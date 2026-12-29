// Package service - per-turn /workspace git checkpoints.
//
// WorkspaceCheckpointer commits the session sandbox's /workspace at the end of
// every agent turn so session fork and rewind can later roll a sandbox back to
// a specific turn. Git metadata lives at sandbox.SessionGitDir, outside
// /workspace, so wiping the work tree cannot drop checkpoint history. It
// mirrors ArtifactCollector's shape deliberately: a narrow injectable
// interface for the sandbox side, and strict best-effort semantics so an
// auxiliary feature can never break a reply.
//
// Contract:
//   - Never returns an error. A failed checkpoint yields nil, the message
//     simply carries no checkpoint, and that fork point degrades.
//   - Never provisions a sandbox. An empty ID skips only the Git checkpoint.
//   - Idempotent inside the sandbox: the script initialises the repository
//     only when absent, so pause/resume and sandbox rebuilds self-heal.
package service

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// SandboxShellRunner is the narrow subset of sandbox behaviour the
// checkpointer needs. *sandbox.SessionBoundManager satisfies it in production;
// tests use a fake to assert on the emitted script without a real sandbox.
type SandboxShellRunner interface {
	ExecShellCommand(
		ctx context.Context,
		sessionID, command, workDir string,
		timeout time.Duration,
		env map[string]string,
	) (*sandbox.ExecuteResult, error)
}

// workspaceCheckpointTimeout bounds the git round-trip. `git add -A` walks the
// whole working tree, so this is generous relative to a normal commit but
// still short enough that a wedged sandbox cannot stall the completion path.
const workspaceCheckpointTimeout = 30 * time.Second

// gitSHAPattern matches a full 40-character hex object name. The script's last
// stdout line must look like one; anything else means git printed a warning or
// the script diverged, and we refuse to record a checkpoint we cannot trust.
var gitSHAPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

// WorkspaceCheckpointer commits /workspace after each agent turn.
type WorkspaceCheckpointer struct {
	workspace *webWorkspaceDeps
	runner    SandboxShellRunner
	activity  interfaces.ActivityRegistry
}

// NewWorkspaceCheckpointer wires optional Git checkpoint execution.
func NewWorkspaceCheckpointer(runner SandboxShellRunner) *WorkspaceCheckpointer {
	return &WorkspaceCheckpointer{runner: runner}
}

// WithActivityRegistry makes Checkpoint flag commits taken while background
// work is live. Without a registry every checkpoint is unflagged.
func (c *WorkspaceCheckpointer) WithActivityRegistry(activity interfaces.ActivityRegistry) *WorkspaceCheckpointer {
	if c != nil {
		c.activity = activity
	}
	return c
}

// backgroundActive reports whether background work is live in the session. A
// failed lookup counts as live: an unusable fork point is recoverable, a rewind
// onto a half-written tree is not.
func (c *WorkspaceCheckpointer) backgroundActive(ctx context.Context, sessionID string) bool {
	if c.activity == nil {
		return false
	}
	tenantID, ok := types.SandboxTenantIDFromContext(ctx)
	if !ok || tenantID == 0 {
		return false
	}
	live, err := c.activity.List(ctx, interfaces.SessionRef{TenantID: tenantID, SessionID: sessionID})
	if err != nil {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] background lookup failed session=%s: %v", sessionID, err)
		return true
	}
	return len(live) > 0
}

// checkpointScript renders the idempotent init-and-commit script.
//
// Ordering matters in two places:
//
//   - `safe.directory` is passed per-invocation via git_ws. /workspace is
//     owned by uid 1000 while shell_exec runs as root by default, and git
//     refuses to touch a dubiously-owned repository — including from the
//     rev-parse probe below. -c avoids writing ~/.gitconfig every turn.
//
//   - `--allow-empty` is mandatory. A turn that only answered a question
//     without touching a file would otherwise produce no commit, leaving that
//     message with no checkpoint and making it unusable as a fork point. With
//     it, every turn has exactly one checkpoint and fork boundaries are always
//     resolvable.
func checkpointScriptFor(l sandbox.WorkspaceLayout, messageID string) string {
	return fmt.Sprintf(`set -e
%s
%s
git_ws rm -q --cached --ignore-unmatch -- .octo-workspace-scope '.octo-restore-*'
git_ws add -A -- . ':!.octo-workspace-scope' ':!.octo-restore-*'
git_ws commit -q --allow-empty -m 'turn:%s'
git_ws rev-parse HEAD`, gitWorkspacePreambleFor(l), gitWorkspaceEnsureRepo(), messageID)
}

func checkpointScript(workspace, gitDir, messageID string) string {
	return checkpointScriptFor(sandbox.WorkspaceLayout{
		Origin: sandbox.WorkspaceOriginRemote, Root: workspace, GitDir: gitDir,
	}, messageID)
}

// WithWorkspace includes the authorized persistent head without starting a container.
func (c *WorkspaceCheckpointer) WithWorkspace(db *gorm.DB, files interfaces.FileService, resolver interfaces.StorageBackendResolver, shares access.SharedAgentFileLookup) *WorkspaceCheckpointer {
	c.workspace = &webWorkspaceDeps{db: db, files: files, resolver: resolver, shares: shares}
	return c
}

// Layout lookup is read-only. Providers without layout metadata use the
// standard isolated remote workspace, including turns without a sandbox.
func isIsolatedWebWorkspaceLayout(ctx context.Context, provider any, sessionID string) (bool, error) {
	p, ok := provider.(sandbox.SessionWorkspaceLayoutProvider)
	if !ok {
		return true, nil
	}
	layout, err := p.SessionWorkspaceLayout(ctx, sessionID)
	if err != nil {
		return false, err
	}
	return isolatedWebLayout(layout.Normalized()), nil
}

