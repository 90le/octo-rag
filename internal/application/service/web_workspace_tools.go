package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type webWorkspaceDeps struct {
	db       *gorm.DB
	files    interfaces.FileService
	resolver interfaces.StorageBackendResolver
	shares   access.SharedAgentFileLookup
}

// NewWebAgentService adds live share resolution without changing the existing constructors.
func NewWebAgentService(deps AgentServiceDeps, shares interfaces.AgentShareService) interfaces.AgentService {
	s := NewAgentServiceFromDeps(deps).(*agentService)
	s.workspaceShares = shares
	return s
}

func (s *agentService) webTools(ctx context.Context, sid string, cfg *types.AgentConfig, mgr sandbox.Manager) *webWorkspaceTools {
	if s.hostDesktop || cfg == nil || cfg.SkillInstallMode() || types.HasIMKnowledgeScope(ctx) || types.IsIMSandboxTurn(ctx) {
		return nil
	}
	deps := webWorkspaceDeps{s.db, s.fileService, s.storageResolver, s.workspaceShares}
	return deps.tools(ctx, sid, mgr)
}

type webWorkspaceTools struct {
	sandbox.SessionFileStore
	mgr    sandbox.Manager
	shell  sandbox.SessionShellExecutor
	sid    string
	ws     *SessionWorkspaceService
	shares access.SharedAgentFileLookup
}

// Only opt into manifest storage for the ordinary, isolated remote layout.
// Once selected, failed admission must never fall back to the raw filesystem.
func (d webWorkspaceDeps) tools(ctx context.Context, sid string, mgr sandbox.Manager) *webWorkspaceTools {
	if d.db == nil || mgr == nil || mgr.GetType() == sandbox.SandboxTypeHost || mgr.GetType() == sandbox.SandboxTypeDisabled {
		return nil
	}
	p, _ := types.PrincipalFromContext(ctx)
	if p.Type != types.PrincipalWebUser {
		return nil
	}
	store := sessionSandboxFileStore(mgr)
	if store == nil {
		return nil
	}
	w := &webWorkspaceTools{SessionFileStore: store, mgr: mgr, shell: sessionSandboxShellExecutor(mgr), sid: sid, shares: d.shares}
	if provider, ok := mgr.(sandbox.SessionWorkspaceLayoutProvider); ok {
		layout, err := provider.SessionWorkspaceLayout(ctx, sid)
		if err != nil {
			return w
		}
		if layout.Root != sandbox.SessionWorkspaceRoot {
			return nil
		}
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	fs := d.files
	if d.resolver != nil {
		live, provider, err := d.resolver.ResolveFileService(ctx, &types.Tenant{ID: tenant}, "", "", "")
		if provider != "" && provider != "local" {
			return nil
		}
		if err != nil {
			return w
		}
		fs = live
	}
	driver, ok := fs.(workspaceDriver)
	if fs == nil {
		return w
	}
	if !ok || !driver.SupportsWorkspaceObjects() {
		return nil
	}
	policy := TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(d.db)}
	settings, _, err := policy.loadWorkspaceSettings(ctx, tenant)
	if err != nil {
		return w
	}
	if !settings.Defaults.allows("web", false) {
		return nil
	}
	call, err := w.caller(ctx, sid)
	if err == nil {
		w.ws, _, err = OpenSessionWorkspace(call, d.db, d.files, d.resolver)
	}
	if err != nil {
		logger.Warnf(ctx, "[workspace] web admission failed: %v", err)
	}
	return w
}

// The server's delegation binding and the shared filesystem route must agree.
// Change only the IO context, retaining the worker's access level and cancellation.
func (w *webWorkspaceTools) caller(ctx context.Context, sid string) (context.Context, error) {
	if sid != w.sid || sid == "" || types.CheckSharedSandboxCaller(ctx) != nil || agentSandboxBlocked(ctx) {
		return nil, ErrWorkspaceUnavailable
	}
	active, _ := types.SessionIDFromContext(ctx)
	parent := types.SharedSandboxSessionIDFromContext(ctx)
	if b := collaboration.FromContext(ctx); b != nil && b.Child != nil {
		caller := types.CallerFromContext(ctx)
		if b.Closing || parent != sid || b.Scope.SessionID != sid || b.Scope.UserID != caller.UserID || b.Scope.TenantID != caller.TenantID ||
			(active != sid && active != b.Child.Member.SessionID) {
			return nil, ErrWorkspaceUnavailable
		}
		ctx = collaboration.WithBinding(ctx, nil)
	} else if active != sid || parent != "" {
		return nil, ErrWorkspaceUnavailable
	}
	return WithSessionWorkspaceShares(types.WithSessionID(ctx, sid), w.shares), nil
}

