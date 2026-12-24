package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/mark3labs/mcp-go/mcp"
)

const (
	defaultAskTimeout      = 4 * time.Minute
	askProgressInterval    = 15 * time.Second
	askCompleteWaitTimeout = 15 * time.Second
	askSessionTitleMaxLen  = 60
	askChannel             = "mcp"
)

// askTimeoutFromEnv returns the per-run server-side deadline. The default
// remains four minutes for compatibility; operators can raise it for long
// agentic MCP calls without changing unrelated chat endpoints.
func askTimeoutFromEnv() time.Duration {
	value := strings.TrimSpace(os.Getenv("WEKNORA_MCP_ASK_TIMEOUT"))
	if value == "" {
		return defaultAskTimeout
	}
	timeout, err := time.ParseDuration(value)
	if err != nil {
		// Match other WeKnora timeout variables that accept bare seconds.
		timeout, err = time.ParseDuration(value + "s")
	}
	if err != nil || timeout <= 0 {
		return defaultAskTimeout
	}
	return timeout
}

// startAskProgress emits an initial notification and then monotonic progress
// updates until the request ends. A nil reporter disables the ticker entirely.
func startAskProgress(ctx context.Context, interval time.Duration, report func(float64)) func() {
	if report == nil {
		return func() {}
	}
	if interval <= 0 {
		interval = askProgressInterval
	}

	stop := make(chan struct{})
	finished := make(chan struct{})
	report(0)
	go func() {
		defer close(finished)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		progress := 0.0
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case <-ticker.C:
				progress++
				report(progress)
			}
		}
	}()
	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			close(stop)
			<-finished
		})
	}
}

func askTool() mcp.Tool {
	return mcp.NewTool(types.MCPEndpointToolAsk,
		mcp.WithDescription("Ask the workspace a question and get a synthesized answer with citations. "+
			brand.Name+" retrieves from the knowledge bases in scope and runs the agent configured on this "+
			"endpoint. Pass the returned session_id on follow-up questions to keep the conversation going. "+
			"This can take up to a few minutes for agentic runs; prefer search_knowledge when you only need "+
			"raw passages."),
		mcp.WithString("question", mcp.Required(), mcp.Description("The question to answer")),
		mcp.WithString("session_id",
			mcp.Description("Session id returned by a previous ask call, to continue that conversation")),
		mcp.WithArray("knowledge_base_ids", mcp.WithStringItems(),
			mcp.Description("Optional knowledge base ids or names to retrieve from; defaults to the "+
				"endpoint scope or the agent's own configuration")),
		// Not read-only: it creates a session and messages, and the configured
		// agent may run its own tools. Clients must not auto-approve it.
		mcp.WithReadOnlyHintAnnotation(false),
	)
}

type askReference struct {
	KnowledgeID    string     `json:"knowledge_id"`
	KnowledgeTitle string     `json:"knowledge_title,omitempty"`
	ChunkID        string     `json:"chunk_id"`
	Score          float64    `json:"score,omitempty"`
	Excerpt        string     `json:"excerpt"`
	Images         []askImage `json:"images,omitempty"`
}

// Keep image references separate from the truncated excerpt. OriginalURL is
// parser provenance, not a serving URL, and must not be exposed as a fallback.
type askImage struct {
	URL     string `json:"url"`
	Caption string `json:"caption,omitempty"`
	OCRText string `json:"ocr_text,omitempty"`
}

