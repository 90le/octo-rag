package quality

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// RetryFailedQualityReviews executes the RetryFailedQualityReviews operation on Service.
func (s *Service) RetryFailedQualityReviews(ctx context.Context, scopeID, messageID string) (int64, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return 0, shared.ErrDenied
	}
	q := s.DB.WithContext(ctx).Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND state = 'failed'", p.TenantID)
	if scopeID != "" {
		q = q.Where("scope_id = ?", scopeID)
	}
	if messageID != "" {
		q = q.Where("message_id = ?", messageID)
	}
	res := q.Updates(map[string]any{
		"state":         "queued",
		"attempt_count": 0,
		"available_at":  nil,
		"updated_at":    time.Now().UTC(),
	})
	return res.RowsAffected, res.Error
}

// LoadQualityRowsV3 executes the LoadQualityRowsV3 operation on Service.
func (s *Service) LoadQualityRowsV3(
	ctx context.Context, scopeID string, f shared.QualityFilterV3,
) ([]shared.QualityRow, []shared.QualityLibrary, bool, time.Time, time.Time, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, nil, false, time.Time{}, time.Time{}, shared.ErrDenied
	}
	if f.To.IsZero() {
		f.To = time.Now().UTC()
	}
	if f.From.IsZero() {
		f.From = f.To.AddDate(0, 0, -14)
	}
	if !f.From.Before(f.To) || f.To.After(f.From.AddDate(0, 0, 93)) || len(f.Keyword) > 600 || f.Page > 10000 {
		return nil, nil, false, time.Time{}, time.Time{}, shared.ErrInvalid
	}

	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var scopes []octointegration.Scope
	if err := quiet.Where("tenant_id = ? AND sync_status = 'verified' AND verified_at IS NOT NULL", p.TenantID).
		Find(&scopes).Error; err != nil {
		return nil, nil, false, time.Time{}, time.Time{}, err
	}
	scopeByID := map[string]*octointegration.Scope{}
	for i := range scopes {
		scopeByID[scopes[i].ID] = &scopes[i]
	}

	var kbs []struct{ ID, Name string }
	if err := quiet.Table("knowledge_bases").
		Select("id, name").
		Where("tenant_id = ? AND deleted_at IS NULL", p.TenantID).
		Order("name, id").
		Find(&kbs).Error; err != nil {
		return nil, nil, false, time.Time{}, time.Time{}, err
	}
	libraries := make([]shared.QualityLibrary, 0, len(kbs))
	validKBs := map[string]bool{}
	for _, kb := range kbs {
		if strings.HasPrefix(kb.Name, "__") {
			continue
		}
		validKBs[kb.ID] = true
		libraries = append(libraries, shared.QualityLibrary{ID: kb.ID, Name: kb.Name})
	}

	botNames := map[string]string{}
	var channels []struct{ ID, Name string }
	if quiet.Table("im_channels").
		Select("id, name").
		Where("tenant_id = ? AND platform = 'octo' AND deleted_at IS NULL", p.TenantID).
		Find(&channels).
		Error == nil {
		for _, ch := range channels {
			botNames[ch.ID] = ch.Name
		}
	}

	q := quiet.Table("octo_message_inbox").
		Select("channel_id, message_id, input, authority, reply, state, created_at").
		Where("tenant_id = ? AND state IN ? AND created_at >= ? AND created_at < ?",
			p.TenantID, []string{"delivered", "failed"}, f.From, f.To)
	if f.ChannelID != "" {
		q = q.Where("channel_id = ?", f.ChannelID)
	}
	if scopeID != "" {
		q = q.Where("authority LIKE ?", `%"ScopeID":"`+scopeID+`"%`)
	}
	cursor, err := q.Order("created_at DESC, message_id DESC").Rows()
	if err != nil {
		return nil, nil, false, time.Time{}, time.Time{}, err
	}
	defer func() { _ = cursor.Close() }()

	const candidateLimit = 12000
	rows := []shared.QualityRow{}
	truncated := false
	for count := 0; cursor.Next(); count++ {
		if count == candidateLimit {
			truncated = true
			break
		}
		var entry struct {
			ChannelID, MessageID, Input, Authority, Reply, State string
			CreatedAt                                            time.Time
		}
		if err := s.DB.ScanRows(cursor, &entry); err != nil {
			return nil, nil, false, time.Time{}, time.Time{}, err
		}
		row, ok := ParseQualityInboxV3(
			entry.ChannelID,
			entry.MessageID,
			entry.Input,
			entry.Authority,
			entry.Reply,
			entry.State,
			entry.CreatedAt,
			scopeByID,
			validKBs,
			botNames,
		)
		if !ok {
			continue
		}
		if scopeID != "" && row.ScopeID != scopeID {
			continue
		}
		if f.SourceType == "dm" && row.SourceType != "dm" {
			continue
		}
		if f.SourceType == "group" && row.SourceType != "group" {
			continue
		}
		if f.SourceType == "subarea" && row.SourceType != "subarea" {
			continue
		}
		if !f.IncludeDM && row.SourceType == "dm" {
			continue
		}
		if f.LibraryID != "" && !shared.Contains(row.Libraries, f.LibraryID) {
			continue
		}
		rows = append(rows, row)
	}
	if err := cursor.Err(); err != nil {
		return nil, nil, false, time.Time{}, time.Time{}, err
	}

	if err := s.EnrichQualityV3(ctx, p.TenantID, rows); err != nil {
		return nil, nil, false, time.Time{}, time.Time{}, err
	}

	kept := rows[:0]
	for _, row := range rows {
		if IsQualityDeleted(row) {
			continue
		}
		kept = append(kept, row)
	}
	rows = kept

	counts := map[string]int{}
	for _, row := range rows {
		if IsQualityActive(row) && row.Outcome == "suspected_gap" {
			counts[row.GroupKey]++
		}
	}
	for i := range rows {
		rows[i].Repeats = counts[rows[i].GroupKey]
	}
	return rows, libraries, truncated, f.From, f.To, nil
}

