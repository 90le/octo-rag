package reports

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// HydrateScheduleTargets implements the HydrateScheduleTargets operation.
func HydrateScheduleTargets(s *shared.ReportSchedule) {
	if s == nil {
		return
	}
	if s.SenderChannelID == "" {
		s.SenderChannelID = s.ChannelID
	}
	if strings.TrimSpace(s.DeliveryTargetsJSON) != "" && s.DeliveryTargetsJSON != "[]" {
		var parsed []shared.DeliveryTarget
		if json.Unmarshal([]byte(s.DeliveryTargetsJSON), &parsed) == nil {
			s.DeliveryTargets = parsed
			return
		}
	}
	s.DeliveryTargets = []shared.DeliveryTarget{}
}

// SerializeScheduleTargets implements the SerializeScheduleTargets operation.
func SerializeScheduleTargets(s *shared.ReportSchedule) error {
	if s == nil {
		return nil
	}
	if s.SenderChannelID == "" {
		s.SenderChannelID = s.ChannelID
	}
	if s.ChannelID == "" {
		s.ChannelID = s.SenderChannelID
	}
	if len(s.DeliveryTargets) == 0 {
		if strings.TrimSpace(s.DeliveryTargetsJSON) == "" {
			s.DeliveryTargetsJSON = "[]"
		}
		return nil
	}
	if len(s.DeliveryTargets) > 30 {
		return shared.ErrInvalid
	}
	seen := map[string]bool{}
	clean := make([]shared.DeliveryTarget, 0, len(s.DeliveryTargets))
	for _, t := range s.DeliveryTargets {
		if t.Kind != "group" && t.Kind != "dm" {
			return shared.ErrInvalid
		}
		if t.Kind == "group" && !shared.ValidText(t.GroupID, 128) {
			return shared.ErrInvalid
		}
		if t.Kind == "dm" && !shared.ValidText(t.UID, 128) {
			return shared.ErrInvalid
		}
		if t.Key == "" {
			if t.Kind == "dm" {
				t.Key = "dm:" + t.UID
			} else if t.SubareaID != "" {
				t.Key = "group:" + t.GroupID + ":" + t.SubareaID
			} else {
				t.Key = "group:" + t.GroupID
			}
		}
		if seen[t.Key] {
			continue
		}
		seen[t.Key] = true
		clean = append(clean, t)
	}
	raw, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	s.DeliveryTargets = clean
	s.DeliveryTargetsJSON = string(raw)
	return nil
}

// BotDeliveryTargets executes the BotDeliveryTargets operation on Service.
func (s *Service) BotDeliveryTargets(ctx context.Context, tenant uint64, channelID string) (*shared.BotDeliveryTargetsResponse, error) {
	if !shared.ValidText(channelID, 128) {
		return nil, shared.ErrInvalid
	}
	cb := s.Callbacks()
	var out *shared.BotDeliveryTargetsResponse
	var err error
	if cb.BotDeliveryTargets != nil {
		out, err = cb.BotDeliveryTargets(ctx, tenant, channelID)
	} else {
		out, err = s.FallbackBotDeliveryTargets(ctx, tenant, channelID)
	}
	if err == nil && out != nil {
		out.DMCandidates, err = s.CollectDMCandidates(ctx, tenant, channelID, out.DMCandidates)
	}
	return out, err
}

// VerifyBotFriend executes the VerifyBotFriend operation on Service.
func (s *Service) VerifyBotFriend(ctx context.Context, tenant uint64, channelID, uid string) (*shared.BotFriendVerifyResult, error) {
	if !shared.ValidText(channelID, 128) || !shared.ValidText(uid, 128) {
		return nil, shared.ErrInvalid
	}
	cb := s.Callbacks()
	if cb.BotVerifyFriend == nil {
		return &shared.BotFriendVerifyResult{
			OK:            false,
			UID:           strings.TrimSpace(uid),
			ReasonCode:    "adapter_unavailable",
			ReasonMessage: "当前未连接实时 Octo 适配器，无法校验好友关系",
		}, nil
	}
	return cb.BotVerifyFriend(ctx, tenant, channelID, strings.TrimSpace(uid))
}

