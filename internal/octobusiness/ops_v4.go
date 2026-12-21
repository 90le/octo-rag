package octobusiness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// deriveIssueHint computes a pure, non-mutating operational next-step hint from
// remediation, retest, and reply facts without ever modifying Issue.Status.
// Priority is designed for zero-contact workspaces so missing contacts never
// mask actionable retest/reply/close states.
func deriveIssueHint(iss *Issue) (key, label, tone string) {
	if iss == nil {
		return "", "", ""
	}
	if iss.ArchiveState == "trash" {
		return "trash", "回收站中", "default"
	}
	if iss.ArchiveState == "archived" {
		return "archived", "已归档", "default"
	}
	if iss.Status == "resolved" || iss.Status == "closed" {
		return "done", "已办结", "ok"
	}
	if iss.ReplyUncertain > 0 {
		return "blocked", "送达待核对 · 禁重发", "err"
	}
	if iss.VerificationMode == "strict" {
		switch iss.RemediationState {
		case "waiting":
			return "blocked", "等新版同步生效", "warn"
		case "needs_source":
			return "blocked", "严格门禁 · 待绑定文档", "warn"
		case "unavailable":
			return "blocked", "目标文档当前不可读", "err"
		}
		if iss.StrictPassed < 3 {
			return "verify", fmt.Sprintf("严格三测 %d/3 待核验", iss.StrictPassed), "brand"
		}
	}
	if iss.RetestPending > 0 {
		return "verify", fmt.Sprintf("复测待人工核验 (%d)", iss.RetestPending), "brand"
	}
	passed := iss.RetestVerified > 0
	if iss.VerificationMode == "strict" {
		passed = iss.StrictPassed >= 3
	}
	if passed && iss.ReplySent == 0 && iss.Kind == "bug" && iss.MessageID != "" {
		return "reply", "复测通过 · 错答待回告", "err"
	}
	if iss.ReplySent > 0 || (passed && (iss.Kind != "bug" || iss.MessageID == "")) {
		return "ready", "验证与回告齐备 · 可核对办结", "ok"
	}
	if iss.Kind == "bug" && iss.MessageID != "" && iss.RetestTotal > 0 && iss.RetestVerified == 0 {
		return "blocked", "复测未通过 · 待续修", "err"
	}
	if iss.CoordinatorUID == "" && iss.OwnerUID == "" && iss.RetestTotal == 0 {
		return "unassigned", "待认领 · 可一键复测", "warn"
	}
	if iss.RetestTotal == 0 {
		return "verify", "待补资料 / 一键复测", "brand"
	}
	return "verify", "跟进处理中", "brand"
}

// Keep document publication, lifecycle and version checks identical to the
// individual remediation view; never infer availability from a cached ID.
func (s *Service) remediationStates(ctx context.Context, tenant uint64, issues []Issue, rems map[string]remediationRecord) (map[string]string, error) {
	type sourceKey struct{ library, source, external string }
	states := make(map[string]string)
	keys := map[string]sourceKey{}
	var targets [][]any
	for _, iss := range issues {
		r := rems[iss.ID]
		if r.Revision <= 0 || r.VerificationMode == "lightweight" {
			continue
		}
		base := r.Plan.Source
		if base == nil {
			states[iss.ID] = "ready"
			if r.Plan.Cause == "material" {
				states[iss.ID] = "needs_source"
			}
			continue
		}
		states[iss.ID] = "unavailable"
		keys[iss.ID] = sourceKey{iss.KnowledgeBaseID, base.DataSource, base.ExternalID}
		targets = append(targets, []any{iss.KnowledgeBaseID, base.DataSource, base.ExternalID})
	}
	if len(targets) == 0 {
		return states, nil
	}
	var docs []types.Knowledge
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND channel = ?", tenant, "local_folder").
		Where("(knowledge_base_id,metadata->>'datasource_id',metadata->>'external_id') IN ?", targets).
		Order("id").Find(&docs).Error; err != nil {
		return nil, err
	}
	published := map[sourceKey]*repairSource{}
	for i := range docs {
		if src := publishedSource(&docs[i]); src != nil {
			key := sourceKey{docs[i].KnowledgeBaseID, src.DataSource, src.ExternalID}
			if published[key] == nil {
				published[key] = src
			}
		}
	}
	for id, key := range keys {
		if src := published[key]; src != nil {
			plan := rems[id].Plan
			states[id] = "ready"
			if plan.WaitForUpdate && src.Version == plan.Source.Version {
				states[id] = "waiting"
			}
		}
	}
	return states, nil
}