type webRevisionKey struct{}

func (w *webWorkspaceTools) WithWorkspaceRevision(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, webRevisionKey{}, id)
}

func webPath(file string) (string, bool, error) {
	if file != path.Clean(file) || strings.Contains(file, "\\") {
		return "", false, ErrWorkspaceManifest
	}
	if file == sandbox.SessionWorkspaceRoot {
		return "", true, nil
	}
	rel, ok := strings.CutPrefix(file, sandbox.SessionWorkspaceRoot+"/")
	if !ok {
		return "", false, nil
	}
	first, _, _ := strings.Cut(rel, "/")
	switch first {
	case "input", "output", ".skills":
		return "", false, nil
	case "project":
		if file == projectRoot {
			return "", true, nil
		}
	}
	rel, err := workspace.IMWorkspaceRelative(file)
	if err != nil || strings.HasPrefix(rel, webRestorePrefix) || !restorableProjectPath(rel) {
		return "", false, ErrWorkspaceManifest
	}
	return rel, true, nil
}

func (w *webWorkspaceTools) route(ctx context.Context, sid, file string) (context.Context, string, bool, error) {
	call, err := w.caller(ctx, sid)
	if err != nil || w.ws == nil {
		return nil, "", false, ErrWorkspaceUnavailable
	}
	rel, persistent, err := webPath(file)
	if !persistent && ctx.Value(webRevisionKey{}) != nil {
		return nil, "", false, ErrWorkspaceManifest
	}
	return call, rel, persistent, err
}

func (w *webWorkspaceTools) ListSessionFiles(ctx context.Context, sid, dir string) (out []sandbox.RemoteDirEntry, err error) {
	call, rel, local, err := w.route(ctx, sid, dir)
	if err != nil {
		return nil, err
	}
	if !local {
		err = w.remote(call, func() error {
			var e error
			out, e = w.SessionFileStore.ListSessionFiles(call, sid, dir)
			return e
		})
		return out, err
	}
	items, err := w.ws.ListFiles(call, w.ws.scope, path.Join(projectRoot, rel))
	if err != nil {
		return nil, err
	}
	for _, v := range items {
		name := path.Base(v.Path)
		out = append(out, sandbox.RemoteDirEntry{Name: name, Path: path.Join(dir, name), Type: v.Type, Size: v.Size, ModTime: v.ModTime})
	}
	return out, nil
}

func (w *webWorkspaceTools) ListWorkspaceVersions(ctx context.Context, sid, file string, limit int) ([]sandbox.IMWorkspaceVersion, error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil || !local || limit <= 0 {
		return nil, ErrWorkspaceUnavailable
	}
	history, incomplete, err := w.ws.listVersionHistory(call, w.ws.scope, rel, 0)
	if err != nil {
		return nil, err
	}
	var out []sandbox.IMWorkspaceVersion
	for i := len(history) - 1; i >= 0 && len(out) < min(10, limit); i-- {
		v := history[i]
		entry := sandbox.IMWorkspaceVersion{HistoryIncomplete: incomplete, RevisionID: v.RevisionID, Sequence: v.Sequence, Size: v.Size, SHA256: v.SHA256}
		if !incomplete {
			entry.FileVersion = i + 1
			entry.TotalVersions = len(history)
		}
		out = append(out, entry)
	}
	return out, nil
}

func (w *webWorkspaceTools) StatSessionFileWithDigest(ctx context.Context, sid, file string) (stat *sandbox.RemoteStatEntry, digest string, inline []byte, err error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return nil, "", nil, err
	}
	if !local {
		err = w.remote(call, func() error {
			var e error
			stat, e = w.SessionFileStore.StatSessionFile(call, sid, file)
			return e
		})
		return stat, "", nil, err
	}
	if rev, ok := ctx.Value(webRevisionKey{}).(string); ok {
		v, err := w.ws.read(call, w.ws.scope, rel, rev, 8<<20)
		if err != nil {
			return nil, "", nil, err
		}
		return &sandbox.RemoteStatEntry{Path: file, Type: sandbox.RemoteEntryFile, Size: v.Size}, v.SHA256, v.Data, nil
	}
	stat, digest, _, err = w.ws.StatFile(call, w.ws.scope, rel)
	if stat != nil {
		stat.Path = file
	}
	return stat, digest, nil, err
}

