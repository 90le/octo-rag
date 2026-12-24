package mcpserver

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/stretchr/testify/require"
)

type askProofPlan struct {
	answer        string
	current       []types.ResumeSource
	knowledgeRefs []*types.SearchResult
	failed        bool
	cancelled     bool
	err           error
}

type askProofObservation struct {
	history        []chat.Message
	historySources []types.ResumeSource
	proofSources   []types.ResumeSource
}

type proofAskMessageService struct {
	interfaces.MessageService
	mu      sync.Mutex
	next    int
	byID    map[string]*types.Message
	byOrder map[string][]string
}

func newProofAskMessageService() *proofAskMessageService {
	return &proofAskMessageService{
		byID:    make(map[string]*types.Message),
		byOrder: make(map[string][]string),
	}
}

func cloneAskMessage(message *types.Message) *types.Message {
	if message == nil {
		return nil
	}
	cloned := *message
	cloned.ExecutionContext.ResultSourceProof = collaboration.CloneResultSourceProof(
		message.ExecutionContext.ResultSourceProof,
	)
	return &cloned
}

func (s *proofAskMessageService) CreateMessage(_ context.Context, message *types.Message) (*types.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.next++
	cloned := cloneAskMessage(message)
	if cloned.ID == "" {
		cloned.ID = fmt.Sprintf("mcp-message-%d", s.next)
	}
	// Keep a deterministic order across the three turns; the handler only
	// needs stable message identities for persistence.
	cloned.CreatedAt = time.Unix(1700000000, 0).UTC().Add(time.Duration(s.next) * time.Second)
	s.byID[cloned.ID] = cloned
	s.byOrder[cloned.SessionID] = append(s.byOrder[cloned.SessionID], cloned.ID)
	return cloneAskMessage(cloned), nil
}

func (s *proofAskMessageService) UpdateMessage(_ context.Context, message *types.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if message == nil {
		return errors.New("nil message")
	}
	s.byID[message.ID] = cloneAskMessage(message)
	return nil
}

func (s *proofAskMessageService) ordered(sessionID string) []*types.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := s.byOrder[sessionID]
	out := make([]*types.Message, 0, len(ids))
	for _, id := range ids {
		if message := s.byID[id]; message != nil {
			out = append(out, cloneAskMessage(message))
		}
	}
	return out
}

func (s *proofAskMessageService) assistants(sessionID string) []*types.Message {
	var out []*types.Message
	for _, message := range s.ordered(sessionID) {
		if message.Role == "assistant" && message.IsCompleted {
			out = append(out, message)
		}
	}
	return out
}

type proofAskSessionService struct {
	interfaces.SessionService
	mu           sync.Mutex
	session      *types.Session
	messages     *proofAskMessageService
	live         map[types.ResumeSource]bool
	plans        []askProofPlan
	observations []askProofObservation
}

func (s *proofAskSessionService) CreateSession(_ context.Context, input *types.Session) (*types.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session := *input
	session.ID = "mcp-session-1"
	session.OwnerAuthSource = types.AuthSourceForBoundOwnerID(session.UserID)
	s.session = &session
	created := session
	return &created, nil
}

func (s *proofAskSessionService) SetSessionOwnerID(_ context.Context, _ uint64, id, ownerID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil || s.session.ID != id {
		return errors.New("session not found")
	}
	s.session.UserID = ownerID
	s.session.OwnerAuthSource = types.AuthSourceForBoundOwnerID(ownerID)
	return nil
}

func (s *proofAskSessionService) GetSessionByID(_ context.Context, tenantID uint64, id string) (*types.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil || s.session.ID != id || s.session.TenantID != tenantID {
		return nil, errors.New("session not found")
	}
	session := *s.session
	return &session, nil
}

func (*proofAskSessionService) RejectSendIfRewinding(context.Context, string) error { return nil }

func (*proofAskSessionService) HoldSandboxTurn(
	ctx context.Context, _, _ string,
) (context.Context, func(), error) {
	return ctx, func() {}, nil
}

func sourceFromAskRef(ref *types.SearchResult) (types.ResumeSource, bool) {
	if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" {
		return types.ResumeSource{}, false
	}
	sum := sha256.Sum256([]byte(ref.Content))
	return types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: ref.KnowledgeBaseID,
		KnowledgeID: ref.KnowledgeID, ChunkID: ref.ID,
		ContentRevision: ref.ContentRevision, Digest: hex.EncodeToString(sum[:]),
	}, true
}

