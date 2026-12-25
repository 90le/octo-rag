package sandbox

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
)

// Controlled project transfer limits. They fit inside the 256 MiB IM
// workspace together with inputs, Skill packages and this turn's outputs.
const (
	IMMaxProjectFiles         = 1000
	IMMaxProjectDepth         = 16
	IMMaxProjectPathBytes     = 1024
	IMMaxProjectFileBytes     = 32 << 20
	IMMaxProjectBytes         = 128 << 20
	IMMaxProjectManifestBytes = 112 << 10
)

var (
	// ErrIMProjectExists rejects an overwrite attempt during restore.
	ErrIMProjectExists = errors.New("octo sandbox: project file already exists")
	// ErrIMProjectCapacity rejects a project tree or file beyond its limit.
	ErrIMProjectCapacity = errors.New("octo sandbox: project capacity limit exceeded")
	// ErrIMProjectInvalid rejects unsafe, changed or malformed project content.
	ErrIMProjectInvalid = errors.New("octo sandbox: project content rejected")
)

// IMProjectFile is one validated regular file returned in a sealed snapshot.
type IMProjectFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// IMProjectSnapshot is the bounded, non-following view of the project working
// copy. Digest covers sorted relative paths, sizes and file digests.
type IMProjectSnapshot struct {
	Present    bool            `json:"present"`
	Digest     string          `json:"digest"`
	TotalBytes int64           `json:"total_bytes"`
	Files      []IMProjectFile `json:"files"`
}

// IMProjectFileStore is the narrow project-area capability. Callers use the
// dedicated project methods, not generic session writes, Shell write paths or
// Skill staging markers.
type IMProjectFileStore interface {
	RestoreIMProjectFile(
		context.Context, string, string, string, string, int64, io.Reader,
	) error
	InspectIMProject(context.Context, string, string) (IMProjectSnapshot, error)
	ReadIMProjectFile(
		context.Context, string, string, string, string, int64, int64,
	) ([]byte, error)
}

//go:embed im_project.py
var imProjectHelper string

func imProjectRequest(action string, args ...string) RemoteExecRequest {
	return imProjectRequestAt(SessionProjectRoot, action, args...)
}

func imProjectRequestAt(root, action string, args ...string) RemoteExecRequest {
	argv := []string{
		"-I", "-B", "-S", "-c", imProjectHelper, root, action,
	}
	argv = append(argv, args...)
	return RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: argv,
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime,
	}
}

func validateIMProjectContext(ctx context.Context, sessionID, sandboxID string) (types.IMSandboxGrant, error) {
	expected, err := expectedIMSandbox(ctx, sessionID)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if err != nil || expected != sandboxID || !ok || grant.SessionID != sessionID ||
		!grant.AllowProject || !types.HasIMKnowledgeScope(ctx) || grant.Revalidate(ctx) != nil {
		return types.IMSandboxGrant{}, types.ErrIMSandboxDenied
	}
	return grant, nil
}

func imProjectResultError(result *ExecuteResult) error {
	if result == nil {
		return ErrIMProjectInvalid
	}
	switch result.ExitCode {
	case 0:
		return nil
	case 4:
		return ErrIMProjectCapacity
	case 5:
		return ErrIMProjectExists
	default:
		return ErrIMProjectInvalid
	}
}