func (w *webWorkspaceTools) StatSessionFile(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	stat, _, _, err := w.StatSessionFileWithDigest(ctx, sid, file)
	return stat, err
}

func (w *webWorkspaceTools) ReadSessionFile(ctx context.Context, sid, file string) (data []byte, err error) {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return nil, err
	}
	if !local {
		err = w.remote(call, func() error {
			var e error
			data, e = w.SessionFileStore.ReadSessionFile(call, sid, file)
			return e
		})
		return data, err
	}
	rev, _ := ctx.Value(webRevisionKey{}).(string)
	v, err := w.ws.read(call, w.ws.scope, rel, rev, 8<<20)
	return v.Data, err
}

func (w *webWorkspaceTools) WriteSessionWorkspaceFile(ctx context.Context, sid, file string, data []byte) error {
	return w.WriteSessionWorkspaceFileIfMatch(ctx, sid, file, data, "")
}

func (w *webWorkspaceTools) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, file string, data []byte, expected string) error {
	call, rel, local, err := w.route(ctx, sid, file)
	if err != nil {
		return err
	}
	if !local {
		return w.remote(call, func() error {
			if writer, ok := w.SessionFileStore.(sandbox.AtomicSessionFileWriter); ok {
				return writer.WriteSessionWorkspaceFileIfMatch(call, sid, file, data, expected)
			}
			if expected != "" {
				return sandbox.ErrSandboxCASUnsupported
			}
			return w.SessionFileStore.WriteSessionWorkspaceFile(call, sid, file, data)
		})
	}
	_, err = w.ws.WriteFile(call, w.ws.scope, SessionWorkspaceWriteRequest{RelPath: rel, Data: data, ExpectedSHA256: expected})
	return err
}

// The session lock protects admission, the hydrated generation and publication.
// Never hold it across a user command or the lifetime of a terminal.
type webLiveSession struct {
	sync.Mutex
	users   int // protected by webSessions
	active  int
	scope   WorkspaceScope
	base    *WorkspaceManifest
	lookup  map[string]string
	retry   bool
	owned   bool
	binding string
}

var webSessions = struct {
	sync.Mutex
	byID map[string]*webLiveSession
}{byID: make(map[string]*webLiveSession)}

func lockWebSession(sid string) *webLiveSession {
	webSessions.Lock()
	l := webSessions.byID[sid]
	if l == nil {
		l = &webLiveSession{}
		webSessions.byID[sid] = l
	}
	l.users++
	webSessions.Unlock()
	l.Lock()
	return l
}

func (l *webLiveSession) release(sid string) {
	webSessions.Lock()
	l.users--
	if l.users == 0 && l.active == 0 && !l.retry {
		delete(webSessions.byID, sid)
	}
	webSessions.Unlock()
	l.Unlock()
}

func (w *webWorkspaceTools) join(ctx context.Context, l *webLiveSession, hydrate bool) error {
	if w.ws == nil {
		return ErrWorkspaceUnavailable
	}
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	if l.active > 0 {
		if l.scope != w.ws.scope {
			return ErrWorkspaceConflict
		}
	} else {
		if hydrate && head != nil {
			if err := w.hydrate(ctx, head); err != nil {
				return err
			}
		}
		// A panel reconnect may attach to an older running sandbox. Merely
		// closing it must never roll back a newer direct edit.
		l.lookup = nil
		if !hydrate {
			l.lookup = make(map[string]string)
			if err := w.scan(ctx, func(rel string, data []byte) error {
				l.lookup[rel] = workspaceDigest(data)
				return nil
			}); err != nil {
				return err
			}
		}
		l.base = head
		l.scope = w.ws.scope
	}
	l.active++
	return nil
}

func (w *webWorkspaceTools) hydrate(ctx context.Context, head *WorkspaceManifest) error {
	if err := validateProjectCapacity(head.Files); err != nil {
		return err
	}
	writer, ok := w.SessionFileStore.(sandbox.AtomicSessionFileWriter)
	if !ok {
		return sandbox.ErrSandboxCASUnsupported
	}
	for _, f := range head.Files {
		file := sandbox.SessionWorkspaceRoot + "/" + f.Path
		if rel, local, err := webPath(file); err != nil || !local || rel != f.Path || workspace.LegacyProjectPrefix(f.Path) {
			return ErrWorkspaceManifest
		}
		v, err := w.ws.ReadVersion(ctx, w.ws.scope, f.Path, head.RevisionID)
		if err != nil {
			return err
		}
		if v.SHA256 != f.SHA256 {
			return ErrWorkspaceConflict
		}
		if err := w.restoreFile(ctx, writer, file, v); err != nil {
			return err
		}
	}
	// Recheck after the last remote write, before handing over the shell.
	live, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	if live == nil || live.RevisionID != head.RevisionID {
		return ErrWorkspaceConflict
	}
	return nil
}