func isolatedWebLayout(layout sandbox.WorkspaceLayout) bool {
	return layout.Root == sandbox.SessionWorkspaceRoot && !layout.IsSharedRemote() && !layout.IsHost()
}

// A scope without a revision or explicit empty flag records a failed
// manifest read. Its Git tree alone cannot represent the persistent files.
func hasPersistentWorkspace(cp *types.SandboxCheckpoint) bool {
	return cp != nil && (cp.WorkspaceScopeKey != "" || hasWorkspaceSnapshot(cp))
}

// Checkpoint captures the Git and persistent snapshots independently.
func (c *WorkspaceCheckpointer) Checkpoint(ctx context.Context, sessionID, sandboxID, messageID string) *types.SandboxCheckpoint {
	if c == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(messageID) == "" {
		return nil
	}
	cp := c.gitCheckpoint(ctx, sessionID, sandboxID, messageID)
	d := c.workspace
	if d == nil || !types.HasDirectWebPrincipal(ctx) || types.IsIMSandboxTurn(ctx) {
		return cp
	}
	if isolated, err := isIsolatedWebWorkspaceLayout(ctx, c.runner, sessionID); err != nil || !isolated {
		return cp
	}
	ctx = WithSessionWorkspaceShares(types.WithSessionID(ctx, sessionID), d.shares)
	ws, scope, err := OpenSessionWorkspace(ctx, d.db, d.files, d.resolver)
	if err != nil || scope.Channel != "web" {
		return cp
	}
	var pin SandboxPin
	if turn, ok := webWorkspaceTurnFromContext(ctx); ok {
		pin = turn.Pin
	} else {
		pin, err = NewSessionSandboxPinner(d.db).Read(ctx, sessionID)
		if err != nil || pin.IsZero() {
			return cp
		}
	}
	if cp == nil {
		cp = &types.SandboxCheckpoint{CommittedAt: time.Now().UTC(), BackgroundActive: c.backgroundActive(ctx, sessionID)}
	}
	cp.WorkspaceScopeKey = workspaceScopeDigest(scope)
	cp.WorkspaceAgentID = scope.AgentID
	cp.WorkspaceConfigID = pin.ConfigID
	cp.WorkspaceConfigTenantID = pin.TenantOr(scope.TenantID)
	head, err := ws.manifest(ctx, scope, "")
	if err != nil {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] cannot read persistent head: %v", err)
		return cp
	}
	if head == nil || len(head.Files) == 0 {
		cp.WorkspaceEmpty = true
	} else {
		cp.WorkspaceRevision = head.RevisionID
	}
	return cp
}

func (c *WorkspaceCheckpointer) gitCheckpoint(
	ctx context.Context, sessionID, sandboxID, messageID string,
) *types.SandboxCheckpoint {
	if c == nil || c.runner == nil {
		return nil
	}
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(messageID) == "" {
		return nil
	}
	// No bound sandbox means there is nothing to snapshot, and a checkpoint
	// without a sandbox ID could never be validated at fork time anyway.
	if strings.TrimSpace(sandboxID) == "" {
		return nil
	}
	if v, ok := c.runner.(WorkspaceVersioning); ok && !v.VersionsWorkspace(ctx, sessionID) {
		return nil
	}

	layout, err := workspaceLayoutFor(ctx, c.runner, sessionID)
	if err != nil {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] layout unavailable session=%s: %v", sessionID, err)
		return nil
	}
	command := checkpointScriptFor(layout, messageID)
	// Read before committing: no tool runs while the turn is finishing, so no
	// background work can start between this read and the commit.
	backgroundActive := c.backgroundActive(ctx, sessionID)
	var result *sandbox.ExecuteResult
	if runner, ok := c.runner.(sandbox.SessionInstallShellExecutor); ok {
		// Git operates on the existing workspace. Do not prepare artifact/input
		// directories or let a late checkpoint provision a replacement sandbox.
		result, err = runner.ExecShellCommandWithOptions(ctx, sessionID, command, sandbox.ShellExecOptions{
			WorkDir: layout.Root, Timeout: workspaceCheckpointTimeout,
			SkipWorkspacePrep: true, ExpectedSandboxID: sandboxID,
		})
	} else {
		result, err = c.runner.ExecShellCommand(ctx, sessionID, command,
			layout.Root, workspaceCheckpointTimeout, nil)
	}
	if err != nil {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] exec failed session=%s message=%s: %v",
			sessionID, messageID, err)
		return nil
	}
	if result == nil {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] nil result session=%s message=%s",
			sessionID, messageID)
		return nil
	}
	if result.ExitCode != 0 {
		logger.Warnf(ctx,
			"[WorkspaceCheckpointer] git exited %d session=%s message=%s stderr=%s",
			result.ExitCode, sessionID, messageID, truncateForLog(result.Stderr))
		return nil
	}

	sha := lastNonEmptyLine(result.Stdout)
	if !gitSHAPattern.MatchString(sha) {
		logger.Warnf(ctx,
			"[WorkspaceCheckpointer] unexpected stdout tail session=%s message=%s tail=%q",
			sessionID, messageID, truncateForLog(sha))
		return nil
	}

	return &types.SandboxCheckpoint{
		SandboxID:        sandboxID,
		CommitSHA:        sha,
		CommittedAt:      time.Now().UTC(),
		BackgroundActive: backgroundActive,
	}
}

func lastNonEmptyLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return line
		}
	}
	return ""
}

func truncateForLog(s string) string {
	const limit = 256
	s = strings.TrimSpace(s)
	if len(s) <= limit {
		return s
	}
	return s[:limit] + "…"
}