func (s *proofAskSessionService) validatedHistory(
	rows []*types.Message,
) ([]chat.Message, []types.ResumeSource) {
	type turn struct {
		user      *types.Message
		assistant *types.Message
	}
	var order []string
	turns := make(map[string]*turn)
	for _, message := range rows {
		if message == nil || message.RequestID == "" {
			continue
		}
		t := turns[message.RequestID]
		if t == nil {
			t = &turn{}
			turns[message.RequestID] = t
			order = append(order, message.RequestID)
		}
		switch message.Role {
		case "user":
			t.user = message
		case "assistant":
			t.assistant = message
		}
	}

	var history []chat.Message
	var historySources []types.ResumeSource
	seen := make(map[types.ResumeSource]bool)
	for _, requestID := range order {
		t := turns[requestID]
		if t.assistant == nil || !t.assistant.IsCompleted {
			continue
		}
		var turnSources []types.ResumeSource
		if proof := t.assistant.ExecutionContext.ResultSourceProof; proof != nil {
			verified, err := collaboration.ValidateStoredResultSourceProof(proof, t.assistant.Content)
			if err != nil {
				continue
			}
			turnSources = verified
		} else if len(t.assistant.KnowledgeReferences) > 0 {
			// This is the legacy compatibility path the old MCP persistence
			// accidentally exercised: no proof, only live-looking refs.
			for _, ref := range t.assistant.KnowledgeReferences {
				source, ok := sourceFromAskRef(ref)
				if !ok {
					turnSources = nil
					break
				}
				turnSources = append(turnSources, source)
			}
			if len(turnSources) != len(t.assistant.KnowledgeReferences) {
				continue
			}
		} else {
			continue
		}
		allowed := true
		for _, source := range turnSources {
			if !s.live[source] {
				allowed = false
				break
			}
		}
		if !allowed {
			continue
		}
		if t.user != nil {
			history = append(history, chat.Message{Role: "user", Content: t.user.Content})
		}
		history = append(history, chat.Message{Role: "assistant", Content: t.assistant.Content})
		for _, source := range turnSources {
			if !seen[source] {
				seen[source] = true
				historySources = append(historySources, source)
			}
		}
	}
	return history, historySources
}

func (s *proofAskSessionService) AgentQA(
	ctx context.Context, req *types.QARequest, bus *event.EventBus,
) error {
	s.mu.Lock()
	rows := s.messages.ordered(req.Session.ID)
	history, historySources := s.validatedHistory(rows)
	index := len(s.observations)
	if index >= len(s.plans) {
		s.mu.Unlock()
		return errors.New("missing MCP proof plan")
	}
	plan := s.plans[index]
	proofSources := append([]types.ResumeSource(nil), historySources...)
	seen := make(map[types.ResumeSource]bool, len(proofSources))
	for _, source := range proofSources {
		seen[source] = true
	}
	for _, source := range plan.current {
		if !seen[source] {
			seen[source] = true
			proofSources = append(proofSources, source)
		}
	}
	s.observations = append(s.observations, askProofObservation{
		history:        append([]chat.Message(nil), history...),
		historySources: append([]types.ResumeSource(nil), historySources...),
		proofSources:   append([]types.ResumeSource(nil), proofSources...),
	})
	s.mu.Unlock()

	refs := make([]interface{}, 0, len(plan.knowledgeRefs))
	for _, ref := range plan.knowledgeRefs {
		refs = append(refs, ref)
	}
	data := event.AgentCompleteData{
		MessageID: req.AssistantMessageID, SessionID: req.Session.ID,
		FinalAnswer: plan.answer, KnowledgeRefs: refs,
		Failed: plan.failed, Cancelled: plan.cancelled,
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: proofSources,
		},
	}
	if err := bus.Emit(ctx, event.Event{
		Type: event.EventAgentComplete, SessionID: req.Session.ID, Data: data,
	}); err != nil {
		return err
	}
	return plan.err
}

func (s *proofAskSessionService) observation(index int) askProofObservation {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.observations[index]
}

func (s *proofAskSessionService) revoke(source types.ResumeSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, source)
}

