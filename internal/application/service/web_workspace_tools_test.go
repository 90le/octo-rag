package service

import (
	"bytes"
	"context"
	"encoding/base64"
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
		files                        map[string]string
		starts, writes, stops, reads int
		running, chat                bool
		kind                         sandbox.SandboxType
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
	if strings.Contains(cmd, "cat /workspace/data.txt > /workspace/summary.txt") {
		m.files["/workspace/summary.txt"] = m.files["/workspace/data.txt"]
		m.files["/workspace/output/result"] = "temporary"
	}
	return &sandbox.ExecuteResult{}, nil
}

func (m *webTestManager) WriteSessionWorkspaceFileIfMatch(_ context.Context, _, file string, data []byte, _ string) error {
	m.writes++
	if !m.running {
		m.starts++
		m.running = true
	}
	m.files[file] = string(data)
	return nil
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
	require.Zero(t, m.starts+m.reads+m.writes)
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
	require.Zero(t, m.starts+m.writes+m.reads)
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
	ctx = WithSessionWorkspaceShares(ctx, shares)
	ws, sc, err := OpenSessionWorkspace(ctx, db, files, nil)
	require.NoError(t, err)
	req := SessionWorkspaceWriteRequest{RelPath: "notes.md", Data: []byte("ok")}
	_, err = ws.WriteFile(ctx, sc, req)
	require.NoError(t, err)
	shares.agent = nil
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
	require.Len(t, head.Files, 2)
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
	webShellJobs
	mgr *webTestManager
}

func (j webBackgroundTest) SubmitShellJob(context.Context, interfaces.SessionRef, tools.ShellJobSubmitRequest) (tools.ShellJobSubmission, error) {
	if j.mgr.files["/workspace/data.txt"] != "input" {
		return tools.ShellJobSubmission{}, ErrWorkspaceUnavailable
	}
	return tools.ShellJobSubmission{Background: true, Result: interfaces.WorkResult{ID: "job"}}, nil
}

func (j webBackgroundTest) Status(context.Context, interfaces.SessionRef, []string, interfaces.StatusOptions) ([]interfaces.WorkResult, error) {
	j.mgr.files["/workspace/async.txt"] = "finished"
	return []interfaces.WorkResult{{ID: "job", Terminal: true, State: interfaces.WorkStateSucceeded}}, nil
}

func TestWebWorkspaceBackgroundCompletion(t *testing.T) {
	ctx, _, m, w := webToolsFixture(t)
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/data.txt", []byte("input")))
	submit := webJobSubmitter{webBackgroundTest{mgr: m}, w}
	call, cancel := context.WithCancel(ctx)
	_, err := submit.SubmitShellJob(call, interfaces.SessionRef{TenantID: 7, SessionID: webSID}, tools.ShellJobSubmitRequest{})
	cancel()
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		l := lockWebSession(webSID)
		defer l.release(webSID)
		return l.active == 0
	}, 5*time.Second, 50*time.Millisecond)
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
	require.Error(t, run("folder/file", digestOf("wrong")))
	require.Error(t, run("link/sentinel", digest))
	require.Error(t, run("leaf", digest))
	read, err := os.ReadFile(filepath.Join(root, "folder/file"))
	require.NoError(t, err)
	require.Equal(t, digest, workspaceDigest(read))
	read, err = os.ReadFile(sentinel)
	require.NoError(t, err)
	require.Equal(t, "outside", string(read))
}