// The backend atomic writer accepts at most 8 MiB. Larger objects use
// private random parts and a single digest-verified rename. The helper never
// interpolates filenames into code and opens each component relative to a
// directory descriptor. A failed or interrupted transfer cannot publish parts.
const (
	webRestorePrefix  = ".octo-restore-"
	webRestoreProgram = `import base64,hashlib,os,stat,sys
name,token,count,digest=sys.argv[1:]
parts=base64.b64decode(name).decode().split("/")
if any(p in ("",".","..") for p in parts): raise ValueError()
flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
root=os.open("/workspace",flags)
parent=root
tmp=token+"final"
chunks=[token+str(i) for i in range(int(count))]
try:
 for part in parts[:-1]:
  try: os.mkdir(part,0o700,dir_fd=parent)
  except FileExistsError: pass
  parent=os.open(part,flags,dir_fd=parent)
 try:
  old=os.stat(parts[-1],dir_fd=parent,follow_symlinks=False)
  if not stat.S_ISREG(old.st_mode) or old.st_nlink!=1: raise ValueError()
 except FileNotFoundError: pass
 h=hashlib.sha256()
 fd=os.open(tmp,os.O_WRONLY|os.O_NOFOLLOW|os.O_CREAT|os.O_EXCL,0o600,dir_fd=root)
 with os.fdopen(fd,"wb") as out:
  for chunk in chunks:
   src=os.open(chunk,os.O_RDONLY|os.O_NOFOLLOW|os.O_NONBLOCK,dir_fd=root)
   with os.fdopen(src,"rb") as inp:
    if not stat.S_ISREG(os.fstat(src).st_mode): raise ValueError()
    data=inp.read((8<<20)+1)
    if len(data)>8<<20: raise ValueError()
    h.update(data)
    out.write(data)
 if h.hexdigest()!=digest: raise ValueError()
 os.replace(tmp,parts[-1],src_dir_fd=root,dst_dir_fd=parent)
finally:
 for item in chunks+[tmp]:
  try: os.unlink(item,dir_fd=root)
  except FileNotFoundError: pass`
)

func (w *webWorkspaceTools) restoreFile(ctx context.Context, writer sandbox.AtomicSessionFileWriter, file string, v SessionWorkspaceReadResult) error {
	const chunk = 8 << 20
	if len(v.Data) <= chunk {
		return writer.WriteSessionWorkspaceFileIfMatch(ctx, w.sid, file, v.Data, "")
	}
	if len(v.Data) > sandbox.IMMaxProjectFileBytes || w.shell == nil {
		return ErrWorkspaceUnavailable
	}
	token := webRestorePrefix + uuid.NewString() + "-"
	count := 0
	for start := 0; start < len(v.Data); start += chunk {
		part := fmt.Sprintf("%s/%s%d", sandbox.SessionWorkspaceRoot, token, count)
		if err := writer.WriteSessionWorkspaceFileIfMatch(ctx, w.sid, part, v.Data[start:min(start+chunk, len(v.Data))], ""); err != nil {
			return err
		}
		count++
	}
	name := base64.StdEncoding.EncodeToString([]byte(strings.TrimPrefix(file, sandbox.SessionWorkspaceRoot+"/")))
	cmd := fmt.Sprintf(`for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c '%s' %s %s %d %s
done
exit 127`, webRestoreProgram, name, token, count, v.SHA256)
	res, err := w.shell.ExecShellCommand(ctx, w.sid, cmd, sandbox.SessionWorkspaceRoot, time.Minute, nil)
	if err != nil {
		return err
	}
	if res == nil || res.ExitCode != 0 {
		return ErrWorkspaceUnavailable
	}
	return nil
}

type boundedWebReader interface {
	ReadSessionFileBounded(context.Context, string, string, int64) ([]byte, error)
}