// FallbackBotDeliveryTargets executes the FallbackBotDeliveryTargets operation on Service.
func (s *Service) FallbackBotDeliveryTargets(
	ctx context.Context,
	tenant uint64,
	channelID string,
) (*shared.BotDeliveryTargetsResponse, error) {
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var ch struct {
		ID, Name, Credentials string
	}
	if err := quiet.Table("im_channels").Select("id, name, credentials").
		Where("tenant_id = ? AND id = ? AND platform = 'octo' AND deleted_at IS NULL", tenant, channelID).
		Take(&ch).Error; err != nil {
		return nil, err
	}
	accountID := shared.OctoChannelAccountID(ch.Credentials)
	if accountID == "" {
		return nil, shared.ErrDenied
	}
	var scopes []struct {
		octointegration.Scope
		KBCount int
	}
	if err := quiet.Table("octo_scopes AS sc").
		Select("sc.id, sc.group_id, sc.subarea_id, sc.display_name, sc.inherit_parent, COUNT(DISTINCT kb.id) AS kb_count").
		Joins("LEFT JOIN octo_scopes AS parent ON sc.inherit_parent AND sc.subarea_id <> '' AND parent.tenant_id = sc.tenant_id AND parent.account_id = sc.account_id AND parent.group_id = sc.group_id AND parent.subarea_id = ''").
		Joins("LEFT JOIN octo_scope_bindings AS b ON b.tenant_id = sc.tenant_id AND (b.scope_id = sc.id OR b.scope_id = parent.id)").
		Joins("LEFT JOIN knowledge_bases AS kb ON kb.id = b.knowledge_base_id AND kb.tenant_id = sc.tenant_id AND kb.deleted_at IS NULL").
		Where("sc.tenant_id = ? AND sc.account_id = ?", tenant, accountID).
		Group("sc.id, sc.group_id, sc.subarea_id, sc.display_name, sc.inherit_parent").
		Order("sc.group_id, sc.subarea_id").Scan(&scopes).Error; err != nil {
		return nil, err
	}
	groups := make([]shared.BotDeliveryGroup, 0, len(scopes))
	for _, sc := range scopes {
		kind := "主群"
		key := "group:" + sc.GroupID
		if sc.SubareaID != "" {
			kind = "子区"
			key += ":" + sc.SubareaID
		}
		groups = append(groups, shared.BotDeliveryGroup{
			Key:          key,
			GroupID:      sc.GroupID,
			SubareaID:    sc.SubareaID,
			Kind:         kind,
			Label:        sc.DisplayName,
			BoundKBCount: sc.KBCount,
			Inherited:    sc.InheritParent && sc.SubareaID != "",
		})
	}
	return &shared.BotDeliveryTargetsResponse{
		ChannelID:    ch.ID,
		AccountID:    accountID,
		BotName:      ch.Name,
		Groups:       groups,
		DMCandidates: []shared.BotDMCandidate{},
	}, nil
}

// CollectDMCandidates executes the CollectDMCandidates operation on Service.
func (s *Service) CollectDMCandidates(
	ctx context.Context,
	tenant uint64,
	channelID string,
	existing []shared.BotDMCandidate,
) ([]shared.BotDMCandidate, error) {
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	seen := map[string]bool{}
	out := make([]shared.BotDMCandidate, 0, len(existing)+12)
	for _, c := range existing {
		if c.UID != "" && !seen[c.UID] {
			seen[c.UID] = true
			out = append(out, c)
		}
	}
	var inbox []struct{ Input string }
	recentAdded := 0
	if err := quiet.Table("octo_message_inbox").Select("input").
		Where("tenant_id = ? AND channel_id = ?", tenant, channelID).
		Order("created_at DESC").Limit(120).Find(&inbox).Error; err != nil {
		return nil, err
	}
	for _, row := range inbox {
		var in struct {
			UserID, UserName, ChatType string
		}
		if json.Unmarshal([]byte(row.Input), &in) == nil && in.ChatType == "direct" && in.UserID != "" &&
			!seen[in.UserID] {
			seen[in.UserID] = true
			out = append(out, shared.BotDMCandidate{
				UID:    in.UserID,
				Name:   shared.FirstNonEmpty(in.UserName, in.UserID),
				Source: "recent_dm",
			})
			recentAdded++
			if recentAdded >= 15 {
				break
			}
		}
	}
	var contacts []shared.Contact
	if err := quiet.Where("tenant_id = ?", tenant).Order("is_default DESC, name").Limit(50).Find(&contacts).Error; err != nil {
		return nil, err
	}
	for _, c := range contacts {
		if c.UID != "" {
			if seen[c.UID] {
				for i := range out {
					if out[i].UID == c.UID && (out[i].Name == "" || out[i].Name == out[i].UID) &&
						strings.TrimSpace(c.Name) != "" {
						out[i].Name = strings.TrimSpace(c.Name)
					}
				}
				continue
			}
			seen[c.UID] = true
			out = append(out, shared.BotDMCandidate{
				UID:    c.UID,
				Name:   shared.FirstNonEmpty(c.Name, c.UID),
				Source: "contact",
			})
			if len(out) >= 40 {
				break
			}
		}
	}
	missing := make([]string, 0, len(out))
	for _, c := range out {
		if c.UID != "" && (strings.TrimSpace(c.Name) == "" || c.Name == c.UID) {
			missing = append(missing, c.UID)
		}
	}
	if len(missing) > 0 {
		resolved := s.ResolveOctoNicknames(ctx, tenant, channelID, missing)
		for i := range out {
			if nick := resolved[out[i].UID]; nick != "" &&
				(strings.TrimSpace(out[i].Name) == "" || out[i].Name == out[i].UID) {
				out[i].Name = nick
			}
		}
	}
	return out, nil
}