// QueryQualityV3 executes the QueryQualityV3 operation on Service.
func (s *Service) QueryQualityV3(
	ctx context.Context, scopeID string, f shared.QualityFilterV3,
) (*shared.QualityPage, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	f.Page = max(1, f.Page)
	if f.PageSize <= 0 {
		f.PageSize = 20
	}
	f.PageSize = min(f.PageSize, 100)

	rows, libraries, truncated, fromAt, toAt, err := s.LoadQualityRowsV3(ctx, scopeID, f)
	if err != nil {
		return nil, err
	}
	f.From, f.To = fromAt, toAt

	keyword := strings.ToLower(strings.TrimSpace(f.Keyword))
	cb := s.Callbacks()
	if keyword != "" && len(rows) > 0 && cb.ResolveOctoUserNames != nil {
		byChannel := map[string][]string{}
		for _, r := range rows {
			if r.UserID != "" && (r.AskerName == "" || r.AskerName == r.UserID) {
				byChannel[r.ChannelID] = append(byChannel[r.ChannelID], r.UserID)
			}
		}
		resolved := map[string]string{}
		for chID, uids := range byChannel {
			for uid, nick := range s.ResolveOctoNicknames(ctx, p.TenantID, chID, uids) {
				if nick != "" {
					resolved[uid] = nick
				}
			}
		}
		for i := range rows {
			if nick := resolved[rows[i].UserID]; nick != "" {
				rows[i].AskerName = nick
				if rows[i].SourceType == "dm" {
					rows[i].ScopeName = "私聊 · " + nick
				}
			}
		}
	}
	scopedRows := make([]shared.QualityRow, 0, len(rows))
	for _, row := range rows {
		if (f.Group != "" && f.Group != row.GroupKey) ||
			(f.Topic != "" && (row.Review == nil || row.Review.Topic != f.Topic)) ||
			(keyword != "" && !strings.Contains(
				strings.ToLower(row.Question+"\n"+row.Answer+"\n"+row.ScopeName+"\n"+row.AskerName+"\n"+row.UserID),
				keyword)) {
			continue
		}
		scopedRows = append(scopedRows, row)
	}
	filtered := make([]shared.QualityRow, 0, len(scopedRows))
	for _, row := range scopedRows {
		if !QualityMatchesV3(row, f.Outcome) {
			continue
		}
		filtered = append(filtered, row)
	}

	stats := QualityStats(scopedRows)
	stats.Counts = QualityCategoryCounts(scopedRows)
	page := &shared.QualityPage{
		Rows:       []shared.QualityRow{},
		Libraries:  libraries,
		SampleSize: stats.Questions,
		Truncated:  truncated,
		Since:      f.From,
		Until:      f.To,
		Total:      len(filtered),
		Stats:      stats,
	}
	start := min(len(filtered), (f.Page-1)*f.PageSize)
	page.Rows = append(page.Rows, filtered[start:min(start+f.PageSize, len(filtered))]...)
	if len(page.Rows) > 0 && cb.ResolveOctoUserNames != nil {
		byChannel := map[string][]string{}
		for _, r := range page.Rows {
			if r.UserID != "" && (r.AskerName == "" || r.AskerName == r.UserID) {
				byChannel[r.ChannelID] = append(byChannel[r.ChannelID], r.UserID)
			}
		}
		resolved := map[string]string{}
		for chID, uids := range byChannel {
			for uid, nick := range s.ResolveOctoNicknames(ctx, p.TenantID, chID, uids) {
				if nick != "" {
					resolved[uid] = nick
				}
			}
		}
		for i := range page.Rows {
			if nick := resolved[page.Rows[i].UserID]; nick != "" {
				page.Rows[i].AskerName = nick
				if page.Rows[i].SourceType == "dm" {
					page.Rows[i].ScopeName = "私聊 · " + nick
				}
			}
		}
	}
	return page, nil
}

// ParseQualityInboxV3 implements the ParseQualityInboxV3 operation.
func ParseQualityInboxV3(
	channelID, messageID, rawInput, rawAuthority, reply, state string,
	createdAt time.Time,
	scopeByID map[string]*octointegration.Scope,
	validKBs map[string]bool,
	botNames map[string]string,
) (shared.QualityRow, bool) {
	var input struct {
		MessageType, UserID, UserName, Content, ChatType string
		Extra                                            map[string]string
	}
	var authority struct {
		AccountID, ScopeID string
		KnowledgeBaseIDs   []string
	}
	if json.Unmarshal([]byte(rawInput), &input) != nil ||
		json.Unmarshal([]byte(rawAuthority), &authority) != nil ||
		input.MessageType != "text" || input.UserID == "" ||
		input.Extra["octo_card_event_key"] != "" {
		return shared.QualityRow{}, false
	}
	question := input.Content
	if clean, ok := types.OctoAddressedQuestion(input.Extra); ok {
		question = clean
	}
	question = strings.TrimSpace(question)
	if _, _, cmd := shared.Confirmation(question); cmd || strings.HasPrefix(question, "/") || question == "" {
		return shared.QualityRow{}, false
	}

	isDirect := input.ChatType == "direct" || authority.ScopeID == ""
	srcType := "group"
	scopeName := ""
	if isDirect {
		srcType = "dm"
		scopeName = "私聊 · " + shared.FirstNonEmpty(input.UserName, input.UserID)
	} else {
		sc := scopeByID[authority.ScopeID]
		if sc == nil {
			return shared.QualityRow{}, false
		}
		scopeName = sc.DisplayName
		if sc.SubareaID != "" {
			srcType = "subarea"
		}
	}

	libs := make([]string, 0, len(authority.KnowledgeBaseIDs))
	for _, kb := range authority.KnowledgeBaseIDs {
		if len(validKBs) == 0 || validKBs[kb] {
			libs = append(libs, kb)
		}
	}
	evidence := shared.QualityTurn{}
	_ = json.Unmarshal([]byte(input.Extra[shared.QualityTurnKey]), &evidence)
	inbox := QualityInboxRow{
		MessageID: messageID,
		Input:     rawInput,
		Authority: rawAuthority,
		Reply:     reply,
		State:     state,
		CreatedAt: createdAt,
	}
	row := shared.QualityRow{
		ID:          messageID,
		Question:    shared.LimitQualityText(question, 4000),
		Answer:      shared.LimitQualityText(reply, 8000),
		Outcome:     QualityOutcome(inbox, evidence),
		CreatedAt:   createdAt,
		SourceType:  srcType,
		ScopeID:     authority.ScopeID,
		ScopeName:   scopeName,
		ChannelID:   channelID,
		BotName:     botNames[channelID],
		AskerName:   shared.FirstNonEmpty(input.UserName, input.UserID),
		Interrupted: state != "delivered",
		UserID:      input.UserID,
		Name:        input.UserName,
		Libraries:   libs,
	}
	if state != "delivered" {
		row.Answer = ""
	}
	for _, src := range evidence.Sources {
		if (len(libs) == 0 || shared.Contains(libs, src.Library)) && (src.WikiSlug != "" || src.ChunkID != "") &&
			len(row.Sources) < 12 {
			row.Sources = append(row.Sources, src)
		}
	}
	sortedLibs := append([]string(nil), libs...)
	sort.Strings(sortedLibs)
	if isDirect {
		row.GroupKey = "dm:" + shared.Digest(
			"dm",
			channelID,
			input.UserID,
			QualityQuestionKey(row.Question),
			strings.Join(sortedLibs, ","),
		)
	} else {
		row.GroupKey = shared.Digest(authority.ScopeID, channelID,
			QualityQuestionKey(row.Question), strings.Join(sortedLibs, ","))
	}
	return row, true
}

// EnrichQualityV3 executes the EnrichQualityV3 operation on Service.
func (s *Service) EnrichQualityV3(ctx context.Context, tenant uint64, rows []shared.QualityRow) error {
	if len(rows) == 0 {
		return nil
	}
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	for i := 0; i < len(rows); i += 80 {
		window := rows[i:min(i+80, len(rows))]
		ids := make([]string, 0, len(window))
		for _, r := range window {
			ids = append(ids, r.ID)
		}
		var reviews []shared.QualityReview
		if err := quiet.Model(&shared.QualityReview{}).
			Where("tenant_id = ? AND message_id IN ?", tenant, ids).
			Find(&reviews).Error; err != nil {
			return err
		}
		byMsg := map[string]shared.QualityReview{}
		for _, rv := range reviews {
			if prev, exists := byMsg[rv.MessageID]; !exists {
				byMsg[rv.MessageID] = rv
			} else {
				byMsg[rv.MessageID] = MergeQualityReviewRows(prev, rv)
			}
		}
		for j := range window {
			if rv, ok := byMsg[window[j].ID]; ok {
				view := rv.View()
				window[j].Review = &view
				if rv.GroupID != "" && window[j].SourceType != "dm" {
					window[j].GroupKey = rv.GroupID
				}
			}
		}
		var msgs []struct {
			RequestID   string
			IsCompleted bool
			AgentSteps  string
		}
		if quiet.Table("messages").Select("request_id, is_completed, agent_steps").
			Where("role = 'assistant' AND request_id IN ?", ids).Find(&msgs).Error == nil {
			byReq := map[string]struct {
				done  bool
				steps string
			}{}
			for _, m := range msgs {
				byReq[m.RequestID] = struct {
					done  bool
					steps string
				}{m.IsCompleted, m.AgentSteps}
			}
			for j := range window {
				if meta, ok := byReq[window[j].ID]; ok {
					if !meta.done {
						window[j].Interrupted = true
						if window[j].Outcome == "answered" {
							window[j].Outcome = "failed"
						}
					}
					window[j].AgentTrace = ParseAgentTraceSummary(meta.steps)
				}
			}
		}
		if err := s.MarkUnavailableQualitySources(ctx, tenant, window); err != nil {
			return err
		}
	}
	return nil
}

