package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/background"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const webSID = "web-session"

type (
	webTestStore   interface{ sandbox.SessionFileStore }
	webTestManager struct {
		sandbox.Manager
		webTestStore
		beforeWrite                           func(string, string)
		duringExec                            func()
		destroyErr                            error
		turnErr                               error
		probeErr                              error
		probes                                int
		output                                string
		files                                 map[string]string
		starts, writes, stops, reads, markers int
		running, chat                         bool
		kind                                  sandbox.SandboxType
	}
)

func (m *webTestManager) GetType() sandbox.SandboxType { return m.kind }
func (m *webTestManager) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	return m, nil
}
func (m *webTestManager) SessionShellExecutor() sandbox.SessionShellExecutor { return m }
func (m *webTestManager) SessionFileStore() sandbox.SessionFileStore         { return m }
func (m *webTestManager) ExecShellCommand(_ context.Context, _, cmd, _ string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	if !m.running {
		m.starts++
		m.running = true
	}
	if strings.Contains(cmd, webUnlinkAliasProgram) {
		args := strings.Fields(strings.Split(cmd, webUnlinkAliasProgram)[1])
		name, err := base64.StdEncoding.DecodeString(args[1])
		file := "/workspace/project/" + string(name)
		if err != nil || digestOf(m.files[file]) != args[2] {
			return &sandbox.ExecuteResult{ExitCode: 1}, nil
		}
		delete(m.files, file)
		return &sandbox.ExecuteResult{Stdout: "removed"}, nil
	}
	if m.duringExec != nil && cmd != "true" {
		m.duringExec()
	}
	if cmd == "inspect" {
		return &sandbox.ExecuteResult{Stdout: m.files["/workspace/fresh.md"] + "/" + m.files["/workspace/notes.md"]}, nil
	}
	if strings.Contains(cmd, "cat /workspace/data.txt > /workspace/summary.txt") {
		m.files["/workspace/summary.txt"] = m.files["/workspace/data.txt"]
		m.files["/workspace/output/result"] = "temporary"
	}
	return &sandbox.ExecuteResult{}, nil
}

func (m *webTestManager) WriteSessionWorkspaceFileIfMatch(_ context.Context, _, file string, data []byte, expected string) error {
	if m.beforeWrite != nil {
		m.beforeWrite(file, expected)
	}
	old, exists := m.files[file]
	if expected == sandbox.AtomicCreateOnly {
		if exists {
			return sandbox.ErrSandboxFileConflict
		}
	} else if expected != "" && (!exists || digestOf(old) != expected) {
		return sandbox.ErrSandboxFileConflict
	}
	if file == "/workspace/.octo-workspace-scope" {
		m.markers++
	} else {
		m.writes++
	}
	if !m.running {
		m.starts++
		m.running = true
	}
	m.files[file] = string(data)
	return nil
}

func (m *webTestManager) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	layout := sandbox.RemoteWorkspaceLayout()
	if m.output != "" {
		layout.OutputDir = m.output
	}
	return layout, nil
}

func (m *webTestManager) StatSessionFile(_ context.Context, _, file string) (*sandbox.RemoteStatEntry, error) {
	data, ok := m.files[file]
	if !ok {
		return nil, &sandbox.RemoteError{Kind: sandbox.RemoteErrorKindNotFound}
	}
	return &sandbox.RemoteStatEntry{Type: sandbox.RemoteEntryFile, Path: file, Size: int64(len(data))}, nil
}

func (m *webTestManager) ListSessionFiles(context.Context, string, string) ([]sandbox.RemoteDirEntry, error) {
	m.reads++
	var out []sandbox.RemoteDirEntry
	for name, s := range m.files {
		if name == "/workspace/oversize" {
			out = append(out, sandbox.RemoteDirEntry{Path: name, Type: sandbox.RemoteEntryFile, Size: sandbox.IMMaxProjectFileBytes + 1})
			continue
		}
		out = append(out, sandbox.RemoteDirEntry{Path: name, Type: sandbox.RemoteEntryFile, Size: int64(len(s))})
	}
	return out, nil
}

func (m *webTestManager) ReadSessionFile(_ context.Context, _, file string) ([]byte, error) {
	data, ok := m.files[file]
	if !ok {
		return nil, &sandbox.RemoteError{Kind: sandbox.RemoteErrorKindNotFound}
	}
	return []byte(data), nil
}

func (m *webTestManager) ReadSessionFileBounded(_ context.Context, _, file string, n int64) ([]byte, error) {
	m.reads++
	if int64(len(m.files[file])) > n {
		return nil, ErrWorkspaceUnavailable
	}
	return []byte(m.files[file]), nil
}

func webToolsFixture(t *testing.T) (context.Context, *agentService, *webTestManager, *webWorkspaceTools) {
	db, ctx, files, _ := workspaceAccessFixture(t)
	mgr := &webTestManager{files: map[string]string{}, kind: sandbox.SandboxTypeDocker}
	s := &agentService{db: db, fileService: files, sandboxResolver: mgr, sandboxPinner: NewSessionSandboxPinner(db)}
	w := s.webTools(ctx, webSID, &types.AgentConfig{}, mgr)
	require.NotNil(t, w)
	require.NotNil(t, w.ws)
	// Each fixture owns a separate DB but uses the same session ID. Drop
	// retained recovery state only when this fixture is torn down.
	t.Cleanup(func() {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		require.NoError(t, w.clearRecovery(context.WithoutCancel(ctx), l))
		require.Zero(t, l.active)
		l.unsaved, l.owned, l.retry = false, false, false
		l.pendingProvision = nil
		l.staleAliases = nil
		l.tainted = false
	})
	return ctx, s, mgr, w
}

func webTool(ctx context.Context, t *testing.T, tool types.Tool, args string) *types.ToolResult {
	t.Helper()
	start := time.Now()
	result, err := tool.Execute(ctx, []byte(args))
	t.Logf("%s %s", tool.Name(), time.Since(start))
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	return result
}

func TestWebWorkspaceZeroDocker(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	registry := func() *tools.ToolRegistry {
		r := tools.NewToolRegistry()
		cfg := &types.AgentConfig{SkillsEnabled: true, SandboxConfigID: "cfg"}
		s.registerSandboxShellIfAllowed(ctx, r, webSID, cfg, tools.HostApprovals{})
		s.registerSandboxFileTools(ctx, r, webSID, cfg, tools.HostApprovals{})
		return r
	}
	tool := func(r *tools.ToolRegistry, name string) types.Tool {
		v, e := r.GetTool(name)
		require.NoError(t, e)
		return v
	}
	r := registry()
	webTool(ctx, t, tool(r, tools.ToolWriteSandboxFile), `{"path":"/workspace/notes.md","content":"one"}`)
	r = registry()
	webTool(ctx, t, tool(r, tools.ToolEditSandboxFile), `{"path":"/workspace/notes.md","expected_sha256":"`+digestOf("one")+`","edits":[{"old_string":"one","new_string":"two"}]}`)
	list := tool(r, tools.ToolListSandboxFiles)
	require.Contains(t, webTool(ctx, t, list, `{"path":"/workspace"}`).Output, "/workspace/notes.md")
	versions := webTool(ctx, t, list, `{"path":"notes.md","include_versions":true}`).Data["versions"].([]sandbox.IMWorkspaceVersion)
	require.Len(t, versions, 2)
	reader := tool(r, tools.ToolReadFile)
	read := webTool(ctx, t, reader, fmt.Sprintf(`{"path":"notes.md","workspace_revision":%q}`, versions[1].RevisionID))
	require.Equal(t, digestOf("one"), read.Data["sha256"])
	require.Equal(t, digestOf("two"), webTool(ctx, t, reader, `{"path":"notes.md"}`).Data["sha256"])
	require.Zero(t, m.starts+m.reads+m.writes+m.markers)
}

func TestWebWorkspaceChildCAS(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	const file = "/workspace/notes.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	child := collaboration.WithBinding(types.WithSharedSandboxSessionID(ctx, webSID), &collaboration.Binding{
		Scope: collaboration.Scope{TenantID: 7, UserID: "operator", SessionID: webSID}, Child: &collaboration.Work{},
	})
	member := collaboration.FromContext(child).Child
	member.Member.SessionID = "child"
	member.Member.ConfigJSON = `{"parent_agent_id":"agent"}`
	child = types.WithSessionID(child, "child")
	worker := s.webTools(child, webSID, &types.AgentConfig{}, m)
	require.NotNil(t, worker.ws)
	results := make(chan error, 2)
	for _, body := range []string{"first", "second"} {
		go func() {
			results <- worker.WriteSessionWorkspaceFileIfMatch(child, webSID, file, []byte(body), digestOf("base"))
		}()
	}
	a, b := <-results, <-results
	if a != nil {
		a, b = b, a
	}
	require.NoError(t, a)
	require.ErrorIs(t, b, sandbox.ErrSandboxFileConflict)
	current, err := worker.ReadSessionFile(child, webSID, file)
	require.NoError(t, err)
	webTool(child, t, tools.NewEditSandboxFileTool(worker), fmt.Sprintf(`{"path":%q,"expected_sha256":%q,"edits":[{"old_string":%q,"new_string":"merged"}]}`, file, workspaceDigest(current), current))
	history, err := w.ListWorkspaceVersions(ctx, webSID, file, 10)
	require.NoError(t, err)
	require.Len(t, history, 3)
	require.Equal(t, digestOf("base"), history[2].SHA256)
	require.Zero(t, m.starts+m.writes+m.reads+m.markers)
}

