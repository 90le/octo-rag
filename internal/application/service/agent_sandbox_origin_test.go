package service

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestIMHistoryWebAgentConfig(t *testing.T) {
	s := &sessionService{cfg: &config.Config{}}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	req := &types.QARequest{
		Session: &types.Session{ID: "s-1", TenantID: 7, IMPlatform: "octo"},
		CustomAgent: &types.CustomAgent{ID: "a", TenantID: 7, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, WebSearchProviderID: "unused",
			KBSelectionMode: "none", SandboxConfigID: "selected",
			SkillsSelectionMode: "selected", SelectedSkills: []string{"report"},
		}},
		SkillNames: []string{"report"}, LocalBrowserEnabled: true,
	}
	for _, shared := range []bool{false, true} {
		req.SharedAgentReadOnly = shared
		cfg, err := s.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
		require.NoError(t, err)
		require.Empty(t, cfg.SandboxConfigID)
		require.False(t, cfg.SkillsEnabled)
		require.False(t, cfg.LocalBrowserEnabled)
		require.Empty(t, cfg.PinnedSkillNames)
		require.Empty(t, cfg.AllowedSkills)
	}

	// Neither a native IM turn (checked separately against its grant) nor a
	// regular Web chat using the same agent loses the configured selection.
	req.SharedAgentReadOnly = false
	native, err := s.buildAgentConfig(types.WithIMKnowledgeScope(ctx, nil), req, &types.Tenant{ID: 7}, 7)
	require.NoError(t, err)
	require.Equal(t, "selected", native.SandboxConfigID)
	require.True(t, native.SkillsEnabled)
	req.Session.IMPlatform = ""
	web, err := s.buildAgentConfig(ctx, req, &types.Tenant{ID: 7}, 7)
	require.NoError(t, err)
	require.Equal(t, "selected", web.SandboxConfigID)
	require.True(t, web.SkillsEnabled)
	require.True(t, web.LocalBrowserEnabled)
	require.Equal(t, []string{"report"}, web.PinnedSkillNames)
}

type imHistoryModel struct {
	fakeAgentChatModel
	requested, sawHistory bool
}

func (m *imHistoryModel) ChatStream(
	ctx context.Context, messages []chat.Message, opts *chat.ChatOptions,
) (<-chan types.StreamResponse, error) {
	if m.requested {
		return m.fakeAgentChatModel.ChatStream(ctx, messages, opts)
	}
	m.requested = true
	for _, msg := range messages {
		if msg.Role == "assistant" && strings.Contains(msg.Content, "previous answer") {
			m.sawHistory = true
		}
	}
	out := make(chan types.StreamResponse, 1)
	out <- types.StreamResponse{
		ResponseType: types.ResponseTypeAnswer, Done: true, FinishReason: "tool_calls",
		ToolCalls: []types.LLMToolCall{
			{ID: "stored", Type: "function", Function: types.FunctionCall{
				Name: tools.ToolReadFile, Arguments: `{"path":"attachment://doc-1"}`,
			}},
			{ID: "workspace", Type: "function", Function: types.FunctionCall{
				Name: tools.ToolReadFile, Arguments: `{"path":"/workspace/input/report.pdf"}`,
			}},
		},
	}
	close(out)
	return out, nil
}