// QualityMatchesV3 implements the QualityMatchesV3 operation.
func QualityMatchesV3(row shared.QualityRow, outcome string) bool {
	return QualityMatches(row, outcome)
}

func qualityStateRank(state string) int {
	switch state {
	case "done":
		return 4
	case "working":
		return 3
	case "queued":
		return 2
	case "failed":
		return 1
	default:
		return 0
	}
}

// MergeQualityReviewRows implements the MergeQualityReviewRows operation.
func MergeQualityReviewRows(a, b shared.QualityReview) shared.QualityReview {
	out := a
	other := b
	if qualityStateRank(b.State) > qualityStateRank(a.State) ||
		(qualityStateRank(b.State) == qualityStateRank(a.State) && b.UpdatedAt.After(a.UpdatedAt)) {
		out, other = b, a
	}
	if out.Disposition == "" && other.Disposition != "" {
		out.Disposition = other.Disposition
	}
	if out.IssueID == "" && other.IssueID != "" {
		out.IssueID = other.IssueID
	}
	if out.Topic == "" && other.Topic != "" {
		out.Topic = other.Topic
	}
	if out.GroupID == "" && other.GroupID != "" {
		out.GroupID = other.GroupID
	}
	if out.LibraryID == "" && other.LibraryID != "" {
		out.LibraryID = other.LibraryID
	}
	return out
}

// ParseAgentTraceSummary implements the ParseAgentTraceSummary operation.
func ParseAgentTraceSummary(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var steps []struct {
		ToolCalls []struct {
			Name string `json:"name"`
		} `json:"tool_calls"`
		Thought string `json:"thought"`
	}
	if json.Unmarshal([]byte(raw), &steps) != nil {
		return nil
	}
	out := []string{}
	for _, st := range steps {
		for _, tc := range st.ToolCalls {
			if tc.Name != "" && len(out) < 8 {
				out = append(out, tc.Name)
			}
		}
	}
	return out
}

// QualityBatchV3 executes the QualityBatchV3 operation on Service.
func (s *Service) QualityBatchV3(ctx context.Context, p shared.Principal, in shared.QualityBatchInput) ([]shared.OperationResult, error) {
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var scopes []octointegration.Scope
	if err := quiet.Where("tenant_id = ? AND sync_status = 'verified' AND verified_at IS NOT NULL", p.TenantID).
		Find(&scopes).Error; err != nil {
		return nil, err
	}
	scopeByID := map[string]*octointegration.Scope{}
	for i := range scopes {
		scopeByID[scopes[i].ID] = &scopes[i]
	}
	var kbs []struct{ ID, Name string }
	if err := quiet.Table("knowledge_bases").
		Select("id, name").
		Where("tenant_id = ? AND deleted_at IS NULL", p.TenantID).
		Find(&kbs).Error; err != nil {
		return nil, err
	}
	validKBs := map[string]bool{}
	for _, kb := range kbs {
		if !strings.HasPrefix(kb.Name, "__") {
			validKBs[kb.ID] = true
		}
	}

	var linked shared.Issue
	if in.Action == "link" {
		if !shared.ValidText(in.Value, 128) {
			return nil, shared.ErrInvalid
		}
		if err := s.IssueQuery(ctx, p, shared.IssueFilter{Visibility: "all"}).Where("id = ?",
			in.Value).Take(&linked).Error; err != nil {
			return nil, shared.ErrDenied
		}
	}

	loadInboxRow := func(tx *gorm.DB, msgID string) (shared.QualityRow, error) {
		var entry struct {
			ChannelID, MessageID, Input, Authority, Reply, State string
			CreatedAt                                            time.Time
		}
		if err := tx.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
			Table("octo_message_inbox").
			Select("channel_id, message_id, input, authority, reply, state, created_at").
			Where("tenant_id = ? AND message_id = ? AND state IN ?",
				p.TenantID, msgID, []string{"delivered", "failed"}).
			Take(&entry).Error; err != nil {
			return shared.QualityRow{}, err
		}
		row, ok := ParseQualityInboxV3(
			entry.ChannelID,
			entry.MessageID,
			entry.Input,
			entry.Authority,
			entry.Reply,
			entry.State,
			entry.CreatedAt,
			scopeByID,
			validKBs,
			nil,
		)
		if !ok {
			return shared.QualityRow{}, shared.ErrDenied
		}
		return row, nil
	}

	groupID := ""
	var canonical shared.QualityRow
	switch in.Action {
	case "split":
		groupID = uuid.NewString()
	case "merge":
		var err error
		canonical, err = loadInboxRow(s.DB, in.Value)
		if err != nil {
			return nil, err
		}
		if canonical.SourceType == "dm" {
			return nil, shared.ErrDenied
		}
		groupID = canonical.GroupKey
		var saved shared.QualityReview
		if quiet.Where("tenant_id = ? AND channel_id = ? AND message_id = ?", p.TenantID,
			canonical.ChannelID, canonical.ID).Take(&saved).Error == nil && saved.GroupID != "" {
			groupID = saved.GroupID
		}
	}

	seen := map[string]bool{}
	for _, id := range in.Messages {
		if seen[id] || !shared.ValidText(id, 255) {
			return nil, shared.ErrInvalid
		}
		seen[id] = true
	}

	results := make([]shared.OperationResult, 0, len(in.Messages))
	for _, id := range in.Messages {
		err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			row, err := loadInboxRow(tx, id)
			if err != nil {
				return err
			}
			scoped := s.withDB(tx)
			reviewScopeID := shared.CanonicalQualityReviewScopeID(row.SourceType, row.ScopeID)
			review := shared.QualityReview{
				TenantID:  p.TenantID,
				ChannelID: row.ChannelID,
				ScopeID:   reviewScopeID,
				MessageID: id,
				UpdatedAt: time.Now().UTC(),
			}
			columns := []string{"updated_at"}
			switch in.Action {
			case "review":
				lib := in.LibraryID
				if lib == "" && len(row.Libraries) > 0 {
					lib = row.Libraries[0]
				}
				if !shared.ValidText(lib, 128) || !validKBs[lib] {
					return shared.ErrDenied
				}
				if len(row.Libraries) > 0 && !shared.Contains(row.Libraries, lib) {
					return shared.ErrDenied
				}
				if err := scoped.WriteQualityReview(ctx, review, []string{"updated_at"}); err != nil {
					return err
				}
				change := tx.Model(&shared.QualityReview{}).
					Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ? AND state <> 'working'",
						p.TenantID, row.ChannelID, reviewScopeID, id).
					Updates(map[string]any{
						"state": "queued", "library_id": lib,
						"available_at": nil, "attempt_count": 0,
					})
				if change.Error != nil {
					return change.Error
				}
				if change.RowsAffected != 1 {
					return shared.ErrConflict
				}
				return shared.Audit(
					tx,
					p,
					types.AuditAction("octo.quality.review"),
					id,
					map[string]string{"scope_id": reviewScopeID},
				)
			case "topic":
				review.Topic = strings.TrimSpace(in.Value)
				columns = append(columns, "topic")
			case "disposition":
				if in.Value == "deleted" {
					var existing shared.QualityReview
					if err := tx.Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
						p.TenantID, row.ChannelID, reviewScopeID,
						id).Take(&existing).Error; err != nil || existing.Disposition != "trash" {
						return shared.ErrConflict
					}
				}
				review.Disposition = in.Value
				columns = append(columns, "disposition")
			case "archive":
				review.Disposition = "archived"
				columns = append(columns, "disposition")
			case "trash":
				review.Disposition = "trash"
				columns = append(columns, "disposition")
			case "restore":
				review.Disposition = ""
				columns = append(columns, "disposition")
			case "delete":
				var existing shared.QualityReview
				if err := tx.Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
					p.TenantID, row.ChannelID, reviewScopeID,
					id).Take(&existing).Error; err != nil || existing.Disposition != "trash" {
					return shared.ErrConflict
				}
				review.Disposition = "deleted"
				columns = append(columns, "disposition")
			case "link":
				if len(row.Libraries) > 0 && !shared.Contains(row.Libraries, linked.KnowledgeBaseID) {
					return shared.ErrDenied
				}
				review.IssueID = linked.ID
				review.Disposition = ""
				columns = append(columns, "issue_id", "disposition")
			case "unlink":
				review.IssueID = ""
				columns = append(columns, "issue_id")
			case "merge":
				if row.SourceType == "dm" || row.ScopeID != canonical.ScopeID ||
					!SameQualityLibraries(row.Libraries, canonical.Libraries) {
					return shared.ErrDenied
				}
				review.GroupID = groupID
				columns = append(columns, "group_id")
			case "split":
				if row.SourceType == "dm" {
					return shared.ErrDenied
				}
				review.GroupID = groupID
				columns = append(columns, "group_id")
			}
			if err := scoped.WriteQualityReview(ctx, review, columns); err != nil {
				return err
			}
			return shared.Audit(
				tx,
				p,
				types.AuditAction("octo.quality."+in.Action),
				id,
				map[string]string{"scope_id": row.ScopeID},
			)
		})
		results = append(results, shared.OperationResult{ID: id, State: shared.OperationState(err)})
	}
	return results, nil
}

