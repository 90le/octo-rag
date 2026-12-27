package issues

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// DeriveIssueHint computes a pure, non-mutating operational next-step hint from
// remediation, retest, and reply facts without ever modifying Issue.Status.
func DeriveIssueHint(iss *shared.Issue) (key, label, tone string) {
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

// RemediationStates executes the RemediationStates operation on Service.
func (s *Service) RemediationStates(ctx context.Context, tenant uint64, issues []shared.Issue, rems map[string]shared.RemediationRecord) (map[string]string, error) {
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
	if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND channel = ?", tenant, "local_folder").
		Where("(knowledge_base_id,metadata->>'datasource_id',metadata->>'external_id') IN ?", targets).
		Order("id").Find(&docs).Error; err != nil {
		return nil, err
	}
	published := map[sourceKey]*shared.RepairSource{}
	for i := range docs {
		if src := PublishedSource(&docs[i]); src != nil {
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

// EnrichIssuesOps executes the EnrichIssuesOps operation on Service.
func (s *Service) EnrichIssuesOps(ctx context.Context, tenant uint64, issues []shared.Issue) error {
	if len(issues) == 0 {
		return nil
	}
	ids := make([]string, 0, len(issues))
	for _, iss := range issues {
		ids = append(ids, iss.ID)
	}
	quiet := s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)

	remByIssue := map[string]shared.RemediationRecord{}
	coordIDs := make([]string, 0, len(issues))
	var rems []shared.RemediationRecord
	if err := quiet.Where("tenant_id = ? AND issue_id IN ?", tenant, ids).Find(&rems).Error; err != nil {
		return err
	}
	for _, r := range rems {
		remByIssue[r.IssueID] = r
		if r.Coordinator != "" {
			coordIDs = append(coordIDs, r.Coordinator)
		}
	}
	states, err := s.RemediationStates(ctx, tenant, issues, remByIssue)
	if err != nil {
		return err
	}
	coordNames := s.ResolveConsoleUserNames(ctx, coordIDs)

	type retestAgg struct {
		total, verified, pending int
		latestByScenario         map[string]shared.RetestRecord
	}
	rtByIssue := map[string]*retestAgg{}
	var runs []shared.RetestRecord
	if err := quiet.Select("issue_id,scenario,state,review_state,plan_revision").Where("tenant_id = ? AND issue_id IN ?", tenant, ids).
		Order("created_at DESC, id DESC").Find(&runs).Error; err != nil {
		return err
	}
	for _, r := range runs {
		agg := rtByIssue[r.IssueID]
		if agg == nil {
			agg = &retestAgg{latestByScenario: map[string]shared.RetestRecord{}}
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
	}
	for _, rp := range replies {
		agg := rpByIssue[rp.IssueID]
		if rp.Status == "sent" {
			agg.sent++
		} else if rp.Status == "uncertain" || (rp.Status == "sending" && time.Since(rp.UpdatedAt) > 2*time.Minute) {
			agg.uncertain++
		}
		rpByIssue[rp.IssueID] = agg
	}

	for i := range issues {
		iss := &issues[i]
		iss.VerificationMode = "lightweight"
		iss.RemediationState = "unclaimed"
		if rec, ok := remByIssue[iss.ID]; ok {
			iss.CoordinatorUID = rec.Coordinator
			if rec.Coordinator != "" {
				iss.CoordinatorName = shared.FirstNonEmpty(coordNames[rec.Coordinator], rec.Coordinator)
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
		iss.DerivedHint, iss.DerivedHintLabel, iss.DerivedHintTone = DeriveIssueHint(iss)
	}
	return nil
}

// IssueQueueCounts executes the IssueQueueCounts operation on Service.
func (s *Service) IssueQueueCounts(ctx context.Context, p shared.Principal, base shared.IssueFilter) (map[string]int64, error) {
	base.Status, base.Hint, base.Visibility = "", "", "detail"
	rows := s.IssueQuery(ctx, p, base).Select("id,status,archive_state")
	var counts struct{ OpenCount, Mine, Done, Archive, Trash int64 }
	err := s.DB.WithContext(ctx).Table("(?) AS i", rows).
		Joins("LEFT JOIN octo_issue_remediations AS r ON r.issue_id=i.id AND r.tenant_id=?", p.TenantID).
		Select(`COUNT(CASE WHEN archive_state='' AND status IN ('open','inprogress') THEN 1 END) AS open_count,
		COUNT(CASE WHEN archive_state='' AND status IN ('open','inprogress') AND r.coordinator=? THEN 1 END) AS mine,
		COUNT(CASE WHEN archive_state='' AND status IN ('resolved','closed') THEN 1 END) AS done,
		COUNT(CASE WHEN archive_state='archived' THEN 1 END) AS archive,
		COUNT(CASE WHEN archive_state='trash' THEN 1 END) AS trash`, p.UserID).Scan(&counts).Error
	return map[string]int64{"open": counts.OpenCount, "mine": counts.Mine, "done": counts.Done, "archive": counts.Archive, "trash": counts.Trash}, err
}

// CreateConsoleIssue executes the CreateConsoleIssue operation on Service.
func (s *Service) CreateConsoleIssue(ctx context.Context, in shared.ConsoleIssueInput) (*shared.Issue, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	if !shared.Contains([]string{"missing", "bug", "suggestion"}, in.Kind) ||
		!shared.ValidText(in.Title, 300) || !shared.ValidText(in.KnowledgeBaseID, 128) ||
		len(in.Description) > 12000 || len(in.Expected) > 4000 || len(in.Steps) > 6000 ||
		len(in.OriginalMessage) > 4000 || len(in.ScopeID) > 128 || len(in.ContactID) > 128 {
		return nil, shared.ErrInvalid
	}
	if _, err := s.CheckKB(ctx, p, in.KnowledgeBaseID, false); err != nil {
		return nil, err
	}
	actorName := s.ResolveConsoleUserName(ctx, p.UserID, p.UserName)
	scopeName := "控制台手工登记"
	accountID, channelID, scopeID, groupID, subareaID := "", "console", "", "", ""
	if strings.TrimSpace(in.ScopeID) != "" {
		sc, scErr := octointegration.NewStore(s.DB).Get(ctx, p.TenantID, strings.TrimSpace(in.ScopeID))
		if scErr != nil {
			return nil, shared.ErrInvalid
		}
		scopeID = sc.ID
		scopeName = sc.DisplayName
		accountID = sc.AccountID
		groupID = sc.GroupID
		subareaID = sc.SubareaID
		if ids := shared.OctoChannelIDsByAccount(ctx,
			s.DB.Session(&gorm.Session{Logger: gormlogger.Discard}), p.TenantID, sc.AccountID); len(ids) > 0 {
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
	issue := &shared.Issue{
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
		var contact shared.Contact
		if err := s.DB.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
			p.TenantID, issue.KnowledgeBaseID, in.ContactID).First(&contact).Error; err != nil {
			return nil, err
		}
		issue.OwnerUID, issue.OwnerName = contact.UID, contact.Name
	}
	claimSelf := in.ClaimSelf == nil || *in.ClaimSelf
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := shared.InsertIssue(tx, p, issue); err != nil {
			return err
		}
		ev := shared.IssueEvent{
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
			rec := shared.RemediationRecord{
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
		return shared.Audit(tx, p, "octo.issue.console_created", issue.ID, map[string]string{
			"kind":              issue.Kind,
			"knowledge_base_id": issue.KnowledgeBaseID,
		})
	})
	if err != nil {
		return nil, err
	}
	one := []shared.Issue{*issue}
	if err := s.EnrichIssuesOps(ctx, p.TenantID, one); err != nil {
		return nil, err
	}
	return &one[0], nil
}

// ClaimIssueCoordinator executes the ClaimIssueCoordinator operation on Service.
func (s *Service) ClaimIssueCoordinator(ctx context.Context, p shared.Principal, issue *shared.Issue) error {
	if !p.Console || issue.TenantID != p.TenantID {
		return shared.ErrDenied
	}
	actorName := s.ResolveConsoleUserName(ctx, p.UserID, p.UserName)
	return s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var current shared.RemediationRecord
		found := tx.Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).Limit(1).Find(&current)
		if found.Error != nil {
			return found.Error
		}
		now := time.Now().UTC()
		if found.RowsAffected == 0 {
			rec := shared.RemediationRecord{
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
			if err := tx.Model(&shared.RemediationRecord{}).
				Where("tenant_id = ? AND issue_id = ?", p.TenantID, issue.ID).
				Updates(map[string]any{"coordinator": p.UserID, "updated_at": now}).Error; err != nil {
				return err
			}
		}
		ev := shared.IssueEvent{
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
		return shared.Audit(tx, p, "octo.issue.claimed", issue.ID, map[string]string{"coordinator": p.UserID})
	})
}

// ResolveUncertainReply executes the ResolveUncertainReply operation on Service.
func (s *Service) ResolveUncertainReply(
	ctx context.Context,
	issueID, replyID, resolution, note string,
) (*shared.ManualReply, error) {
	if !shared.Contains([]string{"sent", "failed"}, resolution) || len(note) > 1000 {
		return nil, shared.ErrInvalid
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	issue, _, err := s.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	actorName := s.ResolveConsoleUserName(ctx, p.UserID, p.UserName)
	var reply shared.ManualReply
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("tenant_id = ? AND issue_id = ? AND id = ?",
			p.TenantID, issue.ID, replyID).Take(&reply).Error; err != nil {
			return err
		}
		isStuck := reply.Status == "sending" && time.Since(reply.UpdatedAt) > 2*time.Minute
		if reply.Status != "uncertain" && !isStuck {
			return shared.ErrConflict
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
		reply.Receipt = shared.LimitQualityText(receipt, 240)
		reply.UpdatedAt = time.Now().UTC()
		if err := tx.Model(&shared.ManualReply{}).Where("tenant_id = ? AND id = ?", p.TenantID, reply.ID).
			Updates(map[string]any{
				"status": reply.Status, "receipt": reply.Receipt,
				"updated_at": reply.UpdatedAt,
			}).Error; err != nil {
			return err
		}
		ev := shared.IssueEvent{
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
		return shared.Audit(tx, p, "octo.issue.reply_resolved", issue.ID, map[string]string{
			"reply_id": reply.ID, "resolution": resolution,
		})
	})
	return &reply, err
}