func (w *webWorkspaceTools) scan(ctx context.Context, visit func(string, []byte) error) error {
	entries, err := w.SessionFileStore.ListSessionFiles(ctx, w.sid, sandbox.SessionWorkspaceRoot)
	if err != nil {
		return err
	}
	reader, ok := w.SessionFileStore.(boundedWebReader)
	if !ok {
		return ErrWorkspaceUnavailable
	}
	var total int64
	count := 0
	for _, entry := range entries {
		rel, under := strings.CutPrefix(entry.Path, sandbox.SessionWorkspaceRoot+"/")
		if entry.Type != sandbox.RemoteEntryFile || !under || workspace.LegacyProjectPrefix(rel) || strings.HasPrefix(rel, webRestorePrefix) || strings.Contains("/"+strings.ToLower(rel)+"/", "/.git/") {
			continue
		}
		if !restorableProjectPath(rel) {
			return ErrWorkspaceManifest
		}
		if entry.Size < 0 || entry.Size > sandbox.IMMaxProjectFileBytes || entry.Size > sandbox.IMMaxProjectBytes-total {
			return sandbox.ErrIMProjectCapacity
		}
		count++
		if count > sandbox.IMMaxProjectFiles {
			return sandbox.ErrIMProjectCapacity
		}
		total += entry.Size
		data, err := reader.ReadSessionFileBounded(ctx, w.sid, entry.Path, max(1, entry.Size))
		if err != nil {
			return err
		}
		if int64(len(data)) != entry.Size {
			return ErrWorkspaceConflict
		}
		if err := visit(rel, data); err != nil {
			return err
		}
	}
	return nil
}

// Omitted files stay in the manifest. Never infer a deletion from an incomplete
// provider listing. Compare against the hydrated revision, not a newer head.
func (w *webWorkspaceTools) syncBack(ctx context.Context, l *webLiveSession) error {
	head, err := w.ws.manifest(ctx, w.ws.scope, "")
	if err != nil {
		return err
	}
	var deps *types.WorkspaceSourceDeps
	var sources []types.KnowledgeOriginalRef
	var refs []types.WorkspaceSourceRef
	if l.base != nil {
		for _, f := range l.base.Files {
			deps = mergeWorkspaceDeps(deps, f.SourceDeps)
			sources = append(sources, f.Sources...)
			refs = append(refs, f.SourceRefs...)
		}
	}
	var edits []WorkspaceDeltaWithDeps
	used := map[string]bool{}
	candidate := &WorkspaceManifest{}
	if head != nil {
		candidate.Files = append(candidate.Files, head.Files...)
	}
	err = w.scan(ctx, func(rel string, data []byte) error {
		size := int64(len(data))
		digest := workspaceDigest(data)
		base, _ := projectFile(l.base, rel)
		if digest == base.SHA256 || digest == l.lookup[rel] {
			return nil
		}
		old, _ := projectFile(head, rel)
		if digest == old.SHA256 {
			return nil
		}
		if old.SHA256 != base.SHA256 {
			return sandbox.ErrSandboxFileConflict
		}
		if _, err := validateProjectWrite(candidate, SessionWorkspaceWriteRequest{RelPath: rel, Data: data}); err != nil {
			return err
		}
		if old.FileID == "" {
			old = WorkspaceFile{FileID: allocateProjectFileID(w.ws.scope, head, used, rel), Path: rel, Kind: "file"}
			candidate.Files = append(candidate.Files, old)
		}
		for i := range candidate.Files {
			if candidate.Files[i].Path == rel {
				candidate.Files[i].Size = size
			}
		}
		edits = append(edits, WorkspaceDeltaWithDeps{SourceDeps: deps, WorkspaceDelta: WorkspaceDelta{
			FileID: old.FileID, Kind: old.Kind, Path: rel, Size: size, SHA256: digest, Sources: sources, SourceRefs: refs,
			Open: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(data)), nil },
		}})
		return nil
	})
	if err != nil {
		return err
	}
	// A sibling direct edit could otherwise become a false new baseline for
	// bytes still visible in a second PTY. Never advance across that revision.
	if len(edits) == 0 {
		return nil
	}
	if (head == nil) != (l.base == nil) || head != nil && head.RevisionID != l.base.RevisionID {
		return ErrWorkspaceConflict
	}
	req := WorkspaceTurnRequest{OperationID: uuid.NewString(), TurnID: uuid.NewString(), LeaseID: uuid.NewString(), ReserveActualBytes: true, ExpiresAt: time.Now().UTC().Add(5 * time.Minute)}
	if head != nil {
		req.BaseRevision = head.RevisionID
		req.ExpectedRevision = head.RevisionID
		req.Runtime = head.Runtime
	}
	turn, err := w.ws.store.BeginTurn(ctx, w.ws.scope, req, w.ws.fence, w.ws.runtime)
	if err != nil {
		return err
	}
	saved, err := turn.SaveWithSourceDeps(ctx, edits)
	if err == nil {
		l.base = saved
		for _, edit := range edits {
			delete(l.lookup, edit.Path)
		}
	}
	return err
}