// AnalyzeQualityDM executes the AnalyzeQualityDM operation on Service.
func (s *Service) AnalyzeQualityDM(
	ctx context.Context, models shared.QualityModelResolver, p shared.Principal, input shared.QualityAnalysisInput,
) (*shared.QualityDraft, error) {
	if !shared.ValidText(input.LibraryID, 128) || len(input.Messages) != 1 || !shared.ValidText(input.Messages[0], 255) {
		return nil, shared.ErrInvalid
	}
	if _, err := s.CheckKB(ctx, p, input.LibraryID, false); err != nil {
		return nil, err
	}
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var entry struct {
		ChannelID, MessageID, Input, Authority, Reply, State string
		CreatedAt                                            time.Time
	}
	if err := quiet.Table("octo_message_inbox").
		Select("channel_id, message_id, input, authority, reply, state, created_at").
		Where("tenant_id = ? AND message_id = ? AND state IN ?",
			p.TenantID, input.Messages[0], []string{"delivered", "failed"}).
		Take(&entry).Error; err != nil {
		return nil, err
	}
	validKBs := map[string]bool{input.LibraryID: true}
	row, ok := ParseQualityInboxV3(
		entry.ChannelID,
		entry.MessageID,
		entry.Input,
		entry.Authority,
		entry.Reply,
		entry.State,
		entry.CreatedAt,
		nil,
		validKBs,
		nil,
	)
	if !ok || row.SourceType != "dm" {
		return nil, shared.ErrDenied
	}
	scope := &shared.QualityScope{Scope: &octointegration.Scope{TenantID: p.TenantID}}
	excerpts, err := s.QualityMaterials(ctx, scope, input.LibraryID, []shared.QualityRow{row})
	if err != nil {
		return nil, err
	}
	settings, err := s.ReadQualitySettings(ctx, p.TenantID)
	if err != nil {
		return nil, err
	}
	modelID := settings.ModelID
	if modelID == "" {
		var ch struct{ ModelID string }
		if quiet.Table("im_channels AS c").
			Select("a.config->>'model_id' AS model_id").
			Joins("JOIN custom_agents a ON a.id = c.agent_id AND a.tenant_id = c.tenant_id AND a.deleted_at IS NULL").
			Where("c.tenant_id = ? AND c.id = ? AND c.deleted_at IS NULL", p.TenantID, entry.ChannelID).
			Take(&ch).Error == nil {
			modelID = ch.ModelID
		}
	}
	finding, err := AssessQualityWithTopics(ctx, models, modelID, excerpts, s.LoadTenantTopTopics(ctx, p.TenantID))
	if err != nil {
		return nil, err
	}
	signature := QualitySignature(excerpts)
	review := shared.QualityReview{
		TenantID:  p.TenantID,
		ChannelID: entry.ChannelID,
		ScopeID:   "",
		MessageID: row.ID,
		LibraryID: input.LibraryID,
	}
	if err := s.RecordQualityFinding(ctx, review, modelID, finding, signature); err != nil {
		return nil, err
	}
	return &shared.QualityDraft{Finding: finding, Excerpts: excerpts}, nil
}

// ReadQualityStatus executes the ReadQualityStatus operation on Service.
func (s *Service) ReadQualityStatus(ctx context.Context, tenant uint64) (*shared.QualityStatusView, error) {
	settings, err := s.ReadQualitySettings(ctx, tenant)
	if err != nil {
		return nil, err
	}
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	out := &shared.QualityStatusView{
		Enabled:       settings.Enabled,
		ModelID:       settings.ModelID,
		PerRun:        settings.PerRun,
		DailyLimit:    settings.DailyLimit,
		SamplePercent: settings.SamplePercent,
	}
	if v, ok := qualityRunNowGuard.Load(tenant); ok {
		out.RunningNow, _ = v.(bool)
	}
	now := time.Now().UTC()
	day := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	dayStart := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location()).UTC()
	_ = quiet.Model(&shared.QualityAttempt{}).
		Where("tenant_id = ? AND started_at >= ?", tenant, dayStart).
		Count(&out.TodayUsed).
		Error

	var stateCounts []struct {
		State string
		Cnt   int64
	}
	if quiet.Model(&shared.QualityReview{}).
		Select("state, COUNT(*) AS cnt").
		Where("tenant_id = ? AND disposition NOT IN ?", tenant, []string{"trash", "deleted"}).
		Group("state").Find(&stateCounts).Error == nil {
		for _, sc := range stateCounts {
			switch sc.State {
			case "queued":
				out.Queued = sc.Cnt
			case "working":
				out.Working = sc.Cnt
			case "failed":
				out.Failed = sc.Cnt
			case "done":
				out.Done = sc.Cnt
			}
		}
	}
	_ = quiet.Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND (scope_id = '' OR scope_id LIKE 'dm:%') AND state = 'done' AND disposition NOT IN ?",
			tenant, []string{"trash", "deleted"}).
		Count(&out.DMReviewed).Error
	return out, nil
}