func (s *Server) handleAsk(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ep, err := endpointFromContext(ctx)
	if err != nil {
		return mcp.NewToolResultError("unauthorized"), nil
	}
	question, err := req.RequireString("question")
	if err != nil || strings.TrimSpace(question) == "" {
		return mcp.NewToolResultError("question is required"), nil
	}
	question = strings.TrimSpace(question)

	selectors, err := optionalKnowledgeBaseSelectors(req)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	agent, err := s.resolveAskAgent(ctx, ep)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	kbIDs, err := s.resolveAskKnowledgeBases(ctx, ep, agent, selectors)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}
	session, err := s.resolveAskSession(ctx, ep, req.GetString("session_id", ""), question)
	if err != nil {
		return mcp.NewToolResultError(err.Error()), nil
	}

	var reportProgress func(float64)
	if req.Params.Meta != nil && req.Params.Meta.ProgressToken != nil && s.mcp != nil {
		token := req.Params.Meta.ProgressToken
		reportProgress = func(progress float64) {
			err := s.mcp.SendNotificationToClient(ctx, string(mcp.MethodNotificationProgress), map[string]any{
				"progressToken": token,
				"progress":      progress,
				"message":       brand.Name + " is still generating the answer.",
			})
			if err != nil {
				// Progress is best effort: notification failure must never cancel QA.
				logger.Debugf(ctx, "[mcpserver] failed to send ask progress notification: %v", err)
			}
		}
	}
	answer, refs, err := s.runQA(ctx, session, agent, question, kbIDs, reportProgress)
	if err != nil {
		logger.Warnf(ctx, "[mcpserver] ask failed: %v", err)
		if errors.Is(err, context.DeadlineExceeded) {
			return mcp.NewToolResultError("answer timed out"), nil
		}
		return mcp.NewToolResultError("failed to answer; retry when the session is available"), nil
	}
	structured := map[string]any{
		"answer":     answer,
		"session_id": session.ID,
		"agent_id":   agent.ID,
		"references": refs,
	}
	var text string
	if len(refs) > 0 {
		var b strings.Builder
		b.WriteString(answer)
		b.WriteString("\n\nSources:\n")
		for i, r := range refs {
			title := r.KnowledgeTitle
			if title == "" {
				title = r.KnowledgeID
			}
			fmt.Fprintf(&b, "[%d] %s (document %s)\n", i+1, title, r.KnowledgeID)
			for _, img := range r.Images {
				// Preserve image references for text-only MCP hosts as well.
				// strconv.Quote, unlike json.Marshal, keeps & < > literal.
				fmt.Fprintf(&b, "  Image: %s\n", strconv.Quote(img.URL))
			}
		}
		fmt.Fprintf(&b, "\nsession_id: %s", session.ID)
		text = b.String()
	} else {
		text = fmt.Sprintf("%s\n\nsession_id: %s", answer, session.ID)
	}
	return mcp.NewToolResultStructured(structured, text), nil
}

// resolveAskAgent picks the agent configured on the endpoint. Callers cannot
// name an agent: letting a client choose any tenant agent (or an internal
// builtin such as the wiki fixer or skill installer, which carry write and
// shell tools) would bypass the endpoint's tool allowlist.
func (s *Server) resolveAskAgent(ctx context.Context, ep *types.MCPEndpoint) (*types.CustomAgent, error) {
	agentID := strings.TrimSpace(ep.DefaultAgentID)
	if agentID == "" {
		agentID = types.BuiltinQuickAnswerID
	}
	agent, err := s.agentService.GetAgentByID(ctx, agentID)
	if err != nil || agent == nil {
		return nil, fmt.Errorf("the agent configured on this endpoint (%q) is not available", agentID)
	}
	if !types.MCPEndpointAgentAllowed(agent, ep.TenantID) {
		return nil, fmt.Errorf("the agent configured on this endpoint (%q) is not available", agentID)
	}
	// Never mutate the shared agent. Neither the endpoint nor a selected
	// agent may opt this turn into extensions, delegation or external tools.
	turn := *agent
	cfg := &turn.Config
	cfg.SandboxConfigID = ""
	cfg.ManagedSandbox = nil
	cfg.SkillsSelectionMode = "none"
	cfg.SelectedSkills = nil
	cfg.MCPSelectionMode = "none"
	cfg.MCPServices = nil
	cfg.WebSearchEnabled = false
	cfg.WebFetchEnabled = false
	cfg.DataAnalysisEnabled = false
	cfg.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	return &turn, nil
}

