package octobusiness

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/quality"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// purgeTrashedIssueTx permanently deletes an issue that is already in the trash
// queue together with its dependent audit/remediation/retest/reply records, and
// detaches any octo_quality_reviews.issue_id pointing to it.
func purgeTrashedIssueTx(tx *gorm.DB, p Principal, row *Issue) error {
	if row == nil || row.ArchiveState != "trash" {
		return ErrConflict
	}
	quiet := tx.Session(&gorm.Session{Logger: gormlogger.Discard})
	_ = quiet.Model(&shared.QualityReview{}).
		Where("tenant_id = ? AND issue_id = ?", p.TenantID, row.ID).
		Updates(map[string]any{"issue_id": "", "updated_at": time.Now().UTC()}).Error
	for _, stmt := range []struct {
		model any
		cond  string
	}{
		{&shared.ManualReply{}, "tenant_id = ? AND issue_id = ?"},
		{&shared.RetestRecord{}, "tenant_id = ? AND issue_id = ?"},
		{&shared.RemediationRecord{}, "tenant_id = ? AND issue_id = ?"},
		{&IssueEvent{}, "tenant_id = ? AND issue_id = ?"},
	} {
		if err := quiet.Where(stmt.cond, p.TenantID, row.ID).Delete(stmt.model).Error; err != nil {
			return err
		}
	}
	if err := tx.Where("tenant_id = ? AND id = ?", p.TenantID, row.ID).Delete(&Issue{}).Error; err != nil {
		return err
	}
	return shared.Audit(tx, p, "octo.issue.deleted", row.ID, map[string]string{
		"knowledge_base_id": row.KnowledgeBaseID,
		"title":             shared.LimitQualityText(row.Title, 120),
	})
}