// TriggerTenantQualityRunAsync executes the TriggerTenantQualityRunAsync operation on Service.
func (s *Service) TriggerTenantQualityRunAsync(tenant uint64, models shared.QualityModelResolver) bool {
	if models == nil {
		return false
	}
	if _, loaded := qualityRunNowGuard.LoadOrStore(tenant, true); loaded {
		return false
	}
	go func() {
		defer qualityRunNowGuard.Delete(tenant)
		runCtx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if err := s.RunQualityReviewsForTenant(runCtx, tenant, models); err != nil {
			logger.Warnf(runCtx, "[Octo] manual quality review incomplete: %v", err)
		}
	}()
	return true
}

// RunQualityReviewsForTenant executes the RunQualityReviewsForTenant operation on Service.
func (s *Service) RunQualityReviewsForTenant(ctx context.Context, tenant uint64, models shared.QualityModelResolver) error {
	if models == nil || tenant == 0 {
		return shared.ErrInvalid
	}
	now := time.Now().UTC()
	tenantCtx := QualityWorkerContext(ctx, tenant)
	setting, err := s.ReadQualitySettings(tenantCtx, tenant)
	if err != nil {
		return err
	}
	if err := s.DB.WithContext(tenantCtx).Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND state = 'working' AND available_at <= ?", tenant, now).
		Update("state", gorm.Expr("CASE WHEN attempt_count >= 3 THEN 'failed' ELSE 'queued' END")).Error; err != nil {
		return err
	}
	discoveryErr := s.ScheduleQualityCandidates(tenantCtx, setting, now)
	return errors.Join(discoveryErr, s.DispatchQualityReviews(tenantCtx, models, now, tenant))
}

// QualityWorkerContext implements the QualityWorkerContext operation.
func QualityWorkerContext(ctx context.Context, tenant uint64) context.Context {
	const worker = "octo-quality-worker"
	ctx = types.WithCaller(ctx, types.Caller{TenantID: tenant, UserID: worker, Role: types.TenantRoleAdmin})
	ctx = types.WithExecutionTenant(ctx, tenant)
	return shared.WithPrincipal(ctx, shared.Principal{TenantID: tenant, UserID: worker, Console: true, ChannelID: "console"})
}

// RunQualityReviews executes the RunQualityReviews operation on Service.
func (s *Service) RunQualityReviews(ctx context.Context, models shared.QualityModelResolver) error {
	if models == nil {
		return nil
	}
	now := time.Now().UTC()
	q := s.DB.WithContext(ctx)
	if err := q.Model(&shared.QualityReview{}).Where("state = ? AND available_at <= ?", "working", now).
		Update("state", gorm.Expr("CASE WHEN attempt_count >= 3 THEN 'failed' ELSE 'queued' END")).Error; err != nil {
		return err
	}
	discoveryErr := s.DiscoverQualityReviews(ctx, now, s.ScheduleQualityCandidates)
	return errors.Join(discoveryErr, s.DispatchQualityReviews(ctx, models, time.Now().UTC(), 0))
}

// DiscoverQualityReviews executes the DiscoverQualityReviews operation on Service.
func (s *Service) DiscoverQualityReviews(ctx context.Context, now time.Time, schedule func(context.Context, shared.QualitySettings, time.Time) error) error {
	budget := time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		budget = min(budget, time.Until(deadline)/4)
	}
	discovery, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	var settings []shared.QualitySettings
	const batch = 100
	after := s.QualityDiscoveryCursor.Load()
	q := s.DB.WithContext(discovery).Where("enabled = TRUE").Order("tenant_id").Limit(batch)
	if err := q.Session(&gorm.Session{}).Where("tenant_id > ?", after).Find(&settings).Error; err != nil {
		return err
	}
	if len(settings) == 0 && after != 0 {
		if err := q.Find(&settings).Error; err != nil {
			return err
		}
	}
	var discoveryErr error
	for _, setting := range settings {
		if err := discovery.Err(); err != nil {
			return errors.Join(discoveryErr, err)
		}
		s.QualityDiscoveryCursor.Store(setting.TenantID)
		if err := schedule(QualityWorkerContext(discovery, setting.TenantID), setting, now); err != nil {
			discoveryErr = errors.Join(discoveryErr, err)
		}
	}
	return discoveryErr
}

func qualityBudgetStart(now time.Time) time.Time {
	day := now.In(time.FixedZone("Asia/Shanghai", 8*3600))
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, day.Location()).UTC()
}

// PendingQualityReviews executes the PendingQualityReviews operation on Service.
func (s *Service) PendingQualityReviews(ctx context.Context, now time.Time, tenant uint64) ([]shared.QualityReview, error) {
	db := s.DB.WithContext(ctx)
	items := db.Model(&shared.QualityReview{}).
		Select("tenant_id,channel_id,scope_id,message_id,library_id,attempt_count, ROW_NUMBER() OVER (PARTITION BY tenant_id ORDER BY updated_at,channel_id,scope_id,message_id) AS turn_rank").
		Where("state = 'queued' AND (available_at IS NULL OR available_at <= ?)", now)
	usage := db.Model(&shared.QualityAttempt{}).Select("tenant_id,COUNT(*) AS used,MAX(started_at) AS last_served").
		Where("started_at >= ?", qualityBudgetStart(now)).Group("tenant_id")
	if tenant != 0 {
		items = items.Where("tenant_id = ?", tenant)
		usage = usage.Where("tenant_id = ?", tenant)
	}
	defaults := QualityDefaults(0)
	var pending []shared.QualityReview
	err := db.Table("(?) AS jobs", items).Select("jobs.*").
		Joins("LEFT JOIN octo_quality_settings cfg ON cfg.tenant_id = jobs.tenant_id").
		Joins("LEFT JOIN (?) AS budget ON budget.tenant_id = jobs.tenant_id", usage).
		Where("jobs.turn_rank <= COALESCE(cfg.per_run, ?) AND jobs.turn_rank + COALESCE(budget.used,0) <= COALESCE(cfg.daily_limit, ?)", defaults.PerRun, defaults.DailyLimit).
		Order("jobs.turn_rank, CASE WHEN budget.last_served IS NULL THEN 0 ELSE 1 END, budget.last_served, jobs.tenant_id").
		Limit(300).Find(&pending).Error
	return pending, err
}

// DispatchQualityReviews executes the DispatchQualityReviews operation on Service.
func (s *Service) DispatchQualityReviews(ctx context.Context, models shared.QualityModelResolver, now time.Time, tenant uint64) error {
	pending, err := s.PendingQualityReviews(ctx, now, tenant)
	if err != nil || len(pending) == 0 {
		return err
	}
	byTenant := make(map[uint64]shared.QualitySettings)
	var ids []uint64
	for _, item := range pending {
		if _, seen := byTenant[item.TenantID]; !seen {
			ids = append(ids, item.TenantID)
			byTenant[item.TenantID] = QualityDefaults(item.TenantID)
		}
	}
	var settings []shared.QualitySettings
	if err := s.DB.WithContext(ctx).Where("tenant_id IN ?", ids).Find(&settings).Error; err != nil {
		return err
	}
	for _, setting := range settings {
		byTenant[setting.TenantID] = setting
	}

	const maxConcurrency = 4
	sem := make(chan struct{}, maxConcurrency)
	var wg sync.WaitGroup
	var errs []error
	var mu sync.Mutex
	record := func(err error) {
		if err != nil {
			mu.Lock()
			errs = append(errs, err)
			mu.Unlock()
		}
	}
dispatch:
	for _, item := range pending {
		select {
		case <-ctx.Done():
			break dispatch
		case sem <- struct{}{}:
		}
		tenantCtx := QualityWorkerContext(ctx, item.TenantID)
		setting := byTenant[item.TenantID]
		if err := s.ReserveQualityAttempt(tenantCtx, item, setting); err != nil {
			<-sem
			if !errors.Is(err, shared.ErrConflict) {
				record(err)
			}
			continue
		}
		wg.Add(1)
		go func() {
			defer func() { <-sem; wg.Done() }()
			record(s.ExecuteQualityReview(tenantCtx, models, item, setting))
		}()
	}
	wg.Wait()
	return errors.Join(ctx.Err(), errors.Join(errs...))
}

