package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func attachWorkspaceWorker(t *testing.T, f *channelTestTurn) (*channelCollaborationTurn, context.Context) {
	t.Helper()
	registry := tools.NewToolRegistry()
	for _, name := range []string{tools.ToolReadFile, tools.ToolShellExec, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile, "deliver_artifact", "deliver_text_file", "mcp_write"} {
		registry.RegisterTool(&workspaceProbe{BaseTool: tools.NewBaseTool(name, "test", json.RawMessage(`{"type":"object"}`))})
	}
	require.NoError(t, f.service.attach(f.ctx, &agent.AgentEngine{}, registry, f.cfg, "parent", "message"))
	turn := f.service.channelTurn(f.scope)
	require.NotNil(t, turn)
	t.Cleanup(func() { turn.parent.End(false) })
	w := &collaboration.Work{Scope: f.scope, Member: collaboration.Member{Name: "research", SessionID: "child"}}
	b := &collaboration.Binding{Scope: f.scope, Child: w, Runtime: f.service.Runtime}
	worker, cancel := turn.workerContext(context.Background(), b, turn.workers["research"].sandboxKBs)
	t.Cleanup(cancel)
	return turn, worker
}

type workspaceProbe struct{ tools.BaseTool }

func (*workspaceProbe) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return nil, errors.New("unexpected tool execution")
}

func TestChannelWorkerSandboxScope(t *testing.T) {
	for _, tc := range []struct {
		name                   string
		shell, skills, project bool
		query                  string
		want                   []string
	}{
		{"none", false, false, false, "", nil},
		{"veto", true, true, true, "禁止使用沙箱", nil},
		{"skill veto", false, true, false, "不要使用技能", nil},
		{"skills", false, true, false, "", []string{tools.ToolReadFile, tools.ToolListSandboxFiles}},
		{"project", false, false, true, "", []string{tools.ToolReadFile, tools.ToolListSandboxFiles, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile}},
		{"shell", true, true, true, "", []string{tools.ToolReadFile, tools.ToolListSandboxFiles, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newChannelTestTurn(t)
			g := types.IMSandboxGrant{SessionID: "parent", TenantID: 7, ConfigID: "parent-pin", AllowFileDelivery: true, AllowShell: tc.shell, AllowSkills: tc.skills, AllowProject: tc.project, TurnBarrier: types.NewIMSandboxTurnBarrier(), Revalidate: func(context.Context) error { return nil }}
			if tc.name != "none" {
				f.ctx = types.WithIMSandboxGrant(f.ctx, g)
			}
			if tc.query != "" {
				f.ctx = types.WithCollaborationQuery(f.ctx, tc.query)
			}
			f.ctx = types.WithIMSandboxPolicy(f.ctx, "parent-policy")
			if tc.project {
				f.cfg.Collaboration.Members[0].KnowledgeBaseIDs = nil
				f.ctx = types.WithIMWorkspaceIdentity(f.ctx, types.IMWorkspaceIdentity{SessionID: "parent", TenantID: 7, Project: true, Delivery: true})
				f.ctx = (&IMProjectTurn{grant: g, source: func(context.Context) error { return errors.New("source revoked") }}).Apply(f.ctx)
			}
			turn, worker := attachWorkspaceWorker(t, f)
			member := turn.workers["research"]
			require.ElementsMatch(t, tc.want, member.tools)
			child, ok := types.IMSandboxGrantFromContext(worker)
			require.Equal(t, len(tc.want) > 0, ok)
			require.Nil(t, types.ChannelCollaborationFromContext(worker))
			require.Nil(t, worker.Value(channelTestSecret{}))
			if !ok {
				require.Empty(t, types.SharedSandboxSessionIDFromContext(worker))
				return
			}
			var saved delegatedConfig
			require.NoError(t, json.Unmarshal([]byte(member.snapshot), &saved))
			require.Equal(t, g.ConfigID, saved.Inherited.SandboxConfigID)
			require.False(t, child.AllowFileDelivery)
			require.Same(t, g.TurnBarrier, child.TurnBarrier)
			require.Equal(t, "parent", types.SharedSandboxSessionIDFromContext(worker))
			require.Equal(t, "parent-policy", types.IMSandboxPolicyFromContext(worker))
			sid, _ := types.SessionIDFromContext(worker)
			require.Equal(t, "child", sid)
			call, err := turn.sandboxCall(types.WithoutIMSandboxExecution(worker))
			require.NoError(t, err)
			sid, _ = types.SessionIDFromContext(call)
			require.Equal(t, "parent", sid)
			if tc.project {
				identity, ok := types.IMWorkspaceIdentityFromContext(call)
				require.True(t, ok && identity.Project && !identity.Delivery)
				require.Same(t, g.TurnBarrier, call.Value(activeIMProjectKey{}))
				require.EqualError(t, CheckIMProjectSources(call), "source revoked")
			}
			f.revoked.Store(true)
			require.ErrorIs(t, child.Revalidate(worker), types.ErrIMSandboxDenied)
		})
	}
}

type blockingSharedBackend struct {
	*imTestBackend
	entered chan struct{}
	release chan struct{}
	stopped atomic.Int32
	calls   atomic.Int32
}

func (b *blockingSharedBackend) WriteSessionWorkspaceFile(ctx context.Context, _, _ string, _ []byte) error {
	if b.calls.Add(1) > 1 {
		return nil
	}
	close(b.entered)
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-b.release:
		return nil
	}
}

