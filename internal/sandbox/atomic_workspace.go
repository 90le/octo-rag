package sandbox

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
)

// ErrSandboxFileConflict means the conditional writer did not replace the file.
var ErrSandboxFileConflict = errors.New("sandbox: file modified concurrently")

// ErrSandboxCASUnsupported means no conditional write was attempted.
var ErrSandboxCASUnsupported = errors.New("sandbox: atomic conditional write requires python3 in sandbox image")

// Only fixed interpreter paths are trusted. File names and content never
// enter the shell program. Drain stdin before reporting an unavailable image.
const workspacePythonProbe = `for p in /usr/local/bin/python3 /usr/bin/python3; do
 [ -x "$p" ] && exec "$p" -I -B -S -c "$1" "$2" "$3" "$4" "$5"
done
while IFS= read -r line; do :; done
exit 127`

// AtomicSessionFileWriter compares and replaces the same file at the backend.
// A conflict guarantees no replacement. Transport failures must not be retried.
type AtomicSessionFileWriter interface {
	WriteSessionWorkspaceFileIfMatch(ctx context.Context, sessionID, filePath string, content []byte, expectedSHA256 string) error
}

//go:embed atomic_workspace.py
var atomicWorkspaceHelper string

// AtomicCreateOnly publishes a file only if no directory entry already
// exists at its destination. An empty expectation still allows replacement.
const AtomicCreateOnly = "absent"

const workspaceConflictExit = 6

// WriteSessionWorkspaceFileIfMatch runs a fixed compare-and-replace helper on the bound machine.
func (m *SessionBoundManager) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, file string, body []byte, expected string) error {
	if err := m.requireRemoteBackend(); err != nil {
		return err
	}
	// An empty digest means create or replace under the same directory lock.
	if strings.TrimSpace(sid) == "" || (expected != "" && expected != AtomicCreateOnly && !validIMSkillHex(expected, 64)) || len(body) > 8<<20 {
		return errors.New("sandbox: invalid conditional write")
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	if path.Clean(file) != file || strings.Contains(file, "\\") || strings.TrimSpace(file) != file {
		return errors.New("sandbox: invalid workspace file")
	}
	if types.IsIMSandboxTurn(ctx) {
		return m.writeIMWorkspaceVersion(ctx, sid, file, body, expected, digest)
	}
	sc, err := m.scope(ctx, sid)
	if err != nil {
		return err
	}
	clean, err := workspace.CleanWriteFileIn(sc.layout, file)
	if err != nil {
		return err
	}
	if !workspace.IsUnder(clean, sc.layout.Root) {
		return errors.New("sandbox: invalid workspace file")
	}
	ctx, release, err := m.admitUser(ctx, sc, "file")
	if err != nil {
		return err
	}
	defer release()
	handle, err := m.resolveScope(ctx, sc)
	if err != nil {
		return err
	}
	if sc.user {
		err = m.prepareSessionDirs(ctx, handle, DefaultSandboxExecUser, sc.layout.InputDir, sc.layout.OutputDir)
	} else {
		err = m.ensureSessionWorkspaceDirs(ctx, handle, SessionOutputRoot)
	}
	if err != nil {
		return err
	}
	result, err := m.client.Exec(ctx, handle, workspaceWriteRequest(sc.layout.Root, clean, expected, digest, body))
	if err != nil {
		return err
	}
	return checkWorkspaceWrite(remoteExecuteResult(result, nil, 0), digest)
}

func workspaceWriteRequest(root, clean, expected, digest string, body []byte) RemoteExecRequest {
	return RemoteExecRequest{
		Command: "/bin/sh", Args: []string{"-c", workspacePythonProbe, "_", atomicWorkspaceHelper, clean, expected, digest, fmt.Sprint(len(body))},
		User: DefaultSandboxExecUser, WorkDir: root, Stdin: string(body), MaxOutputBytes: 256, Timeout: IMMaxCommandTime,
	}
}

func (m *SessionBoundManager) writeIMWorkspaceVersion(ctx context.Context, sid, file string, body []byte, expected, digest string) error {
	id, err := expectedIMSandbox(ctx, sid)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if err != nil || !ok || !grant.AllowShell || grant.SessionID != sid || !types.HasIMKnowledgeScope(ctx) || grant.Revalidate(ctx) != nil {
		return types.ErrIMSandboxDenied
	}
	clean, err := cleanSessionWorkspaceWritePath(file)
	if err != nil || !workspace.IsUnder(clean, SessionWorkspaceRoot) {
		return types.ErrIMSandboxDenied
	}
	result, err := m.execIMRequest(ctx, sid, id, workspaceWriteRequest(SessionWorkspaceRoot, clean, expected, digest, body))
	if err != nil {
		return err
	}
	if grant.Revalidate(ctx) != nil {
		return types.ErrIMSandboxDenied
	}
	return checkWorkspaceWrite(result, digest)
}

func checkWorkspaceWrite(result *ExecuteResult, digest string) error {
	if result != nil && !result.Killed && result.ExitCode == 127 {
		return ErrSandboxCASUnsupported
	}
	if result != nil && !result.Killed && result.Stderr == "" {
		switch result.ExitCode {
		case workspaceConflictExit:
			return ErrSandboxFileConflict
		case 0:
			if result.Stdout == digest {
				return nil
			}
		}
	}
	return errors.New("sandbox: conditional workspace write unconfirmed")
}