// AdhocReportInput represents AdhocReportInput data.
type AdhocReportInput struct {
	Title           string                  `json:"title"`
	SenderChannelID string                  `json:"sender_channel_id"`
	DeliveryTargets []shared.DeliveryTarget `json:"delivery_targets"`
	Format          string                  `json:"format"`
	CustomNote      string                  `json:"custom_note"`
	ScopeID         string                  `json:"scope_id"`
	KnowledgeBaseID string                  `json:"knowledge_base_id"`
	From            *time.Time              `json:"from"`
	To              *time.Time              `json:"to"`
}

// CreateAdhocReportRun executes the CreateAdhocReportRun operation on Service.
func (s *Service) CreateAdhocReportRun(ctx context.Context, in AdhocReportInput) (*shared.ReportRunViewV3, error) {
	p, _ := shared.CurrentPrincipal(ctx)
	if !shared.ValidText(in.SenderChannelID, 128) || len(in.DeliveryTargets) == 0 || len(in.CustomNote) > 2000 {
		return nil, shared.ErrInvalid
	}
	tmp := shared.ReportSchedule{SenderChannelID: in.SenderChannelID, DeliveryTargets: in.DeliveryTargets}
	if err := SerializeScheduleTargets(&tmp); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	to := now
	from := now.AddDate(0, 0, -14)
	if in.From != nil {
		from = in.From.UTC()
	}
	if in.To != nil {
		to = in.To.UTC()
	}
	issueF := shared.IssueFilter{
		ScopeID:         in.ScopeID,
		KnowledgeBaseID: in.KnowledgeBaseID,
		From:            &from,
		To:              &to,
	}
	report, err := s.Report(ctx, issueF)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(in.CustomNote) != "" {
		report.Notice = strings.TrimSpace(in.CustomNote)
	}
	richMD := s.BuildRichReportMarkdown(ctx, p, report, issueF, in.CustomNote)
	snap, _ := json.Marshal(report)
	labels := make([]string, 0, len(tmp.DeliveryTargets))
	for _, t := range tmp.DeliveryTargets {
		labels = append(labels, shared.FirstNonEmpty(t.Label, t.Key))
	}
	runID := uuid.NewString()
	run := shared.ReportRun{
		ID:         runID,
		TenantID:   p.TenantID,
		ScheduleID: "adhoc",
		DueAt:      now,
		Status:     "pending",
		FromAt:     &from,
		ToAt:       &to,
		Target:     shared.LimitQualityText(strings.Join(labels, "、"), 240),
		Snapshot:   string(snap),
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	deliveries := make([]shared.ReportRunDelivery, 0, len(tmp.DeliveryTargets))
	for _, t := range tmp.DeliveryTargets {
		deliveries = append(deliveries, shared.ReportRunDelivery{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			RunID:          runID,
			ScheduleID:     "adhoc",
			SenderChannel:  in.SenderChannelID,
			TargetKey:      t.Key,
			TargetKind:     t.Kind,
			TargetLabel:    shared.FirstNonEmpty(t.Label, t.Key),
			Status:         "pending",
			IdempotencyKey: shared.Digest("report_delivery", shared.FmtTenant(p.TenantID), runID, t.Key, "0"),
			CreatedAt:      now,
			UpdatedAt:      now,
		})
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&run).Error; err != nil {
			return err
		}
		for i := range deliveries {
			if err := tx.Create(&deliveries[i]).Error; err != nil {
				return err
			}
		}
		return shared.Audit(tx, p, "octo.report.adhoc_queued", runID, map[string]any{
			"sender_channel_id": in.SenderChannelID,
			"target_count":      len(deliveries),
		})
	})
	if err != nil {
		return nil, err
	}
	if richMD != "" {
		run.Summary = richMD
	} else if file, fErr := ReportFile(report, "markdown"); fErr == nil {
		run.Summary = file.Content
	}
	return &shared.ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: in.SenderChannelID,
		ScheduleName:    shared.FirstNonEmpty(strings.TrimSpace(in.Title), "按需汇总报告"),
		Template:        "quality",
		Deliveries:      deliveries,
	}, nil
}