func TestWebWorkspaceHybrid(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	require.NoError(t, s.db.AutoMigrate(&types.TenantUserEnvVar{}))
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/data.txt", []byte("input")))
	require.Zero(t, m.starts)
	registry := tools.NewToolRegistry()
	s.registerSandboxShellIfAllowed(ctx, registry, webSID, &types.AgentConfig{SkillsEnabled: true, SandboxConfigID: "cfg"}, tools.HostApprovals{})
	shell, err := registry.GetTool(tools.ToolShellExec)
	require.NoError(t, err)
	webTool(ctx, t, shell, `{"command":"cat /workspace/data.txt > /workspace/summary.txt"}`)
	require.Equal(t, 1, m.starts)
	require.Equal(t, 1, m.writes)
	next := s.webTools(ctx, webSID, &types.AgentConfig{}, m)
	before := m.reads
	require.Contains(t, webTool(ctx, t, tools.NewReadFileTool(next), `{"path":"/workspace/summary.txt"}`).Output, "input")
	require.Equal(t, before, m.reads)
	head, err := next.ws.manifest(ctx, next.ws.scope, "")
	require.NoError(t, err)
	require.Len(t, head.Files, 2)
	require.EqualValues(t, 2, head.Sequence)
	_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	again, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Equal(t, head.RevisionID, again.RevisionID)
}

func TestWebWorkspaceFallback(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	cfg := &types.AgentConfig{}
	m.kind = sandbox.SandboxTypeHost
	require.Nil(t, s.webTools(ctx, webSID, cfg, m))
	m.kind = sandbox.SandboxTypeDocker
	cfg.EnableSkillInstallMode(types.BuiltinSkillInstallerID, "skills")
	require.Nil(t, s.webTools(ctx, webSID, cfg, m))
	s.storageResolver = sessionObjectResolver{}
	require.Nil(t, s.webTools(ctx, webSID, &types.AgentConfig{}, m))
}

func TestWebWorkspaceShareRevocation(t *testing.T) {
	db, ctx, files, _ := workspaceAccessFixture(t)
	require.NoError(t, db.Model(&types.Session{}).Where("id=?", webSID).Updates(map[string]any{"sandbox_config_tenant_id": 8, "sandbox_config_id": "lender-cfg"}).Error)
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{ID: "lender-cfg", TenantID: 8, Name: "office", SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
	policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(db), now: time.Now}
	_, err := policy.WorkspacePolicySettings(workspacePolicyCtx(8, types.TenantRoleAdmin), 8, "", policyPatch(0, `{"enabled":true,"web":true}`))
	require.NoError(t, err)
	shares := &workspaceTestShare{agent: &types.CustomAgent{ID: "agent", TenantID: 8, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "lender-cfg"}}}
	ctx = types.WithSandboxTenantID(types.WithExecutionTenant(ctx, 8), 7)
	mgr := &webTestManager{kind: sandbox.SandboxTypeDocker, files: map[string]string{}}
	service := &agentService{db: db, fileService: files, workspaceShares: shares}
	web := service.webTools(ctx, webSID, &types.AgentConfig{SandboxConfigID: "lender-cfg"}, mgr)
	require.NotNil(t, web)
	require.NotNil(t, web.ws)
	require.EqualValues(t, 7, web.ws.scope.TenantID)
	require.NoError(t, web.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/shared.md", []byte("shared")))
	ctx = WithSessionWorkspaceShares(ctx, shares)
	ws, sc, err := OpenSessionWorkspace(ctx, db, files, nil)
	require.NoError(t, err)
	req := SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte("ok")}
	_, err = ws.WriteFile(ctx, sc, req)
	require.NoError(t, err)
	terminal := NewSandboxTerminalService(NewSessionSandboxPinner(db), mgr, nil, nil, HostSandboxManager{}).WithWorkspace(files, nil, shares)
	term, err := terminal.workspaceTerminal(ctx, web, sandbox.RemoteTerminalOptions{AllowResume: true})
	require.NoError(t, err)
	require.NotNil(t, term.Reauthorize)
	require.NoError(t, term.Reauthorize(ctx))
	shares.agent = nil
	require.ErrorIs(t, term.Reauthorize(ctx), ErrTerminalAuthDenied)
	require.NoError(t, term.Session.Close())
	require.ErrorIs(t, term.OnClose(ctx), ErrTerminalAuthDenied)
	_, err = web.ReadSessionFile(ctx, webSID, "/workspace/shared.md")
	require.Error(t, err)
	_, err = ws.ReadFile(ctx, sc, req.RelPath, 10)
	require.Error(t, err)
	_, err = ws.WriteFile(ctx, sc, req)
	require.Error(t, err)
}

func TestWebWorkspaceAtomicBatchAndQuota(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	require.NoError(t, w.begin(ctx))
	for _, rel := range []string{"a.md", "b.md", ".git/config", "dir/.git/index", "project/link", "input/doc", ".skills/skill", "output/result", "oversize"} {
		m.files["/workspace/"+rel] = "data"
	}
	require.ErrorIs(t, w.finish(ctx, nil), sandbox.ErrIMProjectCapacity)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	delete(m.files, "/workspace/oversize")
	require.NoError(t, w.begin(ctx))
	require.NoError(t, w.finish(ctx, nil))
	head, err = w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.EqualValues(t, 1, head.Sequence)
	require.Len(t, head.Files, 3)
	_, alias := projectFile(head, "link")
	require.True(t, alias)
	require.NoError(t, w.begin(ctx))
	m.files["/workspace/a.md"] = "shell edit"
	m.files["/workspace/b.md"] = "other"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte("chat edit")))
	require.ErrorIs(t, w.finish(ctx, nil), sandbox.ErrSandboxFileConflict)
	data, err := w.ReadSessionFile(ctx, webSID, "/workspace/b.md")
	require.NoError(t, err)
	require.Equal(t, "data", string(data))
}

type webBackgroundTest struct {
	polls int
	webShellJobs
	mgr *webTestManager
}

func (j webBackgroundTest) SubmitShellJob(context.Context, interfaces.SessionRef, tools.ShellJobSubmitRequest) (tools.ShellJobSubmission, error) {
	if j.mgr.files["/workspace/data.txt"] != "input" {
		return tools.ShellJobSubmission{}, ErrWorkspaceUnavailable
	}
	return tools.ShellJobSubmission{Background: true, Result: interfaces.WorkResult{ID: "job"}}, nil
}

func (j *webBackgroundTest) Status(context.Context, interfaces.SessionRef, []string, interfaces.StatusOptions) ([]interfaces.WorkResult, error) {
	j.polls++
	if j.polls <= 2 {
		return nil, context.DeadlineExceeded
	}
	j.mgr.files["/workspace/async.txt"] = "finished"
	return []interfaces.WorkResult{{ID: "job", Terminal: true, State: interfaces.WorkStateSucceeded}}, nil
}

func TestWebWorkspaceBackgroundCompletion(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/data.txt", []byte("input")))
	submit := webJobSubmitter{&webBackgroundTest{mgr: m}, w}
	call, cancel := context.WithCancel(ctx)
	_, err := submit.SubmitShellJob(call, interfaces.SessionRef{TenantID: 7, SessionID: webSID}, tools.ShellJobSubmitRequest{})
	cancel()
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		return l.active == 0
	}, 10*time.Second, 50*time.Millisecond)
	body, err := w.ReadSessionFile(ctx, webSID, "/workspace/async.txt")
	require.NoError(t, err)
	require.Equal(t, "finished", string(body))
}

func TestWebWorkspaceLargeRestoreNoFollow(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sandbox restore requires POSIX directory descriptors")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("sandbox interpreter unavailable")
	}
	root := t.TempDir()
	outside := t.TempDir()
	sentinel := filepath.Join(outside, "sentinel")
	require.NoError(t, os.WriteFile(sentinel, []byte("outside"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(root, "link")))
	require.NoError(t, os.Symlink(sentinel, filepath.Join(root, "leaf")))
	script := strings.Replace(webRestoreProgram, `"/workspace"`, fmt.Sprintf("%q", root), 1)
	data := bytes.Repeat([]byte{1, 0, 3, 255}, (8<<20)/4+1)
	run := func(name, digest string) error {
		require.NoError(t, os.WriteFile(filepath.Join(root, "part0"), data[:8<<20], 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(root, "part1"), data[8<<20:], 0o600))
		return exec.CommandContext(t.Context(), python, "-I", "-B", "-S", "-c", script, base64.StdEncoding.EncodeToString([]byte(name)), "part", "2", digest).Run()
	}
	digest := workspaceDigest(data)
	require.NoError(t, run("folder/file", digest))
	executable := filepath.Join(root, "folder/file")
	require.NoError(t, os.Chmod(executable, 0o751))
	require.NoError(t, run("folder/file", digest))
	info, err := os.Stat(executable)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o751), info.Mode().Perm())
	require.Error(t, run("folder/file", digestOf("wrong")))
	require.Error(t, run("link/sentinel", digest))
	require.Error(t, run("leaf", digest))
	read, err := os.ReadFile(filepath.Join(root, "folder/file"))
	require.NoError(t, err)
	require.Equal(t, digest, workspaceDigest(read))
	read, err = os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "outside", string(read))
	// The large-object path is also used when the replacement is empty.
	empty := func(expected string) error {
		return exec.CommandContext(t.Context(), python, "-I", "-B", "-S", "-c", script, base64.StdEncoding.EncodeToString([]byte("folder/file")), "empty", "0", digestOf(""), expected).Run()
	}
	for _, expected := range []string{sandbox.AtomicCreateOnly, digestOf("stale")} {
		var exit *exec.ExitError
		require.ErrorAs(t, empty(expected), &exit)
		require.Equal(t, 6, exit.ExitCode())
	}
	require.NoError(t, empty(digest))
	info, err = os.Stat(executable)
	require.NoError(t, err)
	require.Zero(t, info.Size())
	require.NoError(t, os.Rename(executable, executable+".old"))
	require.NoError(t, empty(sandbox.AtomicCreateOnly))
}

func TestWebWorkspaceCurrentTurn(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	agent := &types.CustomAgent{ID: "current", TenantID: 7, Name: "current", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, s.db.Create(agent).Error)
	ctx = withChildSource(ctx, childSource{Agent: agent, SandboxConfigID: "cfg"})
	cfg := &types.AgentConfig{SandboxConfigID: "cfg"}
	for _, stale := range []any{nil, `{"agent_id":"agent","agent_enabled":true}`} {
		require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).Updates(map[string]any{"agent_config": stale, "sandbox_config_id": ""}).Error)
		w := s.webTools(ctx, webSID, cfg, m)
		require.NotNil(t, w.ws)
		require.Equal(t, agent.ID, w.ws.scope.AgentID)
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/current.md", []byte("ok")))
		require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("sandbox_config_id", "wrong").Error)
		_, err := w.ReadSessionFile(ctx, webSID, "/workspace/current.md")
		require.Error(t, err)
	}
	require.Zero(t, m.starts)
}

