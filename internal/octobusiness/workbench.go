package octobusiness

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
	gormlogger "gorm.io/gorm/logger"
)

func (s *Service) issueEvidence(ctx context.Context, issue *Issue) (*shared.IssueEvidence, error) {
	s.ensureInit()
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console || p.TenantID != issue.TenantID {
		return nil, ErrDenied
	}
	if _, err = s.base.CheckKB(ctx, p, issue.KnowledgeBaseID, false); err != nil {
		return nil, err
	}
	if issue.MessageID == "" {
		if q := strings.TrimSpace(issue.OriginalMessage); q != "" {
			return &shared.IssueEvidence{Question: shared.LimitQualityText(q, 4000)}, nil
		}
		return nil, nil
	}
	if !issue.IsDirect && issue.GroupID == "" {
		return nil, nil
	}
	inbox := s.db.Session(&gorm.Session{Logger: gormlogger.Discard}).WithContext(ctx).
		Table("octo_message_inbox").Where("tenant_id = ? AND channel_id = ?", p.TenantID, issue.ChannelID)
	var row shared.EvidenceInbox
	if err := inbox.Session(&gorm.Session{}).Where("message_id = ?", issue.MessageID).Take(&row).Error; err != nil {
		return nil, ignoreMissingEvidence(err)
	}
	feedback := row.Message(issue)
	if feedback != nil && (issue.IdempotencyKey == shared.QualityIssueKey(issue) || issue.IsDirect) {
		question := feedback.Content
		if clean, ok := types.OctoAddressedQuestion(feedback.Extra); ok {
			question = clean
		}
		answer := ""
		if row.State == "delivered" {
			answer = shared.LimitQualityText(row.Reply, 8000)
		}
		return &shared.IssueEvidence{
			Referenced:        feedback.SourcesFor(issue.KnowledgeBaseID),
			Question:          shared.LimitQualityText(strings.TrimSpace(question), 4000),
			QuestionMessageID: feedback.Extra["octo_message_id"], Answer: answer,
		}, nil
	}
	if feedback == nil || feedback.Quote == nil || !feedback.Quote.IsBotMessage ||
		!shared.ValidText(feedback.Quote.MessageID, 32) || !shared.ValidText(feedback.Quote.SenderID, 128) ||
		!strings.HasPrefix(issue.MessageID, "octo:"+feedback.Quote.SenderID+":") {
		return nil, nil
	}
	evidence := &shared.IssueEvidence{Answer: feedback.Quote.Content, AnswerMessageID: feedback.Quote.MessageID}
	originalID := feedback.OriginalQuestionID()
	if originalID == "" || originalID == feedback.Extra["octo_message_id"] {
		return evidence, nil
	}
	var original shared.EvidenceInbox
	id := "octo:" + feedback.Quote.SenderID + ":" + originalID
	if err := inbox.Where("message_id = ? AND state = 'delivered'", id).Take(&original).Error; err != nil {
		return evidence, ignoreMissingEvidence(err)
	}
	src := original.Message(issue)
	if src == nil || src.MessageType != "text" ||
		src.Extra["octo_message_id"] != originalID {
		return evidence, nil
	}
	question := src.Content
	if clean, ok := types.OctoAddressedQuestion(src.Extra); ok {
		question = clean
	}
	if !shared.ValidText(question, 8000) {
		return evidence, nil
	}
	evidence.Question, evidence.QuestionMessageID = question, originalID
	evidence.Referenced = src.SourcesFor(issue.KnowledgeBaseID)
	if original.Reply != "" {
		evidence.Answer = original.Reply
	}
	return evidence, nil
}

func ignoreMissingEvidence(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	return err
}

func (s *Service) retestIssue(
	ctx context.Context, sessions interfaces.SessionService, id, scenario string, revision int,
) (*shared.IssueRetest, error) {
	s.ensureInit()
	p, issue, err := s.issuesSvc.RetestAdminIssue(ctx, id)
	if err != nil {
		return nil, err
	}
	evidence, err := s.issueEvidence(ctx, issue)
	if err != nil {
		return nil, err
	}
	if evidence == nil || evidence.Question == "" {
		return nil, shared.ErrRetestUnavailable
	}
	agent, err := s.issuesSvc.RetestAgent(ctx, issue)
	if err != nil {
		return nil, err
	}
	run, err := s.issuesSvc.PrepareRun(ctx, issue, evidence.Question, scenario, revision)
	if err != nil {
		return nil, err
	}
	evidence.Question = run.Question
	run, err = s.issuesSvc.BeginIssueRetest(ctx, p, issue, evidence.QuestionMessageID, time.Now().UTC(), run)
	if err != nil {
		return nil, err
	}
	result, executionErr := s.executeIssueRetest(ctx, sessions, issue, evidence, agent)
	if executionErr == nil && run.PlanRevision > 0 {
		executionErr = s.issuesSvc.ValidateRunVersion(ctx, issue, run)
	}
	if err = s.issuesSvc.FinishIssueRetest(ctx, issue, run, result, executionErr); err != nil {
		return nil, err
	}
	if executionErr != nil {
		return nil, executionErr
	}
	result.ID = run.ID
	return result, nil
}

