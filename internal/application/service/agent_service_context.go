package service

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	secutils "github.com/Tencent/WeKnora/internal/utils"
	"golang.org/x/sync/errgroup"
)

// getKnowledgeBaseInfos retrieves detailed information for knowledge bases.
// kbTenantMap carries the tenant each KB should be queried under (source tenant
// for directly shared KBs); a missing entry falls back to the request tenant.
func (s *agentService) getKnowledgeBaseInfos(
	ctx context.Context,
	kbIDs []string,
	kbTenantMap map[string]uint64,
	snapshot *agentKnowledgeBaseSnapshot,
) ([]*agent.KnowledgeBaseInfo, error) {
	if len(kbIDs) == 0 {
		return []*agent.KnowledgeBaseInfo{}, nil
	}
	if snapshot == nil {
		snapshot = &agentKnowledgeBaseSnapshot{
			service: s.knowledgeBaseService, byID: make(map[string]*types.KnowledgeBase), fallback: true,
		}
	}

	// Snapshot.resolve may populate a fallback map. Resolve on the caller
	// goroutine; only the independent scoped listings run concurrently.
	kbInfos := make([]*agent.KnowledgeBaseInfo, len(kbIDs))
	var listings errgroup.Group
	listings.SetLimit(4)
	for i, kbID := range kbIDs {
		if ctx.Err() != nil {
			break
		}
		// Get knowledge base details
		kb, err := snapshot.resolve(ctx, kbID, true)
		if err != nil || kb == nil {
			logger.Warnf(ctx, "Failed to get knowledge base %s: %v", secutils.SanitizeForLog(kbID), err)
			kbInfos[i] = &agent.KnowledgeBaseInfo{
				ID:          kbID,
				Name:        kbID,
				Type:        "document",
				Description: "",
				DocCount:    0,
				RecentDocs:  []agent.RecentDocInfo{},
			}
			continue
		}

		// Skip hidden/system-managed knowledge bases (e.g., __chat_history__)
		if kb.IsTemporary {
			logger.Debugf(ctx, "Skipping temporary knowledge base %s (%s) from prompt", kb.ID, kb.Name)
			continue
		}

		// Document/FAQ listing below is tenant-scoped, so a directly shared KB
		// must be queried under its source tenant — the request context belongs
		// to the receiving tenant and would silently yield doc_count=0. The
		// tenant comes from the SearchTarget that buildSearchTargets already
		// authorized; this only widens the metadata query, never the KB set.
		metaCtx := ctx
		if scopeTenantID := kbTenantMap[kbID]; scopeTenantID != 0 {
			metaCtx = context.WithValue(ctx, types.TenantIDContextKey, scopeTenantID)
		}

		listings.Go(func() error {
			if err := ctx.Err(); err != nil {
				return err
			}
			kbInfos[i] = s.promptKBInfo(metaCtx, kbID, kb)
			return nil
		})
	}
	if err := listings.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(kbInfos, func(info *agent.KnowledgeBaseInfo) bool { return info == nil }), nil
}