type webAttachment struct{ interfaces.AttachmentReader }

func (webAttachment) Resolve(context.Context, string, bool) (*interfaces.AttachmentDocument, error) {
	return &interfaces.AttachmentDocument{Attachment: types.MessageAttachment{Content: "current text"}}, nil
}

func TestWebWorkspaceExactReadSkipsCopy(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	tool := tools.NewReadFileTool(w).WithAttachments(webAttachment{}).WithAttachmentCopies(map[string]string{"/workspace/input/a.md": "attachment://doc"})
	require.Contains(t, webTool(ctx, t, tool, `{"path":"/workspace/input/a.md"}`).Output, "current text")
	result, err := tool.Execute(ctx, []byte(`{"path":"/workspace/input/a.md","workspace_revision":"nonexistent"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.NotContains(t, result.Output, "current text")
	require.Zero(t, m.starts)
}

func TestWebWorkspaceCustomOutput(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	m.output = "/workspace/custom-output"
	w := s.webTools(ctx, webSID, &types.AgentConfig{}, m)
	layout, err := w.SessionWorkspaceLayout(ctx, webSID)
	require.NoError(t, err)
	require.Equal(t, m.output, layout.OutputDir)
	file := m.output + "/result.txt"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("artifact")))
	require.Equal(t, "artifact", m.files[file])
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/custom-output-2/report.md", []byte("persistent")))
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Len(t, head.Files, 1)
	require.Equal(t, "custom-output-2/report.md", head.Files[0].Path)
}

func TestWebWorkspaceSwitchIsolatesScope(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	const secret = "/workspace/secret_a.md"
	require.NoError(t, w.begin(ctx))
	m.files[secret] = "private"
	require.NoError(t, w.finish(ctx, nil))
	other := &types.CustomAgent{ID: "other", Name: "other", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, s.db.Create(other).Error)
	ctx = withChildSource(ctx, childSource{Agent: other, SandboxConfigID: "cfg"})
	next := s.webTools(ctx, webSID, &types.AgentConfig{SandboxConfigID: "cfg"}, m)
	require.NotNil(t, next.ws)
	require.NotEqual(t, w.ws.scope, next.ws.scope)
	next.activity = background.NewMemoryActivityRegistry(nil)
	m.chat = true
	_, err := next.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.Zero(t, m.stops)
	m.chat = false
	_, err = next.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, 1, m.stops)
	require.NotContains(t, m.files, secret)
	require.Equal(t, workspaceScopeDigest(next.ws.scope), m.files["/workspace/.octo-workspace-scope"])
	call, err := next.caller(ctx, webSID)
	require.NoError(t, err)
	head, err := next.ws.manifest(call, next.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	require.NoError(t, next.begin(call))
	delete(m.files, "/workspace/.octo-workspace-scope")
	m.files[secret] = "untagged"
	require.ErrorIs(t, next.finish(call, nil), ErrWorkspaceConflict)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	_, err = svc.OpenSessionTerminal(ctx, webSID, sandbox.RemoteTerminalOptions{})
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	_, err = next.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.Equal(t, "untagged", m.files[secret])
	require.Equal(t, 1, m.stops)
}

func TestWebWorkspaceSchedulerWorkerCAS(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	const file = "/workspace/shared.txt"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	scope := collaboration.Scope{TenantID: 7, UserID: "operator", SessionID: webSID, ID: "turn"}
	scheduler := &AgentCollaboration{users: &collaborationUsers{active: true}, members: &collaborationMembers{active: true}, tenants: &collaborationTenants{}}
	worker, err := scheduler.workerContext(context.Background(), scope)
	require.NoError(t, err)
	require.Equal(t, types.AuthSourceWeb, types.PrincipalAuthSourceFromContext(worker))
	require.True(t, types.HasDirectWebPrincipal(worker))
	child := &collaboration.Work{Scope: scope}
	child.Member.SessionID = "child"
	child.Member.ConfigJSON = `{"parent_agent_id":"agent"}`
	worker = collaboration.WithBinding(types.WithSessionID(worker, "child"), &collaboration.Binding{Scope: scope, Child: child})
	worker = types.WithSharedSandboxSessionID(worker, webSID)
	store := s.webTools(worker, webSID, &types.AgentConfig{SandboxConfigID: "cfg"}, m)
	require.NotNil(t, store.ws)
	require.NoError(t, store.WriteSessionWorkspaceFileIfMatch(worker, webSID, file, []byte("worker"), digestOf("base")))
	require.ErrorIs(t, store.WriteSessionWorkspaceFileIfMatch(worker, webSID, file, []byte("stale"), digestOf("base")), sandbox.ErrSandboxFileConflict)
	data, err := w.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "worker", string(data))
	require.Zero(t, m.starts+m.markers)
}

func TestWebWorkspaceForeignShellLease(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	const file = "/workspace/active.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	require.NoError(t, w.begin(ctx))
	require.NoError(t, w.finish(ctx, nil))
	m.files[file] = "in flight"
	w.activity = background.NewMemoryActivityRegistry(nil)
	require.NoError(t, w.activity.Add(ctx, w.sessionRef(), interfaces.BackgroundActivity{Kind: "shell", ID: "job", StartedAt: time.Now()}, time.Minute, 0))
	writes := m.writes + m.markers
	_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.Equal(t, writes, m.writes+m.markers)
	require.Equal(t, "in flight", m.files[file])
}

func TestWebWorkspaceRemoteReadsLookupOnly(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	entries, err := w.ListSessionFiles(ctx, webSID, "/workspace/output")
	require.NoError(t, err)
	require.Nil(t, entries)
	const file = "/workspace/output/a.txt"
	_, err = w.StatSessionFile(ctx, webSID, file)
	require.ErrorIs(t, err, sandbox.ErrNoLiveSessionSandbox)
	_, err = w.ReadSessionFile(ctx, webSID, file)
	require.ErrorIs(t, err, sandbox.ErrNoLiveSessionSandbox)
	require.Zero(t, m.starts+m.markers+m.writes)
	require.Empty(t, m.files)
}

func TestWebWorkspaceManagedCandidate(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	cfg := types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "static", ManagedSandbox: &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"managed-1"}}}
	agent := &types.CustomAgent{ID: "managed", Name: "managed", TenantID: 7, Config: cfg}
	require.NoError(t, s.db.Create(agent).Error)
	for _, id := range []string{"managed-1", "other"} {
		require.NoError(t, s.db.Create(&types.TenantSandboxConfigEntity{ID: id, TenantID: 7, Name: id, SandboxType: "docker", Config: &types.TenantSandboxConfig{SandboxType: "docker"}}).Error)
		require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("sandbox_config_id", id).Error)
		call := withChildSource(ctx, childSource{Agent: agent, SandboxConfigID: id})
		w := s.webTools(call, webSID, &types.AgentConfig{SandboxConfigID: id}, m)
		svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
		term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "static"}, sandbox.RemoteTerminalOptions{}, agent.ID)
		if id == "managed-1" {
			require.NoError(t, err)
			require.NoError(t, term.OnClose(ctx))
			require.NotNil(t, w.ws)
			require.NoError(t, w.WriteSessionWorkspaceFile(call, webSID, "/workspace/report.md", []byte("saved")))
		} else {
			require.Nil(t, w.ws)
			require.Error(t, err)
		}
	}
	require.Equal(t, 1, m.starts)
}

func (m *webTestManager) BeginSessionTurn(ctx context.Context, _ string) (context.Context, func(), error) {
	if m.chat {
		return ctx, nil, sandbox.ErrSessionTurnActive
	}
	m.chat = true
	return ctx, func() { m.chat = false }, nil
}

func (m *webTestManager) TryLockRewind(context.Context, string) (func(), error) {
	if m.chat {
		return nil, sandbox.ErrSessionTurnActive
	}
	return func() {}, nil
}

func TestWebWorkspaceAgentSwitchBeforeTurnLease(t *testing.T) {
	ctx, agents, m, w := webToolsFixture(t)
	svc := &sessionService{agentService: agents, sandboxResolver: m, sandboxPinner: agents.sandboxPinner, busyGate: NewSessionBusyGate()}
	session := &types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb}
	first := &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{SandboxConfigID: "cfg", AgentMode: "smart-reasoning"}}
	next := &types.CustomAgent{ID: "other", TenantID: 7, Name: "other", Config: first.Config}
	require.NoError(t, agents.db.Create(next).Error)
	req := &types.QARequest{Session: session, CustomAgent: first}
	turn, end, err := svc.HoldWebAgentTurn(ctx, req)
	require.NoError(t, err)
	require.True(t, m.chat)
	require.Zero(t, m.starts+m.markers)
	require.NoError(t, w.begin(turn))
	const secret = "/workspace/secret_a.md"
	m.files[secret] = "private"
	require.NoError(t, w.finish(turn, nil))
	end()
	require.False(t, m.chat)
	// Same scope can reuse its binding without provisioning or recycling.
	_, end, err = svc.HoldWebAgentTurn(ctx, req)
	require.NoError(t, err)
	require.Equal(t, 1, m.starts)
	require.Zero(t, m.stops)
	end()
	req.CustomAgent = next
	turn, end, err = svc.HoldWebAgentTurn(ctx, req)
	require.NoError(t, err)
	defer end()
	require.True(t, m.chat)
	require.Equal(t, 1, m.stops)
	require.Equal(t, 1, m.starts)
	require.NotContains(t, m.files, secret)
	turn = withChildSource(turn, childSource{Agent: next, SandboxConfigID: "cfg"})
	second := agents.webTools(turn, webSID, &types.AgentConfig{SandboxConfigID: "cfg"}, m)
	require.NotNil(t, second.ws)
	_, err = second.ExecShellCommand(turn, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, 2, m.starts)
	require.NotContains(t, m.files, secret)
	entries, err := second.ListSessionFiles(turn, webSID, "/workspace")
	require.NoError(t, err)
	require.Empty(t, entries)
}

type pausedWorkspaceClient struct {
	*operationRequestClient
	t *testing.T
}

func (c *pausedWorkspaceClient) List(context.Context, sandbox.RemoteListFilter) ([]sandbox.RemoteSandboxSummary, error) {
	return []sandbox.RemoteSandboxSummary{{ID: "sb1", State: sandbox.RemoteStatePaused}}, nil
}

func (c *pausedWorkspaceClient) Connect(context.Context, sandbox.RemoteConnectRequest) (sandbox.RemoteSandboxHandle, error) {
	c.t.Fatal("lookup-only reads must not connect")
	return nil, context.Canceled
}

func TestWebWorkspacePausedReads(t *testing.T) {
	ctx, s, _, _ := webToolsFixture(t)
	store := sandbox.NewMemorySessionSandboxBindingStore()
	_, err := store.Create(ctx, sandbox.SessionSandboxKey{TenantID: 7, SessionID: webSID}, sandbox.SessionSandboxBinding{
		Version: sandbox.SessionSandboxBindingVersion, Provider: sandbox.SandboxTypeDocker, TenantID: 7, SessionID: webSID, SandboxID: "sb1", TemplateID: "template", CreatedAt: time.Now(),
	})
	require.NoError(t, err)
	cfg := sandbox.DefaultConfig()
	cfg.DockerImage = "template"
	mgr, err := sandbox.NewSessionBoundManager(sandbox.SessionBoundManagerConfig{Config: cfg, Store: store, Client: &pausedWorkspaceClient{&operationRequestClient{}, t}, Checker: operationSessionChecker{}, SkipHealthProbe: true})
	require.NoError(t, err)
	w := s.webTools(ctx, webSID, &types.AgentConfig{}, mgr)
	_, err = w.ListSessionFiles(ctx, webSID, "/workspace/input")
	require.ErrorIs(t, err, sandbox.ErrSandboxPaused)
	_, err = w.StatSessionFile(ctx, webSID, "/workspace/output/a")
	require.ErrorIs(t, err, sandbox.ErrSandboxPaused)
	_, err = w.ReadSessionFile(ctx, webSID, "/workspace/output/a")
	require.ErrorIs(t, err, sandbox.ErrSandboxPaused)
}

func TestWebWorkspaceNonLocalSkipsProbe(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	s.storageResolver = sessionObjectResolver{}
	m.probeErr = context.DeadlineExceeded
	svc := &sessionService{agentService: s, sandboxResolver: m, sandboxPinner: s.sandboxPinner}
	req := &types.QARequest{Session: &types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb}, CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 7}}
	_, probeErr := svc.recycleForeignWebScope(ctx, req, webSID, "cfg")
	require.NoError(t, probeErr)
	require.Zero(t, m.probes)
}

func TestWebWorkspaceResumedParentScope(t *testing.T) {
	ctx, s, m, first := webToolsFixture(t)
	const file = "/workspace/a.md"
	require.NoError(t, first.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("first")))
	var saved delegatedConfig
	saved.captureExecution(withChildSource(ctx, childSource{Agent: &types.CustomAgent{ID: "agent", TenantID: 7}, Pin: SandboxPin{TenantID: 7, ConfigID: "cfg"}}))
	raw, err := json.Marshal(saved)
	require.NoError(t, err)
	other := &types.CustomAgent{ID: "second", Name: "second", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
	require.NoError(t, s.db.Create(other).Error)
	require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", `{"agent_id":"second","agent_enabled":true}`).Error)
	second := s.webTools(ctx, webSID, &types.AgentConfig{}, m)
	require.NoError(t, second.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("second")))
	child := &collaboration.Work{}
	child.Member.SessionID = "child"
	child.Member.ConfigJSON = string(raw)
	worker := collaboration.WithBinding(types.WithSessionID(types.WithSharedSandboxSessionID(ctx, webSID), "child"), &collaboration.Binding{
		Scope: collaboration.Scope{TenantID: 7, UserID: "operator", SessionID: webSID}, Child: child,
	})
	w := s.webTools(worker, webSID, &types.AgentConfig{}, m)
	data, err := w.ReadSessionFile(worker, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "first", string(data))
	require.NoError(t, w.WriteSessionWorkspaceFile(worker, webSID, file, []byte("worker")))
	data, err = second.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "second", string(data))
	m.running = true
	m.files["/workspace/.octo-workspace-scope"] = workspaceScopeDigest(second.ws.scope)
	_, err = w.ReadSessionFile(worker, webSID, file)
	require.Error(t, err)
	child.Member.ConfigJSON = "{}"
	require.Nil(t, s.webTools(worker, webSID, &types.AgentConfig{}, m).ws)
}

func TestWebWorkspaceHydrateUnchanged(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	const name = "/workspace/unchanged.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, name, []byte("saved")))
	for range 2 {
		_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
		require.NoError(t, err)
	}
	require.Equal(t, 1, m.writes)
	require.Equal(t, "saved", m.files[name])
	require.Contains(t, webRestoreProgram, "os.fchmod(")
}

func TestWebWorkspaceSyncLeaseNestedAndRecovery(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	w.activity = background.NewMemoryActivityRegistry(nil)
	const file = "/workspace/data.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("base")))
	active := func() {
		items, err := w.activity.List(ctx, w.sessionRef())
		require.NoError(t, err)
		require.Len(t, items, 1)
		require.Equal(t, interfaces.ActivityKindSandboxWorkspaceSync, items[0].Kind)
	}
	m.duringExec = func() {
		active()
		other := &webLiveSession{}
		require.ErrorIs(t, w.beginLocked(ctx, other), ErrWorkspaceConflict)
		require.ErrorIs(t, w.begin(ctx), ErrWorkspaceConflict)
		active()
		m.files[file] = "shell"
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	}
	_, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	items, err := w.activity.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
}

type workspaceShellFunc func(context.Context, string) (*sandbox.ExecuteResult, error)

func (fn workspaceShellFunc) ExecShellCommand(ctx context.Context, _, command, _ string, _ time.Duration, _ map[string]string) (*sandbox.ExecuteResult, error) {
	return fn(ctx, command)
}

func TestWebWorkspaceResolveBeforeLease(t *testing.T) {
	for _, mode := range []string{"untagged", "foreign", "stale", "marker-race"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			const marker = "/workspace/.octo-workspace-scope"
			const legacy = "/workspace/legacy.txt"
			resolved := false
			w.shell = workspaceShellFunc(func(call context.Context, cmd string) (*sandbox.ExecuteResult, error) {
				require.Equal(t, "true", cmd)
				require.Zero(t, m.reads+m.markers)
				active, err := w.activity.List(call, w.sessionRef())
				require.NoError(t, err)
				require.Empty(t, active, "the stale image rebuild must precede registration")
				resolved, m.running = true, true
				switch mode {
				case "untagged":
					m.files[legacy] = "original"
				case "foreign":
					m.files[marker] = digestOf("foreign")
					m.files[legacy] = "private"
					m.chat = true
				case "stale":
					clear(m.files)
				}
				return &sandbox.ExecuteResult{}, nil
			})
			if mode == "stale" {
				m.running = true
				m.files[legacy] = "old image"
			}
			m.beforeWrite = func(file, expected string) {
				require.True(t, resolved)
				if file == marker {
					require.Equal(t, sandbox.AtomicCreateOnly, expected)
					if mode == "marker-race" {
						m.files[marker] = digestOf("another")
					}
				}
			}
			err := w.begin(ctx)
			require.True(t, resolved)
			switch mode {
			case "stale":
				require.NoError(t, err)
				require.NotContains(t, m.files, legacy)
				require.Equal(t, workspaceScopeDigest(w.ws.scope), m.files[marker])
				require.NoError(t, w.finish(ctx, nil))
			case "marker-race":
				require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
				require.Equal(t, digestOf("another"), m.files[marker])
			default:
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				require.Contains(t, m.files, legacy)
				require.Zero(t, m.stops+m.markers)
			}
			live, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Empty(t, live)
		})
	}
}

func TestWebWorkspaceHydrationCreateRace(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	const file = "/workspace/new.txt"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("chat")))
	m.beforeWrite = func(name, expected string) {
		require.Equal(t, file, name)
		require.Equal(t, sandbox.AtomicCreateOnly, expected)
		m.files[file] = "concurrent"
	}
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	require.Equal(t, "concurrent", m.files[file])
	require.NoError(t, term.Session.Close())
	require.ErrorIs(t, term.OnClose(ctx), sandbox.ErrSandboxFileConflict)
}

func TestWebWorkspaceReplaceLargeOldFile(t *testing.T) {
	for _, size := range []int{100, 0} {
		ctx, _, m, w := webToolsFixture(t)
		const file = "/workspace/large.bin"
		old := strings.Repeat("x", 9<<20)
		body := strings.Repeat("y", size)
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte(body)))
		m.files[file] = old
		m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
		m.running = true
		invoked := false
		w.shell = workspaceShellFunc(func(_ context.Context, command string) (*sandbox.ExecuteResult, error) {
			if command == "true" {
				return &sandbox.ExecuteResult{}, nil
			}
			require.Contains(t, command, webRestoreProgram)
			require.Contains(t, command, fmt.Sprintf(" %d %s %s", min(1, size), digestOf(body), digestOf(old)))
			invoked = true
			m.files[file] = body
			return &sandbox.ExecuteResult{}, nil
		})
		require.NoError(t, w.begin(ctx))
		require.True(t, invoked)
		require.Equal(t, body, m.files[file])
		require.NoError(t, w.finish(ctx, nil))
		w.shell = workspaceShellFunc(func(context.Context, string) (*sandbox.ExecuteResult, error) {
			return &sandbox.ExecuteResult{ExitCode: 6}, nil
		})
		err := w.restoreFile(ctx, m, file, SessionWorkspaceReadResult{SHA256: digestOf("")}, sandbox.AtomicCreateOnly, 9<<20)
		require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	}
}

type failingSyncRenew struct{ interfaces.ActivityRegistry }

func (failingSyncRenew) Renew(context.Context, interfaces.SessionRef, string, time.Duration) (bool, error) {
	return false, context.DeadlineExceeded
}

func TestWebWorkspaceSyncLeaseLost(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	w.activity = failingSyncRenew{background.NewMemoryActivityRegistry(nil)}
	w.shell = workspaceShellFunc(func(run context.Context, command string) (*sandbox.ExecuteResult, error) {
		if command == "true" {
			return &sandbox.ExecuteResult{}, nil
		}
		m.files["/workspace/partial.txt"] = "partial"
		l := lockWebSession(webSID)
		p := l.syncLease
		l.release(webSID)
		require.NotNil(t, p)
		require.False(t, p.renew(ctx, nil))
		select {
		case <-run.Done():
			return nil, run.Err()
		case <-time.After(time.Second):
			t.Fatal("command was not cancelled")
		}
		return nil, nil
	})
	_, err := w.ExecShellCommand(ctx, webSID, "run", "", time.Minute, nil)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
	live, err := w.activity.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, live, 1)
	require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
}

func TestWebWorkspaceProjectAliasTools(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	written := webTool(ctx, t, tools.NewWriteSandboxFileTool(w, 0), `{"path":"/workspace/project/notes.md","content":"one"}`)
	require.Equal(t, "/workspace/notes.md", written.Data["path"])
	require.Contains(t, written.Output, "/workspace/notes.md")
	require.NotContains(t, written.Output, "/workspace/project/")
	webTool(ctx, t, tools.NewEditSandboxFileTool(w), `{"path":"/workspace/project/notes.md","expected_sha256":"`+digestOf("one")+`","edits":[{"old_string":"one","new_string":"two"}]}`)
	for _, path := range []string{"/workspace/project/notes.md", "/workspace/notes.md"} {
		data, err := w.ReadSessionFile(ctx, webSID, path)
		require.NoError(t, err)
		require.Equal(t, "two", string(data))
	}
	require.Zero(t, m.starts+m.reads+m.writes+m.markers)
	m.duringExec = func() {
		require.Equal(t, "two", m.files[written.Data["path"].(string)])
		m.files["/workspace/project/shell_out.md"] = "from shell"
	}
	_, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	got, err := w.ReadSessionFile(ctx, webSID, "/workspace/shell_out.md")
	require.NoError(t, err)
	require.Equal(t, "from shell", string(got))
	m.duringExec = func() {
		m.files["/workspace/dup.md"] = "root"
		m.files["/workspace/project/dup.md"] = "alias"
	}
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	_, err = w.ReadSessionFile(ctx, webSID, "/workspace/dup.md")
	require.Error(t, err)
}

func TestWebWorkspaceLastShellPublishes(t *testing.T) {
	for _, abort := range []bool{false, true} {
		t.Run(fmt.Sprintf("abort=%t", abort), func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			require.NoError(t, w.begin(ctx))
			m.files["/workspace/partial.tmp"] = "half"
			require.ErrorIs(t, w.begin(ctx), ErrWorkspaceConflict)
			submit := webJobSubmitter{&webBackgroundTest{mgr: m}, w}
			_, err := submit.SubmitShellJob(ctx, w.sessionRef(), tools.ShellJobSubmitRequest{})
			require.ErrorIs(t, err, ErrWorkspaceConflict)
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			require.Nil(t, head)
			delete(m.files, "/workspace/partial.tmp")
			m.files["/workspace/result.md"] = "done"
			if abort {
				require.ErrorIs(t, w.finish(ctx, context.Canceled), context.Canceled)
			} else {
				require.NoError(t, w.finish(ctx, nil))
			}
			head, err = w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			items, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			if abort {
				require.Nil(t, head)
				require.Len(t, items, 1)
				require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
				return
			}
			require.Empty(t, items)
			require.EqualValues(t, 1, head.Sequence)
			require.Len(t, head.Files, 1)
			require.Equal(t, "result.md", head.Files[0].Path)
		})
	}
}

func TestWebWorkspaceLegacyProjectOnly(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	m.running = true
	m.files["/workspace/project/legacy.md"] = "old"
	require.ErrorIs(t, w.begin(ctx), ErrWorkspaceConflict)
	require.Equal(t, map[string]string{"/workspace/project/legacy.md": "old"}, m.files)
	require.Zero(t, m.writes+m.markers+m.stops)
}

func TestWebWorkspaceExecutionCompletion(t *testing.T) {
	for _, tc := range []struct {
		name     string
		out      *sandbox.ExecuteResult
		err      error
		complete bool
	}{
		{"killed", &sandbox.ExecuteResult{Killed: true, ExitCode: 137}, nil, false},
		{"provider-error", &sandbox.ExecuteResult{Error: "timeout"}, nil, false},
		{"missing", nil, nil, false},
		{"rpc", nil, context.DeadlineExceeded, false},
		{"exit-one", &sandbox.ExecuteResult{ExitCode: 1}, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
				if cmd == "true" {
					return &sandbox.ExecuteResult{}, nil
				}
				m.files["/workspace/part.txt"] = "bytes"
				return tc.out, tc.err
			})
			got, err := w.ExecShellCommand(ctx, webSID, "run", "", time.Minute, nil)
			require.Same(t, tc.out, got)
			require.ErrorIs(t, err, tc.err)
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			live, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			l := lockWebSession(webSID)
			pending := l.unsaved
			l.release(webSID)
			if tc.complete {
				require.NotNil(t, head)
				require.Equal(t, digestOf("bytes"), head.Files[0].SHA256)
				require.Empty(t, live)
				require.False(t, pending)
			} else {
				require.Nil(t, head)
				require.True(t, pending)
				require.Len(t, live, 1)
				require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, live[0].Kind)
			}
		})
	}
}

type unavailableWorkspaceResolver struct{ calls int }

func (r *unavailableWorkspaceResolver) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	r.calls++
	return nil, context.DeadlineExceeded
}

func TestWebWorkspaceEligibilityBeforeResolve(t *testing.T) {
	for _, mode := range []string{"disabled", "s3"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, _ := webToolsFixture(t)
			if mode == "disabled" {
				policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(s.db), now: time.Now}
				_, err := policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"web":false}`))
				require.NoError(t, err)
			} else {
				s.storageResolver = sessionObjectResolver{}
			}
			resolver := &unavailableWorkspaceResolver{}
			svc := &sessionService{agentService: s, sandboxResolver: resolver, sandboxPinner: s.sandboxPinner, busyGate: NewSessionBusyGate()}
			req := &types.QARequest{Session: &types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb}, CustomAgent: &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}}
			_, probeErr := svc.recycleForeignWebScope(ctx, req, webSID, "cfg")
			require.NoError(t, probeErr)
			require.Zero(t, resolver.calls)
			_, release, err := svc.HoldWebAgentTurn(ctx, req)
			require.NoError(t, err)
			release()
		})
	}
}