func (b *blockingSharedBackend) StopIMSession(context.Context, string, string) error {
	b.stopped.Add(1)
	return nil
}

func TestChannelWorkerSandboxInFlightStop(t *testing.T) {
	for _, reason := range []string{"seal", "revoke", "cancel", "member-cancel", "member-deadline"} {
		t.Run(reason, func(t *testing.T) {
			f := newChannelTestTurn(t)
			db := newPinTestDB(t)
			require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
			require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "test", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
			require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "parent", "tenant_id": uint64(7)}).Error)
			pinner := NewSessionSandboxPinner(db)
			_, err := pinner.Pin(f.ctx, "parent", SandboxPin{ConfigID: "cfg", TenantID: 7})
			require.NoError(t, err)
			barrier := types.NewIMSandboxTurnBarrier()
			parent, cancel := context.WithCancel(types.WithSessionID(f.ctx, "parent"))
			defer cancel()
			f.ctx = types.WithIMSandboxGrant(parent, types.IMSandboxGrant{SessionID: "parent", TenantID: 7, AllowShell: true, AllowFileDelivery: true, ConfigID: "cfg", TurnBarrier: barrier, Revalidate: func(context.Context) error { return nil }})
			pin, err := validateIMSandboxPin(f.ctx, pinner, "parent", false)
			require.NoError(t, err)
			baseline, err := pin.fingerprint()
			require.NoError(t, err)
			turn, worker := attachWorkspaceWorker(t, f)
			backend := &blockingSharedBackend{imTestBackend: &imTestBackend{ensureFn: func(_ context.Context, sid string, _ bool) (string, error) {
				if sid != "parent" {
					return "", types.ErrIMSandboxDenied
				}
				return "pinned", nil
			}}, entered: make(chan struct{}), release: make(chan struct{})}
			guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: baseline}
			agents := &agentService{}
			registry := tools.NewToolRegistry()
			call, err := turn.sandboxCall(types.WithoutIMSandboxExecution(worker))
			require.NoError(t, err)
			setup := &agentSetupSandbox{service: agents, session: "parent", tenant: 7, config: "cfg", im: true, manager: guard}
			registerChannelSandbox(call, agents, setup, turn, turn.workers["research"], registry, &types.AgentConfig{SandboxConfigID: "cfg"})
			require.ElementsMatch(t, []string{tools.ToolReadFile, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile, tools.ToolListSandboxFiles}, registry.ListTools())
			tool, err := registry.GetTool(tools.ToolWriteSandboxFile)
			require.NoError(t, err)
			child, stopChild := context.WithCancel(worker)
			defer stopChild()
			if reason == "member-deadline" {
				var stop context.CancelFunc
				child, stop = context.WithTimeout(child, 500*time.Millisecond)
				defer stop()
			}
			run := func(worker context.Context) error {
				result, err := tool.Execute(types.WithoutIMSandboxExecution(worker), json.RawMessage(`{"path":"shared.md","content":"test"}`))
				if err == nil && !result.Success {
					return errors.New(result.Error)
				}
				return err
			}
			done := make(chan error, 1)
			go func() { done <- run(child) }()
			select {
			case <-backend.entered:
			case err := <-done:
				t.Fatalf("did not reach guarded write: %v", err)
			case <-time.After(4 * time.Second):
				t.Fatal("write never started")
			}
			switch reason {
			case "member-cancel", "member-deadline":
				if reason == "member-cancel" {
					stopChild()
				}
				select {
				case err := <-done:
					require.ErrorIs(t, err, child.Err())
				case <-time.After(3 * time.Second):
					t.Fatal("member waited for backend I/O")
				}
				require.Zero(t, backend.stopped.Load())
				require.Error(t, run(child))
				close(backend.release)
				require.NoError(t, run(worker))
				require.EqualValues(t, 2, backend.calls.Load())
				require.Zero(t, backend.stopped.Load())
				return
			case "seal":
				deadline, stop := context.WithTimeout(context.Background(), 2*time.Second)
				defer stop()
				require.NoError(t, barrier.SealAndStop(deadline))
			case "revoke":
				f.revoked.Store(true)
			case "cancel":
				cancel()
			}
			select {
			case err := <-done:
				require.Error(t, err)
			case <-time.After(4 * time.Second):
				t.Fatal("write not cancelled")
			}
			require.Eventually(t, func() bool { return backend.stopped.Load() > 0 }, 3*time.Second, 10*time.Millisecond)
			require.Error(t, run(worker))
		})
	}
}