// resolveAskKnowledgeBases picks the retrieval scope for one ask call:
// explicit selectors win; otherwise a restricted endpoint pins its own list;
// otherwise the agent's configuration decides, except that an agent with no
// knowledge bases of its own falls back to everything the endpoint can see
// so the call does not fail with "no search targets".
func (s *Server) resolveAskKnowledgeBases(
	ctx context.Context, ep *types.MCPEndpoint, agent *types.CustomAgent, requested []string,
) ([]string, error) {
	hasRequest := false
	for _, r := range requested {
		if strings.TrimSpace(r) != "" {
			hasRequest = true
			break
		}
	}
	if hasRequest {
		kbs, err := s.selectKnowledgeBases(ctx, ep, requested)
		if err != nil {
			return nil, err
		}
		return knowledgeBaseIDs(kbs), nil
	}
	if ep.RestrictsKnowledgeBases() {
		kbs, err := s.allowedKnowledgeBases(ctx, ep)
		if err != nil {
			return nil, err
		}
		return knowledgeBaseIDs(kbs), nil
	}
	mode := strings.ToLower(strings.TrimSpace(agent.Config.KBSelectionMode))
	agentHasNoKBs := mode == "none" || ((mode == "selected" || mode == "") && len(agent.Config.KnowledgeBases) == 0)
	if agentHasNoKBs {
		kbs, err := s.allowedKnowledgeBases(ctx, ep)
		if err != nil {
			return nil, err
		}
		return knowledgeBaseIDs(kbs), nil
	}
	return nil, nil
}

func (s *Server) resolveAskSession(
	ctx context.Context, ep *types.MCPEndpoint, sessionID, question string,
) (*types.Session, error) {
	ownerID := types.MCPEndpointPrincipal(ep.TenantID, ep.ID).StorageID()
	if sessionID = strings.TrimSpace(sessionID); sessionID != "" {
		session, err := s.sessionService.GetSessionByID(ctx, ep.TenantID, sessionID)
		if err != nil || session == nil || session.UserID != ownerID {
			return nil, fmt.Errorf("session %q was not found on this endpoint", sessionID)
		}
		return session, nil
	}
	title := question
	if runes := []rune(title); len(runes) > askSessionTitleMaxLen {
		title = string(runes[:askSessionTitleMaxLen])
	}
	// Stamp the owner in the insert itself. This also lets owner-scoped
	// cleanup find this session if a legacy binder fails.
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceMCPEndpoint)
	created, err := s.sessionService.CreateSession(ctx, &types.Session{
		UserID:      ownerID,
		TenantID:    ep.TenantID,
		Title:       title,
		Description: "MCP endpoint " + ep.Name,
	})
	if err != nil {
		logger.Warnf(ctx, "[mcpserver] session creation failed: %v", err)
		return nil, errors.New("failed to create session")
	}
	if created.UserID == ownerID && created.OwnerAuthSource == types.AuthSourceMCPEndpoint {
		return created, nil
	}
	if err := s.sessionService.SetSessionOwnerID(ctx, ep.TenantID, created.ID, ownerID); err != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if deleteErr := s.sessionService.DeleteSession(cleanup, created.ID); deleteErr != nil {
			logger.Warnf(cleanup, "[mcpserver] failed to remove unbound session %s: %v", created.ID, deleteErr)
		}
		return nil, errors.New("failed to bind session")
	}
	created.UserID = ownerID
	created.OwnerAuthSource = types.AuthSourceForBoundOwnerID(ownerID)
	return created, nil
}