// enrichIssuesOps populates transient summaries without per-issue document reads.
func (s *Service) enrichIssuesOps(ctx context.Context, tenant uint64, issues []Issue) error {
	if len(issues) == 0 {
		return nil
	}
	ids := make([]string, 0, len(issues))
	for _, iss := range issues {
		ids = append(ids, iss.ID)
	}
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)

	// 1. Remediation records (coordinator, verification_mode, revision)
	remByIssue := map[string]remediationRecord{}
	coordIDs := make([]string, 0, len(issues))
	var rems []remediationRecord
	if err := quiet.Where("tenant_id = ? AND issue_id IN ?", tenant, ids).Find(&rems).Error; err != nil {
		return err
	} else {
		for _, r := range rems {
			remByIssue[r.IssueID] = r
			if r.Coordinator != "" {
				coordIDs = append(coordIDs, r.Coordinator)
			}
		}
	}
	states, err := s.remediationStates(ctx, tenant, issues, remByIssue)
	if err != nil {
		return err
	}
	coordNames := s.resolveConsoleUserNames(ctx, coordIDs)

	// 2. Retest runs (counts + per-scenario strict pass status)
	type retestAgg struct {
		total, verified, pending int
		latestByScenario         map[string]retestRecord
	}
	rtByIssue := map[string]*retestAgg{}
	var runs []retestRecord
	if err := quiet.Select("issue_id,scenario,state,review_state,plan_revision").Where("tenant_id = ? AND issue_id IN ?", tenant, ids).
		Order("created_at DESC, id DESC").Find(&runs).Error; err != nil {
		return err
	} else {
		for _, r := range runs {
			agg := rtByIssue[r.IssueID]
			if agg == nil {
				agg = &retestAgg{latestByScenario: map[string]retestRecord{}}
				rtByIssue[r.IssueID] = agg
			}
			agg.total++
			if r.State == "completed" {
				switch r.ReviewState {
				case "verified":
					agg.verified++
				case "":
					agg.pending++
				}
			}
			scn := r.Scenario
			if scn == "" {
				scn = "original"
			}
			if _, exists := agg.latestByScenario[scn]; !exists {
				agg.latestByScenario[scn] = r
			}
		}
	}

	// 3. Replies (sent & uncertain counts)
	type replyAgg struct{ sent, uncertain int }
	rpByIssue := map[string]replyAgg{}
	var replies []struct {
		IssueID, Status string
		UpdatedAt       time.Time
	}
	if err := quiet.Table("octo_issue_replies").
		Select("issue_id, status, updated_at").
		Where("tenant_id = ? AND issue_id IN ? AND status <> 'preview'", tenant, ids).
		Find(&replies).Error; err != nil {
		return err
	} else {
		for _, rp := range replies {
			agg := rpByIssue[rp.IssueID]
			if rp.Status == "sent" {
				agg.sent++
			} else if rp.Status == "uncertain" || (rp.Status == "sending" && time.Since(rp.UpdatedAt) > 2*time.Minute) {
				agg.uncertain++
			}
			rpByIssue[rp.IssueID] = agg
		}
	}

	for i := range issues {
		iss := &issues[i]
		iss.VerificationMode = "lightweight"
		iss.RemediationState = "unclaimed"
		if rec, ok := remByIssue[iss.ID]; ok {
			iss.CoordinatorUID = rec.Coordinator
			if rec.Coordinator != "" {
				iss.CoordinatorName = firstNonEmpty(coordNames[rec.Coordinator], rec.Coordinator)
			}
			if rec.VerificationMode != "" {
				iss.VerificationMode = rec.VerificationMode
			} else if rec.Revision > 0 {
				iss.VerificationMode = "strict"
			}
			if rec.Revision > 0 && iss.VerificationMode == "strict" {
				iss.RemediationState = states[iss.ID]
			} else if rec.Coordinator != "" {
				iss.RemediationState = "ready"
			}
		}
		if agg := rtByIssue[iss.ID]; agg != nil {
			iss.RetestTotal = agg.total
			iss.RetestVerified = agg.verified
			iss.RetestPending = agg.pending
			if rec, ok := remByIssue[iss.ID]; ok && iss.VerificationMode == "strict" && rec.Revision > 0 {
				passed := 0
				for _, scn := range []string{"original", "paraphrase", "counterexample"} {
					if lr, ok := agg.latestByScenario[scn]; ok &&
						lr.PlanRevision == rec.Revision && lr.State == "completed" && lr.ReviewState == "verified" {
						passed++
					}
				}
				iss.StrictPassed = passed
			}
		}
		if rp, ok := rpByIssue[iss.ID]; ok {
			iss.ReplySent = rp.sent
			iss.ReplyUncertain = rp.uncertain
		}
		iss.DerivedHint, iss.DerivedHintLabel, iss.DerivedHintTone = deriveIssueHint(iss)
	}
	return nil
}