// ListAllReportRuns executes the ListAllReportRuns operation on Service.
func (s *Service) ListAllReportRuns(
	ctx context.Context, status, scheduleID string, offset, limit int,
) (out []shared.ReportRunViewV3, total, attention int64, err error) {
	p, _ := shared.CurrentPrincipal(ctx)
	db := s.DB.WithContext(ctx)
	options := &sql.TxOptions{ReadOnly: true}
	if db.Name() == "postgres" {
		options.Isolation = sql.LevelRepeatableRead
	}
	now := time.Now().UTC()
	var totals struct{ Total, Attention int64 }
	err = db.Transaction(func(tx *gorm.DB) error {
		stale := tx.Model(&shared.ReportRunDelivery{}).Select("run_id").
			Where("tenant_id=? AND status='sending'", p.TenantID)
		cutoff := now.Add(-shared.ReportTaskTimeout - shared.ReportRecoveryGrace)
		if tx.Name() == "sqlite" {
			stale = stale.Where("julianday(updated_at)<julianday(?)", cutoff)
		} else {
			stale = stale.Where("updated_at < ?", cutoff)
		}
		effective := gorm.Expr("CASE WHEN id IN (?) THEN 'uncertain' ELSE status END", stale)
		runs := tx.Model(&shared.ReportRun{}).Where("tenant_id = ?", p.TenantID)
		statuses := runs.Session(&gorm.Session{}).Select("? AS effective_status, schedule_id", effective)
		if err := tx.Table("(?) AS summary", statuses).Select(
			"COUNT(CASE WHEN (?='' OR effective_status=?) AND (?='' OR schedule_id=?) THEN 1 END) AS total, "+
				"COUNT(CASE WHEN effective_status IN ('pending','failed','uncertain') THEN 1 END) AS attention",
			status, status, scheduleID, scheduleID).Scan(&totals).Error; err != nil {
			return err
		}
		if status != "" {
			runs = runs.Where("? = ?", effective, status)
		}
		if scheduleID != "" {
			runs = runs.Where("schedule_id = ?", scheduleID)
		}
		var pageRows []shared.ReportRun
		if err := runs.Omit("snapshot").Order("due_at DESC, id DESC").Offset(offset).Limit(limit).Find(&pageRows).Error; err != nil {
			return err
		}
		var viewErr error
		out, viewErr = ReportRunViews(tx, p, pageRows, now)
		return viewErr
	}, options)
	return out, totals.Total, totals.Attention, err
}

// ReportRunViews implements the ReportRunViews operation.
func ReportRunViews(db *gorm.DB, p shared.Principal, runs []shared.ReportRun, now time.Time) ([]shared.ReportRunViewV3, error) {
	schedMap := map[string]shared.ReportSchedule{}
	runIDs := make([]string, 0, len(runs))
	scheduleIDs := make([]string, 0, len(runs))
	for _, r := range runs {
		runIDs = append(runIDs, r.ID)
		scheduleIDs = append(scheduleIDs, r.ScheduleID)
	}
	delivByRun := map[string][]shared.ReportRunDelivery{}
	if len(runIDs) > 0 {
		var scheds []shared.ReportSchedule
		if err := db.Select("id,name,sender_channel_id,channel_id,template").
			Where("tenant_id = ? AND id IN ?", p.TenantID, scheduleIDs).Find(&scheds).Error; err != nil {
			return nil, err
		}
		for _, sc := range scheds {
			HydrateScheduleTargets(&sc)
			schedMap[sc.ID] = sc
		}
		var rows []shared.ReportRunDelivery
		if err := db.
			Where("tenant_id = ? AND run_id IN ?", p.TenantID, runIDs).
			Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, d := range rows {
			delivByRun[d.RunID] = append(delivByRun[d.RunID], d)
		}
	}
	out := make([]shared.ReportRunViewV3, 0, len(runs))
	for _, r := range runs {
		sc := schedMap[r.ScheduleID]
		name := sc.Name
		if name == "" {
			if r.ScheduleID == "adhoc" {
				name = "按需汇总报告"
			} else {
				name = "历史报告"
			}
		}
		sender := sc.SenderChannelID
		ds := delivByRun[r.ID]
		ProjectInterruptedReportDeliveries(&r, ds, now)
		if sender == "" && len(ds) > 0 {
			sender = ds[0].SenderChannel
		}
		if ds == nil {
			ds = []shared.ReportRunDelivery{}
		}
		out = append(out, shared.ReportRunViewV3{
			ReportRun:       r,
			SenderChannelID: sender,
			ScheduleName:    name,
			Template:        sc.Template,
			Deliveries:      ds,
		})
	}
	return out, nil
}