func TestChannelWorkerFailureDetails(t *testing.T) {
	f := newChannelTestTurn(t)
	w := &collaboration.Work{Scope: f.scope, Member: collaboration.Member{SessionID: "child"}}
	b := &collaboration.Binding{Scope: f.scope, Child: w, Runtime: f.service.Runtime}
	saved := &delegatedConfig{Inherited: &inheritedAgentConfig{}}
	for _, tc := range []struct {
		want string
		data any
		err  error
	}{
		{"agent_qa_error: model unavailable", nil, errors.New("model unavailable: api_key=private")},
		{"event_error: rate limit exceeded", event.ErrorData{Error: "rate limit exceeded: Bearer private\npanic goroutine" + strings.Repeat("x", 500)}, nil},
		{"not_completed", nil, nil},
		{"empty_answer", event.AgentCompleteData{}, nil},
		{"completion_evidence_failed", event.AgentCompleteData{FinalAnswer: "answer", RequiresEvidence: true}, nil},
		{"suspended_not_allowed", event.AgentCompleteData{Suspended: &types.PromptSuspension{}}, nil},
		{"artifact_limit_exceeded", event.AgentCompleteData{SessionID: "child", Artifacts: make(types.MessageArtifacts, 6)}, nil},
	} {
		f.service.sessions = &collaborationSessions{run: func(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
			if tc.data == nil {
				return tc.err
			}
			kind := event.EventAgentComplete
			if _, ok := tc.data.(event.ErrorData); ok {
				kind = event.EventError
			}
			return bus.Emit(ctx, event.Event{Type: kind, Data: tc.data})
		}}
		_, err := f.service.executeChannelWorker(f.ctx, b, saved, nil)
		require.ErrorIs(t, err, errChannelWorker)
		require.Contains(t, err.Error(), tc.want)
		require.NotContains(t, err.Error(), "private")
		require.NotContains(t, err.Error(), "goroutine")
		require.Less(t, len(err.Error()), 180)
	}
}

type siblingWorkspace struct {
	mu   sync.Mutex
	data []byte
}