func (s *agentService) promptKBInfo(ctx context.Context, kbID string, kb *types.KnowledgeBase) *agent.KnowledgeBaseInfo {
	// Get document count and recent documents
	docCount := 0
	recentDocs := []agent.RecentDocInfo{}

	listDocuments := kb.Type != types.KnowledgeBaseTypeFAQ
	if !listDocuments {
		pageResult, err := s.knowledgeService.ListFAQEntries(ctx, kbID, &types.Pagination{
			Page:     1,
			PageSize: 10,
		}, nil, 0, "", "", "", nil)
		if err == nil && pageResult != nil {
			docCount = int(pageResult.Total)
			if entries, ok := pageResult.Data.([]*types.FAQEntry); ok {
				for _, entry := range entries {
					if len(recentDocs) >= 10 {
						break
					}
					recentDocs = append(recentDocs, agent.RecentDocInfo{
						ChunkID:             entry.ChunkID,
						KnowledgeID:         entry.KnowledgeID,
						KnowledgeBaseID:     entry.KnowledgeBaseID,
						Title:               entry.StandardQuestion,
						Type:                string(types.ChunkTypeFAQ),
						CreatedAt:           entry.CreatedAt.Format("2006-01-02"),
						FAQStandardQuestion: entry.StandardQuestion,
						FAQSimilarQuestions: entry.SimilarQuestions,
						FAQAnswers:          entry.Answers,
					})
				}
			}
		} else if err != nil {
			listDocuments = ctx.Err() == nil
			logger.Warnf(ctx, "Failed to list FAQ entries for %s: %v", kbID, err)
		}
	}

	// Fallback to generic knowledge listing when not FAQ or FAQ retrieval failed
	if listDocuments {
		pageResult, err := s.knowledgeService.ListPagedKnowledgeByKnowledgeBaseID(ctx, kbID, &types.Pagination{
			Page:     1,
			PageSize: 10,
		}, types.KnowledgeListFilter{
			ParseStatus: types.ParseStatusCompleted,
		})

		if err == nil && pageResult != nil {
			docCount = int(pageResult.Total)

			// Convert to Knowledge slice
			if knowledges, ok := pageResult.Data.([]*types.Knowledge); ok {
				for _, k := range knowledges {
					if len(recentDocs) >= 10 {
						break
					}
					recentDocs = append(recentDocs, agent.RecentDocInfo{
						KnowledgeID: k.ID,
						Title:       k.Title,
						Description: k.Description,
						FileName:    k.FileName,
						Type:        k.FileType,
						CreatedAt:   k.CreatedAt.Format("2006-01-02"),
						FileSize:    k.FileSize,
					})
				}
			}
		}
	}

	kbType := kb.Type
	if kbType == "" {
		kbType = "document" // Default type
	}
	var profile *types.KnowledgeBaseProfile
	if kb.GeneratedProfile.HasText() {
		profile = kb.GeneratedProfile
	}
	return &agent.KnowledgeBaseInfo{
		ID:           kb.ID,
		Name:         kb.Name,
		Type:         kbType,
		Description:  kb.Description,
		DocCount:     docCount,
		Capabilities: kbRetrievalCapabilities(kb),
		RecentDocs:   recentDocs,
		Profile:      profile,
	}
}

// kbRetrievalCapabilities reports which retrieval surfaces a KB exposes.
// Surfaces are the static facts the hybrid agent prompt consults to pick its
// retrieval strategy — the agent should NOT need to probe this via search.
//
// Returned values are a subset of {"wiki", "chunks"}:
//   - "wiki"   → the KB has wiki ingestion enabled (wiki_search / wiki_read_page)
//   - "chunks" → the KB has vector and/or keyword (BM25) indexing enabled
//     (knowledge_search / grep_chunks)
func kbRetrievalCapabilities(kb *types.KnowledgeBase) []string {
	if kb == nil {
		return nil
	}
	caps := make([]string, 0, 2)
	if kb.IsWikiEnabled() {
		caps = append(caps, "wiki")
	}
	if kb.IsVectorEnabled() || kb.IsKeywordEnabled() {
		caps = append(caps, "chunks")
	}
	return caps
}

// getSelectedDocumentInfos retrieves detailed information for user-selected documents (via @ mention)
// This loads the actual content of the documents to include in the system prompt
// resolveQuestionOriginInfo turns a suggested question's origin into the
// names the runtime context shows. It re-checks the base against this turn's
// search targets rather than trusting the caller, and keeps a document only
// when it belongs to that base.
func (s *agentService) resolveQuestionOriginInfo(
	ctx context.Context, origin *types.QuestionOrigin, targets types.SearchTargets,
	kbInfos []*agent.KnowledgeBaseInfo,
) *agent.QuestionOriginInfo {
	if origin == nil || origin.KnowledgeBaseID == "" || !targets.ContainsKB(origin.KnowledgeBaseID) {
		return nil
	}
	info := &agent.QuestionOriginInfo{
		KnowledgeBaseID:   origin.KnowledgeBaseID,
		KnowledgeBaseName: s.knowledgeBaseName(ctx, origin.KnowledgeBaseID, kbInfos),
	}
	if origin.KnowledgeID == "" {
		return info
	}
	docs, err := s.getSelectedDocumentInfos(ctx, []string{origin.KnowledgeID})
	if err != nil || len(docs) != 1 || docs[0].KnowledgeBaseID != origin.KnowledgeBaseID {
		logger.Infof(ctx, "Question origin document %s dropped: not found in knowledge base %s",
			secutils.SanitizeForLog(origin.KnowledgeID), secutils.SanitizeForLog(origin.KnowledgeBaseID))
		return info
	}
	info.Document = docs[0]
	return info
}