// DeliverMultiTargetRun executes the DeliverMultiTargetRun operation on Service.
func (s *Service) DeliverMultiTargetRun(
	ctx context.Context,
	p shared.Principal,
	runID, onlyDeliveryID string,
) (*shared.ReportRunViewV3, error) {
	var run shared.ReportRun
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, runID).Take(&run).Error; err != nil {
		return nil, err
	}
	var deliveries []shared.ReportRunDelivery
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND run_id = ?", p.TenantID, runID).
		Order("created_at ASC, id ASC").Find(&deliveries).Error; err != nil {
		return nil, err
	}
	if len(deliveries) == 0 {
		return nil, shared.ErrConflict
	}
	var report shared.Report
	if run.Snapshot == "" || json.Unmarshal([]byte(run.Snapshot), &report) != nil {
		return nil, shared.ErrConflict
	}
	cb := s.Callbacks()
	if cb.MultiTargetDelivery == nil {
		return nil, shared.ReportAccessError("channel")
	}

	foundTarget := onlyDeliveryID == ""
	latest := deliveries
	for i := range deliveries {
		d := &deliveries[i]
		if onlyDeliveryID != "" {
			if d.ID != onlyDeliveryID {
				continue
			}
			foundTarget = true
			if d.Status != "failed" {
				return nil, shared.ErrConflict
			}
		} else if d.Status != "pending" {
			continue
		}

		previous := d.Status
		d.Status, d.AttemptCount = "sending", d.AttemptCount+1
		d.Receipt, d.ErrorCode, d.ErrorMessage, d.SentAt = "", "", "", nil
		sendCtx, stopSend := context.WithTimeout(ctx, shared.ReportTaskTimeout)
		if _, err := s.SaveReportDelivery(sendCtx, p, &run, *d, previous, d.AttemptCount-1, nil); err != nil {
			stopSend()
			return nil, err
		}
		runKey := shared.Digest("multi_report", shared.FmtTenant(p.TenantID), run.ID, d.TargetKey, strconv.Itoa(d.AttemptCount))
		receipt, sendErr := cb.MultiTargetDelivery(sendCtx, p.TenantID, d.SenderChannel, DeliveryTargetFromRow(*d), runKey, &report, nil)
		stopSend()
		now := time.Now().UTC()
		switch code := shared.ReportErrorCode(sendErr); {
		case sendErr == nil && strings.TrimSpace(receipt) != "":
			d.Status, d.Receipt, d.SentAt = "sent", receipt, &now
		case receipt == "" && code != "" && code != "delivery_unconfirmed":
			d.Status, d.ErrorCode, d.ErrorMessage = "failed", code, "投递失败，请核对渠道和目标权限"
		default:
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", shared.UnconfirmedReportMessage
		}
		write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		rows, err := s.SaveReportDelivery(write, p, &run, *d, "sending", d.AttemptCount, nil)
		cancel()
		if err != nil {
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", shared.UnconfirmedReportMessage
			d.Receipt, d.SentAt = "", nil
			recovery, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			_, recoveryErr := s.SaveReportDelivery(recovery, p, &run, *d, "sending", d.AttemptCount, nil)
			stop()
			return nil, errors.Join(err, recoveryErr)
		}
		latest = rows
	}
	if !foundTarget {
		return nil, gorm.ErrRecordNotFound
	}

	if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
		run.Summary = file.Content
	}
	return &shared.ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: deliveries[0].SenderChannel,
		ScheduleName:    "多目标报告发送",
		Deliveries:      latest,
	}, nil
}

// DeliveryTargetFromRow implements the DeliveryTargetFromRow operation.
func DeliveryTargetFromRow(d shared.ReportRunDelivery) shared.DeliveryTarget {
	t := shared.DeliveryTarget{
		Key:   d.TargetKey,
		Kind:  d.TargetKind,
		Label: d.TargetLabel,
	}
	if d.TargetKind == "dm" {
		t.UID = strings.TrimPrefix(d.TargetKey, "dm:")
		t.ChannelKind = "私聊"
		return t
	}
	rest := strings.TrimPrefix(d.TargetKey, "group:")
	if g, sub, ok := strings.Cut(rest, ":"); ok {
		t.GroupID, t.SubareaID, t.ChannelKind = g, sub, "子区"
	} else {
		t.GroupID, t.ChannelKind = rest, "主群"
	}
	return t
}