func (s *siblingWorkspace) StatSessionFile(_ context.Context, sid, p string) (*sandbox.RemoteStatEntry, error) {
	if sid != "parent" || p != "/workspace/shared.md" {
		return nil, errors.New("wrong session or path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Size: int64(len(s.data))}, nil
}

func (s *siblingWorkspace) ReadSessionFile(_ context.Context, sid, p string) ([]byte, error) {
	if sid != "parent" || p != "/workspace/shared.md" {
		return nil, errors.New("unexpected workspace")
	}
	s.mu.Lock()
	data := append([]byte(nil), s.data...)
	s.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	return data, nil
}

func (s *siblingWorkspace) WriteSessionWorkspaceFile(_ context.Context, sid, p string, data []byte) error {
	if sid != "parent" || p != "/workspace/shared.md" {
		return errors.New("wrong session or path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = data
	return nil
}

// Run the actual scheduler and session handoff. Replace the model and remote
// filesystem only; each member creates its own tool against the same store.
func TestScheduledSiblingsShareWorkspace(t *testing.T) {
	for _, im := range []bool{false, true} {
		t.Run(map[bool]string{false: "web", true: "im"}[im], func(t *testing.T) {
			f := newChannelTestTurn(t)
			s := f.service
			scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "message"}
			var turn *channelCollaborationTurn
			sink := &siblingWorkspace{data: []byte("base")}
			ready := make(chan string, 3)
			start := make(chan struct{})
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			s.Bind(&collaborationSessions{run: func(call context.Context, req *types.QARequest, bus *event.EventBus) error {
				b := collaboration.FromContext(call)
				ready <- req.Session.ID
				select {
				case <-start:
				case <-ctx.Done():
					return ctx.Err()
				}
				if b == nil || b.Child == nil || types.SharedSandboxSessionIDFromContext(call) != "parent" {
					return errors.New("missing parent binding")
				}
				call = tools.WithToolExecContext(call, &tools.ToolExecContext{SessionID: req.Session.ID})
				var tool types.Tool = tools.NewWriteSandboxFileTool(sink, 0)
				if im {
					tool = &delegatedSandboxTool{Tool: tool, turn: turn}
				}
				args, _ := json.Marshal(tools.WriteSandboxFileInput{Path: "shared.md", Mode: "append", Content: "|" + b.Child.Member.Name})
				result, err := tool.Execute(call, args)
				if err != nil {
					return err
				}
				if !result.Success {
					return errors.New(result.Error)
				}
				return bus.Emit(call, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "updated"}})
			}})
			if im {
				scope = f.scope
				f.ctx = types.WithIMSandboxGrant(f.ctx, types.IMSandboxGrant{SessionID: "parent", TenantID: 7, ConfigID: "parent-pin", AllowShell: true, Revalidate: func(context.Context) error { return nil }})
				f.cfg.Collaboration.Members = append(f.cfg.Collaboration.Members, types.CollaborationMember{Name: "third", Role: "third task"})
				turn, _ = attachWorkspaceWorker(t, f)
			} else {
				require.NoError(t, s.Runtime.Store.Ensure(f.webCtx, scope))
				snapshot, err := s.resolve(f.webCtx, "a", types.AssistantAccessReadOnly)
				require.NoError(t, err)
				var requests []collaboration.SpawnRequest
				for _, name := range []string{"research", "review", "third"} {
					requests = append(requests, collaboration.SpawnRequest{Key: name, Name: name, AgentID: "a", Config: snapshot, Query: "update " + name})
				}
				_, err = s.Runtime.SpawnBatch(f.webCtx, scope, requests)
				require.NoError(t, err)
			}
			s.Runtime.Tick(ctx)
			ids := map[string]bool{}
			for range 3 {
				select {
				case id := <-ready:
					ids[id] = true
				case <-ctx.Done():
					t.Fatalf("only %d workers arrived", len(ids))
				}
			}
			close(start)
			require.Len(t, ids, 3)
			require.NotContains(t, ids, "parent")
			require.Eventually(t, func() bool {
				g, err := s.Runtime.Store.Read(ctx, scope)
				return err == nil && len(g.Events) == 3
			}, 5*time.Second, 10*time.Millisecond)
			g, err := s.Runtime.Store.Read(ctx, scope)
			require.NoError(t, err)
			for _, m := range g.Members {
				require.Equal(t, "succeeded", m.Runs[0].State, m.Runs[0].Result.Error)
			}
			sink.mu.Lock()
			defer sink.mu.Unlock()
			require.ElementsMatch(t, []string{"base", "research", "review", "third"}, strings.Split(string(sink.data), "|"))
		})
	}
}

func TestChannelWorkerProjectCommittedByParent(t *testing.T) {
	f := newIMWorkspaceTestFixture(t)
	actor := f.addActor(t, imWorkspaceActorSpec{Subject: "alice", ConversationID: "group-project", ProjectOnly: true})
	pinner := NewSessionSandboxPinner(f.db)
	require.NoError(t, pinner.recordOwner(actor.ctx, actor.session, 7))
	pin, err := pinner.Read(actor.ctx, actor.session)
	require.NoError(t, err)
	validated, err := validateIMSandboxPin(actor.ctx, pinner, actor.session, false)
	require.NoError(t, err)
	parent, err := validated.withBaseline(actor.ctx)
	require.NoError(t, err)
	fingerprint, err := validated.fingerprint()
	require.NoError(t, err)
	backend := &projectTurnTestContainer{imProjectBackend: &imProjectBackend{imTestBackend: &imTestBackend{}}}
	backend.ensureFn = func(context.Context, string, bool) (string, error) { return "pinned", nil }
	backend.stopFn = func(context.Context, string, string) error { backend.body = ""; return nil }
	backend.inspectFn = func(context.Context, string, string) (sandbox.IMProjectSnapshot, error) {
		size := int64(len(backend.body))
		return sandbox.IMProjectSnapshot{Present: true, TotalBytes: size, Files: []sandbox.IMProjectFile{{Path: "report.md", Size: size, SHA256: digestOf(backend.body)}}}, nil
	}
	backend.readFn = func(context.Context, string, string, string, string, int64, int64) ([]byte, error) {
		return []byte(backend.body), nil
	}
	guard := &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: fingerprint}
	manager := &IMProjectTurnManager{db: f.db, files: f.files, pinner: pinner}
	project, err := manager.beginGuarded(parent, IMProjectTurnStart{TurnID: "shared-project", Fence: workingFence}, guard, validated.grant, pin)
	require.NoError(t, err)
	parent = project.Apply(parent)
	scope := collaboration.Scope{TenantID: 7, SessionID: actor.session}
	capability := &types.ChannelCollaboration{Reauthorize: func(context.Context) error { return nil }}
	grant, snapshot := admittedWorkerSandbox(parent, capability, scope)
	require.NotNil(t, grant)
	principal, _ := types.PrincipalFromContext(parent)
	turn := &channelCollaborationTurn{parentSandboxGrant: grant, parentSandboxCtx: snapshot, principal: principal, live: context.Background()}
	binding := &collaboration.Binding{Scope: scope, Child: &collaboration.Work{Scope: scope, Member: collaboration.Member{SessionID: "worker"}}}
	worker, cancel := turn.workerContext(context.Background(), binding, []string{"kb"})
	defer cancel()
	worker = types.WithoutIMSandboxExecution(worker)
	call, err := turn.sandboxCall(worker)
	require.NoError(t, err)
	agents := &agentService{}
	setup := &agentSetupSandbox{service: agents, session: actor.session, tenant: 7, config: grant.ConfigID, im: true, manager: guard}
	registry := tools.NewToolRegistry()
	member := channelWorkerGrant{tools: []string{tools.ToolReadFile, tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile}}
	registerChannelSandbox(call, agents, setup, turn, member, registry, &types.AgentConfig{SandboxConfigID: grant.ConfigID})
	require.ElementsMatch(t, member.tools, registry.ListTools())
	exec := func(name, args string) *types.ToolResult {
		t.Helper()
		tool, err := registry.GetTool(name)
		require.NoError(t, err)
		result, err := tool.Execute(worker, json.RawMessage(args))
		require.NoError(t, err)
		return result
	}
	first := exec(tools.ToolWriteSandboxFile, `{"path":"project/report.md","content":"first"}`)
	require.True(t, first.Success, first.Error)
	require.Empty(t, first.OutputFiles)
	read := exec(tools.ToolReadFile, `{"path":"project/report.md"}`)
	require.True(t, read.Success, read.Error)
	require.Equal(t, digestOf("first"), read.Data["sha256"])
	args := `{"path":"project/report.md","expected_sha256":"` + digestOf("first") + `","edits":[{"old_string":"first","new_string":"final"}]}`
	edited := exec(tools.ToolEditSandboxFile, args)
	require.True(t, edited.Success, edited.Error)
	require.Contains(t, exec(tools.ToolEditSandboxFile, args).Error, digestOf("final"))
	manifest, changed, err := project.Finish(parent)
	require.NoError(t, err)
	require.True(t, changed)
	require.Len(t, manifest.Files, 1)
	for _, file := range manifest.Files {
		require.Equal(t, digestOf("final"), file.SHA256)
	}
	require.Empty(t, backend.body)
	_, err = turn.sandboxCall(worker)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
}

type sharedOriginalReader struct{ testAgentOriginalReader }

func (sharedOriginalReader) Read(_ context.Context, k *types.Knowledge, _ int, _ io.Writer) (types.KnowledgeOriginalRef, error) {
	return types.KnowledgeOriginalRef{TenantID: k.TenantID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, ResourceID: "resource", PolicyRevision: "rev", SourceSHA256: "digest", SHA256: "digest", Size: 1}, nil
}