// knowledgeBaseName returns a base's display name, preferring the already
// loaded kbInfos. A base reached only through a document or tag scope is not
// in kbInfos when other bases are selected, so it is looked up directly.
func (s *agentService) knowledgeBaseName(
	ctx context.Context, kbID string, kbInfos []*agent.KnowledgeBaseInfo,
) string {
	for _, kb := range kbInfos {
		if kb != nil && kb.ID == kbID {
			return kb.Name
		}
	}
	if s.knowledgeBaseService == nil {
		return ""
	}
	kb, err := s.knowledgeBaseService.GetKnowledgeBaseByID(ctx, kbID)
	if err != nil || kb == nil {
		return ""
	}
	return kb.Name
}

// resolvePageContextInfo turns the page the user has open into what the
// runtime context shows. The config's page context is already narrowed to
// this turn's search targets; this keeps only the parts that exist in that
// base, so the model is never pointed at a document, page or issue it cannot
// find. Parts that fail to resolve are dropped individually.
func (s *agentService) resolvePageContextInfo(
	ctx context.Context, page *types.PageContext, targets types.SearchTargets,
	kbInfos []*agent.KnowledgeBaseInfo, assistant bool,
) *agent.PageContextInfo {
	if page == nil {
		return nil
	}
	info := &agent.PageContextInfo{}
	if page.AgentID != "" && s.customAgentService != nil {
		agentCtx := ctx
		if tenantID := types.CallerFromContext(ctx).TenantID; tenantID != 0 {
			agentCtx = types.WithExecutionTenant(ctx, tenantID)
		}
		if a, err := s.customAgentService.GetAgentByID(agentCtx, page.AgentID); err == nil && a != nil {
			info.Agent = &agent.PageContextAgent{ID: a.ID, Name: a.Name}
		}
	}
	if assistant {
		s.resolveAssistantPageContext(ctx, page, info)
		info.Title = page.Title
		info.View = page.View
		info.Selection = page.Selection
	}
	if kbID := page.KnowledgeBaseID; kbID != "" && targets.ContainsKB(kbID) {
		s.resolveKnowledgeBasePageContext(ctx, page, targets, kbInfos, info)
	}
	if info.Empty() {
		return nil
	}
	return info
}

// Bounds on the chat exchange quoted into a page context.
const (
	pageContextQuestionRunes   = 600
	pageContextAnswerRunes     = 2000
	pageContextMaxReferences   = 10
	pageContextQuestionLookups = 4
)

// resolveAssistantPageContext adds the page identifier and the settings and
// chat resources only the assistant is shown. Each is dropped unless the
// caller can read it.
func (s *agentService) resolveAssistantPageContext(
	ctx context.Context, page *types.PageContext, info *agent.PageContextInfo,
) {
	info.Page, info.Section = page.Page, page.Section
	tenantID := types.CallerFromContext(ctx).TenantID
	if page.ModelID != "" && s.modelService != nil {
		if m, err := s.modelService.GetModelByID(ctx, page.ModelID); err == nil && m != nil {
			name := m.DisplayName
			if name == "" {
				name = m.Name
			}
			info.Model = &agent.PageContextModel{
				ID: m.ID, Name: name, Type: string(m.Type), Source: string(m.Source), IsBuiltin: m.IsBuiltin,
			}
		} else {
			logger.Infof(ctx, "Page context model %s dropped: not visible", secutils.SanitizeForLog(page.ModelID))
		}
	}
	if page.MCPServiceID != "" && s.mcpServiceService != nil && tenantID != 0 {
		svc, err := s.mcpServiceService.GetMCPServiceByID(ctx, tenantID, page.MCPServiceID)
		if err == nil && svc != nil {
			info.MCPService = &agent.PageContextMCPService{
				ID: svc.ID, Name: svc.Name, Transport: string(svc.TransportType), Enabled: svc.Enabled,
			}
		} else {
			logger.Infof(ctx, "Page context MCP service %s dropped: not visible",
				secutils.SanitizeForLog(page.MCPServiceID))
		}
	}
	if page.SessionID != "" && page.MessageID != "" && s.messageService != nil {
		info.Message = s.pageContextMessage(ctx, page.SessionID, page.MessageID)
	}
}