// runQA executes one turn synchronously and returns the final answer and
// the references it cited. It mirrors the IM channel's non-streaming path.
func (s *Server) runQA(
	ctx context.Context, session *types.Session, agent *types.CustomAgent, question string, kbIDs []string,
	reportProgress func(float64),
) (string, []askReference, error) {
	ctx, cancel := context.WithTimeout(ctx, askTimeoutFromEnv())
	defer cancel()

	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceMCPEndpoint)
	guard, ok := s.sessionService.(interface {
		RejectSendIfRewinding(context.Context, string) error
		HoldSandboxTurn(context.Context, string, string) (context.Context, func(), error)
	})
	if !ok {
		return "", nil, errors.New("session turn guard unavailable")
	}
	if err := guard.RejectSendIfRewinding(ctx, session.ID); err != nil {
		return "", nil, err
	}
	ctx, release, err := guard.HoldSandboxTurn(ctx, session.ID, "")
	if err != nil {
		return "", nil, err
	}
	defer release()
	requestID := uuid.New().String()
	userMsg, err := s.messageService.CreateMessage(ctx, &types.Message{
		SessionID:   session.ID,
		Role:        "user",
		Content:     question,
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: true,
		Channel:     askChannel,
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to create user message: %w", err)
	}
	assistantMsg, err := s.messageService.CreateMessage(ctx, &types.Message{
		SessionID:   session.ID,
		Role:        "assistant",
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: false,
		Channel:     askChannel,
	})
	if err != nil {
		return "", nil, fmt.Errorf("failed to create assistant message: %w", err)
	}
	stopProgress := startAskProgress(ctx, askProgressInterval, reportProgress)
	defer stopProgress()

	var (
		mu        sync.Mutex
		answer    strings.Builder
		fallback  bool
		final     string
		refs      []*types.SearchResult
		proof     *types.ResultSourceProof
		failed    bool
		cancelled bool
		qaErr     error
		done      = make(chan struct{})
		returned  = make(chan struct{})
		doneOnce  sync.Once
	)
	closeDone := func() { doneOnce.Do(func() { close(done) }) }

	bus := event.NewEventBus()
	bus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}
		mu.Lock()
		answer.WriteString(data.Content)
		fallback = fallback || data.IsFallback
		mu.Unlock()
		if data.Done {
			closeDone()
		}
		return nil
	})
	bus.On(event.EventAgentReferences, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentReferencesData)
		if !ok {
			return nil
		}
		mu.Lock()
		collectReferences(&refs, data.References)
		mu.Unlock()
		return nil
	})
	bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		mu.Lock()
		if data.FinalAnswer != "" {
			final = data.FinalAnswer
		}
		if len(data.KnowledgeRefs) > 0 {
			var completeRefs []*types.SearchResult
			collectReferences(&completeRefs, data.KnowledgeRefs)
			if len(completeRefs) > 0 {
				refs = completeRefs
			}
		}
		proof = nil
		if data.SourceProof != nil {
			if sourceProof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
				proof = collaboration.CloneResultSourceProof(sourceProof)
			}
		}
		failed, cancelled = data.Failed, data.Cancelled
		mu.Unlock()

		return nil
	})
	bus.On(event.EventError, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.ErrorData)
		if !ok {
			return nil
		}
		mu.Lock()
		qaErr = fmt.Errorf("%s", data.Error)
		mu.Unlock()
		closeDone()

		return nil
	})

	useAgent := agent.IsAgentMode()
	go func() {
		if useAgent {
			defer closeDone()
			defer close(returned)
		}
		req := &types.QARequest{
			Session:            session,
			TurnLeaseHeld:      true,
			Query:              question,
			AssistantMessageID: assistantMsg.ID,
			UserMessageID:      userMsg.ID,
			CustomAgent:        agent,
			KnowledgeBaseIDs:   kbIDs,
			// Web search is never enabled from the MCP surface: the builtin
			// quick-answer agent turns it on by default, which would make an
			// otherwise read-only endpoint reach the public internet.
			WebSearchEnabled: false,
		}
		var runErr error
		if useAgent {
			runErr = s.sessionService.AgentQA(ctx, req, bus)
		} else {
			runErr = s.sessionService.KnowledgeQA(ctx, req, bus)
		}
		if runErr != nil {
			mu.Lock()
			if qaErr == nil {
				qaErr = runErr
			}
			mu.Unlock()
			closeDone()
		}
	}()

	select {
	case <-done:
		if useAgent {
			timer := time.NewTimer(askCompleteWaitTimeout)
			select {
			case <-returned:
			case <-ctx.Done():
			case <-timer.C:
				mu.Lock()
				qaErr = context.DeadlineExceeded
				mu.Unlock()
				cancel()
			}
			timer.Stop()
		}
	case <-ctx.Done():
	}

	mu.Lock()
	text := answer.String()
	if strings.TrimSpace(text) == "" && final != "" {
		text = final
	}
	collected := append([]*types.SearchResult(nil), refs...)
	sourceProof := collaboration.CloneResultSourceProof(proof)
	runErr := qaErr
	isFallback := fallback
	completeFailed, completeCancelled := failed, cancelled
	mu.Unlock()

	if runErr == nil {
		switch {
		case completeCancelled:
			runErr = context.Canceled
		case completeFailed:
			runErr = errors.New("agent execution failed")
		default:
			runErr = ctx.Err()
		}
	}
	if strings.TrimSpace(text) == "" {
		if runErr != nil {
			text = "The answer was interrupted before completion."
		} else {
			text = "No answer could be produced for this question."
		}
	}
	assistantMsg.Content = text
	assistantMsg.IsCompleted = runErr == nil
	assistantMsg.IsFallback = runErr != nil || isFallback
	if runErr != nil {
		assistantMsg.RunState = "failed"
		if errors.Is(runErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) && !errors.Is(runErr, context.DeadlineExceeded) {
			assistantMsg.RunState = "cancelled"
		}
	}
	if len(collected) > 0 {
		assistantMsg.KnowledgeReferences = types.References(collected)
	}
	assistantMsg.ExecutionContext.ResultSourceProof = sourceProof
	collaboration.FinalizeMessageSourceProof(assistantMsg)
	persistCtx, stopPersist := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stopPersist()
	if err := s.messageService.UpdateMessage(persistCtx, assistantMsg); err != nil {
		logger.Warnf(ctx, "[mcpserver] failed to persist assistant message: %v", err)
	}
	return text, summarizeReferences(collected), runErr
}