func TestChannelCollaborationNarrowOriginalScope(t *testing.T) {
	f := newChannelTestTurn(t)
	f.ctx = types.WithIMSandboxGrant(f.ctx, types.IMSandboxGrant{SessionID: "parent", TenantID: 7, ConfigID: "parent-pin", AllowShell: true, Revalidate: func(context.Context) error { return nil }})
	f.ctx = types.WithIMOriginals(f.ctx, "rev")
	f.ctx = types.WithIMOriginalCheck(f.ctx, func(context.Context, string, string, string) (string, error) { return "digest", nil })
	f.ctx = types.WithKnowledgeOriginals(f.ctx, sharedOriginalReader{})
	f.cfg.Collaboration.Members = append(f.cfg.Collaboration.Members, types.CollaborationMember{Name: "full", Role: "all targets"})
	turn, restricted := attachWorkspaceWorker(t, f)
	require.Empty(t, turn.workers["research"].tools)
	require.Contains(t, turn.workers["full"].tools, tools.ToolReadFile)
	_, err := turn.sandboxCall(restricted)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	catalog := types.OriginalCatalog(f.ctx)
	handle, ref, err := catalog.Select(f.ctx, 0, func(context.Context) (*types.Knowledge, error) {
		return &types.Knowledge{TenantID: 7, ID: "doc", KnowledgeBaseID: "other"}, nil
	})
	require.NoError(t, err)
	require.NoError(t, types.RegisterOriginalInput(f.ctx, handle, ref))
	_, err = turn.sandboxCall(restricted)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	b := &collaboration.Binding{Scope: f.scope, Runtime: f.service.Runtime, Child: &collaboration.Work{Scope: f.scope, Member: collaboration.Member{Name: "full", SessionID: "full-worker"}}}
	full, stop := turn.workerContext(t.Context(), b, []string{"kb", "other"})
	defer stop()
	_, err = turn.sandboxCall(full)
	require.NoError(t, err)
	_, err = turn.sandboxCall(types.WithIMKnowledgeScope(full, []string{"other"}))
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
}

type sharedLayoutManager struct{ capableManager }

func (m *sharedLayoutManager) SessionWorkspaceLayout(_ context.Context, id string) (sandbox.WorkspaceLayout, error) {
	return sandbox.UserWorkspaceLayout(id)
}

type sharedLayoutStore struct {
	stubSessionFileStore
	parent string
	root   string
	body   []byte
}

func (s *sharedLayoutStore) SessionWorkspaceLayout(_ context.Context, id string) (sandbox.WorkspaceLayout, error) {
	return sandbox.UserWorkspaceLayout(id)
}

func (s *sharedLayoutStore) ListSessionFiles(_ context.Context, id, dir string) ([]sandbox.RemoteDirEntry, error) {
	if id != s.parent || dir != s.root {
		return nil, errors.New("wrong listing")
	}
	return []sandbox.RemoteDirEntry{{Path: s.root + "/shared.md", Type: sandbox.RemoteEntryFile}}, nil
}

func (s *sharedLayoutStore) StatSessionFile(_ context.Context, id, file string) (*sandbox.RemoteStatEntry, error) {
	if id != s.parent || file != s.root+"/shared.md" {
		return nil, errors.New("wrong stat")
	}
	return &sandbox.RemoteStatEntry{Path: file, Size: int64(len(s.body)), Type: sandbox.RemoteEntryFile}, nil
}

func (s *sharedLayoutStore) ReadSessionFile(ctx context.Context, id, file string) ([]byte, error) {
	_, err := s.StatSessionFile(ctx, id, file)
	return s.body, err
}

func (s *sharedLayoutStore) WriteSessionWorkspaceFile(ctx context.Context, id, file string, data []byte) error {
	if _, err := s.StatSessionFile(ctx, id, file); err != nil {
		return err
	}
	s.body = data
	return nil
}