// pageContextMessage loads the chosen message through the message service,
// which enforces the caller's read access to its session, and quotes the
// question it answered.
func (s *agentService) pageContextMessage(
	ctx context.Context, sessionID, messageID string,
) *agent.PageContextMessage {
	msg, err := s.messageService.GetMessage(ctx, sessionID, messageID)
	if err != nil || msg == nil {
		logger.Infof(ctx, "Page context message %s dropped: not readable", secutils.SanitizeForLog(messageID))
		return nil
	}
	out := &agent.PageContextMessage{
		SessionID: sessionID, MessageID: msg.ID, Role: msg.Role, AgentID: msg.AgentID,
	}
	if msg.Role == "user" {
		out.Question = truncatePageContextText(msg.Content, pageContextQuestionRunes)
		return out
	}
	out.Answer = truncatePageContextText(msg.Content, pageContextAnswerRunes)
	for _, ref := range msg.KnowledgeReferences {
		if ref == nil || ref.KnowledgeID == "" {
			continue
		}
		if len(out.References) == pageContextMaxReferences {
			break
		}
		if slices.ContainsFunc(out.References, func(r *agent.PageContextReference) bool {
			return r.KnowledgeID == ref.KnowledgeID
		}) {
			continue
		}
		title := ref.KnowledgeTitle
		if title == "" {
			title = ref.KnowledgeFilename
		}
		out.References = append(out.References, &agent.PageContextReference{
			KnowledgeID: ref.KnowledgeID, KnowledgeBaseID: ref.KnowledgeBaseID, Title: title,
		})
	}
	earlier, err := s.messageService.GetMessagesBySessionBeforeTime(
		ctx, sessionID, msg.CreatedAt, pageContextQuestionLookups)
	if err != nil {
		return out
	}
	for i := len(earlier) - 1; i >= 0; i-- {
		if m := earlier[i]; m != nil && m.Role == "user" && m.RequestID == msg.RequestID {
			out.Question = truncatePageContextText(m.Content, pageContextQuestionRunes)
			break
		}
	}
	return out
}

func truncatePageContextText(s string, limit int) string {
	s = strings.TrimSpace(s)
	runes := []rune(s)
	if len(runes) <= limit {
		return s
	}
	return string(runes[:limit]) + "…"
}

// resolveKnowledgeBasePageContext adds the open knowledge base, after the
// caller checked this turn's search targets reach it, with its document and
// Wiki resources.
func (s *agentService) resolveKnowledgeBasePageContext(
	ctx context.Context, page *types.PageContext, targets types.SearchTargets,
	kbInfos []*agent.KnowledgeBaseInfo, info *agent.PageContextInfo,
) {
	kbID := page.KnowledgeBaseID
	info.KnowledgeBaseID = kbID
	info.KnowledgeBaseName = s.knowledgeBaseName(ctx, kbID, kbInfos)
	if page.KnowledgeID != "" {
		docs, err := s.getSelectedDocumentInfos(ctx, []string{page.KnowledgeID})
		if err == nil && len(docs) == 1 && docs[0].KnowledgeBaseID == kbID {
			info.Document = docs[0]
		} else {
			logger.Infof(ctx, "Page context document %s dropped: not found in knowledge base %s",
				secutils.SanitizeForLog(page.KnowledgeID), secutils.SanitizeForLog(kbID))
		}
	}
	if s.wikiPageService == nil {
		return
	}
	scopes := tools.NewWikiScopesFromSearchTargets(targets, []string{kbID})
	if len(scopes) == 0 {
		return
	}
	scope := scopes[0]
	// Cache page lookups because the open page and several issue references
	// can name the same slug. Failed or out-of-scope lookups stay excluded.
	pages := make(map[string]*types.WikiPage)
	pageInScope := func(slug string) *types.WikiPage {
		if page, ok := pages[slug]; ok {
			return page
		}
		pages[slug] = nil
		page, err := s.wikiPageService.GetPageBySlug(ctx, kbID, slug)
		if err != nil || page == nil {
			return nil
		}
		allowed, err := tools.WikiPageInScope(ctx, page, scope, s.knowledgeService)
		if err != nil {
			logger.Warnf(ctx, "Page context wiki scope check failed: %v", err)
			return nil
		}
		if allowed {
			pages[slug] = page
		}
		return pages[slug]
	}
	if page.WikiSlug != "" {
		if wikiPage := pageInScope(page.WikiSlug); wikiPage != nil {
			info.WikiPage = &agent.PageContextWikiPage{Slug: wikiPage.Slug, Title: wikiPage.Title}
		} else {
			logger.Infof(ctx, "Page context wiki page %s dropped: unavailable in scope of knowledge base %s",
				secutils.SanitizeForLog(page.WikiSlug), secutils.SanitizeForLog(kbID))
		}
	}
	if len(page.WikiIssueIDs) > 0 {
		info.WikiIssues = s.pageContextIssues(ctx, kbID, page.WikiIssueIDs)
		if len(scope.KnowledgeIDs) > 0 || len(scope.TagIDs) > 0 {
			kept := info.WikiIssues[:0]
			for _, issue := range info.WikiIssues {
				if pageInScope(issue.Slug) != nil {
					kept = append(kept, issue)
				}
			}
			info.WikiIssues = kept
		}
	}
}