// ReserveQualityAttempt executes the ReserveQualityAttempt operation on Service.
func (s *Service) ReserveQualityAttempt(ctx context.Context, item shared.QualityReview, settings shared.QualitySettings) error {
	now := time.Now().UTC()
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if settings.UpdatedAt.IsZero() {
			settings.UpdatedAt = now
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&settings).Error; err != nil {
				return err
			}
		}
		var lock shared.QualitySettings
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("tenant_id = ?", item.TenantID).Take(&lock).Error; err != nil {
			return err
		}
		var count int64
		start := qualityBudgetStart(now)
		if err := tx.Model(&shared.QualityAttempt{}).Where("tenant_id = ? AND started_at >= ?", item.TenantID, start).
			Count(&count).Error; err != nil {
			return err
		}
		if count >= int64(lock.DailyLimit) {
			return shared.ErrConflict
		}
		match := tx.Model(&shared.QualityReview{}).Where(
			"tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
			item.TenantID, item.ChannelID, item.ScopeID, item.MessageID,
		).Where("state = ? AND attempt_count = ?", "queued", item.AttemptCount).Updates(map[string]any{
			"state": "working", "available_at": now.Add(5 * time.Minute),
			"attempt_count": item.AttemptCount + 1, "updated_at": now,
		})
		if match.Error != nil {
			return match.Error
		}
		if match.RowsAffected != 1 {
			return shared.ErrConflict
		}
		return tx.Create(&shared.QualityAttempt{
			ID: uuid.NewString(), TenantID: item.TenantID, ChannelID: item.ChannelID,
			ScopeID: item.ScopeID, MessageID: item.MessageID, StartedAt: now,
		}).Error
	})
}

// ScheduleQualityCandidates executes the ScheduleQualityCandidates operation on Service.
func (s *Service) ScheduleQualityCandidates(ctx context.Context, setting shared.QualitySettings, now time.Time) error {
	var scopes []octointegration.Scope
	if err := s.DB.WithContext(ctx).Select("id").
		Where("tenant_id = ? AND sync_status = ?", setting.TenantID, "verified").
		Order("id").Limit(100).Find(&scopes).Error; err != nil {
		return err
	}
	type candidate struct {
		review shared.QualityReview
		risk   int
	}
	var candidates []candidate
	for _, area := range scopes {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		scope, err := s.QualityScope(ctx, area.ID)
		if errors.Is(err, shared.ErrDenied) || errors.Is(err, gorm.ErrRecordNotFound) {
			continue
		}
		if err != nil {
			return err
		}
		rows, _, err := s.CollectQuality(ctx, scope, now.AddDate(0, 0, -14), now)
		if err != nil {
			return err
		}
		if err := s.EnrichQuality(ctx, scope, rows); err != nil {
			return err
		}
		for _, row := range rows {
			if len(row.Libraries) == 0 ||
				(row.Review != nil && (row.Review.State != "" || row.Review.Disposition != "" ||
					row.Review.IssueID != "")) {
				continue
			}
			risk := 0
			if row.Interrupted || row.Outcome != "answered" || row.UnavailableSources > 0 {
				risk = 2
			}
			bucket, _ := strconv.ParseUint(shared.Digest(row.ID)[:4], 16, 32)
			if risk == 0 && int(bucket%100) >= setting.SamplePercent {
				continue
			}
			library := row.Libraries[0]
			if len(row.Sources) > 0 {
				library = row.Sources[0].Library
			}
			candidates = append(candidates, candidate{
				review: shared.QualityReview{
					TenantID: scope.TenantID, ScopeID: scope.ID, ChannelID: scope.ChannelID,
					MessageID: row.ID, LibraryID: library, State: "queued", UpdatedAt: now,
				},
				risk: risk,
			})
		}
	}

	dmRows, _, _, _, _, dmErr := s.LoadQualityRowsV3(ctx, "", shared.QualityFilterV3{
		QualityFilter: shared.QualityFilter{From: now.AddDate(0, 0, -14), To: now},
		SourceType:    "dm",
		IncludeDM:     true,
	})
	if dmErr != nil {
		return dmErr
	}
	for _, row := range dmRows {
		if len(row.Libraries) == 0 ||
			(row.Review != nil && (row.Review.State != "" || row.Review.Disposition != "" ||
				row.Review.IssueID != "")) {
			continue
		}
		risk := 0
		if row.Interrupted || row.Outcome != "answered" || row.UnavailableSources > 0 {
			risk = 2
		}
		bucket, _ := strconv.ParseUint(shared.Digest(row.ID)[:4], 16, 32)
		if risk == 0 && int(bucket%100) >= setting.SamplePercent {
			continue
		}
		library := row.Libraries[0]
		if len(row.Sources) > 0 && row.Sources[0].Library != "" {
			library = row.Sources[0].Library
		}
		candidates = append(candidates, candidate{
			review: shared.QualityReview{
				TenantID: setting.TenantID, ScopeID: "", ChannelID: row.ChannelID,
				MessageID: row.ID, LibraryID: library, State: "queued", UpdatedAt: now,
			},
			risk: risk,
		})
	}

	sort.SliceStable(candidates, func(i, j int) bool { return candidates[i].risk > candidates[j].risk })
	for _, item := range candidates[:min(len(candidates), setting.PerRun)] {
		if err := s.WriteQualityReview(ctx, item.review, []string{"updated_at"}); err != nil {
			return err
		}
		if err := s.DB.WithContext(ctx).Model(&shared.QualityReview{}).
			Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ? AND state = ''",
				item.review.TenantID, item.review.ChannelID, item.review.ScopeID, item.review.MessageID).
			Updates(map[string]any{"state": "queued", "library_id": item.review.LibraryID}).Error; err != nil {
			return err
		}
	}
	return nil
}

// ExecuteQualityReview executes the ExecuteQualityReview operation on Service.
func (s *Service) ExecuteQualityReview(
	ctx context.Context, models shared.QualityModelResolver, item shared.QualityReview, setting shared.QualitySettings,
) error {
	var fields map[string]any
	var err error
	if shared.IsDirectQualityScope(item.ScopeID) {
		fields, err = s.runQualityFindingInbox(ctx, models, item, setting, true)
	} else {
		input := shared.QualityAnalysisInput{
			ScopeID:   item.ScopeID,
			LibraryID: item.LibraryID, Messages: []string{item.MessageID},
		}
		var scope *shared.QualityScope
		scope, err = s.QualityScope(ctx, item.ScopeID)
		if err == nil && scope.ChannelID == item.ChannelID && scope.Permits(item.LibraryID) {
			fields, err = s.runQualityFinding(ctx, models, scope, input, setting)
		} else if err == nil {
			err = shared.ErrDenied
		}
		if err != nil && !errors.Is(err, shared.ErrQualityAnalysis) {
			fields, err = s.runQualityFindingInbox(ctx, models, item, setting, false)
		}
	}
	if err != nil || fields == nil {
		fields = map[string]any{"state": "failed", "available_at": nil, "updated_at": time.Now().UTC()}
		if item.AttemptCount < 2 && errors.Is(err, shared.ErrQualityAnalysis) {
			backoff := time.Duration(item.AttemptCount+1) * time.Minute
			fields["state"], fields["available_at"] = "queued", time.Now().UTC().Add(backoff)
		}
	}
	write, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer stop()
	return s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(write).Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
			item.TenantID, item.ChannelID, item.ScopeID, item.MessageID).
		Where("state = 'working' AND attempt_count = ?", item.AttemptCount+1).Updates(fields).Error
}