type consoleIssueInput struct {
	Kind            string `json:"kind"`
	KnowledgeBaseID string `json:"knowledge_base_id"`
	ScopeID         string `json:"scope_id"`
	Title           string `json:"title"`
	Description     string `json:"description"`
	Expected        string `json:"expected"`
	Steps           string `json:"steps"`
	OriginalMessage string `json:"original_message"`
	ContactID       string `json:"contact_id"`
	ClaimSelf       *bool  `json:"claim_self"`
}

// CreateConsoleIssue allows a workspace administrator to manually register an
// issue directly from the knowledge operations console.
func (h *Handler) CreateConsoleIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in consoleIssueInput
	if c.ShouldBindJSON(&in) != nil {
		respond(c, nil, ErrInvalid)
		return
	}
	row, err := h.service.createConsoleIssue(ctx, in)
	respond(c, row, err)
}

func (s *Service) createConsoleIssue(ctx context.Context, in consoleIssueInput) (*Issue, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	if !contains([]string{"missing", "bug", "suggestion"}, in.Kind) ||
		!validText(in.Title, 300) || !validText(in.KnowledgeBaseID, 128) ||
		len(in.Description) > 12000 || len(in.Expected) > 4000 || len(in.Steps) > 6000 ||
		len(in.OriginalMessage) > 4000 || len(in.ScopeID) > 128 || len(in.ContactID) > 128 {
		return nil, ErrInvalid
	}
	if _, err := s.checkKB(ctx, p, in.KnowledgeBaseID, false); err != nil {
		return nil, err
	}
	actorName := s.resolveConsoleUserName(ctx, p.UserID, p.UserName)
	scopeName := "控制台手工登记"
	accountID, channelID, scopeID, groupID, subareaID := "", "console", "", "", ""
	if strings.TrimSpace(in.ScopeID) != "" {
		sc, scErr := octointegration.NewStore(s.db).Get(ctx, p.TenantID, strings.TrimSpace(in.ScopeID))
		if scErr != nil {
			return nil, ErrInvalid
		}
		scopeID = sc.ID
		scopeName = sc.DisplayName
		accountID = sc.AccountID
		groupID = sc.GroupID
		subareaID = sc.SubareaID
		if ids := octoChannelIDsByAccount(ctx,
			s.db.Session(&gorm.Session{Logger: gormlogger.Discard}), p.TenantID, sc.AccountID); len(ids) > 0 {
			channelID = ids[0]
		}
	}
	desc := strings.TrimSpace(in.Description)
	if desc == "" {
		desc = strings.TrimSpace(in.Title)
	}
	origMsg := strings.TrimSpace(in.OriginalMessage)
	if origMsg == "" {
		origMsg = strings.TrimSpace(in.Title)
	}
	issue := &Issue{
		TenantID:        p.TenantID,
		AccountID:       accountID,
		ChannelID:       channelID,
		ScopeID:         scopeID,
		ScopeName:       scopeName,
		GroupID:         groupID,
		SubareaID:       subareaID,
		IsDirect:        false,
		KnowledgeBaseID: in.KnowledgeBaseID,
		Kind:            in.Kind,
		Title:           strings.TrimSpace(in.Title),
		Description:     desc,
		Expected:        strings.TrimSpace(in.Expected),
		Steps:           strings.TrimSpace(in.Steps),
		ReporterUID:     p.UserID,
		ReporterName:    actorName,
		OriginalMessage: origMsg,
		Attachments:     types.JSON("[]"),
		Status:          "open",
		IdempotencyKey:  "console:" + uuid.NewString(),
	}
	if in.ContactID != "" {
		var contact Contact
		if err := s.db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
			p.TenantID, issue.KnowledgeBaseID, in.ContactID).First(&contact).Error; err != nil {
			return nil, err
		}
		issue.OwnerUID, issue.OwnerName = contact.UID, contact.Name
	}
	claimSelf := in.ClaimSelf == nil || *in.ClaimSelf
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := insertIssue(tx, p, issue); err != nil {
			return err
		}
		ev := IssueEvent{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			IssueID:        issue.ID,
			ActorUID:       p.UserID,
			ActorName:      actorName,
			Status:         issue.Status,
			Note:           "管理员在知识运营台手工登记问题",
			IdempotencyKey: uuid.NewString(),
		}
		if err := tx.Create(&ev).Error; err != nil {
			return err
		}
		if claimSelf {
			rec := remediationRecord{
				IssueID:          issue.ID,
				TenantID:         p.TenantID,
				Coordinator:      p.UserID,
				Revision:         0,
				VerificationMode: "lightweight",
				UpdatedAt:        time.Now().UTC(),
			}
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rec).Error; err != nil {
				return err
			}
		}
		return audit(tx, p, "octo.issue.console_created", issue.ID, map[string]string{
			"kind":              issue.Kind,
			"knowledge_base_id": issue.KnowledgeBaseID,
		})
	})
	if err != nil {
		return nil, err
	}
	one := []Issue{*issue}
	if err := s.enrichIssuesOps(ctx, p.TenantID, one); err != nil {
		return nil, err
	}
	return &one[0], nil
}