func TestWebWorkspaceLegacyAliasAcrossShells(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	const canonical = "/workspace/a.md"
	const alias = "/workspace/project/a.md"
	var cleanups []string
	w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
		switch cmd {
		case "true":
		case "first":
			m.files[alias] = "v1"
		case "second":
			require.Equal(t, "v1", m.files[canonical])
			require.NotContains(t, m.files, alias)
			m.files[alias] = m.files[canonical]
			m.files[canonical] = "v2"
		case "rewrite":
			m.files[alias] = "v3"
		case "diverge":
			m.files[canonical] = "v4"
			m.files[alias] = "v5"
		default:
			require.Contains(t, cmd, webUnlinkAliasProgram)
			cleanups = append(cleanups, cmd)
			delete(m.files, alias)
			return &sandbox.ExecuteResult{Stdout: "removed"}, nil
		}
		return &sandbox.ExecuteResult{}, nil
	})
	for _, cmd := range []string{"first", "second"} {
		_, err := w.ExecShellCommand(ctx, webSID, cmd, "", time.Minute, nil)
		require.NoError(t, err)
	}
	_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
	require.NoError(t, err)
	body, err := w.ReadSessionFile(ctx, webSID, canonical)
	require.NoError(t, err)
	require.Equal(t, "v2", string(body))
	require.Len(t, cleanups, 2)
	for _, cmd := range cleanups {
		require.Contains(t, cmd, digestOf("v1"))
	}
	_, err = w.ExecShellCommand(ctx, webSID, "rewrite", "", time.Minute, nil)
	require.NoError(t, err)
	_, err = w.ExecShellCommand(ctx, webSID, "diverge", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
	got, err := w.ReadSessionFile(ctx, webSID, canonical)
	require.NoError(t, err)
	require.Equal(t, "v3", string(got))
}