func (w *webWorkspaceTools) begin(ctx context.Context) error {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	return w.join(ctx, l, true)
}

func (w *webWorkspaceTools) finish(ctx context.Context, authErr error) error {
	l := lockWebSession(w.sid)
	defer l.release(w.sid)
	l.active--
	if authErr == nil {
		authErr = w.syncBack(ctx, l)
	}
	if l.active == 0 && l.owned {
		return errors.Join(authErr, w.reclaim(ctx, l))
	}
	return authErr
}

func (w *webWorkspaceTools) remote(ctx context.Context, run func() error) (err error) {
	if err = w.begin(ctx); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.finish(ctx, ctx.Err())) }()
	return run()
}

func (w *webWorkspaceTools) ExecShellCommand(ctx context.Context, sid, cmd, dir string, timeout time.Duration, env map[string]string) (*sandbox.ExecuteResult, error) {
	res, _, err := w.ExecShellCommandWithOutputSnapshot(ctx, sid, cmd, sandbox.ShellExecOptions{WorkDir: dir, Timeout: timeout, Env: env}, "")
	return res, err
}

func (w *webWorkspaceTools) ExecShellCommandWithOutputSnapshot(ctx context.Context, sid, cmd string, opts sandbox.ShellExecOptions, dir string) (result *sandbox.ExecuteResult, snapshot *sandbox.ShellOutputSnapshot, err error) {
	call, err := w.caller(ctx, sid)
	if err != nil {
		return nil, nil, err
	}
	err = w.remote(call, func() error {
		var e error
		if combined, ok := w.shell.(interface {
			ExecShellCommandWithOutputSnapshot(context.Context, string, string, sandbox.ShellExecOptions, string) (*sandbox.ExecuteResult, *sandbox.ShellOutputSnapshot, error)
		}); ok {
			result, snapshot, e = combined.ExecShellCommandWithOutputSnapshot(call, sid, cmd, opts, dir)
		} else {
			result, e = w.shell.ExecShellCommand(call, sid, cmd, opts.WorkDir, opts.Timeout, opts.Env)
		}
		return e
	})
	return result, snapshot, err
}

type webShellJobs interface {
	tools.ShellJobSubmitter
	Status(context.Context, interfaces.SessionRef, []string, interfaces.StatusOptions) ([]interfaces.WorkResult, error)
	EndShellJobRun(interfaces.SessionRef, string)
	HoldSkillEnvCapture(context.Context, interfaces.SessionRef, string, func(context.Context))
}
type webJobSubmitter struct {
	webShellJobs
	web *webWorkspaceTools
}

func (s webJobSubmitter) SubmitShellJob(ctx context.Context, ref interfaces.SessionRef, req tools.ShellJobSubmitRequest) (tools.ShellJobSubmission, error) {
	call, err := s.web.caller(ctx, ref.SessionID)
	if err != nil {
		return tools.ShellJobSubmission{}, err
	}
	if err = s.web.begin(call); err != nil {
		return tools.ShellJobSubmission{}, err
	}
	sub, err := s.webShellJobs.SubmitShellJob(call, ref, req)
	if err != nil || !sub.Background {
		return sub, errors.Join(err, s.web.finish(call, err))
	}
	go s.wait(context.WithoutCancel(call), ref, sub.Result.ID)
	return sub, nil
}

func (s webJobSubmitter) wait(ctx context.Context, ref interfaces.SessionRef, id string) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for range tick.C {
		poll, cancel := context.WithTimeout(ctx, 10*time.Second)
		status, err := s.Status(poll, ref, []string{id}, interfaces.StatusOptions{Detailed: true})
		cancel()
		if err == nil && len(status) == 1 && status[0].State == interfaces.WorkStateUnknown {
			err = interfaces.ErrWorkNotFound
		}
		if err == nil && len(status) == 1 && !status[0].Terminal {
			continue
		}
		if err == nil && len(status) != 1 {
			err = interfaces.ErrWorkNotFound
		}
		done, cancel := context.WithTimeout(ctx, time.Minute)
		if err := s.web.finish(done, err); err != nil {
			logger.Warnf(ctx, "[workspace] background sync failed: %v", err)
		}
		cancel()
		return
	}
}
