package sandbox

import (
	"bytes"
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

// Controlled project transfer limits. They fit inside the 512 MiB IM
// workspace together with inputs, Skill packages and this turn's outputs.
const (
	IMMaxAttachmentBytes      = 20 << 20
	IMMaxProjectFiles         = 1000
	IMMaxProjectDepth         = 16
	IMMaxProjectPathBytes     = 1024
	IMMaxProjectFileBytes     = 100 << 20
	IMMaxProjectBytes         = 384 << 20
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

// WorkingProjectFiles is deliberately separate from generic workspace writes
// and from create-only revision restore. Edit and append supply the digest of
// their input so a concurrent replacement cannot be overwritten silently.
type WorkingProjectFiles interface {
	ReadWorkingProjectFile(context.Context, string, string, int64) ([]byte, error)
	WriteWorkingProjectFile(context.Context, string, string, []byte, string) error
}

// WorkingProjectFileStatter verifies the current content inside the sandbox
// without transferring any of the file through the exec stream.
type WorkingProjectFileStatter interface {
	StatWorkingProjectFile(context.Context, string, string, int64) (int64, string, error)
}

// EffectiveIMProjectLimits returns the active-project and single-file byte
// limits from ctx, falling back to IMMaxProjectBytes (384 MiB) and
// IMMaxProjectFileBytes (100 MiB) when unset.
func EffectiveIMProjectLimits(ctx context.Context) (maxProjectBytes, maxFileBytes int64) {
	maxProjectBytes = int64(IMMaxProjectBytes)
	maxFileBytes = int64(IMMaxProjectFileBytes)
	if limits, ok := types.IMProjectLimitsFromContext(ctx); ok {
		if limits.MaxProjectBytes > 0 {
			maxProjectBytes = limits.MaxProjectBytes
		}
		if limits.MaxFileBytes > 0 {
			maxFileBytes = limits.MaxFileBytes
		}
		if maxFileBytes > maxProjectBytes {
			maxFileBytes = maxProjectBytes
		}
	}
	return maxProjectBytes, maxFileBytes
}

func (m *SessionBoundManager) effectiveIMProjectLimits(ctx context.Context) (maxProjectBytes, maxFileBytes int64) {
	maxProjectBytes, maxFileBytes = EffectiveIMProjectLimits(ctx)
	if m != nil && m.config != nil && m.config.DockerWorkspaceTmpfsBytes > 0 {
		headroom := IMProjectHeadroomBytes(m.EffectiveIMWorkspaceTmpfsBytes())
		if _, hasExplicit := types.IMProjectLimitsFromContext(ctx); !hasExplicit || maxProjectBytes > headroom {
			maxProjectBytes = headroom
		}
		if maxFileBytes > maxProjectBytes {
			maxFileBytes = maxProjectBytes
		}
	}
	return maxProjectBytes, maxFileBytes
}

// StatWorkingProjectFile inspects a working project file inside the sandbox
// and returns its verified byte length and SHA-256 hex digest without copying
// file contents across the exec stream.
func (m *SessionBoundManager) StatWorkingProjectFile(ctx context.Context, sid, file string, limit int64) (int64, string, error) {
	_, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	if limit <= 0 || limit > maxFileBytes {
		return 0, "", ErrIMProjectCapacity
	}
	output, err := m.workingProjectRequest(ctx, sid, file, func(root, rel string) RemoteExecRequest {
		req := projectRequestForTurn(ctx, root, "working-stat", rel, fmt.Sprint(limit), fmt.Sprint(IMMaxProjectPathBytes))
		req.MaxOutputBytes = 256
		return req
	})
	if err != nil {
		return 0, "", err
	}
	entry := IMProjectFile{Size: -1}
	if len(output) > 256 || json.Unmarshal([]byte(output), &entry) != nil ||
		entry.Size < 0 || entry.Size > limit || !validIMSkillHex(entry.SHA256, 64) {
		return 0, "", ErrIMProjectInvalid
	}
	return entry.Size, entry.SHA256, nil
}

// ReadWorkingProjectFile reads and digest-verifies a working project file from
// the controlled sandbox directory up to limit bytes.
func (m *SessionBoundManager) ReadWorkingProjectFile(ctx context.Context, sid, file string, limit int64) ([]byte, error) {
	_, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	if limit <= 0 || limit > maxFileBytes {
		return nil, ErrIMProjectCapacity
	}
	const trailer = sha256.Size * 2
	output, err := m.workingProjectRequest(ctx, sid, file, func(root, rel string) RemoteExecRequest {
		req := projectRequestForTurn(ctx, root, "working-read", rel, fmt.Sprint(limit),
			fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(maxFileBytes))
		req.MaxOutputBytes = limit + trailer + 1
		return req
	})
	if err != nil {
		return nil, err
	}
	if len(output) < trailer || int64(len(output)-trailer) > limit {
		return nil, ErrIMProjectInvalid
	}
	body := []byte(output[:len(output)-trailer])
	if fmt.Sprintf("%x", sha256.Sum256(body)) != output[len(output)-trailer:] {
		return nil, ErrIMProjectInvalid
	}
	return body, nil
}

// WriteWorkingProjectFile writes or replaces a working project file atomically
// inside the controlled sandbox directory, checking previous when provided.
func (m *SessionBoundManager) WriteWorkingProjectFile(ctx context.Context, sid, file string, data []byte, previous string) error {
	maxProjectBytes, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	if int64(len(data)) > maxFileBytes {
		return ErrIMProjectCapacity
	}
	if previous != "" && !validIMSkillHex(previous, 64) {
		return ErrIMProjectInvalid
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(data))
	output, err := m.workingProjectRequest(ctx, sid, file, func(root, rel string) RemoteExecRequest {
		req := projectRequestForTurn(ctx, root, "write", rel, digest, fmt.Sprint(len(data)),
			fmt.Sprint(IMMaxProjectFiles), fmt.Sprint(IMMaxProjectDepth), fmt.Sprint(IMMaxProjectPathBytes),
			fmt.Sprint(maxFileBytes), fmt.Sprint(maxProjectBytes), previous)
		req.officeInput = bytes.NewReader(data)
		return req
	})
	if err != nil {
		return err
	}
	if output != digest {
		return ErrIMProjectInvalid
	}
	return nil
}

//go:embed im_project.py
var imProjectHelper string

type legacyProjectKey struct{}

// WithLegacyIMProject keeps the existing physical project directory for
// manifests whose names would overlap transient workspace directories.
func WithLegacyIMProject(ctx context.Context, barrier *types.IMSandboxTurnBarrier) context.Context {
	return context.WithValue(ctx, legacyProjectKey{}, barrier)
}

// LegacyIMProject reports the server-selected layout for this turn only.
func LegacyIMProject(ctx context.Context) bool {
	g, ok := types.IMSandboxGrantFromContext(ctx)
	return ok && g.TurnBarrier != nil && ctx.Value(legacyProjectKey{}) == g.TurnBarrier
}

// IMWorkspaceVersion is the authorized metadata exposed for a single file.
type IMWorkspaceVersion struct {
	HistoryIncomplete bool   `json:"history_incomplete"`
	FileVersion       int    `json:"file_version,omitempty"`
	TotalVersions     int    `json:"total_versions,omitempty"`
	RevisionID        string `json:"workspace_revision"`
	Sequence          int64  `json:"sequence"`
	Size              int64  `json:"size"`
	SHA256            string `json:"sha256"`
}

func projectRequestForTurn(ctx context.Context, root, action string, args ...string) RemoteExecRequest {
	if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && grant.AllowProject && grant.TurnBarrier.RequiresProjectHydration() && !LegacyIMProject(ctx) {
		return imProjectRequestAt(SessionWorkspaceRoot, "unified-"+action, args...)
	}
	return imProjectRequestAt(root, action, args...)
}

// PrepareIMWorkspace installs the shell compatibility alias before any
// untrusted command can run. Storage helpers never traverse this alias.
func (m *SessionBoundManager) PrepareIMWorkspace(ctx context.Context, sid, id string) error {
	g, err := validateIMProjectContext(ctx, sid, id)
	if err != nil || !g.TurnBarrier.RequiresProjectHydration() || LegacyIMProject(ctx) {
		return types.ErrIMSandboxDenied
	}
	result, err := m.execIMRequest(ctx, sid, id, projectRequestForTurn(ctx, SessionProjectRoot, "prepare"))
	if err != nil {
		return err
	}
	if imProjectResultError(result) != nil || result.Stdout != "ready" || result.Stderr != "" || g.Revalidate(ctx) != nil {
		return ErrIMProjectInvalid
	}
	return nil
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
	case workspaceConflictExit:
		return fmt.Errorf("%w: %w", ErrIMProjectInvalid, ErrSandboxFileConflict)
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
	return validateIMProjectSnapshotWithLimits(snapshot, IMMaxProjectBytes, IMMaxProjectFileBytes)
}

func validateIMProjectSnapshotWithLimits(snapshot IMProjectSnapshot, maxProjectBytes, maxFileBytes int64) error {
	if !validIMSkillHex(snapshot.Digest, 64) || snapshot.TotalBytes < 0 ||
		snapshot.TotalBytes > maxProjectBytes || len(snapshot.Files) > IMMaxProjectFiles {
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
			file.Size > maxFileBytes || !validIMSkillHex(file.SHA256, 64) ||
			strings.Count(file.Path, "/") > IMMaxProjectDepth {
			return ErrIMProjectInvalid
		}
		if file.Size > maxProjectBytes-total {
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
	maxProjectBytes, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	if size > maxFileBytes || strings.Count(clean, "/") > IMMaxProjectDepth {
		return ErrIMProjectCapacity
	}
	if input == nil {
		input = strings.NewReader("")
	}
	bounded := io.LimitReader(input, size+1)
	request := projectRequestForTurn(ctx, SessionProjectRoot,
		"restore", relativePath, digest,
		fmt.Sprint(size), fmt.Sprint(IMMaxProjectFiles), fmt.Sprint(IMMaxProjectDepth),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(maxFileBytes), fmt.Sprint(maxProjectBytes),
	)
	request.officeInput = bounded
	result, err := m.execIMRequest(ctx, sessionID, sandboxID, request)
	if err != nil {
		return err
	}
	if err = imProjectResultError(result); err != nil {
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

// InspectIMProject inventories the controlled project tree without following
// links, verifies every regular file and returns a bounded digest manifest.
func (m *SessionBoundManager) InspectIMProject(
	ctx context.Context, sessionID, sandboxID string,
) (IMProjectSnapshot, error) {
	grant, err := validateIMProjectContext(ctx, sessionID, sandboxID)
	if err != nil {
		return IMProjectSnapshot{}, err
	}
	maxProjectBytes, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	request := projectRequestForTurn(ctx, SessionProjectRoot,
		"inspect",
		fmt.Sprint(IMMaxProjectFiles), fmt.Sprint(IMMaxProjectDepth),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(maxFileBytes),
		fmt.Sprint(maxProjectBytes), fmt.Sprint(IMMaxProjectManifestBytes),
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
		validateIMProjectSnapshotWithLimits(snapshot, maxProjectBytes, maxFileBytes) != nil || grant.Revalidate(ctx) != nil {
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
	_, maxFileBytes := m.effectiveIMProjectLimits(ctx)
	if size > maxFileBytes || maxBytes > maxFileBytes || size > maxBytes ||
		strings.Count(clean, "/") > IMMaxProjectDepth {
		return nil, ErrIMProjectCapacity
	}
	ctx, err = WithIMDockerOutputLimit(ctx, maxBytes+1)
	if err != nil {
		return nil, ErrIMProjectInvalid
	}
	request := projectRequestForTurn(ctx, SessionProjectRoot,
		"read", relativePath, digest, fmt.Sprint(size),
		fmt.Sprint(IMMaxProjectPathBytes), fmt.Sprint(maxFileBytes),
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