func TestWebWorkspaceUnlinkCommittedAlias(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sandbox cleanup requires POSIX directory descriptors")
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("sandbox interpreter unavailable")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "project")
	require.NoError(t, os.Mkdir(dir, 0o700))
	script := strings.Replace(webUnlinkAliasProgram, `"/workspace"`, fmt.Sprintf("%q", root), 1)
	run := func(name, digest string) error {
		return exec.CommandContext(t.Context(), python, "-I", "-B", "-S", "-c", script, base64.StdEncoding.EncodeToString([]byte(name)), digest).Run()
	}
	file := filepath.Join(dir, "a.md")
	require.NoError(t, os.WriteFile(file, []byte("new"), 0o600))
	require.Error(t, run("a.md", digestOf("old")))
	require.NoError(t, os.Symlink(file, filepath.Join(dir, "alias")))
	require.Error(t, run("alias", digestOf("new")))
	require.NoError(t, os.Symlink(dir, filepath.Join(dir, "link")))
	require.Error(t, run("link/a.md", digestOf("new")))
	require.FileExists(t, file)
	require.NoError(t, run("a.md", digestOf("new")))
	require.NoFileExists(t, file)
}

func TestWebWorkspaceAliasEditWhileTerminalOpen(t *testing.T) {
	ctx, s, m, w := webToolsFixture(t)
	const canonical = "/workspace/a.md"
	const alias = "/workspace/project/a.md"
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, canonical, []byte("v1")))
	svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil)
	term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
	require.NoError(t, err)
	w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
		if cmd == "edit" {
			m.files[alias] = "v2"
		} else {
			require.Contains(t, cmd, webUnlinkAliasProgram)
			require.Equal(t, "v2", m.files[canonical])
			delete(m.files, alias)
			return &sandbox.ExecuteResult{Stdout: "removed"}, nil
		}
		return &sandbox.ExecuteResult{}, nil
	})
	_, err = w.ExecShellCommand(ctx, webSID, "edit", "", time.Minute, nil)
	require.NoError(t, err)
	require.NotContains(t, m.files, alias)
	require.NoError(t, term.Session.Close())
	require.NoError(t, term.OnClose(ctx))
	got, err := w.ReadSessionFile(ctx, webSID, canonical)
	require.NoError(t, err)
	require.Equal(t, "v2", string(got))
}