// pageContextIssues keeps the requested issues that exist in kbID, in the
// order the client listed them.
func (s *agentService) pageContextIssues(
	ctx context.Context, kbID string, ids []string,
) []*agent.PageContextWikiIssue {
	if len(ids) == 0 {
		return nil
	}
	var issues []*types.WikiPageIssue
	var err error
	if reader, ok := s.wikiPageService.(wikiIssueBatchReader); ok {
		issues, err = reader.ListIssuesByIDs(ctx, kbID, ids)
	} else {
		issues, err = s.wikiPageService.ListIssues(ctx, kbID, "", "")
	}
	if err != nil {
		logger.Warnf(ctx, "Page context issues dropped: list issues of knowledge base %s: %v",
			secutils.SanitizeForLog(kbID), err)
		return nil
	}
	byID := make(map[string]*types.WikiPageIssue, len(issues))
	for _, issue := range issues {
		if issue != nil && issue.KnowledgeBaseID == kbID {
			byID[issue.ID] = issue
		}
	}
	kept := make([]*agent.PageContextWikiIssue, 0, len(ids))
	for _, id := range ids {
		issue, ok := byID[id]
		if !ok {
			continue
		}
		kept = append(kept, &agent.PageContextWikiIssue{
			ID:        issue.ID,
			Slug:      issue.Slug,
			IssueType: issue.IssueType,
			Status:    issue.Status,
		})
	}
	if len(kept) < len(ids) {
		logger.Infof(ctx, "Page context kept %d of %d wiki issues in knowledge base %s",
			len(kept), len(ids), secutils.SanitizeForLog(kbID))
	}
	return kept
}

func (s *agentService) getSelectedDocumentInfos(ctx context.Context, knowledgeIDs []string) ([]*agent.SelectedDocumentInfo, error) {
	if len(knowledgeIDs) == 0 {
		return []*agent.SelectedDocumentInfo{}, nil
	}

	// Get tenant ID from context
	tenantID := uint64(0)
	if tid, ok := types.TenantIDFromContext(ctx); ok {
		tenantID = tid
	}

	// Fetch knowledge metadata (include docs from shared KBs the user has access to)
	knowledges, err := s.knowledgeService.GetKnowledgeBatchWithSharedAccess(ctx, tenantID, knowledgeIDs)
	if err != nil {
		return nil, fmt.Errorf("failed to get knowledge batch: %w", err)
	}

	// Build map for quick lookup
	knowledgeMap := make(map[string]*types.Knowledge)
	for _, k := range knowledges {
		if k != nil {
			knowledgeMap[k.ID] = k
		}
	}

	selectedDocs := make([]*agent.SelectedDocumentInfo, 0, len(knowledgeIDs))

	for _, kid := range knowledgeIDs {
		k, ok := knowledgeMap[kid]
		if !ok {
			logger.Warnf(ctx, "Selected knowledge %s not found", kid)
			continue
		}

		docInfo := &agent.SelectedDocumentInfo{
			KnowledgeID:     k.ID,
			KnowledgeBaseID: k.KnowledgeBaseID,
			Title:           k.Title,
			FileName:        k.FileName,
			FileType:        k.FileType,
		}

		selectedDocs = append(selectedDocs, docInfo)
	}

	logger.Infof(ctx, "Loaded %d selected documents metadata for prompt", len(selectedDocs))
	return selectedDocs, nil
}