// ClaimIssue assigns the current console administrator as the issue coordinator
// in lightweight mode (preserving existing verification mode if already set).
func (h *Handler) ClaimIssue(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, issue, err := h.service.retestAdminIssue(ctx, c.Param("id"))
	if err != nil {
		respond(c, nil, err)
		return
	}
	if err := h.service.claimIssueCoordinator(ctx, p, issue); err != nil {
		respond(c, nil, err)
		return
	}
	view, err := h.service.remediation(ctx, issue)
	respond(c, view, err)
}

func (s *Service) claimIssueCoordinator(ctx context.Context, p Principal, issue *Issue) error {
	if !p.Console || issue.TenantID != p.TenantID {
		return ErrDenied
	}
	actorName := s.resolveConsoleUserName(ctx, p.UserID, p.UserName)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current remediationRecord
		found := tx.Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).Limit(1).Find(&current)
		if found.Error != nil {
			return found.Error
		}
		now := time.Now().UTC()
		if found.RowsAffected == 0 {
			rec := remediationRecord{
				IssueID:          issue.ID,
				TenantID:         p.TenantID,
				Coordinator:      p.UserID,
				Revision:         0,
				VerificationMode: "lightweight",
				UpdatedAt:        now,
			}
			if err := tx.Create(&rec).Error; err != nil {
				return err
			}
		} else {
			if current.Coordinator == p.UserID {
				return nil
			}
			if err := tx.Model(&remediationRecord{}).
				Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).
				Updates(map[string]any{"coordinator": p.UserID, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		ev := IssueEvent{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			IssueID:        issue.ID,
			ActorUID:       p.UserID,
			ActorName:      actorName,
			Status:         issue.Status,
			Note:           fmt.Sprintf("%s 认领了该问题跟进（协调人）", actorName),
			IdempotencyKey: uuid.NewString(),
		}
		if err := tx.Create(&ev).Error; err != nil {
			return err
		}
		return audit(tx, p, "octo.issue.claimed", issue.ID, map[string]string{"coordinator": p.UserID})
	})
}