func TestWebWorkspaceAliasFailureProtectsRecovery(t *testing.T) {
	for _, mode := range []string{"plain-copy", "committed-edit"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			const file = "/workspace/a.md"
			const alias = "/workspace/project/a.md"
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("v1")))
			w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
				switch cmd {
				case "copy":
					m.files[alias] = m.files[file]
					if mode == "committed-edit" {
						m.files[alias] = "v2"
					}
				case "true":
				default:
					return nil, context.DeadlineExceeded
				}
				return &sandbox.ExecuteResult{}, nil
			})
			_, err := w.ExecShellCommand(ctx, webSID, "copy", "", time.Minute, nil)
			require.ErrorIs(t, err, ErrWorkspaceConflict)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			items, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
			require.ErrorIs(t, w.beginLocked(ctx, &webLiveSession{}), ErrWorkspaceConflict)
			body, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			require.Equal(t, m.files[alias], string(body))
			if mode == "committed-edit" {
				require.Equal(t, "v2", string(body))
			}
		})
	}
}

func TestWebWorkspaceAliasAfterRestart(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	const file = "/workspace/a.md"
	const alias = "/workspace/project/a.md"
	for _, body := range []string{"v1", "v2"} {
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte(body)))
	}
	// The old process left a physical copy without any in-memory bookkeeping.
	m.running = true
	m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
	m.files[alias] = "v1"
	m.files[file] = "v2"
	var ran, canRemove bool
	w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
		switch cmd {
		case "true":
		case "inspect":
			ran = true
		default:
			if !canRemove {
				return &sandbox.ExecuteResult{ExitCode: 1}, nil
			}
			if strings.Contains(cmd, webUnlinkAliasProgram) && strings.Contains(cmd, digestOf("v1")) {
				delete(m.files, alias)
				return &sandbox.ExecuteResult{Stdout: "removed"}, nil
			}
		}
		return &sandbox.ExecuteResult{}, nil
	})
	_, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.False(t, ran)
	require.Equal(t, "v1", m.files[alias])
	canRemove = true
	m.files[alias] = "uncommitted"
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.False(t, ran)
	require.Equal(t, "uncommitted", m.files[alias])
	m.files[alias] = "v1"
	_, err = w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
	require.NoError(t, err)
	require.True(t, ran)
	require.NotContains(t, m.files, alias)
	got, err := w.ReadSessionFile(ctx, webSID, file)
	require.NoError(t, err)
	require.Equal(t, "v2", string(got))
	versions, err := w.ListWorkspaceVersions(ctx, webSID, file, 10)
	require.NoError(t, err)
	require.Len(t, versions, 2)
}

func TestWebWorkspaceCleanInterruption(t *testing.T) {
	for _, mode := range []string{"cancelled", "killed", "uncertain"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte("base")))
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			w.shell = workspaceShellFunc(func(_ context.Context, cmd string) (*sandbox.ExecuteResult, error) {
				if cmd == "true" {
					return &sandbox.ExecuteResult{}, nil
				}
				if mode == "cancelled" {
					cancel()
					return nil, context.Canceled
				}
				if mode == "uncertain" {
					m.probeErr = context.DeadlineExceeded
				}
				return &sandbox.ExecuteResult{Killed: true, ExitCode: 137}, nil
			})
			_, err := w.ExecShellCommand(call, webSID, "sleep", "", time.Minute, nil)
			if mode == "cancelled" {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.NoError(t, err)
			}
			l := lockWebSession(webSID)
			pending := l.unsaved
			l.release(webSID)
			items, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			if mode == "uncertain" {
				require.True(t, pending)
				require.Len(t, items, 1)
				require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
				return
			}
			require.False(t, pending)
			require.Empty(t, items)
			_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
			require.NoError(t, err)
		})
	}
}

type failingChunkWriter struct {
	paths  []string
	cancel context.CancelFunc
}

func (x *failingChunkWriter) WriteSessionWorkspaceFileIfMatch(_ context.Context, _, name string, _ []byte, _ string) error {
	x.paths = append(x.paths, name)
	if len(x.paths) == 2 && x.cancel != nil {
		x.cancel()
		return context.DeadlineExceeded
	}
	return nil
}

func TestWebWorkspaceRestoreChunkCleanup(t *testing.T) {
	for _, mode := range []string{"upload", "merge"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, _, w := webToolsFixture(t)
			call, cancel := context.WithCancel(ctx)
			defer cancel()
			writer := &failingChunkWriter{}
			if mode == "upload" {
				writer.cancel = cancel
			}
			var cleanup string
			w.shell = workspaceShellFunc(func(run context.Context, cmd string) (*sandbox.ExecuteResult, error) {
				if strings.Contains(cmd, webRestoreProgram) {
					cancel()
					return nil, context.DeadlineExceeded
				}
				require.NoError(t, run.Err())
				deadline, ok := run.Deadline()
				require.True(t, ok)
				require.LessOrEqual(t, time.Until(deadline), 5*time.Second)
				cleanup = cmd
				return &sandbox.ExecuteResult{}, nil
			})
			err := w.restoreFile(call, writer, "/workspace/large.bin", SessionWorkspaceReadResult{Data: make([]byte, 9<<20)}, "", 0)
			require.ErrorIs(t, err, context.DeadlineExceeded)
			require.Len(t, writer.paths, 2)
			token := strings.TrimSuffix(strings.TrimPrefix(writer.paths[0], "/workspace/"), "0")
			require.True(t, strings.HasPrefix(token, webRestorePrefix))
			require.Contains(t, cleanup, token+" 2")
			require.Contains(t, cleanup, "os.O_NOFOLLOW")
			require.Contains(t, cleanup, "dir_fd=root")
			require.NotContains(t, cleanup, "large.bin")
		})
	}
}

func TestWebWorkspaceCapacityScanOrder(t *testing.T) {
	const maxFile = sandbox.IMMaxProjectFileBytes
	shrink := WorkspaceFile{Path: "a", Size: maxFile - 100}
	grow := WorkspaceFile{Path: "b", Size: maxFile}
	for _, order := range [][]WorkspaceFile{{grow, shrink}, {shrink, grow}} {
		tree := &WorkspaceManifest{}
		tree.Files = []WorkspaceFile{{Path: "a", Size: maxFile}, {Path: "b", Size: maxFile - 100}, {Path: "c", Size: maxFile}, {Path: "d", Size: sandbox.IMMaxProjectBytes - 3*maxFile}, {Path: "other", Size: 100}}
		require.NoError(t, validateProjectCapacity(tree.Files))
		for _, edit := range order {
			require.NoError(t, stageWebFile(tree, edit))
		}
		require.NoError(t, validateProjectCapacity(tree.Files))
		require.ErrorIs(t, stageWebFile(tree, WorkspaceFile{Path: "A", Size: 1}), ErrWorkspaceConflict)
		require.NoError(t, stageWebFile(tree, WorkspaceFile{Path: "extra", Size: 1}))
		require.ErrorIs(t, validateProjectCapacity(tree.Files), sandbox.ErrIMProjectCapacity)
	}
}

func TestWebWorkspaceIgnoresTmpScratchDir(t *testing.T) {
	w := &webWorkspaceTools{layout: sandbox.RemoteWorkspaceLayout()}
	require.False(t, w.isLegacyPopulated("tmp/qa.log"))
	require.True(t, w.isLegacyPopulated("docs/tmp/note.md"))
	rel, persistent, err := w.webPath("/workspace/tmp/qa.log")
	require.NoError(t, err)
	require.False(t, persistent)
	require.Empty(t, rel)
	rel, persistent, err = w.webPath("/workspace/tmp")
	require.NoError(t, err)
	require.False(t, persistent)
	require.Empty(t, rel)
	rel, persistent, err = w.webPath("/workspace/report.md")
	require.NoError(t, err)
	require.True(t, persistent)
	require.Equal(t, "report.md", rel)
}

type pinnedWebShell struct {
	*webTestManager
	binding   string
	lookupErr error
	opts      sandbox.ShellExecOptions
	executed  bool
	replace   bool
}

func (m *pinnedWebShell) BoundSandboxIDChecked(context.Context, string) (string, bool, error) {
	if m.lookupErr != nil {
		return "", false, m.lookupErr
	}
	return m.binding, m.binding != "", nil
}

func (m *pinnedWebShell) ExecShellCommandWithOptions(_ context.Context, _, _ string, opts sandbox.ShellExecOptions) (*sandbox.ExecuteResult, error) {
	m.opts = opts
	if m.replace {
		m.binding = "new"
	}
	if opts.ExpectedSandboxID != m.binding {
		return nil, sandbox.ErrBoundSandboxChanged
	}
	m.executed = true
	return &sandbox.ExecuteResult{}, nil
}

type snapshotWebShell struct{ *pinnedWebShell }