func newProofAskServer(t *testing.T, plans []askProofPlan, live map[types.ResumeSource]bool) (
	*Server, *proofAskSessionService, *proofAskMessageService, context.Context,
) {
	t.Helper()
	messages := newProofAskMessageService()
	sessions := &proofAskSessionService{messages: messages, live: live, plans: plans}
	agent := &types.CustomAgent{
		ID: "agent-home", TenantID: 1,
		Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "none"},
	}
	kbs := &stubKBService{kbs: map[string]*types.KnowledgeBase{
		"kb-a": {ID: "kb-a", TenantID: 1},
		"kb-b": {ID: "kb-b", TenantID: 1},
	}}
	srv := &Server{
		kbService:      kbs,
		sessionService: sessions,
		messageService: messages,
		agentService:   &stubAgentService{agents: map[string]*types.CustomAgent{agent.ID: agent}},
	}
	ep := &types.MCPEndpoint{
		ID: "ep-1", TenantID: 1, Enabled: true, RateLimitPerMinute: 100,
		DefaultAgentID: agent.ID, Tools: types.StringArray{types.MCPEndpointToolAsk},
	}
	return srv, sessions, messages, mcpCallContext(1, ep)
}

func callProofAsk(
	ctx context.Context, t *testing.T, srv *Server, question, sessionID string,
) *mcp.CallToolResult {
	t.Helper()
	args := map[string]any{"question": question}
	if sessionID != "" {
		args["session_id"] = sessionID
	}
	result, err := srv.handleAsk(ctx, mcp.CallToolRequest{Params: mcp.CallToolParams{Arguments: args}})
	require.NoError(t, err)
	return result
}

func askTestSource(kb, doc, chunk, content string) types.ResumeSource {
	sum := sha256.Sum256([]byte(content))
	return types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: kb, KnowledgeID: doc,
		ChunkID: chunk, ContentRevision: 1, Digest: hex.EncodeToString(sum[:]),
	}
}

func askTestRef(source types.ResumeSource, content string) *types.SearchResult {
	return &types.SearchResult{
		ID: source.ChunkID, KnowledgeID: source.KnowledgeID, KnowledgeBaseID: source.KnowledgeBaseID,
		Content: content, ContentRevision: source.ContentRevision,
	}
}

func historyContents(history []chat.Message) string {
	var b strings.Builder
	for _, message := range history {
		b.WriteString(message.Content)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestMCPAskThreeTurnRevocationUsesPersistedSourceProof(t *testing.T) {
	sourceA := askTestSource("kb-a", "doc-a", "chunk-a", "A body")
	sourceB := askTestSource("kb-b", "doc-b", "chunk-b", "B body")
	refB := askTestRef(sourceB, "B body")
	plans := []askProofPlan{
		{answer: "answer from A", current: []types.ResumeSource{sourceA}},
		{answer: "inherited A plus B", current: []types.ResumeSource{sourceB}, knowledgeRefs: []*types.SearchResult{refB}},
		{answer: "fresh answer after revoke"},
	}
	srv, sessions, messages, ctx := newProofAskServer(t, plans, map[types.ResumeSource]bool{
		sourceA: true, sourceB: true,
	})

	first := callProofAsk(ctx, t, srv, "question one", "")
	require.False(t, first.IsError)
	sessionID := "mcp-session-1"
	require.Contains(t, fmt.Sprint(first.StructuredContent), sessionID)
	require.Empty(t, sessions.observation(0).history)

	second := callProofAsk(ctx, t, srv, "question two", sessionID)
	require.False(t, second.IsError)
	obs2 := sessions.observation(1)
	require.Contains(t, historyContents(obs2.history), "answer from A")
	require.Equal(t, []types.ResumeSource{sourceA}, obs2.historySources)
	require.Equal(t, []types.ResumeSource{sourceA, sourceB}, obs2.proofSources)
	stored := messages.assistants(sessionID)
	require.Len(t, stored, 2)
	proof1, err := collaboration.ValidateStoredResultSourceProof(
		stored[0].ExecutionContext.ResultSourceProof, stored[0].Content,
	)
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{sourceA}, proof1)
	proof2, err := collaboration.ValidateStoredResultSourceProof(
		stored[1].ExecutionContext.ResultSourceProof, stored[1].Content,
	)
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{sourceA, sourceB}, proof2,
		"second MCP turn must persist both inherited A and freshly cited B")
	require.Len(t, stored[1].KnowledgeReferences, 1)

	sessions.revoke(sourceA)
	third := callProofAsk(ctx, t, srv, "question three", sessionID)
	require.False(t, third.IsError)
	obs3 := sessions.observation(2)
	require.NotContains(t, historyContents(obs3.history), "inherited A plus B",
		"a revoked inherited source must reject the entire second turn")
	require.NotContains(t, historyContents(obs3.history), "answer from A")
	require.Empty(t, obs3.historySources)
	require.Empty(t, obs3.proofSources,
		"the third turn must not invent a Complete=true proof containing only B")
	stored = messages.assistants(sessionID)
	require.Len(t, stored, 3)
	proof3, err := collaboration.ValidateStoredResultSourceProof(
		stored[2].ExecutionContext.ResultSourceProof, stored[2].Content,
	)
	require.NoError(t, err)
	require.Empty(t, proof3)
	require.True(t, stored[2].ExecutionContext.ResultSourceProof.Complete)
	require.Equal(t, "fresh answer after revoke", stored[2].Content)
}