func (s *Service) runQualityFindingInbox(
	ctx context.Context, models shared.QualityModelResolver, item shared.QualityReview, settings shared.QualitySettings, requireDM bool,
) (map[string]any, error) {
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var entry struct {
		ChannelID, MessageID, Input, Authority, Reply, State string
		CreatedAt                                            time.Time
	}
	if err := quiet.Table("octo_message_inbox").
		Select("channel_id, message_id, input, authority, reply, state, created_at").
		Where("tenant_id = ? AND channel_id = ? AND message_id = ? AND state IN ?",
			item.TenantID, item.ChannelID, item.MessageID, []string{"delivered", "failed"}).
		Take(&entry).Error; err != nil {
		return nil, err
	}
	var scopes []octointegration.Scope
	scopeByID := map[string]*octointegration.Scope{}
	if !requireDM {
		if err := quiet.Where("tenant_id = ?", item.TenantID).Find(&scopes).Error; err != nil {
			return nil, err
		}
		for i := range scopes {
			scopeByID[scopes[i].ID] = &scopes[i]
		}
	}
	validKBs := map[string]bool{}
	var kbs []struct{ ID string }
	if err := quiet.Table("knowledge_bases").Select("id").
		Where("tenant_id = ? AND deleted_at IS NULL", item.TenantID).Find(&kbs).Error; err != nil {
		return nil, err
	}
	for _, kb := range kbs {
		validKBs[kb.ID] = true
	}
	if len(validKBs) == 0 {
		return nil, shared.ErrDenied
	}
	row, ok := ParseQualityInboxV3(
		entry.ChannelID,
		entry.MessageID,
		entry.Input,
		entry.Authority,
		entry.Reply,
		entry.State,
		entry.CreatedAt,
		scopeByID,
		validKBs,
		nil,
	)
	if !ok || len(row.Libraries) == 0 {
		return nil, shared.ErrDenied
	}
	if requireDM && row.SourceType != "dm" {
		return nil, shared.ErrDenied
	}
	libraryID := item.LibraryID
	if libraryID == "" || (len(validKBs) > 0 && !validKBs[libraryID]) {
		if len(row.Libraries) > 0 {
			libraryID = row.Libraries[0]
		}
	}
	if libraryID != "" && len(row.Libraries) > 0 && !shared.Contains(row.Libraries, libraryID) {
		libraryID = row.Libraries[0]
	}
	scope := &shared.QualityScope{Scope: &octointegration.Scope{TenantID: item.TenantID}}
	excerpts, err := s.QualityMaterials(ctx, scope, libraryID, []shared.QualityRow{row})
	if err != nil {
		return nil, err
	}
	model := settings.ModelID
	if model == "" {
		var ch struct{ ModelID string }
		if quiet.Table("im_channels AS c").
			Select("a.config->>'model_id' AS model_id").
			Joins("JOIN custom_agents a ON a.id = c.agent_id AND a.tenant_id = c.tenant_id AND a.deleted_at IS NULL").
			Where("c.tenant_id = ? AND c.id = ? AND c.deleted_at IS NULL", item.TenantID, item.ChannelID).
			Take(&ch).Error == nil {
			model = ch.ModelID
		}
	}
	finding, err := AssessQualityWithTopics(ctx, models, model, excerpts, s.LoadTenantTopTopics(ctx, item.TenantID))
	if err != nil {
		return nil, err
	}
	signature := QualitySignature(excerpts)
	fields := QualityFindingFields(model, finding, signature)
	fields["library_id"] = libraryID
	fields["topic"] = gorm.Expr("CASE WHEN topic = '' THEN ? ELSE topic END", shared.LimitQualityText(finding.Topic, 120))
	return fields, nil
}

func (s *Service) runQualityFinding(
	ctx context.Context, models shared.QualityModelResolver, scope *shared.QualityScope,
	input shared.QualityAnalysisInput, settings shared.QualitySettings,
) (map[string]any, error) {
	rows, err := s.LoadQualityRows(ctx, scope, input)
	if err != nil {
		return nil, err
	}
	excerpts, err := s.QualityMaterials(ctx, scope, input.LibraryID, rows)
	if err != nil {
		return nil, err
	}
	model := settings.ModelID
	if model == "" {
		model = scope.ModelID
	}
	finding, err := AssessQualityWithTopics(ctx, models, model, excerpts, s.LoadTenantTopTopics(ctx, scope.TenantID))
	if err != nil {
		return nil, err
	}
	fresh, err := s.QualityScope(ctx, input.ScopeID)
	if err != nil || fresh.ChannelID != scope.ChannelID {
		return nil, shared.ErrDenied
	}
	freshRows, err := s.LoadQualityRows(ctx, fresh, input)
	if err != nil {
		return nil, err
	}
	current, err := s.QualityMaterials(ctx, fresh, input.LibraryID, freshRows)
	signature := QualitySignature(excerpts)
	if err != nil || signature != QualitySignature(current) {
		return nil, shared.ErrConflict
	}
	fields := QualityFindingFields(model, finding, signature)
	fields["topic"] = gorm.Expr("CASE WHEN topic = '' THEN ? ELSE topic END", shared.LimitQualityText(finding.Topic, 120))
	return fields, nil
}

// BigramJaccard implements the BigramJaccard operation.
func BigramJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	sharedCount := 0
	for k := range a {
		if b[k] {
			sharedCount++
		}
	}
	union := len(a) + len(b) - sharedCount
	if union == 0 {
		return 0
	}
	return float64(sharedCount) / float64(union)
}

