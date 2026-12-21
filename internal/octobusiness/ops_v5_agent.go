package octobusiness

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// issueQueueCounts computes exact queue tab counts (open, mine, done, archive,
// trash) matching the current scope/KB/source/channel/keyword filter.
func (s *Service) issueQueueCounts(ctx context.Context, p Principal, base IssueFilter) (map[string]int64, error) {
	base.Status, base.Hint, base.Visibility = "", "", "detail"
	rows := s.issueQuery(ctx, p, base).Select("id,status,archive_state")
	var counts struct{ OpenCount, Mine, Done, Archive, Trash int64 }
	err := s.db.WithContext(ctx).Table("(?) AS i", rows).
		Joins("LEFT JOIN octo_issue_remediations AS r ON r.issue_id=i.id AND r.tenant_id=?", p.TenantID).
		Select(`COUNT(CASE WHEN archive_state='' AND status IN ('open','inprogress') THEN 1 END) AS open_count,
		COUNT(CASE WHEN archive_state='' AND status IN ('open','inprogress') AND r.coordinator=? THEN 1 END) AS mine,
		COUNT(CASE WHEN archive_state='' AND status IN ('resolved','closed') THEN 1 END) AS done,
		COUNT(CASE WHEN archive_state='archived' THEN 1 END) AS archive,
		COUNT(CASE WHEN archive_state='trash' THEN 1 END) AS trash`, p.UserID).Scan(&counts).Error
	return map[string]int64{"open": counts.OpenCount, "mine": counts.Mine, "done": counts.Done, "archive": counts.Archive, "trash": counts.Trash}, err
}

// purgeTrashedIssueTx permanently deletes an issue that is already in the trash
// queue together with its dependent audit/remediation/retest/reply records, and
// detaches any octo_quality_reviews.issue_id pointing to it.
func purgeTrashedIssueTx(tx *gorm.DB, p Principal, row *Issue) error {
	if row == nil || row.ArchiveState != "trash" {
		return ErrConflict
	}
	quiet := tx.Session(&gorm.Session{Logger: gormlogger.Discard})
	_ = quiet.Model(&qualityReview{}).
		Where("tenant_id = ? AND issue_id = ?", p.TenantID, row.ID).
		Updates(map[string]any{"issue_id": "", "updated_at": time.Now().UTC()}).Error
	for _, stmt := range []struct {
		model any
		cond  string
	}{
		{&manualReply{}, "tenant_id = ? AND issue_id = ?"},
		{&retestRecord{}, "tenant_id = ? AND issue_id = ?"},
		{&remediationRecord{}, "tenant_id = ? AND issue_id = ?"},
		{&IssueEvent{}, "tenant_id = ? AND issue_id = ?"},
	} {
		if err := quiet.Where(stmt.cond, p.TenantID, row.ID).Delete(stmt.model).Error; err != nil {
			return err
		}
	}
	if err := tx.Where("tenant_id = ? AND id = ?", p.TenantID, row.ID).Delete(&Issue{}).Error; err != nil {
		return err
	}
	return audit(tx, p, "octo.issue.deleted", row.ID, map[string]string{
		"knowledge_base_id": row.KnowledgeBaseID,
		"title":             limitQualityText(row.Title, 120),
	})
}

// DeleteTrashedIssue permanently deletes a single issue that is already in trash.
func (h *Handler) DeleteTrashedIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	err = h.service.deleteTrashedIssue(ctx, c.Param("id"))
	respond(c, gin.H{"deleted": err == nil}, err)
}

func (s *Service) deleteTrashedIssue(ctx context.Context, id string) error {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console || !validText(id, 128) {
		return ErrDenied
	}
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scoped := *s
		scoped.db = tx
		var row Issue
		if err := scoped.issueQuery(ctx, p, IssueFilter{Visibility: "detail"}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Where("id = ?", id).Take(&row).Error; err != nil {
			return err
		}
		if _, err := scoped.checkKB(ctx, p, row.KnowledgeBaseID, false); err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, row.KnowledgeBaseID); err != nil {
				return ErrDenied
			}
		}
		return purgeTrashedIssueTx(tx, p, &row)
	})
}