// ResolveUncertainReply lets an operator record the live-chat check outcome for
// an uncertain issue reply ("sent" = confirmed delivered, "failed" = confirmed
// not received so resending is unblocked).
func (h *Handler) ResolveUncertainReply(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	var in struct {
		Resolution string `json:"resolution"`
		Note       string `json:"note"`
	}
	if c.ShouldBindJSON(&in) != nil || !contains([]string{"sent", "failed"}, in.Resolution) || len(in.Note) > 1000 {
		respond(c, nil, ErrInvalid)
		return
	}
	reply, err := h.service.resolveUncertainReply(
		ctx,
		c.Param("id"),
		c.Param("reply"),
		in.Resolution,
		strings.TrimSpace(in.Note),
	)
	respond(c, reply, err)
}

func (s *Service) resolveUncertainReply(
	ctx context.Context,
	issueID, replyID, resolution, note string,
) (*manualReply, error) {
	p, err := currentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	issue, _, err := s.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	actorName := s.resolveConsoleUserName(ctx, p.UserID, p.UserName)
	var reply manualReply
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND issue_id = ? AND id = ?",
			p.TenantID, issue.ID, replyID).Take(&reply).Error; err != nil {
			return err
		}
		isStuck := reply.Status == "sending" && time.Since(reply.UpdatedAt) > 2*time.Minute
		if reply.Status != "uncertain" && !isStuck {
			return ErrConflict
		}
		receipt := "人工核对原会话已送达"
		evNote := "人工核对送达未确认回告：确认原会话已收到"
		if resolution == "failed" {
			receipt = "人工核对原会话未收到（已解除发送锁定）"
			evNote = "人工核对送达未确认回告：确认原会话未收到，允许重新发送"
		}
		if note != "" {
			receipt += " · " + note
			evNote += "：" + note
		}
		reply.Status = resolution
		reply.Receipt = limitQualityText(receipt, 240)
		reply.UpdatedAt = time.Now().UTC()
		if err := tx.Model(&manualReply{}).Where("tenant_id = ? AND id = ?", p.TenantID, reply.ID).
			Updates(map[string]any{
				"status": reply.Status, "receipt": reply.Receipt,
				"updated_at": reply.UpdatedAt,
			}).Error; err != nil {
			return err
		}
		ev := IssueEvent{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			IssueID:        issue.ID,
			ActorUID:       p.UserID,
			ActorName:      actorName,
			Status:         issue.Status,
			Note:           evNote,
			IdempotencyKey: uuid.NewString(),
		}
		if err := tx.Create(&ev).Error; err != nil {
			return err
		}
		return audit(tx, p, "octo.issue.reply_resolved", issue.ID, map[string]string{
			"reply_id": reply.ID, "resolution": resolution,
		})
	})
	return &reply, err
}