func TestIMHistoryWebAgentContinuesWithStoredAttachment(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}, &types.TemporaryDocument{}))
	doc := sessionDocument("doc-1", ".pdf", types.TemporaryDocumentStatusReady, 5, "authorized report")
	doc.SessionID = "s-1"
	require.NoError(t, db.Create(doc).Error)
	require.NoError(t, db.Create(&types.Message{
		ID: "m1", RequestID: "old", SessionID: "s-1", Role: "user", Content: "previous question", IsCompleted: true,
		Attachments: types.MessageAttachments{{ID: "doc-1", FileName: "report.pdf"}},
	}).Error)
	previous := &types.Message{
		ID: "m2", RequestID: "old", SessionID: "s-1", Role: "assistant", Content: "previous answer", IsCompleted: true,
	}
	sealHistoryProof(previous)
	require.NoError(t, db.Create(previous).Error)
	cfg := &config.Config{}
	model := &imHistoryModel{}
	host := &capableManager{typ: sandbox.SandboxTypeHost, shell: &stubShellExecutor{}, files: stubSessionFileStore{}}
	agentSvc := &agentService{cfg: cfg, db: db, hostDesktop: true, hostSandbox: host, collaboration: &AgentCollaboration{}}
	s := &sessionService{
		cfg: cfg, modelService: imQAModelService{model: model}, messageRepo: repository.NewMessageRepository(db),
		agentService: agentSvc, hostDesktop: true, hostSandbox: host,
	}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithCaller(ctx, types.Caller{TenantID: 7, UserID: "owner", Role: types.TenantRoleAdmin})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
	req := &types.QARequest{
		Session: &types.Session{ID: "s-1", TenantID: 7, IMPlatform: "octo"},
		CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, ModelID: "fake", MultiTurnEnabled: true, MaxIterations: 4,
			WebSearchProviderID: "unused", KBSelectionMode: "none", SkillsSelectionMode: "all",
			AllowedTools: []string{tools.ToolShellExec, tools.ToolReadFile, tools.ToolWriteSandboxFile},
		}},
		AssistantMessageID: "answer", TurnLeaseHeld: true, Query: "please explain the previous answer",
		SkillNames: []string{"report"}, LocalBrowserEnabled: true,
	}
	bus := event.NewEventBus()
	var complete event.AgentCompleteData
	bus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		complete = evt.Data.(event.AgentCompleteData)
		return nil
	})
	require.NoError(t, s.AgentQA(ctx, req, bus))
	require.True(t, model.sawHistory)
	require.Equal(t, "ok", complete.FinalAnswer)
	results := map[string]*types.ToolResult{}
	for _, step := range complete.AgentSteps.([]types.AgentStep) {
		for _, call := range step.ToolCalls {
			results[call.ID] = call.Result
		}
	}
	require.NotNil(t, results["stored"])
	require.Contains(t, results["stored"].Output, "authorized report")
	require.NotNil(t, results["workspace"])
	require.Contains(t, results["workspace"].Error, "sandbox file access is unavailable")
	require.Contains(t, model.lastToolDescriptions[tools.ToolReadFile], "attachment://")
	require.NotContains(t, model.lastToolDescriptions[tools.ToolReadFile], "Sandbox files")
	for _, name := range []string{
		tools.ToolShellExec, tools.ToolListSandboxFiles, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile,
		"spawn_agent", "followup_task",
	} {
		require.NotContains(t, model.lastToolNames, name)
	}
}

func TestIMHistoryWebAgentDirectEngine(t *testing.T) {
	db := newPinTestDB(t)
	require.NoError(t, db.Model(&types.Session{}).Where("id = ?", "s-1").
		Update("owner_auth_source", types.AuthSourceIM).Error)
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(8))
	ctx = types.WithSandboxTenantID(ctx, 7)
	s := &agentService{
		sandboxPinner: NewSessionSandboxPinner(db), hostDesktop: true,
		hostSandbox: &capableManager{
			typ: sandbox.SandboxTypeHost, shell: &stubShellExecutor{}, files: stubSessionFileStore{},
		},
	}
	cfg := &types.AgentConfig{
		SharedAgentReadOnly: true, SkillsEnabled: true, SkillDirs: []string{t.TempDir()},
		PinnedSkillNames: []string{"report"}, AllowedTools: []string{tools.ToolShellExec},
	}
	model := &fakeAgentChatModel{}
	engine, err := s.CreateAgentEngine(ctx, cfg, model, nil, nil, "s-1", "answer")
	require.NoError(t, err)
	require.Nil(t, engine.(*agent.AgentEngine).GetSkillsManager())
	_, err = engine.Execute(ctx, "s-1", "answer", "hello", nil)
	require.NoError(t, err)
	require.Empty(t, model.lastToolNames)
	require.True(t, cfg.SkillsEnabled, "a shared preset must not be mutated")
}

type imHistoryParentSessions struct{ collaborationSessions }

func (*imHistoryParentSessions) GetSession(_ context.Context, id string) (*types.Session, error) {
	return &types.Session{ID: id, TenantID: 7, UserID: "u", IMPlatform: "octo"}, nil
}

func TestIMHistoryWebAgentRejectsQueuedWorker(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	s.Bind(&imHistoryParentSessions{})
	_, err := s.run(ctx, collaboration.Work{
		Scope: collaboration.Scope{SessionID: "old", TenantID: 7, UserID: "u", ID: "parent"},
	})
	require.ErrorIs(t, err, collaboration.ErrScope)
}