type qualityStatusView struct {
	Enabled       bool   `json:"enabled"`
	ModelID       string `json:"model_id"`
	PerRun        int    `json:"per_run"`
	DailyLimit    int    `json:"daily_limit"`
	SamplePercent int    `json:"sample_percent"`
	TodayUsed     int64  `json:"today_used"`
	Queued        int64  `json:"queued"`
	Working       int64  `json:"working"`
	Failed        int64  `json:"failed"`
	Done          int64  `json:"done"`
	DMReviewed    int64  `json:"dm_reviewed"`
	RunningNow    bool   `json:"running_now"`
}

func (s *Service) readQualityStatus(ctx context.Context, tenant uint64) (*qualityStatusView, error) {
	settings, err := s.readQualitySettings(ctx, tenant)
	if err != nil {
		return nil, err
	}
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	out := &qualityStatusView{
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
	_ = quiet.Model(&qualityAttempt{}).
		Where("tenant_id = ? AND started_at >= ?", tenant, dayStart).
		Count(&out.TodayUsed).
		Error

	var stateCounts []struct {
		State string
		Cnt   int64
	}
	if quiet.Model(&qualityReview{}).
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
	_ = quiet.Model(&qualityReview{}).
		Where("tenant_id = ? AND (scope_id = '' OR scope_id LIKE 'dm:%') AND state = 'done' AND disposition NOT IN ?",
			tenant, []string{"trash", "deleted"}).
		Count(&out.DMReviewed).Error
	return out, nil
}

// QualityStatus returns real-time AI quality review worker status and daily quota usage.
func (h *Handler) QualityStatus(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		respond(c, nil, ErrDenied)
		return
	}
	out, err := h.service.readQualityStatus(ctx, p.TenantID)
	respond(c, out, err)
}

// RunQualityNow immediately triggers one guarded AI review pass for the tenant
// (covering both group/subarea and private DM queues) without waiting for cron.
func (h *Handler) RunQualityNow(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		respond(c, nil, ErrDenied)
		return
	}
	var in struct {
		RetryFailed bool `json:"retry_failed"`
	}
	if c.Request.Body != nil && c.Request.ContentLength != 0 {
		_ = c.ShouldBindJSON(&in)
	}
	retried := int64(0)
	if in.RetryFailed {
		retried, err = h.service.retryFailedQualityReviews(ctx, "", "")
		if err != nil {
			respond(c, nil, err)
			return
		}
	}
	started := h.service.triggerTenantQualityRunAsync(p.TenantID, h.models)
	status, err := h.service.readQualityStatus(ctx, p.TenantID)
	if err != nil {
		respond(c, nil, err)
		return
	}
	respond(c, gin.H{"started": started, "retried": retried, "status": status}, nil)
}

func (s *Service) triggerTenantQualityRunAsync(tenant uint64, models qualityModelResolver) bool {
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
		if err := s.runQualityReviewsForTenant(runCtx, tenant, models); err != nil {
			logger.Warnf(runCtx, "[Octo] manual quality review incomplete: %v", err)
		}
	}()
	return true
}

func (s *Service) runQualityReviewsForTenant(ctx context.Context, tenant uint64, models qualityModelResolver) error {
	if models == nil || tenant == 0 {
		return ErrInvalid
	}
	now := time.Now().UTC()
	tenantCtx := qualityWorkerContext(ctx, tenant)
	setting, err := s.readQualitySettings(tenantCtx, tenant)
	if err != nil {
		return err
	}
	if err := s.db.WithContext(tenantCtx).Model(&qualityReview{}).
		Where("tenant_id = ? AND state = 'working' AND available_at <= ?", tenant, now).
		Update("state", gorm.Expr("CASE WHEN attempt_count >= 3 THEN 'failed' ELSE 'queued' END")).Error; err != nil {
		return err
	}
	discoveryErr := s.scheduleQualityCandidates(tenantCtx, setting, now)
	return errors.Join(discoveryErr, s.dispatchQualityReviews(tenantCtx, models, now, tenant))
}