// GetReportRunV3 fetches full Markdown summary + per-target delivery receipts
// for any scheduled or ad-hoc report run.
func (h *Handler) GetReportRunV3(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	runID := c.Param("run")
	if !validText(runID, 128) {
		respond(c, nil, ErrInvalid)
		return
	}
	var run ReportRun
	if err := h.service.db.WithContext(ctx).Where("tenant_id = ? AND id = ?",
		p.TenantID, runID).Take(&run).Error; err != nil {
		respond(c, nil, err)
		return
	}
	scheduleName, tpl, sender := "按需汇总报告", "quality", ""
	if run.ScheduleID != "" && run.ScheduleID != "adhoc" {
		var sc ReportSchedule
		if err := h.service.db.WithContext(ctx).
			Where("tenant_id = ? AND id = ?", p.TenantID, run.ScheduleID).
			Take(&sc).
			Error; err == nil {
			hydrateScheduleTargets(&sc)
			scheduleName = firstNonEmpty(sc.Name, "周期运营报告")
			tpl = sc.Template
			sender = sc.SenderChannelID
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			respond(c, nil, err)
			return
		}
	}
	deliveries := []ReportRunDelivery{}
	if err := h.service.db.WithContext(ctx).
		Where("tenant_id = ? AND run_id = ?", p.TenantID, run.ID).
		Order("created_at ASC, id ASC").Find(&deliveries).Error; err != nil {
		respond(c, nil, err)
		return
	}
	projectInterruptedReportDeliveries(&run, deliveries, time.Now().UTC())
	if sender == "" && len(deliveries) > 0 {
		sender = deliveries[0].SenderChannel
	}
	if run.Snapshot != "" {
		var report Report
		if json.Unmarshal([]byte(run.Snapshot), &report) == nil {
			if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
				run.Summary = file.Content
			}
		}
	}
	respond(c, &ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: sender,
		ScheduleName:    scheduleName,
		Template:        tpl,
		Deliveries:      deliveries,
	}, nil)
}

// ResolveUncertainReportDelivery records an operator's live-chat confirmation
// for an uncertain multi-target report delivery ("sent" or "failed").
func (h *Handler) ResolveUncertainReportDelivery(c *gin.Context) {
	ctx, err := ConsoleContext(c)
	if err != nil {
		respond(c, nil, err)
		return
	}
	p, _ := currentPrincipal(ctx)
	var in struct {
		Resolution string `json:"resolution"`
		Note       string `json:"note"`
	}
	if c.ShouldBindJSON(&in) != nil || !contains([]string{"sent", "failed"}, in.Resolution) || len(in.Note) > 1000 {
		respond(c, nil, ErrInvalid)
		return
	}
	out, err := h.service.resolveUncertainReportDelivery(
		ctx,
		p,
		c.Param("run"),
		c.Param("deliveryId"),
		in.Resolution,
		strings.TrimSpace(in.Note),
	)
	respond(c, out, err)
}

func (s *Service) resolveUncertainReportDelivery(
	ctx context.Context, p Principal, runID, deliveryID, resolution, note string,
) (*ReportRunViewV3, error) {
	var run ReportRun
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", p.TenantID, runID).Take(&run).Error; err != nil {
		return nil, err
	}
	var deliveries []ReportRunDelivery
	if err := s.db.WithContext(ctx).Where("tenant_id = ? AND run_id = ?", p.TenantID, runID).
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
		// An operator may arrive before the next scheduled recovery sweep.
		cutoff := now.Add(-reportTaskTimeout - reportRecoveryGrace)
		rows, err := s.recoverReportDelivery(ctx, p, &run, *d, cutoff)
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
		return nil, ErrConflict
	}
	d.Status = resolution
	d.UpdatedAt = now
	if resolution == "sent" {
		d.Receipt = firstNonEmpty(note, "人工核对原会话已送达")
		d.ErrorCode = ""
		d.ErrorMessage = ""
		d.SentAt = &now
	} else {
		d.ErrorCode = "confirmed_undelivered"
		d.ErrorMessage = firstNonEmpty(note, "人工核对原会话未收到，允许单目标重发")
	}
	deliveries, err := s.saveReportDelivery(ctx, p, &run, *d, "uncertain", d.AttemptCount, nil)
	if err != nil {
		return nil, err
	}
	if run.Snapshot != "" {
		var report Report
		if json.Unmarshal([]byte(run.Snapshot), &report) == nil {
			if file, fErr := ReportFile(&report, "markdown"); fErr == nil {
				run.Summary = file.Content
			}
		}
	}
	return &ReportRunViewV3{
		ReportRun:       run,
		SenderChannelID: deliveries[0].SenderChannel,
		ScheduleName:    "多目标报告发送",
		Deliveries:      deliveries,
	}, nil
}