func TestMCPAskPlainTwoTurnHistorySurvivesProofPersistence(t *testing.T) {
	plans := []askProofPlan{
		{answer: "plain first answer"},
		{answer: "plain second answer"},
	}
	srv, sessions, messages, ctx := newProofAskServer(t, plans, map[types.ResumeSource]bool{})

	first := callProofAsk(ctx, t, srv, "plain question one", "")
	require.False(t, first.IsError)
	sessionID := "mcp-session-1"
	require.Contains(t, fmt.Sprint(first.StructuredContent), sessionID)
	stored := messages.assistants(sessionID)
	require.Len(t, stored, 1)
	proof1, err := collaboration.ValidateStoredResultSourceProof(
		stored[0].ExecutionContext.ResultSourceProof, stored[0].Content,
	)
	require.NoError(t, err)
	require.Empty(t, proof1)
	require.True(t, stored[0].ExecutionContext.ResultSourceProof.Complete)

	second := callProofAsk(ctx, t, srv, "plain question two", sessionID)
	require.False(t, second.IsError)
	obs2 := sessions.observation(1)
	require.Contains(t, historyContents(obs2.history), "plain question one")
	require.Contains(t, historyContents(obs2.history), "plain first answer")
	require.Empty(t, obs2.historySources)
	require.Empty(t, obs2.proofSources)
}

func TestMCPAskSourceProofFailureAndCancellationClearProof(t *testing.T) {
	sourceA := askTestSource("kb-a", "doc-a", "chunk-a", "A body")
	for _, tc := range []struct {
		name          string
		failed        bool
		cancelled     bool
		err           error
		wantCompleted bool
		wantRunState  string
	}{
		{name: "success", wantCompleted: true},
		{name: "failed", failed: true, err: errors.New("boom"), wantRunState: "failed"},
		{name: "cancelled", cancelled: true, err: context.Canceled, wantRunState: "cancelled"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := askProofPlan{
				answer: "turn answer", current: []types.ResumeSource{sourceA},
				failed: tc.failed, cancelled: tc.cancelled, err: tc.err,
			}
			srv, _, messages, ctx := newProofAskServer(
				t, []askProofPlan{plan}, map[types.ResumeSource]bool{sourceA: true},
			)
			result := callProofAsk(ctx, t, srv, "turn question", "")
			require.Equal(t, !tc.wantCompleted, result.IsError)
			stored := messages.assistants("mcp-session-1")
			if tc.wantCompleted {
				require.Len(t, stored, 1)
				proof, err := collaboration.ValidateStoredResultSourceProof(
					stored[0].ExecutionContext.ResultSourceProof, stored[0].Content,
				)
				require.NoError(t, err)
				require.Equal(t, []types.ResumeSource{sourceA}, proof)
				require.Empty(t, stored[0].RunState)
				return
			}
			// Incomplete messages are not in assistants(); inspect the raw order.
			all := messages.ordered("mcp-session-1")
			require.Len(t, all, 2)
			assistant := all[1]
			require.False(t, assistant.IsCompleted)
			require.True(t, assistant.IsFallback)
			require.Equal(t, tc.wantRunState, assistant.RunState)
			require.Nil(t, assistant.ExecutionContext.ResultSourceProof)
		})
	}
}

func TestMCPAskAgentDeadlineKeepsTimeoutClassification(t *testing.T) {
	sourceA := askTestSource("kb-a", "doc-a", "chunk-a", "A body")
	srv, _, messages, ctx := newProofAskServer(
		t,
		[]askProofPlan{{
			answer: "timeout answer", current: []types.ResumeSource{sourceA},
			failed: true, err: context.DeadlineExceeded,
		}},
		map[types.ResumeSource]bool{sourceA: true},
	)
	result := callProofAsk(ctx, t, srv, "slow agent question", "")
	require.True(t, result.IsError)
	require.Contains(t, result.Content[0].(mcp.TextContent).Text, "answer timed out")
	all := messages.ordered("mcp-session-1")
	require.Len(t, all, 2)
	require.Equal(t, "failed", all[1].RunState)
	require.Nil(t, all[1].ExecutionContext.ResultSourceProof)
}
