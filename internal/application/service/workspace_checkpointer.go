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
	return checkpointScriptForScope(l, messageID, "")
}

const checkpointScopeMismatch = 74

func checkpointScriptForScope(l sandbox.WorkspaceLayout, messageID, expectedScope string) string {
	var guard string
	if expectedScope != "" {
		// Check inside the pinned exec, before even adopting a legacy .git.
		guard = fmt.Sprintf(`scope_file=%s
test ! -L "$scope_file" && test -f "$scope_file" &&
  test "$(wc -c < "$scope_file")" -eq %d &&
  test "$(head -c %d "$scope_file")" = %s || exit %d
`, shellSingleQuote(l.Root+"/"+webScopeFile), len(expectedScope), len(expectedScope), shellSingleQuote(expectedScope), checkpointScopeMismatch)
	}
	return fmt.Sprintf(`set -e
%s%s
%s
git_ws rm -q --cached --ignore-unmatch -- .octo-workspace-scope '.octo-restore-*'
git_ws add -A -- . ':!.octo-workspace-scope' ':!.octo-restore-*'
git_ws commit -q --allow-empty -m 'turn:%s'
git_ws rev-parse HEAD`, guard, gitWorkspacePreambleFor(l), gitWorkspaceEnsureRepo(), messageID)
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
func checkpointLayout(ctx context.Context, provider any, sessionID string) (sandbox.WorkspaceLayout, error) {
	p, ok := provider.(sandbox.SessionWorkspaceLayoutProvider)
	if !ok {
		return sandbox.RemoteWorkspaceLayout(), nil
	}
	layout, err := p.SessionWorkspaceLayout(ctx, sessionID)
	return layout.Normalized(), err
}

func isIsolatedWebWorkspaceLayout(ctx context.Context, provider any, sessionID string) (bool, error) {
	layout, err := checkpointLayout(ctx, provider, sessionID)
	return err == nil && isolatedWebLayout(layout), err
}

func isolatedWebLayout(layout sandbox.WorkspaceLayout) bool {
	return layout.Root == sandbox.SessionWorkspaceRoot && !layout.IsSharedRemote() && !layout.IsHost()
}

const unavailableWorkspaceScope = "unavailable"

// A scope without a revision or explicit empty flag records a failed
// manifest read. Its Git tree alone cannot represent the persistent files.
func hasPersistentWorkspace(cp *types.SandboxCheckpoint) bool {
	return cp != nil && (cp.WorkspaceScopeKey != "" || hasWorkspaceSnapshot(cp))
}

// RequireRunningSessionSandbox forwards the lookup-only probe to the pinned
// provider. In particular, checkpointing must not resume a stopped machine.
func (a *PinnedSessionSandbox) RequireRunningSessionSandbox(ctx context.Context, sid string) error {
	mgr, err := a.managerChecked(ctx, sid)
	if err != nil {
		return err
	}
	if mgr == nil {
		return sandbox.ErrNoLiveSessionSandbox
	}
	if probe, ok := mgr.(interface {
		RequireRunningSessionSandbox(context.Context, string) error
	}); ok {
		return probe.RequireRunningSessionSandbox(ctx, sid)
	}
	return nil
}

// Checkpoint pairs Git with a persistent snapshot only for the same scope.
func (c *WorkspaceCheckpointer) Checkpoint(ctx context.Context, sessionID, sandboxID, messageID string) *types.SandboxCheckpoint {
	if c == nil || strings.TrimSpace(sessionID) == "" || strings.TrimSpace(messageID) == "" {
		return nil
	}
	d := c.workspace
	persistent := d != nil && types.HasDirectWebPrincipal(ctx) && !types.IsIMSandboxTurn(ctx)
	git := c.runner != nil && strings.TrimSpace(sandboxID) != ""
	if v, ok := c.runner.(WorkspaceVersioning); git && ok {
		git = v.VersionsWorkspace(ctx, sessionID)
	}
	if !git && !persistent {
		return nil
	}
	// Both snapshots must use the same layout observation.
	layout, layoutErr := checkpointLayout(ctx, c.runner, sessionID)
	var cp *types.SandboxCheckpoint
	if persistent && (layoutErr != nil || isolatedWebLayout(layout)) {
		cp = c.persistentCheckpoint(ctx, sessionID, layoutErr)
	}
	if !git || layoutErr != nil || !layout.HasRoot() || layout.GitDir == "" {
		return cp
	}
	var expected string
	if cp != nil {
		if !hasWorkspaceSnapshot(cp) {
			return cp
		}
		expected = cp.WorkspaceScopeKey
		if probe, ok := c.runner.(interface {
			RequireRunningSessionSandbox(context.Context, string) error
		}); ok && probe.RequireRunningSessionSandbox(ctx, sessionID) != nil {
			return cp
		}
		if reader, ok := c.runner.(boundedWebReader); ok {
			raw, err := reader.ReadSessionFileBounded(ctx, sessionID, layout.Root+"/"+webScopeFile, int64(len(expected)))
			if err != nil || string(raw) != expected {
				return cp
			}
		}
	}
	snapshot := c.gitCheckpoint(ctx, sessionID, sandboxID, messageID, layout, expected)
	if cp == nil {
		return snapshot
	}
	if snapshot != nil {
		cp.CommitSHA, cp.SandboxID = snapshot.CommitSHA, snapshot.SandboxID
		cp.BackgroundActive = cp.BackgroundActive || snapshot.BackgroundActive
	}
	return cp
}

func (c *WorkspaceCheckpointer) persistentCheckpoint(ctx context.Context, sessionID string, layoutErr error) *types.SandboxCheckpoint {
	d := c.workspace
	ctx = WithSessionWorkspaceShares(types.WithSessionID(webOwnerContext(ctx), sessionID), d.shares)
	turn, bound := webWorkspaceTurnFromContext(ctx)
	pin := turn.Pin
	// A failed lookup must not make stale Git bytes look authoritative.
	// Retain the resolved identity without attaching unverified Git metadata.
	unavailable := func(err error) *types.SandboxCheckpoint {
		logger.Warnf(ctx, "[WorkspaceCheckpointer] persistent snapshot unavailable: %v", err)
		cp := &types.SandboxCheckpoint{CommittedAt: time.Now().UTC(), BackgroundActive: c.backgroundActive(ctx, sessionID)}
		cp.WorkspaceScopeKey = unavailableWorkspaceScope
		cp.WorkspaceAgentID = turn.AgentID
		cp.WorkspaceConfigID = pin.ConfigID
		if !pin.IsZero() {
			cp.WorkspaceConfigTenantID = pin.TenantOr(webOwner(ctx))
		}
		return cp
	}
	// A layout or storage failure must still retain a known identity so a
	// later rewind can associate this turn with the right workspace.
	lookupErr := layoutErr
	if lookupErr == nil {
		enabled, err := d.workspaceEligibility(ctx, webOwner(ctx))
		if err == nil && !enabled {
			return nil
		}
		lookupErr = err
	}
	if !bound && d.db != nil {
		var err error
		pin, err = NewSessionSandboxPinner(d.db).Read(ctx, sessionID)
		if err != nil {
			return unavailable(err)
		}
		if hasNamedSandboxConfig(pin.ConfigID) {
			var session types.Session
			if err := d.db.WithContext(ctx).Select("owner_auth_source", "agent_config").Where("id=? AND tenant_id=?", sessionID, webOwner(ctx)).Take(&session).Error; err != nil {
				return unavailable(err)
			}
			if last := session.LastRequestState; session.OwnerAuthSource == types.AuthSourceWeb && last != nil && last.AgentEnabled {
				turn.AgentID = last.AgentID
			}
		}
	}
	if lookupErr != nil {
		return unavailable(lookupErr)
	}
	if !hasNamedSandboxConfig(pin.ConfigID) || (!bound && turn.AgentID == "") {
		return nil
	}
	ws, scope, err := OpenSessionWorkspace(ctx, d.db, d.files, d.resolver)
	if err != nil {
		return unavailable(err)
	}
	if scope.Channel != "web" {
		return nil
	}
	cp := &types.SandboxCheckpoint{CommittedAt: time.Now().UTC(), BackgroundActive: c.backgroundActive(ctx, sessionID)}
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

func (c *WorkspaceCheckpointer) gitCheckpoint(ctx context.Context, sessionID, sandboxID, messageID string, layout sandbox.WorkspaceLayout, expectedScope string) *types.SandboxCheckpoint {
	var err error
	command := checkpointScriptForScope(layout, messageID, expectedScope)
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
	if expectedScope != "" && result.ExitCode == checkpointScopeMismatch {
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