func (s *Service) convertQualityToIssue(ctx context.Context, messageID string, in shared.ConvertQualityInput) (*Issue, error) {
	s.ensureInit()
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	if !shared.ValidText(messageID, 255) || !shared.ValidText(in.Title, 300) || !shared.ValidText(in.KnowledgeBaseID, 128) ||
		len(in.Note) > 4000 {
		return nil, ErrInvalid
	}
	kind := in.Kind
	if !shared.Contains([]string{"missing", "bug", "suggestion"}, kind) {
		kind = "suggestion"
	}

	quiet := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx)
	var entry struct {
		ChannelID, MessageID, Input, Authority, Reply, State string
		CreatedAt                                            time.Time
	}
	q := quiet.Table("octo_message_inbox").
		Select("channel_id, message_id, input, authority, reply, state, created_at").
		Where("tenant_id = ? AND message_id = ?", p.TenantID, messageID)
	if in.ChannelID != "" {
		q = q.Where("channel_id = ?", in.ChannelID)
	}
	if err := q.Take(&entry).Error; err != nil {
		return nil, err
	}

	var input struct {
		MessageType, UserID, UserName, Content, ChatType string
		Extra                                            map[string]string
	}
	var authority struct {
		AccountID, ScopeID string
		KnowledgeBaseIDs   []string
	}
	if json.Unmarshal([]byte(entry.Input), &input) != nil ||
		json.Unmarshal([]byte(entry.Authority), &authority) != nil {
		return nil, ErrInvalid
	}
	question := strings.TrimSpace(input.Content)
	if clean, ok := types.OctoAddressedQuestion(input.Extra); ok {
		question = strings.TrimSpace(clean)
	}
	isDirect := input.ChatType == "direct" || (input.ChatType == "" && shared.IsDirectQualityScope(authority.ScopeID))
	scopeID := authority.ScopeID
	if isDirect {
		scopeID = "dm:" + input.UserID
		if input.UserID == "" || (authority.ScopeID != "" && authority.ScopeID != scopeID) {
			return nil, ErrDenied
		}
	} else if in.IsDirect || shared.IsDirectQualityScope(scopeID) {
		return nil, ErrDenied
	}
	if in.ScopeID != "" && in.ScopeID != scopeID {
		return nil, ErrDenied
	}
	if !shared.Contains(authority.KnowledgeBaseIDs, in.KnowledgeBaseID) {
		return nil, fmt.Errorf("%w: select a knowledge base authorized for the original message", ErrDenied)
	}
	if _, err := s.base.CheckKB(ctx, p, in.KnowledgeBaseID, false); err != nil {
		return nil, err
	}
	scopeName := "Octo 私聊"
	groupID, subareaID := input.Extra["octo_group_id"], input.Extra["octo_subarea_id"]
	if !isDirect && scopeID != "" {
		if sc, scErr := octointegration.NewStore(s.db).Get(ctx, p.TenantID, scopeID); scErr == nil {
			scopeName = sc.DisplayName
			groupID, subareaID = sc.GroupID, sc.SubareaID
		}
	}
	reporterName := strings.TrimSpace(input.UserName)
	if input.UserID != "" && (reporterName == "" || reporterName == input.UserID) {
		if resolved := s.base.ResolveOctoNicknames(ctx, p.TenantID, entry.ChannelID,
			[]string{input.UserID}); resolved[input.UserID] != "" {
			reporterName = resolved[input.UserID]
		}
	}
	if isDirect {
		scopeName = "私聊 · " + shared.FirstNonEmpty(reporterName, input.UserID)
	}

	desc := strings.TrimSpace(in.Note)
	var existingReview shared.QualityReview
	reviewResult := quiet.Where("tenant_id = ? AND channel_id = ? AND message_id = ?",
		p.TenantID, entry.ChannelID, messageID).
		Limit(1).
		Find(&existingReview)
	if reviewResult.Error != nil {
		return nil, reviewResult.Error
	}
	var finding shared.QualityFinding
	var invalidFinding bool
	if reviewResult.RowsAffected > 0 && existingReview.Finding != "" {
		invalidFinding = json.Unmarshal([]byte(existingReview.Finding), &finding) != nil
		if !invalidFinding {
			parts := []string{}
			if desc != "" {
				parts = append(parts, desc)
			}
			if finding.Reason != "" {
				parts = append(parts, "AI 复核说明："+finding.Reason)
			}
			if finding.Suggestion != "" {
				parts = append(parts, "改进建议："+finding.Suggestion)
			}
			desc = strings.Join(parts, "\n")
		}
	}
	var turn QualityTurn
	raw := input.Extra[QualityTurnKey]
	unreadable := raw != "" && json.Unmarshal([]byte(raw), &turn) != nil
	kind = quality.GuardQualityGap(kind, finding, invalidFinding || unreadable || entry.State != "delivered" ||
		strings.TrimSpace(entry.Reply) == "" || turn.Status == "failed" || turn.Status == "retrieval_warning")
	if desc == "" {
		desc = "从 Octo 问答质量工作台一键转入跟进。"
	}

	issue := &Issue{
		TenantID:        p.TenantID,
		AccountID:       authority.AccountID,
		ChannelID:       entry.ChannelID,
		ScopeID:         scopeID,
		ScopeName:       scopeName,
		GroupID:         groupID,
		SubareaID:       subareaID,
		IsDirect:        isDirect,
		KnowledgeBaseID: in.KnowledgeBaseID,
		Kind:            kind,
		Title:           strings.TrimSpace(in.Title),
		Description:     shared.LimitQualityText(desc, 3900),
		Status:          "open",
		ReporterUID:     input.UserID,
		ReporterName:    shared.FirstNonEmpty(reporterName, input.UserID),
		MessageID:       entry.MessageID,
		OriginalMessage: shared.LimitQualityText(question, 4000),
		Attachments:     types.JSON("[]"),
	}
	issue.IdempotencyKey = shared.QualityIssueKey(issue)

	if in.ContactID != "" {
		var contact Contact
		if err := s.db.WithContext(ctx).Where("tenant_id = ? AND knowledge_base_id = ? AND id = ?",
			p.TenantID, issue.KnowledgeBaseID, in.ContactID).First(&contact).Error; err != nil {
			return nil, err
		}
		issue.OwnerUID, issue.OwnerName = contact.UID, contact.Name
	}

	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		author := p
		author.AccountID, author.ChannelID, author.ScopeID = issue.AccountID, issue.ChannelID, issue.ScopeID
		author.ScopeName, author.GroupID, author.SubareaID = issue.ScopeName, issue.GroupID, issue.SubareaID
		author.IsDirect, author.MessageID = issue.IsDirect, issue.MessageID
		if err := shared.InsertIssue(tx, author, issue); err != nil {
			return err
		}
		ev := IssueEvent{
			ID:             uuid.NewString(),
			TenantID:       p.TenantID,
			IssueID:        issue.ID,
			ActorUID:       p.UserID,
			ActorName:      p.UserName,
			Status:         issue.Status,
			Note:           "从问答质量一键登记为问题",
			IdempotencyKey: shared.Digest("quality_convert_v3", issue.ID),
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&ev).Error; err != nil {
			return err
		}
		qTx := quality.NewService(s.base.WithDB(tx))
		reviewScopeID := scopeID
		if isDirect {
			reviewScopeID = ""
		}
		review := shared.QualityReview{
			TenantID:    p.TenantID,
			ChannelID:   entry.ChannelID,
			ScopeID:     reviewScopeID,
			MessageID:   messageID,
			IssueID:     issue.ID,
			Disposition: "",
			UpdatedAt:   time.Now().UTC(),
		}
		if err := qTx.WriteQualityReview(ctx, review,
			[]string{"issue_id", "disposition", "updated_at"}); err != nil {
			return err
		}
		return shared.Audit(tx, p, "octo.quality.convert_issue", issue.ID, map[string]string{
			"message_id": messageID,
			"is_direct":  shared.BoolStr(isDirect),
		})
	})
	return issue, err
}