// qualityBatchV3 handles cross-scope and private-DM quality maintenance actions
// when scope_id is empty, preserving strict tenant authorization and dm: group isolation.
func (s *Service) qualityBatchV3(ctx context.Context, p Principal, in qualityBatchInput) ([]operationResult, error) {
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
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

	var linked Issue
	if in.Action == "link" {
		if !validText(in.Value, 128) {
			return nil, ErrInvalid
		}
		if err := s.issueQuery(ctx, p, IssueFilter{Visibility: "all"}).Where("id = ?",
			in.Value).Take(&linked).Error; err != nil {
			return nil, ErrDenied
		}
	}

	loadInboxRow := func(tx *gorm.DB, msgID string) (qualityRow, error) {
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
			return qualityRow{}, err
		}
		row, ok := parseQualityInboxV3(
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
			return qualityRow{}, ErrDenied
		}
		return row, nil
	}

	groupID := ""
	var canonical qualityRow
	switch in.Action {
	case "split":
		groupID = uuid.NewString()
	case "merge":
		var err error
		canonical, err = loadInboxRow(s.db, in.Value)
		if err != nil {
			return nil, err
		}
		if canonical.SourceType == "dm" {
			return nil, ErrDenied
		}
		groupID = canonical.GroupKey
		var saved qualityReview
		if quiet.Where("tenant_id = ? AND channel_id = ? AND message_id = ?", p.TenantID,
			canonical.ChannelID, canonical.ID).Take(&saved).Error == nil && saved.GroupID != "" {
			groupID = saved.GroupID
		}
	}

	seen := map[string]bool{}
	for _, id := range in.Messages {
		if seen[id] || !validText(id, 255) {
			return nil, ErrInvalid
		}
		seen[id] = true
	}

	results := make([]operationResult, 0, len(in.Messages))
	for _, id := range in.Messages {
		err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			row, err := loadInboxRow(tx, id)
			if err != nil {
				return err
			}
			scoped := *s
			scoped.db = tx
			reviewScopeID := canonicalQualityReviewScopeID(row.SourceType, row.ScopeID)
			review := qualityReview{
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
				if lib == "" && len(row.libraries) > 0 {
					lib = row.libraries[0]
				}
				if !validText(lib, 128) || !validKBs[lib] {
					return ErrDenied
				}
				if len(row.libraries) > 0 && !contains(row.libraries, lib) {
					return ErrDenied
				}
				if err := scoped.writeQualityReview(ctx, review, []string{"updated_at"}); err != nil {
					return err
				}
				change := tx.Model(&qualityReview{}).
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
					return ErrConflict
				}
				return audit(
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
					var existing qualityReview
					if err := tx.Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
						p.TenantID, row.ChannelID, reviewScopeID,
						id).Take(&existing).Error; err != nil || existing.Disposition != "trash" {
						return ErrConflict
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
				var existing qualityReview
				if err := tx.Where("tenant_id = ? AND channel_id = ? AND scope_id = ? AND message_id = ?",
					p.TenantID, row.ChannelID, reviewScopeID,
					id).Take(&existing).Error; err != nil || existing.Disposition != "trash" {
					return ErrConflict
				}
				review.Disposition = "deleted"
				columns = append(columns, "disposition")
			case "link":
				if len(row.libraries) > 0 && !contains(row.libraries, linked.KnowledgeBaseID) {
					return ErrDenied
				}
				review.IssueID = linked.ID
				review.Disposition = ""
				columns = append(columns, "issue_id", "disposition")
			case "unlink":
				review.IssueID = ""
				columns = append(columns, "issue_id")
			case "merge":
				if row.SourceType == "dm" || row.ScopeID != canonical.ScopeID ||
					!sameQualityLibraries(row.libraries, canonical.libraries) {
					return ErrDenied
				}
				review.GroupID = groupID
				columns = append(columns, "group_id")
			case "split":
				if row.SourceType == "dm" {
					return ErrDenied
				}
				review.GroupID = groupID
				columns = append(columns, "group_id")
			}
			if err := scoped.writeQualityReview(ctx, review, columns); err != nil {
				return err
			}
			return audit(
				tx,
				p,
				types.AuditAction("octo.quality."+in.Action),
				id,
				map[string]string{"scope_id": row.ScopeID},
			)
		})
		results = append(results, operationResult{ID: id, State: operationState(err)})
	}
	return results, nil
}