func TestCreateAgentEngineSharedSandboxLayout(t *testing.T) {
	const parent = "0f8fad5b-d9cb-469f-a165-70867728950e"
	const child = "7c9e6679-7425-40de-944b-e07fc1f90ae7"
	layout, err := sandbox.UserWorkspaceLayout(parent)
	require.NoError(t, err)
	other, err := sandbox.UserWorkspaceLayout(child)
	require.NoError(t, err)
	s, _, _, ctx := collaborationService(t)
	ctx = types.WithSharedSandboxSessionID(types.WithSessionID(ctx, child), parent)
	files := &sharedLayoutStore{parent: parent, root: layout.Root}
	mgr := &sharedLayoutManager{capableManager: capableManager{typ: sandbox.SandboxTypeDocker, files: files}}
	svc := &agentService{sandboxResolver: stubSandboxResolver{mgr: mgr}}
	model := &fakeAgentChatModel{}
	cfg := &types.AgentConfig{SandboxConfigID: "remote"}
	engine, err := svc.CreateAgentEngine(ctx, cfg, model, nil, nil, child, "message")
	require.NoError(t, err)
	_, err = engine.Execute(ctx, child, "message", "hello", nil)
	require.NoError(t, err)
	require.Contains(t, model.lastSystemPrompt, "Session workspace: "+layout.Root)
	require.NotContains(t, model.lastSystemPrompt, other.Root)
	require.Contains(t, model.lastToolDescriptions[tools.ToolListSandboxFiles], layout.Root)
	registry := tools.NewToolRegistry()
	svc.registerSandboxFileTools(ctx, registry, parent, cfg, tools.HostApprovals{})
	registry.RegisterTool(tools.NewShellExecAsyncTool(nil, nil, nil))
	binding := &collaboration.Binding{Scope: collaboration.Scope{TenantID: 7, SessionID: parent, UserID: "u"}, Runtime: s.Runtime, Child: &collaboration.Work{Member: collaboration.Member{SessionID: child, ConfigJSON: `{"shared_sandbox":true}`}}}
	require.NoError(t, s.attach(collaboration.WithBinding(ctx, binding), &agent.AgentEngine{}, registry, cfg, child, "message"))
	require.NotContains(t, registry.ListTools(), tools.ToolShellExecAsync)
	registry.BindSession(parent)
	ctx = tools.WithToolExecContext(ctx, &tools.ToolExecContext{SessionID: child})
	for _, tc := range []struct{ name, args string }{
		{tools.ToolWriteSandboxFile, `{"path":"shared.md","content":"one"}`},
		{tools.ToolListSandboxFiles, `{"path":"."}`},
		{tools.ToolReadFile, `{"path":"shared.md"}`},
	} {
		tool, err := registry.GetTool(tc.name)
		require.NoError(t, err)
		require.Contains(t, string(tool.Parameters()), layout.Root)
		if tc.name == tools.ToolListSandboxFiles {
			require.IsType(t, &tools.ListSandboxFilesTool{}, tool)
		}
		result, err := tool.Execute(ctx, json.RawMessage(tc.args))
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.Contains(t, result.Output, layout.Root)
	}
	sid, _ := types.SessionIDFromContext(ctx)
	require.Equal(t, child, sid)
}

func (b *blockingSharedBackend) WriteSessionWorkspaceFileIfMatch(ctx context.Context, id, file string, data []byte, previous string) error {
	if previous != "" {
		return sandbox.ErrSandboxFileConflict
	}
	return b.WriteSessionWorkspaceFile(ctx, id, file, data)
}

func (s *sharedLayoutStore) WriteSessionWorkspaceFileIfMatch(ctx context.Context, id, file string, data []byte, previous string) error {
	if previous != "" && previous != digestOf(string(s.body)) {
		return sandbox.ErrSandboxFileConflict
	}
	return s.WriteSessionWorkspaceFile(ctx, id, file, data)
}

func (s *siblingWorkspace) WriteSessionWorkspaceFileIfMatch(_ context.Context, sid, file string, data []byte, previous string) error {
	if sid != "parent" || file != "/workspace/shared.md" {
		return errors.New("wrong session or path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if previous != digestOf(string(s.data)) {
		return sandbox.ErrSandboxFileConflict
	}
	s.data = data
	return nil
}

// The real guard, pin, barrier and registry surround this synthetic container.
type sharedIOBackend struct {
	*imTestBackend
	body          string
	stops         int
	projectWrites int
}

func (b *sharedIOBackend) StopIMSession(context.Context, string, string) error { b.stops++; return nil }
func (b *sharedIOBackend) ReadWorkingProjectFile(context.Context, string, string, int64) ([]byte, error) {
	return []byte(b.body), nil
}

func (b *sharedIOBackend) WriteWorkingProjectFile(context.Context, string, string, []byte, string) error {
	b.projectWrites++
	return nil
}

func (b *sharedIOBackend) WriteSessionWorkspaceFileIfMatch(_ context.Context, sid, file string, data []byte, expected string) error {
	if sid != "parent" || file != "/workspace/draft.md" {
		return types.ErrIMSandboxDenied
	}
	if digestOf(b.body) != expected {
		return sandbox.ErrSandboxFileConflict
	}
	b.body = string(data)
	return nil
}

func (b *sharedIOBackend) ListIMSessionFiles(_ context.Context, sid, dir string) ([]sandbox.RemoteDirEntry, error) {
	if sid != "parent" || dir != "/workspace" {
		return nil, types.ErrIMSandboxDenied
	}
	return []sandbox.RemoteDirEntry{{Path: "/workspace/draft.md", Name: "draft.md", Type: sandbox.RemoteEntryFile, Size: int64(len(b.body))}}, nil
}

func (b *sharedIOBackend) StatSessionFile(_ context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	if sid != "parent" || file != "/workspace/draft.md" {
		return nil, types.ErrIMSandboxDenied
	}
	return &sandbox.RemoteStatEntry{Path: file, Type: sandbox.RemoteEntryFile, Size: int64(len(b.body))}, nil
}

func (b *sharedIOBackend) ReadSessionFileBounded(ctx context.Context, sid, file string, _ int64) ([]byte, error) {
	if _, err := b.StatSessionFile(ctx, sid, file); err != nil {
		return nil, err
	}
	return []byte(b.body), nil
}

func newSharedIOGuard(t *testing.T, project bool) (*channelTestTurn, *imGuardedSandbox, *sharedIOBackend) {
	t.Helper()
	f := newChannelTestTurn(t)
	db := newPinTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSandboxConfigEntity{}))
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "cfg", TenantID: 7, Name: "test", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
	require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "parent", "tenant_id": uint64(7)}).Error)
	pinner := NewSessionSandboxPinner(db)
	_, err := pinner.Pin(f.ctx, "parent", SandboxPin{ConfigID: "cfg", TenantID: 7})
	require.NoError(t, err)
	grant := types.IMSandboxGrant{SessionID: "parent", TenantID: 7, AllowShell: true, AllowProject: project, ConfigID: "cfg", TurnBarrier: types.NewIMSandboxTurnBarrier(), Revalidate: func(context.Context) error { return nil }}
	f.ctx = types.WithIMSandboxGrant(types.WithSessionID(f.ctx, "parent"), grant)
	if project {
		f.ctx = context.WithValue(f.ctx, activeIMProjectKey{}, grant.TurnBarrier)
	}
	pin, err := validateIMSandboxPin(f.ctx, pinner, "parent", false)
	require.NoError(t, err)
	baseline, err := pin.fingerprint()
	require.NoError(t, err)
	backend := &sharedIOBackend{imTestBackend: &imTestBackend{ensureFn: func(context.Context, string, bool) (string, error) { return "container", nil }}, body: "before"}
	return f, &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: baseline}, backend
}