// PreviewAgentTriageWithIssues executes the PreviewAgentTriageWithIssues operation on Service.
func (s *Service) PreviewAgentTriageWithIssues(
	ctx context.Context, in shared.AgentTriageFilterInput, openIssues *shared.IssuePage,
) (*shared.AgentTriagePreview, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	qf := shared.QualityFilterV3{
		QualityFilter: shared.QualityFilter{
			LibraryID: in.KnowledgeBaseID,
			Keyword:   in.Keyword,
		},
		SourceType: in.SourceType,
		ChannelID:  in.ChannelID,
		IncludeDM:  true,
	}
	if in.From != "" {
		if t, e := time.Parse(time.RFC3339, in.From); e == nil {
			qf.From = t
		}
	}
	if in.To != "" {
		if t, e := time.Parse(time.RFC3339, in.To); e == nil {
			qf.To = t
		}
	}
	rows, libraries, _, _, _, err := s.LoadQualityRowsV3(ctx, in.ScopeID, qf)
	if err != nil {
		return nil, err
	}
	kbNames := map[string]string{}
	for _, lib := range libraries {
		kbNames[lib.ID] = lib.Name
	}

	type issueMatcher struct {
		issue    shared.Issue
		features map[string]bool
	}
	matchersByKB := map[string][]issueMatcher{}
	if openIssues != nil {
		for _, iss := range openIssues.Items {
			feat := QualityBigrams(iss.Title + " " + iss.OriginalMessage)
			if len(feat) >= 2 {
				matchersByKB[iss.KnowledgeBaseID] = append(matchersByKB[iss.KnowledgeBaseID], issueMatcher{
					issue:    iss,
					features: feat,
				})
			}
		}
	}

	keyword := strings.ToLower(strings.TrimSpace(in.Keyword))
	out := &shared.AgentTriagePreview{
		AutoDismiss:    []shared.AgentTriageItem{},
		AutoWatch:      []shared.AgentTriageItem{},
		AutoLink:       []shared.AgentTriageItem{},
		CreateIssue:    []shared.AgentTriageItem{},
		UnreviewedIDs:  []string{},
		FailedIDs:      []string{},
		ExistingTopics: s.LoadTenantTopTopics(ctx, p.TenantID),
	}

	for _, row := range rows {
		if !IsQualityActive(row) {
			continue
		}
		if keyword != "" &&
			!strings.Contains(
				strings.ToLower(row.Question+"\n"+row.Answer+"\n"+row.ScopeName+"\n"+row.AskerName),
				keyword,
			) {
			continue
		}
		out.ActiveTotal++

		kbID := ""
		if row.Review != nil && row.Review.LibraryID != "" {
			kbID = row.Review.LibraryID
		} else if len(row.Libraries) > 0 {
			kbID = row.Libraries[0]
		}
		kbName := shared.FirstNonEmpty(kbNames[kbID], kbID)

		isRisky := row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning" ||
			row.UnavailableSources > 0
		base := shared.AgentTriageItem{
			MessageID:         row.ID,
			Question:          shared.LimitQualityText(row.Question, 120),
			SourceType:        row.SourceType,
			ScopeName:         row.ScopeName,
			ScopeID:           row.ScopeID,
			ChannelID:         row.ChannelID,
			KnowledgeBaseID:   kbID,
			KnowledgeBaseName: kbName,
		}
		if row.Review != nil {
			base.Topic = row.Review.Topic
			base.Reason = row.Review.Reason
			base.Confidence = row.Review.Confidence
		}

		if row.Review == nil || row.Review.State == "" {
			if len(out.UnreviewedIDs) < 100 {
				out.UnreviewedIDs = append(out.UnreviewedIDs, row.ID)
			}
		} else if row.Review.State == "failed" {
			if len(out.FailedIDs) < 100 {
				out.FailedIDs = append(out.FailedIDs, row.ID)
			}
		}

		if row.Review != nil && row.Review.State == "done" && row.Review.Suggestion == "dismiss" &&
			!isRisky && row.Outcome == "answered" && row.Repeats <= 1 {
			if base.Reason == "" {
				base.Reason = "AI 复核判定现有答复准确且有据可依，无异常信号"
			}
			if len(out.AutoDismiss) < 80 {
				out.AutoDismiss = append(out.AutoDismiss, base)
			}
			continue
		}

		if row.Review != nil && row.Review.State == "done" && row.Review.Suggestion == "watch" && !isRisky {
			if base.Reason == "" {
				base.Reason = "AI 复核建议持续观察，暂无需建单"
			}
			if len(out.AutoWatch) < 80 {
				out.AutoWatch = append(out.AutoWatch, base)
			}
			continue
		}

		needsIssue := isRisky || (row.Outcome == "suspected_gap" && row.Repeats > 1) ||
			(row.Review != nil && row.Review.State == "done" && row.Review.Suggestion == "process")
		if !needsIssue || kbID == "" {
			continue
		}

		qFeat := QualityBigrams(row.Question)
		bestSim := 0.0
		var bestIssue *shared.Issue
		if len(qFeat) >= 3 {
			for i := range matchersByKB[kbID] {
				m := &matchersByKB[kbID][i]
				sim := BigramJaccard(qFeat, m.features)
				if sim > bestSim {
					bestSim = sim
					bestIssue = &m.issue
				}
			}
		}
		if bestIssue != nil && bestSim >= 0.42 {
			item := base
			item.TargetIssueID = bestIssue.ID
			item.TargetIssueTitle = bestIssue.Title
			item.Similarity = math.Round(bestSim*100) / 100
			if item.Reason == "" {
				item.Reason = "与同知识库在办工单高度相似，建议归并避免重复建单"
			}
			if len(out.AutoLink) < 60 {
				out.AutoLink = append(out.AutoLink, item)
			}
			continue
		}

		item := base
		item.SuggestedKind = SuggestedIssueKind(row)
		if isRisky {
			item.SuggestedKind = "bug"
			if item.Reason == "" {
				item.Reason = "存在对话中断、检索告警或不可读资料（R06：默认按 Bug / 故障排查登记）"
			}
		}
		if row.Review != nil && row.Review.Title != "" {
			item.SuggestedTitle = shared.LimitQualityText(row.Review.Title, 100)
		} else {
			item.SuggestedTitle = shared.LimitQualityText(row.Question, 80)
		}
		if len(out.CreateIssue) < 60 {
			out.CreateIssue = append(out.CreateIssue, item)
		}
	}

	sort.SliceStable(
		out.AutoLink,
		func(i, j int) bool { return out.AutoLink[i].Similarity > out.AutoLink[j].Similarity },
	)
	return out, nil
}

// SummarizeForOperationsReport computes quality statistics for operational reports
// without exposing quality/ internals to reports/.
func (s *Service) SummarizeForOperationsReport(
	ctx context.Context, scope *shared.QualityScope, template, topic string, from, to time.Time,
) (*shared.OperationalReportQualitySummary, error) {
	rows, limited, err := s.CollectQuality(ctx, scope, from, to)
	if err != nil {
		return nil, err
	}
	if err = s.EnrichQuality(ctx, scope, rows); err != nil {
		return nil, err
	}
	if template == "topic" && topic != "" {
		filtered := rows[:0]
		for _, row := range rows {
			if row.Review != nil && row.Review.Topic == topic {
				filtered = append(filtered, row)
			}
		}
		rows = filtered
	}
	repeats := map[string]int{}
	for _, row := range rows {
		if row.Outcome == "suspected_gap" {
			repeats[row.GroupKey]++
		}
	}
	repeated := 0
	attentionPeople := map[string]bool{}
	for i := range rows {
		rows[i].Repeats = repeats[rows[i].GroupKey]
		if rows[i].Outcome == "suspected_gap" && rows[i].Repeats > 1 {
			repeated++
		}
		if QualityMatches(rows[i], "attention") {
			attentionPeople[rows[i].UserID] = true
		}
	}
	stats := QualityStats(rows)
	summary := &shared.OperationalReportQualitySummary{
		Stats:           stats,
		Repeated:        repeated,
		AttentionPeople: len(attentionPeople),
		Limited:         limited,
	}
	if template == "quality" && !limited {
		previous, incomplete, err := s.CollectQuality(ctx, scope, from.Add(-to.Sub(from)), from)
		if err != nil {
			return nil, err
		}
		if !incomplete {
			if err = s.EnrichQuality(ctx, scope, previous); err != nil {
				return nil, err
			}
			old := QualityStats(previous)
			summary.Previous = map[string]int64{
				"questions": int64(old.Questions), "people": int64(old.Users),
				"unavailable": int64(old.Unavailable), "failed": int64(old.Failed),
			}
		}
	}
	return summary, nil
}

// LoadOverviewForRichReport returns aggregate quality stats for ad-hoc rich markdown reports.
func (s *Service) LoadOverviewForRichReport(
	ctx context.Context, scopeID string, f shared.QualityFilterV3,
) (*shared.QualityStatistics, bool, error) {
	rows, _, _, _, _, err := s.LoadQualityRowsV3(ctx, scopeID, f)
	if err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	stats := QualityStats(rows)
	return &stats, true, nil
}