// analyzeQualityDM supports on-demand AI evidence verification for private DM
// turns (scope_id == "") using the same evidence-grounded rubric and preserving
// existing human dispositions.
func (s *Service) analyzeQualityDM(
	ctx context.Context, models qualityModelResolver, p Principal, input qualityAnalysisInput,
) (*qualityDraft, error) {
	if !validText(input.LibraryID, 128) || len(input.Messages) != 1 || !validText(input.Messages[0], 255) {
		return nil, ErrInvalid
	}
	if _, err := s.checkKB(ctx, p, input.LibraryID, false); err != nil {
		return nil, err
	}
	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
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
	row, ok := parseQualityInboxV3(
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
		return nil, ErrDenied
	}
	scope := &qualityScope{Scope: &octointegration.Scope{TenantID: p.TenantID}}
	excerpts, err := s.qualityMaterials(ctx, scope, input.LibraryID, []qualityRow{row})
	if err != nil {
		return nil, err
	}
	settings, err := s.readQualitySettings(ctx, p.TenantID)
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
	finding, err := assessQualityWithTopics(ctx, models, modelID, excerpts, s.loadTenantTopTopics(ctx, p.TenantID))
	if err != nil {
		return nil, err
	}
	signature := qualitySignature(excerpts)
	review := qualityReview{
		TenantID:  p.TenantID,
		ChannelID: entry.ChannelID,
		ScopeID:   "",
		MessageID: row.ID,
		LibraryID: input.LibraryID,
	}
	if err := s.recordQualityFinding(ctx, review, modelID, finding, signature); err != nil {
		return nil, err
	}
	return &qualityDraft{Finding: finding, Excerpts: excerpts}, nil
}

// buildRichReportMarkdown builds a full executive Markdown operations report
// combining QA metrics, KB distribution, top asks, issue funnel, and custom note.
func (s *Service) buildRichReportMarkdown(
	ctx context.Context,
	p Principal,
	report *Report,
	f IssueFilter,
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
	_, _ = fmt.Fprintf(&b, "- **统计范围**：%s\n", firstNonEmpty(report.Scope, "全部获授权范围"))
	_, _ = fmt.Fprintf(&b, "- **生成时间**：%s\n\n", report.GeneratedAt.In(loc).Format("2006-01-02 15:04"))

	// Attempt to include QA summary for the same window (best effort).
	qf := qualityFilterV3{
		qualityFilter: qualityFilter{LibraryID: f.KnowledgeBaseID},
		IncludeDM:     true,
	}
	if report.From != nil {
		qf.From = *report.From
	}
	if report.To != nil {
		qf.To = *report.To
	}
	if rows, _, _, _, _, err := s.loadQualityRowsV3(ctx, f.ScopeID, qf); err == nil && len(rows) > 0 {
		stats := qualityStats(rows)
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
		_ = s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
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
			kbLabel := firstNonEmpty(kbNames[item.KnowledgeBaseID], item.KnowledgeBaseID)
			_, _ = fmt.Fprintf(
				&b,
				"- [%s] **%s**（%s · %s）\n",
				item.Status,
				item.Title,
				kbLabel,
				firstNonEmpty(item.ScopeName, "工作区"),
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