func TestIMSandboxGuardConditionalWrite(t *testing.T) {
	f, guard, backend := newSharedIOGuard(t, false)
	old := digestOf(backend.body)
	backend.ensureFn = func(context.Context, string, bool) (string, error) {
		backend.body = "changed by lead"
		return "container", nil
	}
	write := func(expected string) error {
		return guard.WriteSessionWorkspaceFileIfMatch(f.ctx, "parent", "/workspace/draft.md", []byte("updated"), expected)
	}
	require.ErrorIs(t, write(old), sandbox.ErrSandboxFileConflict)
	require.Equal(t, "changed by lead", backend.body)
	require.NoError(t, write(digestOf(backend.body)))
	require.Equal(t, "updated", backend.body)
	require.Zero(t, backend.stops)
	guard.backend = backend.imTestBackend
	require.ErrorIs(t, write(old), sandbox.ErrSandboxCASUnsupported)
}

func TestIMSandboxCancelDuringEnsureBlocksWrites(t *testing.T) {
	for _, op := range []string{"project", "single", "batch", "cas"} {
		t.Run(op, func(t *testing.T) {
			f, guard, backend := newSharedIOGuard(t, op == "project")
			child, cancel := context.WithCancel(f.ctx)
			defer cancel()
			call := types.WithSharedSandboxCaller(types.WithSharedSandboxSessionID(f.ctx, "parent"), child)
			entered, release := make(chan struct{}), make(chan struct{})
			backend.ensureFn = func(context.Context, string, bool) (string, error) {
				close(entered)
				<-release
				return "container", nil
			}
			done := make(chan error, 1)
			go func() {
				switch op {
				case "project":
					done <- guard.WriteWorkingProjectFile(call, "parent", "/workspace/project/report.md", []byte("new"), "")
				case "single":
					done <- guard.WriteSessionWorkspaceFile(call, "parent", "/workspace/draft.md", []byte("new"))
				case "batch":
					done <- guard.WriteSessionWorkspaceFiles(call, "parent", []sandbox.SessionWorkspaceFile{{Path: "/workspace/draft.md"}})
				case "cas":
					done <- guard.WriteSessionWorkspaceFileIfMatch(call, "parent", "/workspace/draft.md", []byte("new"), digestOf("before"))
				}
			}()
			select {
			case <-entered:
			case err := <-done:
				t.Fatalf("ensure not reached: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("ensure not reached")
			}
			cancel()
			close(release)
			require.ErrorIs(t, <-done, context.Canceled)
			require.Zero(t, backend.projectWrites)
			require.Zero(t, backend.stops)
			require.Equal(t, "before", backend.body)
		})
	}
}

func TestSharedSandboxListingAndPagedRead(t *testing.T) {
	f, guard, backend := newSharedIOGuard(t, false)
	turn, worker := attachWorkspaceWorker(t, f)
	member := turn.workers["research"]
	require.Contains(t, member.tools, tools.ToolListSandboxFiles)
	require.NotContains(t, member.tools, tools.ToolShellExec)
	call, err := turn.sandboxCall(worker)
	require.NoError(t, err)
	agents := &agentService{}
	setup := &agentSetupSandbox{service: agents, session: "parent", tenant: 7, config: "cfg", im: true, manager: guard}
	registry := tools.NewToolRegistry()
	registerChannelSandbox(call, agents, setup, turn, member, registry, &types.AgentConfig{SandboxConfigID: "cfg"})
	require.NotContains(t, registry.ListTools(), tools.ToolShellExec)
	listing, err := registry.ExecuteTool(worker, tools.ToolListSandboxFiles, []byte(`{"path":"/workspace"}`))
	require.NoError(t, err)
	require.True(t, listing.Success, listing.Error)
	require.Contains(t, listing.Output, "draft.md")
	var lines strings.Builder
	for i := range 300 {
		fmt.Fprintf(&lines, "line-%03d some text 测试\n", i)
	}
	backend.body = lines.String()
	const budget = 1024
	registry.SetMaxToolOutputSize(budget)
	var all strings.Builder
	offset := 1
	for page := 0; page < 301; page++ {
		args, _ := json.Marshal(tools.ReadFileInput{Path: "draft.md", Offset: offset})
		result, err := registry.ExecuteTool(worker, tools.ToolReadFile, args)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		require.LessOrEqual(t, utf8.RuneCountInString(result.Output), budget)
		_, text, ok := strings.Cut(result.Output, "```\n")
		require.True(t, ok)
		text, _, ok = strings.Cut(text, "```\n")
		require.True(t, ok)
		all.WriteString(text)
		next, more := result.Data["next_offset"].(int)
		if !more {
			break
		}
		require.Greater(t, next, offset)
		offset = next
	}
	require.Greater(t, offset, 1)
	require.Equal(t, backend.body, all.String())
}

type leaseCheckModel struct {
	fakeAgentChatModel
	inspect func(context.Context) error
}

func (m *leaseCheckModel) ChatStream(ctx context.Context, messages []chat.Message, opts *chat.ChatOptions) (<-chan types.StreamResponse, error) {
	if err := m.inspect(ctx); err != nil {
		return nil, err
	}
	return m.fakeAgentChatModel.ChatStream(ctx, messages, opts)
}

func TestAgentQASharedSandboxHoldsParentLease(t *testing.T) {
	s, agents, _, ctx := collaborationService(t)
	_, mgr, _ := newOperationRequestManager(t)
	gate := NewSessionBusyGate()
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: "parent", ID: "turn"}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	agents.agent.Config.ModelID = "fake"
	agents.agent.Config.KBSelectionMode = "none"
	agents.agent.Config.WebSearchProviderID = "unused"
	cfg := &config.Config{}
	var observed atomic.Bool
	model := &leaseCheckModel{inspect: func(call context.Context) error {
		child, _ := types.SessionIDFromContext(call)
		active, err := mgr.HasActiveTurn(ctx, scope.SessionID)
		if err != nil || !active || child == "" || child == scope.SessionID {
			return errors.New("wrong lease or transcript identity")
		}
		if active, err = mgr.HasActiveTurn(ctx, child); err != nil || active {
			return errors.New("child incorrectly holds sandbox lease")
		}
		if unlock, err := mgr.TryLockRewind(ctx, scope.SessionID); !errors.Is(err, sandbox.ErrSessionTurnActive) {
			if unlock != nil {
				unlock()
			}
			return errors.New("sandbox rewind was not fenced")
		}
		if unlock, err := gate.TryLockRewind(scope.SessionID); !errors.Is(err, ErrRewindSourceBusy) {
			if unlock != nil {
				unlock()
			}
			return errors.New("local rewind was not fenced")
		}
		observed.Store(true)
		return nil
	}}
	service := &sessionService{cfg: cfg, modelService: imQAModelService{model: model}, messageRepo: &historyRepo{}, agentService: &agentService{cfg: cfg, collaboration: s}, sandboxMgr: mgr, busyGate: gate}
	completed := make(chan error, 1)
	s.Bind(&collaborationSessions{run: func(call context.Context, req *types.QARequest, bus *event.EventBus) (err error) {
		req.Session.Kind = types.SessionKindAgentDelegated
		err = service.AgentQA(call, req, bus)
		completed <- err
		return err
	}})
	snapshot, err := s.resolve(ctx, "a", types.AssistantAccessReadOnly)
	require.NoError(t, err)
	_, err = s.Runtime.Spawn(ctx, scope, "worker", "writer", "a", snapshot, "summarize notes")
	require.NoError(t, err)
	s.Runtime.Tick(ctx)
	require.Eventually(t, func() bool {
		g, err := s.Runtime.Store.Read(ctx, scope)
		return err == nil && len(g.Events) > 0
	}, 10*time.Second, 10*time.Millisecond)
	g, err := s.Runtime.Store.Read(ctx, scope)
	require.NoError(t, err)
	require.Equal(t, "succeeded", g.Members[0].Runs[0].State, g.Members[0].Runs[0].Result.Error)
	require.NoError(t, <-completed)
	require.True(t, observed.Load())
	active, err := mgr.HasActiveTurn(ctx, scope.SessionID)
	require.NoError(t, err)
	require.False(t, active)
}