func collectReferences(dst *[]*types.SearchResult, raw interface{}) {
	switch v := raw.(type) {
	case []*types.SearchResult:
		*dst = append(*dst, v...)
	case []interface{}:
		for _, item := range v {
			if sr, ok := item.(*types.SearchResult); ok {
				*dst = append(*dst, sr)
			}
		}
	}
}

const askExcerptMaxRunes = 300

func summarizeReferences(refs []*types.SearchResult) []askReference {
	out := make([]askReference, 0, len(refs))
	seen := map[string]int{}
	for _, r := range refs {
		if r == nil {
			continue
		}
		key := r.ID
		if key == "" {
			key = r.KnowledgeID + ":" + fmt.Sprint(r.ChunkIndex)
		}
		if index, dup := seen[key]; dup {
			out[index].Images = summarizeReferenceImages(r.ImageInfo, out[index].Images)
			continue
		}
		seen[key] = len(out)
		out = append(out, askReference{
			KnowledgeID:    r.KnowledgeID,
			KnowledgeTitle: r.KnowledgeTitle,
			ChunkID:        r.ID,
			Score:          r.Score,
			Excerpt:        truncateExcerpt(strings.TrimSpace(r.Content)),
			Images:         summarizeReferenceImages(r.ImageInfo, nil),
		})
	}
	return out
}

// truncateExcerpt cuts at askExcerptMaxRunes but never inside a storage
// reference: half a handle is unusable and would only cost a failed lookup.
// Whole image references are kept in askReference.Images instead.
func truncateExcerpt(excerpt string) string {
	runes := []rune(excerpt)
	if len(runes) <= askExcerptMaxRunes {
		return excerpt
	}
	cut := len(string(runes[:askExcerptMaxRunes]))
	for _, loc := range types.StorageReferencePattern.FindAllStringIndex(excerpt, -1) {
		if loc[0] >= cut {
			break
		}
		if cut < loc[1] {
			cut = loc[0]
			break
		}
	}
	return excerpt[:cut] + "…"
}

func summarizeReferenceImages(raw string, out []askImage) []askImage {
	var infos []types.ImageInfo
	if err := json.Unmarshal([]byte(raw), &infos); err != nil {
		return out
	}
	seen := make(map[string]int, len(out)+len(infos))
	for i, img := range out {
		seen[img.URL] = i
	}
	for _, info := range infos {
		url := strings.TrimSpace(info.URL)
		if url == "" {
			continue
		}
		if index, dup := seen[url]; dup {
			if out[index].Caption == "" {
				out[index].Caption = info.Caption
			}
			if out[index].OCRText == "" {
				out[index].OCRText = info.OCRText
			}
			continue
		}
		seen[url] = len(out)
		out = append(out, askImage{URL: url, Caption: info.Caption, OCRText: info.OCRText})
	}
	return out
}