func imProjectDigest(files []IMProjectFile) string {
	digest := sha256.New()
	for _, file := range files {
		raw := []byte(file.Path)
		_, _ = fmt.Fprintf(digest, "%d:%s:%d:%s\n", len(raw), raw, file.Size, file.SHA256)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func validateIMProjectSnapshot(snapshot IMProjectSnapshot) error {
	if !validIMSkillHex(snapshot.Digest, 64) || snapshot.TotalBytes < 0 ||
		snapshot.TotalBytes > IMMaxProjectBytes || len(snapshot.Files) > IMMaxProjectFiles {
		return ErrIMProjectInvalid
	}
	if !snapshot.Present && len(snapshot.Files) != 0 {
		return ErrIMProjectInvalid
	}
	var total int64
	previous := ""
	for _, file := range snapshot.Files {
		clean, err := workspace.CleanProjectRelativePathIn(RemoteWorkspaceLayout(), file.Path)
		if err != nil || clean != file.Path || file.Path <= previous || file.Size < 0 ||
			file.Size > IMMaxProjectFileBytes || !validIMSkillHex(file.SHA256, 64) ||
			strings.Count(file.Path, "/") > IMMaxProjectDepth {
			return ErrIMProjectInvalid
		}
		if file.Size > IMMaxProjectBytes-total {
			return ErrIMProjectInvalid
		}
		total += file.Size
		previous = file.Path
	}
	if total != snapshot.TotalBytes || imProjectDigest(snapshot.Files) != snapshot.Digest {
		return ErrIMProjectInvalid
	}
	return nil
}

// RestoreIMProjectFile streams one server-verified file into a new path. It
// never replaces an existing path and rejects an oversized, truncated or
// digest-mismatched stream.
func (m *SessionBoundManager) RestoreIMProjectFile(
	ctx context.Context,
	sessionID, sandboxID, relativePath, digest string,
	size int64,
	input io.Reader,
) error {
	grant, err := validateIMProjectContext(ctx, sessionID, sandboxID)
	if err != nil {
		return err
	}
	clean, err := workspace.CleanProjectRelativePathIn(RemoteWorkspaceLayout(), relativePath)
	if err != nil || clean != relativePath || !validIMSkillHex(digest, 64) || size < 0 || (size > 0 && input == nil) {
		return fmt.Errorf("restore request: %w", ErrIMProjectInvalid)
	}
	if size > IMMaxProjectFileBytes || strings.Count(clean, "/") > IMMaxProjectDepth {
		return ErrIMProjectCapacity
	}
	if input == nil {
		input = strings.NewReader("")
	}
	bounded := io.LimitReader(input, size+1)
	request := imProjectRequest(
		"restore", relativePath, digest,
		fmt.Sprint(size), fmt.Sprint(IMMaxProjectFiles), fmt.Sprint(IMMaxProjectDepth),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(IMMaxProjectFileBytes), fmt.Sprint(IMMaxProjectBytes),
		"diag",
	)
	request.officeInput = bounded
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, request)
	if err != nil {
		return err
	}
	if err = imProjectResultError(result); err != nil {
		if diagnostic := imProjectRestoreDiagnostic(result.Stderr); diagnostic != "" {
			return fmt.Errorf("restore helper exit %d diagnostic %s: %w", result.ExitCode, diagnostic, err)
		}
		return fmt.Errorf("restore helper exit %d: %w", result.ExitCode, err)
	}
	if result.Stdout != digest {
		return fmt.Errorf("restore helper digest reply: %w", ErrIMProjectInvalid)
	}
	if result.Stderr != "" {
		return fmt.Errorf("restore helper stderr: %w", ErrIMProjectInvalid)
	}
	if grant.Revalidate(ctx) != nil {
		return fmt.Errorf("restore grant recheck: %w", types.ErrIMSandboxDenied)
	}
	return nil
}

func imProjectRestoreDiagnostic(stderr string) string {
	const prefix = "octo-project-restore-diagnostic:"
	if !strings.HasPrefix(stderr, prefix) {
		return ""
	}
	value := strings.TrimSpace(strings.TrimPrefix(stderr, prefix))
	if value == "" || len(value) > 32 {
		return ""
	}
	for i := 0; i < len(value); i++ {
		ch := value[i]
		if (ch < '0' || ch > '9') && (ch < 'a' || ch > 'z') && ch != ':' {
			return ""
		}
	}
	return value
}

// InspectIMProject inventories the controlled project tree without following
// links, verifies every regular file and returns a bounded digest manifest.
func (m *SessionBoundManager) InspectIMProject(
	ctx context.Context, sessionID, sandboxID string,
) (IMProjectSnapshot, error) {
	grant, err := validateIMProjectContext(ctx, sessionID, sandboxID)
	if err != nil {
		return IMProjectSnapshot{}, err
	}
	request := imProjectRequest(
		"inspect",
		fmt.Sprint(IMMaxProjectFiles), fmt.Sprint(IMMaxProjectDepth),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(IMMaxProjectFileBytes),
		fmt.Sprint(IMMaxProjectBytes), fmt.Sprint(IMMaxProjectManifestBytes),
	)
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, request)
	if err != nil {
		return IMProjectSnapshot{}, err
	}
	if err = imProjectResultError(result); err != nil {
		return IMProjectSnapshot{}, err
	}
	if result.Stderr != "" || len(result.Stdout) > IMMaxProjectManifestBytes {
		return IMProjectSnapshot{}, ErrIMProjectInvalid
	}
	var snapshot IMProjectSnapshot
	if err = json.Unmarshal([]byte(result.Stdout), &snapshot); err != nil ||
		validateIMProjectSnapshot(snapshot) != nil || grant.Revalidate(ctx) != nil {
		return IMProjectSnapshot{}, ErrIMProjectInvalid
	}
	return snapshot, nil
}

// ReadIMProjectFile performs one bounded read of a known project file. The
// helper repeats component-level NOFOLLOW checks, validates type, link count,
// size and digest, and rejects a file that changes during the read.
func (m *SessionBoundManager) ReadIMProjectFile(
	ctx context.Context,
	sessionID, sandboxID, relativePath, digest string,
	size, maxBytes int64,
) ([]byte, error) {
	grant, err := validateIMProjectContext(ctx, sessionID, sandboxID)
	if err != nil {
		return nil, err
	}
	clean, err := workspace.CleanProjectRelativePathIn(RemoteWorkspaceLayout(), relativePath)
	if err != nil || clean != relativePath || !validIMSkillHex(digest, 64) || size < 0 || maxBytes <= 0 {
		return nil, ErrIMProjectInvalid
	}
	if size > IMMaxProjectFileBytes || maxBytes > IMMaxProjectFileBytes || size > maxBytes ||
		strings.Count(clean, "/") > IMMaxProjectDepth {
		return nil, ErrIMProjectCapacity
	}
	ctx, err = WithIMDockerOutputLimit(ctx, maxBytes+1)
	if err != nil {
		return nil, ErrIMProjectInvalid
	}
	request := imProjectRequest(
		"read", relativePath, digest, fmt.Sprint(size),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(IMMaxProjectFileBytes),
	)
	request.MaxOutputBytes = maxBytes + 1
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, request)
	if err != nil {
		return nil, err
	}
	if err = imProjectResultError(result); err != nil {
		return nil, err
	}
	data := []byte(result.Stdout)
	sum := sha256.Sum256(data)
	if result.Stderr != "" || int64(len(data)) != size ||
		hex.EncodeToString(sum[:]) != digest || grant.Revalidate(ctx) != nil {
		return nil, ErrIMProjectInvalid
	}
	return data, nil
}

var _ IMProjectFileStore = (*SessionBoundManager)(nil)

// IsIMProjectPath reports whether a generic sandbox path targets the
// controlled project working copy.
func IsIMProjectPath(value string) bool {
	return workspace.IsProjectPathIn(RemoteWorkspaceLayout(), value)
}