func TestChannelCollaborationProjectRequiresFullScope(t *testing.T) {
	for _, source := range []string{"grant", "identity", "active"} {
		t.Run(source, func(t *testing.T) {
			f := newChannelTestTurn(t)
			grant := types.IMSandboxGrant{TenantID: 7, SessionID: "parent", ConfigID: "parent-pin", AllowShell: true, AllowProject: source == "grant", TurnBarrier: types.NewIMSandboxTurnBarrier(), Revalidate: func(context.Context) error { return nil }}
			f.ctx = types.WithIMSandboxGrant(f.ctx, grant)
			if source != "active" {
				f.ctx = types.WithIMWorkspaceIdentity(f.ctx, types.IMWorkspaceIdentity{TenantID: 7, SessionID: "parent", Project: source == "identity"})
			}
			if source == "active" {
				f.ctx = context.WithValue(f.ctx, activeIMProjectKey{}, grant.TurnBarrier)
			}
			f.cfg.Collaboration.Members = append(f.cfg.Collaboration.Members, types.CollaborationMember{Name: "full", Role: "all targets"})
			turn, worker := attachWorkspaceWorker(t, f)
			require.Empty(t, turn.workers["research"].tools)
			full := turn.workers["full"]
			require.Contains(t, full.tools, tools.ToolWriteSandboxFile)
			require.ErrorIs(t, turn.checkWorkerInputs(worker, full), types.ErrIMSandboxDenied)
			_, err := turn.sandboxCall(worker)
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			b := &collaboration.Binding{Scope: f.scope, Runtime: f.service.Runtime, Child: &collaboration.Work{Scope: f.scope, Member: collaboration.Member{Name: "full", SessionID: "full-worker"}}}
			all, cancel := turn.workerContext(t.Context(), b, full.sandboxKBs)
			defer cancel()
			_, err = turn.sandboxCall(all)
			require.NoError(t, err)
		})
	}
}