// SaveReportDelivery executes the SaveReportDelivery operation on Service.
func (s *Service) SaveReportDelivery(
	ctx context.Context, p shared.Principal, run *shared.ReportRun, d shared.ReportRunDelivery, previous string, attempt int, staleAt *time.Time,
) ([]shared.ReportRunDelivery, error) {
	var rows []shared.ReportRunDelivery
	err := s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Select("id").
			Where("tenant_id = ? AND id = ?", p.TenantID, run.ID).Take(&shared.ReportRun{}).Error; err != nil {
			return err
		}
		now := time.Now().UTC()
		match := tx.Model(&shared.ReportRunDelivery{}).
			Where("tenant_id = ? AND run_id = ? AND id = ? AND status = ? AND attempt_count = ?",
				p.TenantID, run.ID, d.ID, previous, attempt)
		if staleAt != nil {
			match = match.Where("updated_at = ?", *staleAt)
		}
		update := match.Updates(map[string]any{
			"status": d.Status, "receipt": d.Receipt, "error_code": d.ErrorCode,
			"error_message": d.ErrorMessage, "attempt_count": d.AttemptCount,
			"sent_at": d.SentAt, "updated_at": now,
		})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return shared.ErrConflict
		}
		if err := tx.Where("tenant_id = ? AND run_id = ?", p.TenantID, run.ID).
			Order("created_at ASC, id ASC").Find(&rows).Error; err != nil {
			return err
		}
		run.Status, run.UpdatedAt = ReportDeliveryStatus(rows), now
		parent := tx.Model(&shared.ReportRun{}).Where("tenant_id = ? AND id = ?", p.TenantID, run.ID).
			Updates(map[string]any{"status": run.Status, "updated_at": now})
		if parent.Error != nil {
			return parent.Error
		}
		if parent.RowsAffected != 1 {
			return shared.ErrConflict
		}
		details := map[string]string{"delivery_id": d.ID, "status": d.Status, "attempt": strconv.Itoa(d.AttemptCount)}
		switch {
		case staleAt != nil:
			return shared.Audit(tx, p, "octo.report.delivery_interrupted", run.ID, details)
		case previous == "uncertain":
			details["resolution"] = d.Status
			return shared.Audit(tx, p, "octo.report.delivery_resolved", run.ID, details)
		case d.Status == "sending":
			return shared.Audit(tx, p, "octo.report.delivery_claimed", run.ID, details)
		default:
			return shared.Audit(tx, p, "octo.report.multi_target_delivered", run.ID, details)
		}
	})
	return rows, err
}

// ProjectInterruptedReportDeliveries implements the ProjectInterruptedReportDeliveries operation.
func ProjectInterruptedReportDeliveries(run *shared.ReportRun, rows []shared.ReportRunDelivery, now time.Time) {
	cutoff := now.Add(-shared.ReportTaskTimeout - shared.ReportRecoveryGrace)
	for i := range rows {
		d := &rows[i]
		if d.Status == "sending" && d.UpdatedAt.Before(cutoff) {
			d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", shared.UnconfirmedReportMessage
			run.Status = "uncertain"
		}
	}
}

// RecoverReportDelivery executes the RecoverReportDelivery operation on Service.
func (s *Service) RecoverReportDelivery(
	ctx context.Context, p shared.Principal, run *shared.ReportRun, d shared.ReportRunDelivery, cutoff time.Time,
) ([]shared.ReportRunDelivery, error) {
	if d.Status != "sending" || !d.UpdatedAt.Before(cutoff) || d.TenantID != p.TenantID || d.RunID != run.ID {
		return nil, shared.ErrConflict
	}
	d.Status, d.ErrorCode, d.ErrorMessage = "uncertain", "delivery_unconfirmed", shared.UnconfirmedReportMessage
	return s.SaveReportDelivery(ctx, p, run, d, "sending", d.AttemptCount, &d.UpdatedAt)
}

// RecoverInterruptedReportDeliveries executes the RecoverInterruptedReportDeliveries operation on Service.
func (s *Service) RecoverInterruptedReportDeliveries(ctx context.Context, cutoff time.Time) error {
	var stale []shared.ReportRunDelivery
	if err := s.DB.WithContext(ctx).Where("status = ? AND updated_at < ?", "sending", cutoff).
		Order("updated_at ASC, id ASC").Limit(100).Find(&stale).Error; err != nil {
		return err
	}
	for _, d := range stale {
		p := shared.Principal{TenantID: d.TenantID, UserID: "system"}
		run := shared.ReportRun{TenantID: d.TenantID, ID: d.RunID}
		if _, err := s.RecoverReportDelivery(ctx, p, &run, d, cutoff); err != nil &&
			!errors.Is(err, shared.ErrConflict) && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
	}
	return nil
}