func (s *Service) executeIssueRetest(
	ctx context.Context, sessions interfaces.SessionService, issue *Issue,
	evidence *shared.IssueEvidence, agent *types.CustomAgent,
) (*shared.IssueRetest, error) {
	agent.Config.KBSelectionMode = "selected"
	agent.Config.KnowledgeBases = []string{issue.KnowledgeBaseID}
	configured := agent.Config.AllowedTools
	agent.Config.AllowedTools = []string{}
	for _, tool := range []string{"search_knowledge", "read_document", "wiki_search", "wiki_read_page"} {
		if (configured == nil || shared.Contains(configured, tool)) &&
			(tool != "search_knowledge" || agent.Config.RerankModelID != "") {
			agent.Config.AllowedTools = append(agent.Config.AllowedTools, tool)
		}
	}
	if len(agent.Config.AllowedTools) == 0 {
		return nil, shared.ErrRetestUnavailable
	}
	agent.Config.AgentType = "custom"
	agent.Config.RetrieveKBOnlyWhenMentioned = false
	agent.Config.MultiTurnEnabled = false
	agent.Config.SandboxConfigID = ""
	agent.Config.DataAnalysisEnabled = false
	agent.Config.WebFetchEnabled = false
	agent.Config.WebSearchEnabled = false
	agent.Config.MCPSelectionMode = "none"
	agent.Config.SkillsSelectionMode = "none"
	ctx = WithRetrievalTrace(types.WithIMKnowledgeScope(ctx, agent.Config.KnowledgeBases))
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	bus := event.NewEventBus()
	result := &shared.IssueRetest{Sources: []string{}}
	var incomplete bool
	var wikiSlugs []string
	bus.On(event.EventError, func(_ context.Context, _ event.Event) error {
		incomplete = true
		return nil
	})
	bus.On(event.EventAgentFinalAnswer, func(_ context.Context, e event.Event) error {
		if data, ok := e.Data.(event.AgentFinalAnswerData); ok && (data.Truncated || data.IsFallback) {
			incomplete = true
		}
		return nil
	})
	bus.On(event.EventAgentComplete, func(_ context.Context, e event.Event) error {
		if data, ok := e.Data.(event.AgentCompleteData); ok {
			result.Answer, result.ModelID = data.FinalAnswer, data.ModelID
			for _, raw := range data.KnowledgeRefs {
				ref, ok := raw.(*types.SearchResult)
				if ok && ref != nil && ref.KnowledgeBaseID == issue.KnowledgeBaseID && ref.KnowledgeID != "" &&
					!shared.Contains(result.CitedDocuments, ref.KnowledgeID) {
					result.CitedDocuments = append(result.CitedDocuments, ref.KnowledgeID)
				}
				if ok && ref != nil && ref.KnowledgeBaseID == issue.KnowledgeBaseID &&
					ref.KnowledgeTitle != "" && !shared.Contains(result.Sources, ref.KnowledgeTitle) {
					result.Sources = append(result.Sources, ref.KnowledgeTitle)
				}
			}
		}
		return nil
	})
	bus.On(event.EventAgentToolResult, func(_ context.Context, e event.Event) error {
		data, ok := e.Data.(event.AgentToolResultData)
		if !ok || !data.Success || data.ToolName != "wiki_read_page" {
			return nil
		}
		found, _ := data.Data["found_kbs"].(map[string][]string)
		omitted, _ := data.Data["omitted_slugs"].([]string)
		for slug, ids := range found {
			if len(wikiSlugs) < 50 && shared.Contains(ids, issue.KnowledgeBaseID) &&
				!shared.Contains(omitted, slug) && !shared.Contains(wikiSlugs, slug) {
				wikiSlugs = append(wikiSlugs, slug)
			}
		}
		return nil
	})
	request := &types.QARequest{
		Session:            &types.Session{ID: uuid.NewString(), TenantID: issue.TenantID},
		AssistantMessageID: uuid.NewString(), CustomAgent: agent, Query: evidence.Question,
		KnowledgeBaseIDs: agent.Config.KnowledgeBases, SharedAgentReadOnly: true,
	}
	if err := sessions.AgentQA(ctx, request, bus); err != nil || incomplete || strings.TrimSpace(result.Answer) == "" {
		return nil, shared.ErrRetestIncomplete
	}
	if _, err := s.issuesSvc.RetestAgent(ctx, issue); err != nil {
		return nil, err
	}
	if len(wikiSlugs) > 0 {
		var titles []string
		if err := s.db.WithContext(ctx).Model(&types.WikiPage{}).
			Where("tenant_id = ? AND knowledge_base_id = ? AND status = ? AND slug IN ?",
				issue.TenantID, issue.KnowledgeBaseID, types.WikiPageStatusPublished, wikiSlugs).
			Order("title").Distinct("title").Pluck("title", &titles).Error; err != nil {
			return nil, err
		}
		for _, title := range titles {
			if !shared.Contains(result.Sources, title) {
				result.Sources = append(result.Sources, title)
			}
		}
	}
	return result, nil
}