func (m snapshotWebShell) ExecShellCommandWithOutputSnapshot(ctx context.Context, sid, cmd string, opts sandbox.ShellExecOptions, _ string) (*sandbox.ExecuteResult, *sandbox.ShellOutputSnapshot, error) {
	result, err := m.ExecShellCommandWithOptions(ctx, sid, cmd, opts)
	return result, &sandbox.ShellOutputSnapshot{}, err
}

func TestWebWorkspacePinnedShell(t *testing.T) {
	for _, mode := range []string{"options", "snapshot", "replaced", "lookup-error", "missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			shell := &pinnedWebShell{webTestManager: m, binding: "hydrated", replace: mode == "replaced"}
			w.mgr, w.shell = shell, shell
			switch mode {
			case "snapshot":
				w.shell = snapshotWebShell{shell}
			case "lookup-error":
				shell.lookupErr = context.DeadlineExceeded
			case "missing":
				shell.binding = ""
			}
			w.activity = background.NewMemoryActivityRegistry(nil)
			env := map[string]string{"MODE": "test"}
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a", []byte("ready")))
			var err error
			if mode == "snapshot" {
				opts := sandbox.ShellExecOptions{WorkDir: "/workspace", Timeout: time.Second, Env: env}
				var snapshot *sandbox.ShellOutputSnapshot
				_, snapshot, err = w.ExecShellCommandWithOutputSnapshot(ctx, webSID, "inspect", opts, "/workspace/output")
				require.NotNil(t, snapshot)
			} else {
				_, err = w.ExecShellCommand(ctx, webSID, "inspect", "/workspace", time.Second, env)
			}
			require.Equal(t, "ready", m.files["/workspace/a"])
			switch mode {
			case "lookup-error", "missing":
				if mode == "lookup-error" {
					require.ErrorIs(t, err, context.DeadlineExceeded)
				} else {
					require.ErrorIs(t, err, sandbox.ErrBoundSandboxChanged)
				}
				require.False(t, shell.executed)
				live, e := w.activity.List(ctx, w.sessionRef())
				require.NoError(t, e)
				require.Empty(t, live)
				return
			case "replaced":
				require.ErrorIs(t, err, sandbox.ErrBoundSandboxChanged)
				require.False(t, shell.executed)
			default:
				require.NoError(t, err)
				require.True(t, shell.executed)
			}
			require.Equal(t, sandbox.ShellExecOptions{ExpectedSandboxID: "hydrated", WorkDir: "/workspace", Timeout: time.Second, Env: env}, shell.opts)
		})
	}
}

func TestWebWorkspaceDirectPrincipal(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	deps := s.webWorkspaceDeps()
	direct := deps.tools(ctx, webSID, m)
	require.NotNil(t, direct)
	require.NotNil(t, direct.ws)
	automated := types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "operator", ActingVia: types.AutomationActingVia("job")})
	require.Nil(t, deps.tools(automated, webSID, m))
	require.Nil(t, deps.tools(types.WithTenantAPIKeyScope(ctx, types.TenantAPIKeyScope{}), webSID, m))
}

type stoppedAgentManager struct {
	*webTestManager
	holds, others, wakes int
}

func (m *stoppedAgentManager) BoundSandboxID(context.Context, string) (string, bool) {
	if m.running || m.probeErr != nil {
		return fmt.Sprintf("box-%d", m.stops), true
	}
	return "", false
}

func (m *stoppedAgentManager) BeginSessionTurn(ctx context.Context, _ string) (context.Context, func(), error) {
	m.holds++
	return ctx, func() { m.holds-- }, nil
}

func (m *stoppedAgentManager) HasActiveTurn(context.Context, string) (bool, error) {
	return m.holds+m.others > 0, nil
}

func (m *stoppedAgentManager) TryLockRewind(context.Context, string) (func(), error) {
	if m.holds+m.others > 0 {
		return nil, sandbox.ErrSessionTurnActive
	}
	return func() {}, nil
}

func (m *stoppedAgentManager) DestroySession(ctx context.Context, sid string) error {
	m.probeErr = nil
	return m.webTestManager.DestroySession(ctx, sid)
}
func (m *stoppedAgentManager) SessionShellExecutor() sandbox.SessionShellExecutor { return m }
func (m *stoppedAgentManager) ExecShellCommand(ctx context.Context, sid, cmd, dir string, timeout time.Duration, env map[string]string) (*sandbox.ExecuteResult, error) {
	if m.probeErr != nil {
		m.wakes++
		m.probeErr = nil
	}
	return m.webTestManager.ExecShellCommand(ctx, sid, cmd, dir, timeout, env)
}

func TestWebWorkspaceStoppedAgentSwitch(t *testing.T) {
	for _, mode := range []string{"previous", "updated", "unknown", "peer", "legacy-stopped", "legacy-paused"} {
		t.Run(mode, func(t *testing.T) {
			ctx, agents, m, first := webToolsFixture(t)
			manager := &stoppedAgentManager{webTestManager: m}
			resolver := terminalPrepResolver{manager}
			agents.sandboxResolver = resolver
			svc := &sessionService{agentService: agents, sandboxResolver: resolver, sandboxPinner: agents.sandboxPinner, busyGate: NewSessionBusyGate()}
			next := &types.CustomAgent{ID: "other", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{SandboxConfigID: "cfg", AgentMode: "smart-reasoning"}}
			require.NoError(t, agents.db.Create(next).Error)
			session := &types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb}
			if mode != "unknown" {
				session.LastRequestState = &types.SessionLastRequestState{AgentID: next.ID, AgentEnabled: true}
			}
			legacy := strings.HasPrefix(mode, "legacy-")
			if mode == "previous" || legacy {
				session.LastRequestState.AgentID = first.ws.scope.AgentID
			}
			m.probeErr = sandbox.ErrSandboxStopped
			if mode == "unknown" || mode == "legacy-paused" {
				m.probeErr = sandbox.ErrSandboxPaused
			}
			const secret = "/workspace/first-only"
			if !legacy {
				m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(first.ws.scope)
			}
			m.files[secret] = "private"
			turn, end, err := svc.HoldWebAgentTurn(ctx, &types.QARequest{Session: session, CustomAgent: next})
			require.NoError(t, err)
			defer end()
			require.Equal(t, 1, manager.holds)
			require.Zero(t, manager.wakes+m.starts)
			require.Zero(t, m.stops)
			require.Equal(t, "private", m.files[secret])
			if mode == "peer" {
				manager.others = 1
			}
			call := logger.CloneContext(turn)
			tools := agents.webWorkspaceDeps().tools(call, webSID, manager)
			require.NotNil(t, tools.ws)
			require.NoError(t, tools.WriteSessionWorkspaceFile(call, webSID, "/workspace/notes.md", []byte("second")))
			_, err = tools.ExecShellCommand(call, webSID, "inspect", "", time.Minute, nil)
			require.Equal(t, 1, manager.holds)
			require.Equal(t, 1, manager.wakes)
			if legacy {
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				require.Zero(t, m.stops+m.markers+m.writes)
				require.Equal(t, map[string]string{secret: "private"}, m.files)
			} else if mode == "peer" {
				require.ErrorIs(t, err, sandbox.ErrSessionTurnActive)
				require.Zero(t, m.stops)
				require.Equal(t, "private", m.files[secret])
			} else {
				require.NoError(t, err)
				require.Equal(t, 1, m.stops)
				require.NotContains(t, m.files, secret)
				require.Equal(t, "second", m.files["/workspace/notes.md"])
			}
			end()
			require.Nil(t, ownWebTurn(call, webSID))
			require.Zero(t, manager.holds)
		})
	}
}

type failedRecoveryStat struct {
	*webTestManager
	err error
}

func (s failedRecoveryStat) StatSessionFile(context.Context, string, string) (*sandbox.RemoteStatEntry, error) {
	return nil, s.err
}

func TestWebWorkspaceRecoveryProbeFailure(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	head := &WorkspaceManifest{}
	head.Files = []WorkspaceFile{{Path: "a", SHA256: digestOf("saved")}}
	for _, err := range []error{context.DeadlineExceeded, ErrWorkspaceUnavailable, sandbox.ErrSandboxFileConflict} {
		w.SessionFileStore = failedRecoveryStat{m, err}
		require.ErrorIs(t, w.reconcileRecovery(ctx, &webLiveSession{}, head), err)
	}
}

type resumedOutputJob struct {
	webShellJobs
	got tools.ShellJobSubmitRequest
}

func (j *resumedOutputJob) SubmitShellJob(_ context.Context, _ interfaces.SessionRef, req tools.ShellJobSubmitRequest) (tools.ShellJobSubmission, error) {
	j.got = req
	return tools.ShellJobSubmission{Result: interfaces.WorkResult{Terminal: true, State: interfaces.WorkStateSucceeded}}, nil
}

type resumedOutputStore struct {
	*webTestManager
	before []sandbox.RemoteDirEntry
}

func (s resumedOutputStore) ListSessionFiles(ctx context.Context, sid, dir string) ([]sandbox.RemoteDirEntry, error) {
	if dir != "/workspace/output" {
		return s.webTestManager.ListSessionFiles(ctx, sid, dir)
	}
	if !s.running {
		return nil, sandbox.ErrSandboxStopped
	}
	if s.before == nil {
		return nil, &sandbox.RemoteError{Kind: sandbox.RemoteErrorKindNotFound}
	}
	return s.before, nil
}