// ReportDeliveryStatus implements the ReportDeliveryStatus operation.
func ReportDeliveryStatus(rows []shared.ReportRunDelivery) string {
	status := "sent"
	for _, d := range rows {
		switch d.Status {
		case "uncertain":
			return "uncertain"
		case "failed":
			status = "failed"
		case "pending", "sending":
			if status == "sent" {
				status = "pending"
			}
		}
	}
	return status
}

// GetReportRunV3 executes the GetReportRunV3 operation on Service.
func (s *Service) GetReportRunV3(ctx context.Context, runID string) (*shared.ReportRunViewV3, error) {
	p, _ := shared.CurrentPrincipal(ctx)
	if !shared.ValidText(runID, 128) {
		return nil, shared.ErrInvalid
	}
	var run shared.ReportRun
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?",
		p.TenantID, runID).Take(&run).Error; err != nil {
		return nil, err
	}
	scheduleName, tpl, sender := "按需汇总报告", "quality", ""
	if run.ScheduleID != "" && run.ScheduleID != "adhoc" {
		var sc shared.ReportSchedule
		if err := s.DB.WithContext(ctx).
			Where("tenant_id = ? AND id = ?", p.TenantID, run.ScheduleID).
			Take(&sc).
			Error; err == nil {
			HydrateScheduleTargets(&sc)
			scheduleName = shared.FirstNonEmpty(sc.Name, "周期运营报告")
			tpl = sc.Template
			sender = sc.SenderChannelID
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
	}
	deliveries := []shared.ReportRunDelivery{}
	if err := s.DB.WithContext(ctx).
		Where("tenant_id = ? AND run_id = ?", p.TenantID, run.ID).
		Order("created_at ASC, id ASC").Find(&deliveries).Error; err != nil {
		return nil, err
	}
	ProjectInterruptedReportDeliveries(&run, deliveries, time.Now().UTC())
	if sender == "" && len(deliveries) > 0 {
		sender = deliveries[0].SenderChannel
	}
	if run.Snapshot != "" {
		var report shared.Report
		if json.Unmarshal([]byte(run.Snapshot), &report) == nil {
			if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
				run.Summary = file.Content
			}
		}
	}
	return &shared.ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: sender,
		ScheduleName:    scheduleName,
		Template:        tpl,
		Deliveries:      deliveries,
	}, nil
}

// ResolveUncertainReportDelivery executes the ResolveUncertainReportDelivery operation on Service.
func (s *Service) ResolveUncertainReportDelivery(
	ctx context.Context, p shared.Principal, runID, deliveryID, resolution, note string,
) (*shared.ReportRunViewV3, error) {
	if !shared.Contains([]string{"sent", "failed"}, resolution) || len(note) > 1000 {
		return nil, shared.ErrInvalid
	}
	var run shared.ReportRun
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, runID).Take(&run).Error; err != nil {
		return nil, err
	}
	var deliveries []shared.ReportRunDelivery
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND run_id = ?", p.TenantID, runID).
		Order("created_at ASC, id ASC").Find(&deliveries).Error; err != nil {
		return nil, err
	}
	idx := -1
	for i := range deliveries {
		if deliveries[i].ID == deliveryID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, gorm.ErrRecordNotFound
	}
	now := time.Now().UTC()
	d := &deliveries[idx]
	if d.Status == "sending" {
		cutoff := now.Add(-shared.ReportTaskTimeout - shared.ReportRecoveryGrace)
		rows, err := s.RecoverReportDelivery(ctx, p, &run, *d, cutoff)
		if err != nil {
			return nil, err
		}
		for i := range rows {
			if rows[i].ID == deliveryID {
				d = &rows[i]
				break
			}
		}
	}
	if d.Status != "uncertain" {
		return nil, shared.ErrConflict
	}
	d.Status = resolution
	d.UpdatedAt = now
	if resolution == "sent" {
		d.Receipt = shared.FirstNonEmpty(note, "人工核对原会话已送达")
		d.ErrorCode = ""
		d.ErrorMessage = ""
		d.SentAt = &now
	} else {
		d.ErrorCode = "confirmed_undelivered"
		d.ErrorMessage = shared.FirstNonEmpty(note, "人工核对原会话未收到，允许单目标重发")
	}
	deliveries, err := s.SaveReportDelivery(ctx, p, &run, *d, "uncertain", d.AttemptCount, nil)
	if err != nil {
		return nil, err
	}
	if run.Snapshot != "" {
		var report shared.Report
		if json.Unmarshal([]byte(run.Snapshot), &report) == nil {
			if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
				run.Summary = file.Content
			}
		}
	}
	return &shared.ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: deliveries[0].SenderChannel,
		ScheduleName:    "多目标报告发送",
		Deliveries:      deliveries,
	}, nil
}