func (s *Service) previewAgentTriage(ctx context.Context, in shared.AgentTriageFilterInput) (*shared.AgentTriagePreview, error) {
	s.ensureInit()
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	openIssues, _ := s.ListIssues(ctx, IssueFilter{
		Visibility:      "open",
		KnowledgeBaseID: in.KnowledgeBaseID,
		Page:            1,
		PageSize:        200,
	})
	return s.qualitySvc.PreviewAgentTriageWithIssues(ctx, in, openIssues)
}

func (s *Service) applyAgentTriage(
	ctx context.Context, models shared.QualityModelResolver, in shared.AgentTriageApplyInput,
) (*shared.AgentTriageApplyResult, error) {
	s.ensureInit()
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, ErrDenied
	}
	res := &shared.AgentTriageApplyResult{}

	runBatch := func(ids []string, action, val string) int {
		if len(ids) == 0 {
			return 0
		}
		if len(ids) > 100 {
			ids = ids[:100]
		}
		items, bErr := s.qualitySvc.QualityBatch(ctx, shared.QualityBatchInput{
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

	byIssue := map[string][]string{}
	for _, lk := range in.Links {
		if shared.ValidText(lk.MessageID, 255) && shared.ValidText(lk.IssueID, 128) {
			byIssue[lk.IssueID] = append(byIssue[lk.IssueID], lk.MessageID)
		}
	}
	for issueID, msgIDs := range byIssue {
		res.Linked += runBatch(msgIDs, "link", issueID)
	}

	for i, ci := range in.CreateIssues {
		if i >= 50 {
			break
		}
		issue, cErr := s.convertQualityToIssue(ctx, ci.MessageID, shared.ConvertQualityInput{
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
			_ = s.issuesSvc.ClaimIssueCoordinator(ctx, p, issue)
		}
		if strings.TrimSpace(ci.Topic) != "" {
			_ = runBatch([]string{ci.MessageID}, "topic", strings.TrimSpace(ci.Topic))
		}
	}

	if len(in.EnqueueReviewIDs) > 0 {
		res.EnqueuedReview = runBatch(in.EnqueueReviewIDs, "review", "")
	}
	if in.RunAINow {
		res.AIRunStarted = s.qualitySvc.TriggerTenantQualityRunAsync(p.TenantID, models)
	}
	return res, nil
}