func TestWebWorkspaceAsyncResumedOutput(t *testing.T) {
	for _, mode := range []string{"existing", "missing"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			manager := &stoppedAgentManager{webTestManager: m}
			m.probeErr = sandbox.ErrSandboxStopped
			w.shell, w.mgr = manager, manager
			dir := "/workspace/output"
			store := resumedOutputStore{webTestManager: m}
			if mode == "existing" {
				store.before = []sandbox.RemoteDirEntry{{Path: dir + "/old.txt", Type: sandbox.RemoteEntryFile, Size: 4, ModTime: time.Unix(5, 0)}}
			}
			w.SessionFileStore = store
			_, err := w.ListSessionFiles(ctx, webSID, dir)
			require.ErrorIs(t, err, sandbox.ErrSandboxPaused)
			job := &resumedOutputJob{}
			submit := webJobSubmitter{job, w}
			sub, err := submit.SubmitShellJob(ctx, w.sessionRef(), tools.ShellJobSubmitRequest{OutputDir: dir})
			require.NoError(t, err)
			require.Equal(t, 1, manager.wakes)
			require.True(t, job.got.OutputSeen)
			require.Len(t, job.got.OutputBefore, len(store.before))
			svc := &ShellJobService{listFiles: func(context.Context, string, string) ([]sandbox.RemoteDirEntry, error) {
				return append(store.before, sandbox.RemoteDirEntry{Path: dir + "/new.txt", Type: sandbox.RemoteEntryFile, Size: 3}), nil
			}}
			result := svc.applyOutputFiles(ctx, w.sessionRef(), sub.Result, sandbox.ShellJobMeta{OutputDir: job.got.OutputDir, OutputSeen: job.got.OutputSeen, OutputBefore: job.got.OutputBefore})
			require.Equal(t, []string{"sandbox:new.txt"}, result.OutputFiles)
		})
	}
}

func TestWebWorkspaceShellRetainsSyncUntilRecoveryRegistered(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	reg := &failedRecoveryRegistry{ActivityRegistry: background.NewMemoryActivityRegistry(nil)}
	reg.fail.Store(true)
	w.activity, w.recoveryRenewEvery = reg, 15*time.Millisecond
	m.duringExec = func() { m.files["/workspace/oversize"] = "draft" }
	_, err := w.ExecShellCommand(ctx, webSID, "write", "", time.Minute, nil)
	require.ErrorIs(t, err, sandbox.ErrIMProjectCapacity)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	items, err := reg.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, interfaces.ActivityKindSandboxWorkspaceSync, items[0].Kind)
	require.Eventually(t, func() bool { return reg.renewals.Load() >= 2 }, time.Second, 5*time.Millisecond)
	require.ErrorIs(t, w.beginLocked(ctx, &webLiveSession{}), ErrWorkspaceConflict)
	reg.fail.Store(false)
	require.Eventually(t, func() bool {
		items, err := reg.List(ctx, w.sessionRef())
		return err == nil && len(items) == 1 && items[0].Kind == interfaces.ActivityKindSandboxTerminalRecovery
	}, 2*time.Second, 5*time.Millisecond)
	l := lockWebSession(webSID)
	defer l.release(webSID)
	require.True(t, l.unsaved)
	require.Nil(t, l.syncLease)
	require.Nil(t, l.recoveryFallback)
	require.NoError(t, w.clearRecovery(ctx, l))
	items, err = reg.List(ctx, w.sessionRef())
	require.NoError(t, err)
	require.Empty(t, items)
}

type failingWebStorage struct {
	interfaces.StorageBackendResolver
	calls int
}

func (r *failingWebStorage) ResolveFileService(context.Context, *types.Tenant, string, string, string) (interfaces.FileService, string, error) {
	r.calls++
	return nil, "", context.DeadlineExceeded
}

func TestWebWorkspaceDisabledSkipsStorageFailure(t *testing.T) {
	ctx, s, m, _ := webToolsFixture(t)
	resolver := &failingWebStorage{}
	s.storageResolver = resolver
	d := s.webWorkspaceDeps()
	enabled, err := d.workspaceEligibility(ctx, 7)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, enabled)
	require.Equal(t, 1, resolver.calls)
	policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(s.db), now: time.Now}
	_, err = policy.WorkspacePolicySettings(workspacePolicyCtx(7, types.TenantRoleAdmin), 7, "", policyPatch(1, `{"web":false}`))
	require.NoError(t, err)
	enabled, err = d.workspaceEligibility(ctx, 7)
	require.NoError(t, err)
	require.False(t, enabled)
	require.Nil(t, d.tools(ctx, webSID, m))
	require.Equal(t, 1, resolver.calls)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	enabled, err = d.workspaceEligibility(cancelled, 7)
	require.False(t, enabled)
	require.ErrorIs(t, err, ErrWorkspacePolicyUnavailable)
	require.Equal(t, 1, resolver.calls)
}

func TestWebWorkspaceReservedCaseRetainsUserFiles(t *testing.T) {
	for _, rel := range []string{"Output/report.md", "Input/a.txt", ".Skills/a.txt", "code/.GIT/config", ".Octo-workspace-scope", ".Octo-restore-upload"} {
		t.Run(rel, func(t *testing.T) {
			ctx, s, m, w := webToolsFixture(t)
			w.activity = background.NewMemoryActivityRegistry(nil)
			file := "/workspace/" + rel
			m.files[file] = "draft"
			require.ErrorIs(t, w.prepareScope(ctx, &webLiveSession{}, true), ErrWorkspaceConflict)
			require.Zero(t, m.stops+m.markers)
			delete(m.files, file)
			svc := NewSandboxTerminalService(s.sandboxPinner, m, nil, nil, HostSandboxManager{}).WithWorkspace(s.fileService, nil, nil, w.activity)
			term, err := svc.EnsureSessionTerminal(ctx, webSID, SandboxPin{ConfigID: "cfg"}, sandbox.RemoteTerminalOptions{})
			require.NoError(t, err)
			m.files[file] = "draft"
			_, _, err = w.compareTree(ctx, &webLiveSession{}, nil)
			require.ErrorIs(t, err, ErrWorkspaceManifest)
			require.NoError(t, term.Session.Close())
			require.ErrorIs(t, term.OnClose(ctx), ErrWorkspaceManifest)
			require.Zero(t, m.stops)
			require.Equal(t, "draft", m.files[file])
			items, err := w.activity.List(ctx, w.sessionRef())
			require.NoError(t, err)
			require.Len(t, items, 1)
			require.Equal(t, interfaces.ActivityKindSandboxTerminalRecovery, items[0].Kind)
		})
	}
	ctx, _, m, w := webToolsFixture(t)
	require.NoError(t, w.begin(ctx))
	for _, rel := range []string{"output/artifact.txt", "input/upload.pdf", ".skills/s/SKILL.md", "code/.git/config", ".octo-restore-upload"} {
		m.files["/workspace/"+rel] = "runtime"
	}
	require.NoError(t, w.finish(ctx, nil))
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	require.NoError(t, err)
	require.Nil(t, head)
}

type prunedWorkspaceStore struct {
	*webTestManager
	visited []string
	walks   int
}

func (p *prunedWorkspaceStore) ListSessionFilesPruned(ctx context.Context, sid, root string, skip func(string) bool) ([]sandbox.RemoteDirEntry, error) {
	p.walks++
	for _, dir := range []string{"input", "output", ".skills", "artifacts", "code/.git", "code/.GIT", "Output", "Input", "project"} {
		if !skip(root + "/" + dir) {
			p.visited = append(p.visited, dir)
		}
	}
	return p.ListSessionFiles(ctx, sid, root)
}

func TestWebWorkspacePrunesRuntimeDirectories(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	w.layout.OutputDir = "/workspace/artifacts"
	store := &prunedWorkspaceStore{webTestManager: m}
	w.SessionFileStore = store
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte("body")))
	require.NoError(t, w.begin(ctx))
	require.Equal(t, 2, store.walks, "inspect and hydrate")
	m.files["/workspace/Output/report.md"] = "user data"
	require.ErrorIs(t, w.finish(ctx, nil), ErrWorkspaceManifest)
	require.Equal(t, 3, store.walks, "scan")
	for i := 0; i < 3; i++ {
		require.Equal(t, []string{"code/.GIT", "Output", "Input", "project"}, store.visited[i*4:(i+1)*4])
	}
}

func TestWebWorkspacePeerShellRejectsUnsafeActivity(t *testing.T) {
	for _, mode := range []string{"shell", "sync", "recovery", "other", "blank", "mismatched", "foreign", "dirty"} {
		t.Run(mode, func(t *testing.T) {
			ctx, _, m, w := webToolsFixture(t)
			reg := background.NewMemoryActivityRegistry(nil)
			w.activity = reg
			m.running = true
			m.files["/workspace/"+webScopeFile] = workspaceScopeDigest(w.ws.scope)
			title := "base:"
			item := interfaces.BackgroundActivity{Kind: interfaces.ActivityKindSandboxTerminal, ID: "peer", Title: title}
			require.NoError(t, reg.Add(ctx, w.sessionRef(), item, time.Minute, 0))
			item.ID = "other"
			switch mode {
			case "sync":
				item.Kind = interfaces.ActivityKindSandboxWorkspaceSync
			case "recovery":
				item.Kind = interfaces.ActivityKindSandboxTerminalRecovery
			case "shell", "other":
				item.Kind = mode
			case "blank":
				item.Title = ""
			case "mismatched":
				item.Title = "base:another"
			case "foreign":
				m.files["/workspace/"+webScopeFile] = digestOf("foreign")
			case "dirty":
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/new", []byte("direct")))
				m.files["/workspace/new"] = "local"
			}
			require.NoError(t, reg.Add(ctx, w.sessionRef(), item, time.Minute, 0))
			ran := false
			m.duringExec = func() { ran = true }
			_, err := w.ExecShellCommand(ctx, webSID, "inspect", "", time.Minute, nil)
			if mode == "dirty" {
				require.ErrorIs(t, err, sandbox.ErrSandboxFileConflict)
				require.Equal(t, "local", m.files["/workspace/new"])
			} else {
				require.ErrorIs(t, err, ErrWorkspaceConflict)
			}
			require.False(t, ran)
			require.Zero(t, m.stops+m.starts+m.markers)
		})
	}
}

func TestWebWorkspaceRepairRejectsBindingRace(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	m.running = true
	shell := &pinnedWebShell{webTestManager: m, binding: "original", replace: true}
	w.mgr, w.shell = shell, shell
	l := &webLiveSession{binding: "original", scope: w.ws.scope, unsaved: true}
	err := w.join(ctx, l, false)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.ErrorIs(t, err, sandbox.ErrBoundSandboxChanged)
	require.Equal(t, "original", shell.opts.ExpectedSandboxID)
	require.False(t, shell.executed)
	require.Zero(t, m.markers)
}