type agentTriageFilterInput struct {
	ScopeID         string `json:"scope_id"`
	SourceType      string `json:"source_type"`
	ChannelID       string `json:"channel_id"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	Keyword         string `json:"keyword"`
	From            string `json:"from"`
	To              string `json:"to"`
}

type agentTriageItem struct {
	MessageID         string  `json:"message_id"`
	Question          string  `json:"question"`
	SourceType        string  `json:"source_type"`
	ScopeName         string  `json:"scope_name"`
	ScopeID           string  `json:"scope_id"`
	ChannelID         string  `json:"channel_id"`
	KnowledgeBaseID   string  `json:"knowledge_base_id"`
	KnowledgeBaseName string  `json:"knowledge_base_name"`
	Topic             string  `json:"topic"`
	Reason            string  `json:"reason"`
	Confidence        string  `json:"confidence,omitempty"`
	SuggestedKind     string  `json:"suggested_kind,omitempty"`
	SuggestedTitle    string  `json:"suggested_title,omitempty"`
	TargetIssueID     string  `json:"target_issue_id,omitempty"`
	TargetIssueTitle  string  `json:"target_issue_title,omitempty"`
	Similarity        float64 `json:"similarity,omitempty"`
}

type agentTriagePreview struct {
	ActiveTotal    int               `json:"active_total"`
	AutoDismiss    []agentTriageItem `json:"auto_dismiss"`
	AutoWatch      []agentTriageItem `json:"auto_watch"`
	AutoLink       []agentTriageItem `json:"auto_link"`
	CreateIssue    []agentTriageItem `json:"create_issue"`
	UnreviewedIDs  []string          `json:"unreviewed_ids"`
	FailedIDs      []string          `json:"failed_ids"`
	ExistingTopics []string          `json:"existing_topics"`
}

type agentTriageApplyInput struct {
	DismissIDs []string `json:"dismiss_ids"`
	WatchIDs   []string `json:"watch_ids"`
	ArchiveIDs []string `json:"archive_ids"`
	Links      []struct {
		MessageID string `json:"message_id"`
		IssueID   string `json:"issue_id"`
	} `json:"links"`
	CreateIssues []struct {
		MessageID       string `json:"message_id"`
		ScopeID         string `json:"scope_id"`
		ChannelID       string `json:"channel_id"`
		IsDirect        bool   `json:"is_direct"`
		Title           string `json:"title"`
		KnowledgeBaseID string `json:"knowledge_base_id"`
		Kind            string `json:"kind"`
		Note            string `json:"note"`
		Topic           string `json:"topic"`
	} `json:"create_issues"`
	ClaimCreated     bool     `json:"claim_created"`
	EnqueueReviewIDs []string `json:"enqueue_review_ids"`
	RunAINow         bool     `json:"run_ai_now"`
}

type agentTriageApplyResult struct {
	Dismissed      int  `json:"dismissed"`
	Watched        int  `json:"watched"`
	Archived       int  `json:"archived"`
	Linked         int  `json:"linked"`
	CreatedIssues  int  `json:"created_issues"`
	EnqueuedReview int  `json:"enqueued_review"`
	AIRunStarted   bool `json:"ai_run_started"`
	Skipped        int  `json:"skipped"`
}

// PreviewAgentTriage inspects the active unhandled QA window and produces an
// auditable, operator-reviewable Agent triage plan (auto-dismiss, auto-watch,
// auto-link to matching active Issues, R06-safe issue creation drafts, and
// unreviewed sample queue).
func (h *Handler) PreviewAgentTriage(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in agentTriageFilterInput
	if c.Request.Body != nil && c.Request.ContentLength != 0 && c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	out, err := h.service.previewAgentTriage(ctx, in)
	respond(c, out, err)
}

func (s *Service) previewAgentTriage(ctx context.Context, in agentTriageFilterInput) (*agentTriagePreview, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	qf := qualityFilterV3{
		qualityFilter: qualityFilter{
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
	rows, libraries, _, _, _, err := s.loadQualityRowsV3(ctx, in.ScopeID, qf)
	if err != nil {
		return nil, err
	}
	kbNames := map[string]string{}
	for _, lib := range libraries {
		kbNames[lib.ID] = lib.Name
	}

	// Load open active issues for similarity & duplicate-prevention matching.
	openIssues, _ := s.ListIssues(ctx, IssueFilter{
		Visibility:      "open",
		KnowledgeBaseID: in.KnowledgeBaseID,
		Page:            1,
		PageSize:        200,
	})
	type issueMatcher struct {
		issue    Issue
		features map[string]bool
	}
	matchersByKB := map[string][]issueMatcher{}
	if openIssues != nil {
		for _, iss := range openIssues.Items {
			feat := qualityBigrams(iss.Title + " " + iss.OriginalMessage)
			if len(feat) >= 2 {
				matchersByKB[iss.KnowledgeBaseID] = append(matchersByKB[iss.KnowledgeBaseID], issueMatcher{
					issue:    iss,
					features: feat,
				})
			}
		}
	}

	keyword := strings.ToLower(strings.TrimSpace(in.Keyword))
	out := &agentTriagePreview{
		AutoDismiss:    []agentTriageItem{},
		AutoWatch:      []agentTriageItem{},
		AutoLink:       []agentTriageItem{},
		CreateIssue:    []agentTriageItem{},
		UnreviewedIDs:  []string{},
		FailedIDs:      []string{},
		ExistingTopics: s.loadTenantTopTopics(ctx, p.TenantID),
	}

	for _, row := range rows {
		if !isQualityActive(row) {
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
		} else if len(row.libraries) > 0 {
			kbID = row.libraries[0]
		}
		kbName := firstNonEmpty(kbNames[kbID], kbID)

		isRisky := row.Interrupted || row.Outcome == "failed" || row.Outcome == "retrieval_warning" ||
			row.UnavailableSources > 0
		base := agentTriageItem{
			MessageID:         row.ID,
			Question:          limitQualityText(row.Question, 120),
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

		// Track unreviewed & failed rows so operator can trigger immediate AI review.
		if row.Review == nil || row.Review.State == "" {
			if len(out.UnreviewedIDs) < 100 {
				out.UnreviewedIDs = append(out.UnreviewedIDs, row.ID)
			}
		} else if row.Review.State == "failed" {
			if len(out.FailedIDs) < 100 {
				out.FailedIDs = append(out.FailedIDs, row.ID)
			}
		}

		// 1. Safe auto-dismiss: AI confirmed adequate/dismiss AND no technical/gap/repeat risk.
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

		// 2. Safe auto-watch: AI confirmed watch AND no blocking technical failure.
		if row.Review != nil && row.Review.State == "done" && row.Review.Suggestion == "watch" && !isRisky {
			if base.Reason == "" {
				base.Reason = "AI 复核建议持续观察，暂无需建单"
			}
			if len(out.AutoWatch) < 80 {
				out.AutoWatch = append(out.AutoWatch, base)
			}
			continue
		}

		// 3. Actionable gap/bug/process: first try matching an existing open Issue in same KB!
		needsIssue := isRisky || (row.Outcome == "suspected_gap" && row.Repeats > 1) ||
			(row.Review != nil && row.Review.State == "done" && row.Review.Suggestion == "process")
		if !needsIssue || kbID == "" {
			continue
		}

		qFeat := qualityBigrams(row.Question)
		bestSim := 0.0
		var bestIssue *Issue
		if len(qFeat) >= 3 {
			for i := range matchersByKB[kbID] {
				m := &matchersByKB[kbID][i]
				sim := bigramJaccard(qFeat, m.features)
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

		// 4. Otherwise propose R06-safe new Issue creation.
		item := base
		item.SuggestedKind = row.suggestedIssueKind()
		if isRisky {
			item.SuggestedKind = "bug"
			if item.Reason == "" {
				item.Reason = "存在对话中断、检索告警或不可读资料（R06：默认按 Bug / 故障排查登记）"
			}
		}
		if row.Review != nil && row.Review.Title != "" {
			item.SuggestedTitle = limitQualityText(row.Review.Title, 100)
		} else {
			item.SuggestedTitle = limitQualityText(row.Question, 80)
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

func bigramJaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	shared := 0
	for k := range a {
		if b[k] {
			shared++
		}
	}
	union := len(a) + len(b) - shared
	if union == 0 {
		return 0
	}
	return float64(shared) / float64(union)
}

// ApplyAgentTriage executes operator-confirmed Agent triage actions atomically
// per item, preserving RBAC, R06 guards, and full audit logging.
func (h *Handler) ApplyAgentTriage(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in agentTriageApplyInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	out, err := h.service.applyAgentTriage(ctx, h.models, in)
	respond(c, out, err)
}

func (s *Service) applyAgentTriage(
	ctx context.Context, models qualityModelResolver, in agentTriageApplyInput,
) (*agentTriageApplyResult, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	res := &agentTriageApplyResult{}

	runBatch := func(ids []string, action, val string) int {
		if len(ids) == 0 {
			return 0
		}
		if len(ids) > 100 {
			ids = ids[:100]
		}
		items, bErr := s.qualityBatch(ctx, qualityBatchInput{
			ScopeID:  "",
			Messages: ids,
			Action:   action,
			Value:    val,
		})
		if bErr != nil {
			res.Skipped += len(ids)
			return 0
		}
		ok := 0
		for _, it := range items {
			if it.State == "updated" {
				ok++
			} else {
				res.Skipped++
			}
		}
		return ok
	}

	res.Dismissed = runBatch(in.DismissIDs, "disposition", "dismiss")
	res.Watched = runBatch(in.WatchIDs, "disposition", "watch")
	res.Archived = runBatch(in.ArchiveIDs, "archive", "")

	// Group links by target IssueID for compact batch calls.
	byIssue := map[string][]string{}
	for _, lk := range in.Links {
		if validText(lk.MessageID, 255) && validText(lk.IssueID, 128) {
			byIssue[lk.IssueID] = append(byIssue[lk.IssueID], lk.MessageID)
		}
	}
	for issueID, msgIDs := range byIssue {
		res.Linked += runBatch(msgIDs, "link", issueID)
	}

	// Batch-create issues (bounded to 50 per run).
	for i, ci := range in.CreateIssues {
		if i >= 50 {
			break
		}
		issue, cErr := s.convertQualityToIssue(ctx, ci.MessageID, convertQualityInput{
			ScopeID:         ci.ScopeID,
			ChannelID:       ci.ChannelID,
			IsDirect:        ci.IsDirect,
			Title:           ci.Title,
			KnowledgeBaseID: ci.KnowledgeBaseID,
			Kind:            ci.Kind,
			Note:            ci.Note,
		})
		if cErr != nil {
			res.Skipped++
			continue
		}
		res.CreatedIssues++
		if in.ClaimCreated && issue != nil {
			_ = s.claimIssueCoordinator(ctx, p, issue)
		}
		if strings.TrimSpace(ci.Topic) != "" {
			_ = runBatch([]string{ci.MessageID}, "topic", strings.TrimSpace(ci.Topic))
		}
	}

	if len(in.EnqueueReviewIDs) > 0 {
		res.EnqueuedReview = runBatch(in.EnqueueReviewIDs, "review", "")
	}
	if in.RunAINow {
		res.AIRunStarted = s.triggerTenantQualityRunAsync(p.TenantID, models)
	}
	return res, nil
}