// BuildRichReportMarkdown executes the BuildRichReportMarkdown operation on Service.
func (s *Service) BuildRichReportMarkdown(
	ctx context.Context,
	p shared.Principal,
	report *shared.Report,
	f shared.IssueFilter,
	customNote string,
) string {
	loc := time.FixedZone("Asia/Shanghai", 8*3600)
	fromStr, toStr := "不限起始", "不限结束"
	if report.From != nil {
		fromStr = report.From.In(loc).Format("2006-01-02 15:04")
	}
	if report.To != nil {
		toStr = report.To.In(loc).Format("2006-01-02 15:04")
	}
	var b strings.Builder
	b.WriteString("# " + brand.ChineseName + " 知识运营报告\n\n")
	_, _ = fmt.Fprintf(&b, "- **统计区间**：%s 至 %s（北京时间）\n", fromStr, toStr)
	_, _ = fmt.Fprintf(&b, "- **统计范围**：%s\n", shared.FirstNonEmpty(report.Scope, "全部获授权范围"))
	_, _ = fmt.Fprintf(&b, "- **生成时间**：%s\n\n", report.GeneratedAt.In(loc).Format("2006-01-02 15:04"))

	qf := shared.QualityFilterV3{
		QualityFilter: shared.QualityFilter{LibraryID: f.KnowledgeBaseID},
		IncludeDM:     true,
	}
	if report.From != nil {
		qf.From = *report.From
	}
	if report.To != nil {
		qf.To = *report.To
	}
	if s.LoadQualityOverview != nil {
		if stats, hasRows, err := s.LoadQualityOverview(ctx, f.ScopeID, qf); err == nil && hasRows && stats != nil {
			b.WriteString("## 一、问答质量概览\n")
			_, _ = fmt.Fprintf(&b, "- 文字问答总量：**%d** 条（提问人数 **%d** 人）\n", stats.Questions, stats.Users)
			_, _ = fmt.Fprintf(
				&b,
				"- 待关注样本：**%d** 条 ｜ 异常/失败：**%d** 条 ｜ 资料不可用：**%d** 条\n",
				stats.NeedsReview,
				stats.Failed,
				stats.Unavailable,
			)
			_, _ = fmt.Fprintf(&b, "- AI 复核覆盖：**%d / %d** 条\n\n", stats.Reviewed, stats.Questions)
			if len(stats.Groups) > 0 {
				b.WriteString("### 高频问法 Top 5\n")
				for i, g := range stats.Groups {
					if i >= 5 {
						break
					}
					_, _ = fmt.Fprintf(
						&b, "%d. **%s**（%d 次 / %d 人，疑似未答 %d 次）\n", i+1, g.Question, g.Count, g.Users, g.Gaps,
					)
				}
				b.WriteString("\n")
			}
		}
	}

	b.WriteString("## 二、问题闭环统计\n")
	_, _ = fmt.Fprintf(
		&b,
		"- 登记问题总数：**%d** 件（待处理 %d · 处理中 %d · 已解决 %d · 已关闭 %d）\n",
		report.Total,
		report.Counts["open"],
		report.Counts["inprogress"],
		report.Counts["resolved"],
		report.Counts["closed"],
	)
	if len(report.Items) > 0 {
		kbNames := map[string]string{}
		var kbs []struct{ ID, Name string }
		_ = s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
			Table("knowledge_bases").
			Select("id, name").Where("tenant_id = ? AND deleted_at IS NULL", p.TenantID).Find(&kbs).Error
		for _, kb := range kbs {
			kbNames[kb.ID] = kb.Name
		}
		b.WriteString("\n### 重点问题明细（最近 10 条）\n")
		for i, item := range report.Items {
			if i >= 10 {
				break
			}
			kbLabel := shared.FirstNonEmpty(kbNames[item.KnowledgeBaseID], item.KnowledgeBaseID)
			_, _ = fmt.Fprintf(
				&b,
				"- [%s] **%s**（%s · %s）\n",
				item.Status,
				item.Title,
				kbLabel,
				shared.FirstNonEmpty(item.ScopeName, "工作区"),
			)
		}
	}
	if strings.TrimSpace(customNote) != "" {
		b.WriteString("\n## 三、运营补充结论\n")
		b.WriteString(strings.TrimSpace(customNote) + "\n")
	}
	b.WriteString("\n> 说明：基础统计数字由服务端按当前授权范围核计，关闭问题不代表知识库正文已更新。\n")
	return b.String()
}
