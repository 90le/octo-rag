// Package service - in-place session rewind.
//
// Rewind truncates the current session at a chosen user or assistant message
// and, when the live sandbox still holds that turn's git checkpoint, rolls
// /workspace back to it. Unlike fork it does not snapshot, does not create a
// session, and refuses the whole operation if git reset fails — a half-applied
// rewind (conversation gone, files still ahead) is harder to recover from
// than a 500 the user can retry.
//
// Unopened forks are the exception to "no sandbox means conversation only":
// they still carry ForkBootstrap for the first provision. Rewind retargets
// that SHA to the kept history, or drops the bootstrap when nothing remains
// to reset to, so the lazy sandbox cannot boot ahead of the transcript.
package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// RewindSkipReason explains why rewind left the workspace alone. The
// conversation is still truncated; the code is so the client can say so.
// These are not shared with ForkDegradeReason: the two operations skip for
// overlapping-but-not-identical reasons and the UI copy is different.
type RewindSkipReason string

const (
	// RewindSkipNoSandbox means the session has no bound sandbox to reset.
	RewindSkipNoSandbox RewindSkipReason = "NO_SANDBOX"

	// RewindSkipNoCheckpoint means the history being kept has no git
	// checkpoint (the image has no git, or every kept turn failed to commit).
	RewindSkipNoCheckpoint RewindSkipReason = "NO_CHECKPOINT"
)

var (
	// ErrRewindSourceBusy reports that the session has an agent turn in
	// flight, or the rewind point is an unfinished assistant message. HTTP 409.
	ErrRewindSourceBusy = errors.New("session rewind: session has an active turn")

	// ErrRewindSessionNotFound covers a missing session and a session the
	// caller does not own. Both map to HTTP 404 so ownership is not enumerable.
	ErrRewindSessionNotFound = errors.New("session rewind: session not found")

	// ErrRewindMessageNotFound covers a missing message and a message that
	// belongs to a different session. HTTP 404.
	ErrRewindMessageNotFound = errors.New("session rewind: rewind point message not found")

	// ErrRewindMessageRole is returned when the rewind point exists but is
	// neither a user nor an assistant message. HTTP 400.
	ErrRewindMessageRole = errors.New("session rewind: rewind point must be a user or assistant message")

	// ErrRewindNoCheckpoint is returned when the session has a live sandbox
	// and kept history includes an assistant turn, but no reachable git SHA.
	// Truncating would leave files ahead of the conversation. HTTP 409.
	ErrRewindNoCheckpoint = errors.New("session rewind: no reachable workspace checkpoint")

	// ErrRewindSandboxReplaced is returned when the kept checkpoint belongs
	// to a sandbox the session no longer uses. Truncating would leave the
	// live workspace ahead of the conversation. HTTP 409.
	ErrRewindSandboxReplaced = errors.New("session rewind: sandbox was replaced")
)

const (
	rewindIncompleteLookback = 512
	rewindDeleteAttempts     = 3
	rewindDeleteRetryWait    = 50 * time.Millisecond
)

func isRewindNotFound(err error) bool {
	return errors.Is(err, apperrors.ErrSessionNotFound) || errors.Is(err, gorm.ErrRecordNotFound)
}

// RewindResult is what the HTTP layer renders.
// WorkspaceReset is true when the live sandbox was git-reset, or when an
// unopened fork's ForkBootstrap was retargeted so the first provision lands
// on the rewind SHA.
type RewindResult struct {
	DeletedMessages int              `json:"deleted_messages"`
	WorkspaceReset  bool             `json:"workspace_reset"`
	Reason          RewindSkipReason `json:"reason"`
}

// SessionRewindSandboxPort is the narrow sandbox surface rewind needs.
type SessionRewindSandboxPort interface {
	BoundSandboxID(ctx context.Context, sessionID string) (string, bool)
	HasActiveTurn(ctx context.Context, sessionID string) (bool, error)
	// TryLockRewind locks the session for rewind. Run the workspace reset
	// with the returned context: on a shared machine it carries the
	// session's exclusive window.
	TryLockRewind(ctx context.Context, sessionID string) (context.Context, func(), error)
	SandboxShellRunner
}

type rewindSessionStore interface {
	GetByID(ctx context.Context, tenantID uint64, id string) (*types.Session, error)
	UpdateForkBootstrap(ctx context.Context, sessionID string, b *types.ForkBootstrap) error
	forkSnapshotReleaseStore
}

type rewindMessageStore interface {
	GetMessage(ctx context.Context, sessionID, messageID string) (*types.Message, error)
	GetRecentMessagesBySession(ctx context.Context, sessionID string, limit int) ([]*types.Message, error)
	ListMessagesBySessionUpTo(
		ctx context.Context, sessionID string, boundary time.Time, boundaryID string,
	) ([]*types.Message, error)
	DeleteMessagesFrom(
		ctx context.Context, sessionID string, boundary time.Time, boundaryID string, inclusive bool,
	) ([]*types.Message, error)
}

type rewindIncompleteFinder interface {
	SessionHasIncompleteAssistant(ctx context.Context, sessionID string) (bool, error)
}

// rewindCheckpointLister is the cheap path for "which checkpoint does kept
// history still reach". Rewind never reads message bodies, so a store that
// can return the assistant turns alone — no content, no artifact join —
// answers it without dragging the whole conversation into memory.
type rewindCheckpointLister interface {
	ListAssistantCheckpointsUpTo(
		ctx context.Context, sessionID string, boundary time.Time, boundaryID string,
	) ([]*types.Message, error)
}

type rewindArtifactJanitor interface {
	ListLiveArtifactsByMessageIDs(
		ctx context.Context, sessionID string, messageIDs []string,
	) ([]types.MessageArtifactRecord, error)
	SoftDeleteSessionArtifacts(
		ctx context.Context, sessionID string, refs []types.ArtifactRef, at time.Time,
	) ([]types.ArtifactRef, error)
}

type rewindLiveRunReader interface {
	GetLiveRun(ctx context.Context, sessionID string) (assistantMessageID, requestID string, err error)
}

type rewindStreamDropper interface {
	DropMessageStreams(ctx context.Context, sessionID string, messageIDs []string) error
}

type rewindKnowledgeCleaner interface {
	DeleteMessageKnowledge(ctx context.Context, knowledgeID string)
}

type rewindSuggestionCleaner interface {
	DeleteByMessageID(ctx context.Context, tenantID uint64, sessionID, messageID string) error
}

// rewindSuggestionBatchCleaner is the one-statement form of the above.
type rewindSuggestionBatchCleaner interface {
	DeleteByMessageIDs(ctx context.Context, tenantID uint64, sessionID string, messageIDs []string) error
}

// SessionRewindService implements in-place rewind.
type SessionRewindService struct {
	workspace   *webWorkspaceDeps
	sessions    rewindSessionStore
	messages    rewindMessageStore
	sandbox     SessionRewindSandboxPort
	knowledge   rewindKnowledgeCleaner
	suggestions rewindSuggestionCleaner
	snapshots   ForkSnapshotDeleter
	liveRuns    rewindLiveRunReader
	busyGate    *SessionBusyGate
	activity    interfaces.ActivityRegistry
	// suspendedRuns closes runs suspended on prompts before the cut.
	suspendedRuns *SuspendedRunService
}

// WithWorkspace enables rewind of persistent Web revisions, including
// sessions which never allocated a machine.
func (s *SessionRewindService) WithWorkspace(db *gorm.DB, files interfaces.FileService, resolver interfaces.StorageBackendResolver, shares access.SharedAgentFileLookup) *SessionRewindService {
	s.workspace = &webWorkspaceDeps{db: db, files: files, resolver: resolver, shares: shares}
	return s
}

// SetSuspendedRuns lets rewind close the session's suspended runs.
func (s *SessionRewindService) SetSuspendedRuns(runs *SuspendedRunService) { s.suspendedRuns = runs }

// NewSessionRewindService wires the service. A nil sandbox port skips the
// workspace reset with NO_SANDBOX, which is the correct behaviour for a
// deployment without sandboxes.
func NewSessionRewindService(
	sessions rewindSessionStore,
	messages rewindMessageStore,
	sandboxPort SessionRewindSandboxPort,
	knowledge rewindKnowledgeCleaner,
	suggestions rewindSuggestionCleaner,
) *SessionRewindService {
	return &SessionRewindService{
		sessions:    sessions,
		messages:    messages,
		sandbox:     sandboxPort,
		knowledge:   knowledge,
		suggestions: suggestions,
		busyGate:    NewSessionBusyGate(),
	}
}

// NewSessionRewindServiceFromRepos is the DI-friendly constructor.
func NewSessionRewindServiceFromRepos(
	sessions interfaces.SessionRepository,
	messages interfaces.MessageRepository,
	sandboxPort SessionRewindSandboxPort,
	knowledge interfaces.MessageService,
	suggestions interfaces.MessageSuggestionRepository,
	resolver sandbox.TenantSandboxResolver,
	fallback sandbox.Manager,
	streams interfaces.StreamManager,
	busyGate *SessionBusyGate,
	activity interfaces.ActivityRegistry,
) *SessionRewindService {
	s := NewSessionRewindService(sessions, messages, sandboxPort, knowledge, suggestions)
	s.snapshots = NewResolverForkSnapshotDeleter(resolver, fallback)
	s.liveRuns = streams
	if busyGate != nil {
		s.busyGate = busyGate
	}
	s.activity = activity
	return s
}

// Rewind truncates sessionID at messageID and resets the live workspace when
// a reachable checkpoint exists.
//
// Errors are reserved for conditions the user must act on: a bad request, a
// session they do not own, a busy source, or a git reset that failed. Missing
// sandbox state degrades to a conversation-only rewind and is reported
// through RewindResult.Reason.
func (s *SessionRewindService) Rewind(
	ctx context.Context,
	tenantID uint64,
	userID string,
	sessionID string,
	messageID string,
) (*RewindResult, error) {
	source, err := s.sessions.GetByID(ctx, tenantID, sessionID)
	if err != nil {
		if isRewindNotFound(err) {
			return nil, ErrRewindSessionNotFound
		}
		return nil, fmt.Errorf("session rewind: load session: %w", err)
	}
	if source == nil {
		return nil, ErrRewindSessionNotFound
	}
	// Rewind is a write. Empty user_id rows are tenant-level channel/legacy
	// sessions: list/read scope still surfaces them, but mutating history
	// requires an exact owner match.
	if userID == "" || source.UserID != userID {
		return nil, ErrRewindSessionNotFound
	}
	// Rewinding moves on from a prompt still waiting for an answer; its run
	// is completed first so it does not read as a turn in progress.
	if s.suspendedRuns != nil {
		if _, err := s.suspendedRuns.SupersedeSession(ctx, sessionID); err != nil {
			return nil, fmt.Errorf("session rewind: supersede suspended runs: %w", err)
		}
	}

	rewindPoint, err := s.messages.GetMessage(ctx, sessionID, messageID)
	if err != nil {
		if isRewindNotFound(err) {
			return nil, ErrRewindMessageNotFound
		}
		return nil, fmt.Errorf("session rewind: load rewind point: %w", err)
	}
	if rewindPoint == nil {
		return nil, ErrRewindMessageNotFound
	}
	if rewindPoint.Role != "user" && rewindPoint.Role != "assistant" {
		return nil, ErrRewindMessageRole
	}
	if rewindPoint.Role == "assistant" && !rewindPoint.IsCompleted {
		return nil, ErrRewindSourceBusy
	}

	if err := s.rejectIfBusy(ctx, sessionID); err != nil {
		return nil, err
	}
	if err := s.rejectIfBackgroundActive(ctx, source); err != nil {
		return nil, err
	}

	// The exclusive rewind lock forbids registering new activities. Repair
	// a missing recovery lease before acquiring it, then recheck on restore.
	if s.workspace != nil && s.activity != nil && types.HasDirectWebPrincipal(ctx) {
		l := lockWebSession(sessionID)
		err := l.reconcileRemoteRecovery(ctx, s.activity, interfaces.SessionRef{TenantID: source.TenantID, SessionID: sessionID})
		busy := l.unsaved || l.tainted
		l.release(sessionID)
		if err != nil {
			return nil, err
		}
		if busy {
			return nil, ErrRewindSourceBusy
		}
	}
	history, err := s.keptCheckpointHistory(ctx, sessionID, rewindPoint)
	if err != nil {
		return nil, err
	}

	// Client abort must not leave git reset applied and messages intact.
	// Once we are past the cheap busy reject, finish reset+truncate even if
	// the HTTP request is gone.
	persistCtx := context.WithoutCancel(ctx)
	workCtx, unlock, err := s.lockRewind(persistCtx, sessionID)
	if err != nil {
		return nil, err
	}
	defer unlock()
	// Re-check under the lock. The busy gate now holds off new turns, so no
	// new background work can start before the truncate lands.
	if err := s.rejectIfBackgroundActive(persistCtx, source); err != nil {
		return nil, err
	}

	var abandonedBootstrap *types.ForkBootstrap
	// Resolve once under the rewind lock. A second lookup after restoring
	// heads could fail after mutation, or disagree about an unopened fork.
	currentID, found, err := boundSandboxIDChecked(workCtx, s.sandbox, sessionID)
	if err != nil {
		return nil, fmt.Errorf("session rewind: sandbox binding: %w", err)
	}
	if !found || strings.TrimSpace(currentID) == "" {
		currentID = ""
	}
	workspaceReset, reason, rollback, resetErr := s.resetWorkspaceIfPossible(workCtx, source, currentID, history)
	if resetErr != nil {
		return nil, resetErr
	}
	// Keep compensation live under the rewind lock until metadata and
	// the transcript have both advanced.
	var restoreBootstrap *types.ForkBootstrap
	fail := func(err error) error {
		if rollback != nil {
			err = errors.Join(err, rollback(workCtx))
		}
		if restoreBootstrap != nil {
			if restoreErr := s.sessions.UpdateForkBootstrap(persistCtx, source.ID, restoreBootstrap); restoreErr != nil {
				err = errors.Join(err, fmt.Errorf("session rewind: restore fork bootstrap: %w", restoreErr))
			} else {
				source.ForkBootstrap = restoreBootstrap
			}
		}
		return err
	}
	if !workspaceReset {
		if err := s.rejectIfBusy(persistCtx, sessionID); err != nil {
			return nil, err
		}
	}
	// A manifest-only rewind can succeed before the fork has booted.
	// Keep its future Git bootstrap aligned independently of that success.
	if pending := source.ForkBootstrap; pending != nil && !pending.Consumed() {
		if currentID == "" {
			// An unconsumed bootstrap's only pointer, ConsumedAt, is nil.
			// Preserve its value before the store can update the session.
			original := *pending
			aligned, abandoned, err := s.syncPendingForkBootstrap(persistCtx, source, history)
			if err != nil {
				return nil, fail(err)
			}
			if abandoned != nil || (aligned && source.ForkBootstrap.CommitSHA != original.CommitSHA) {
				restoreBootstrap = &original
			}
			abandonedBootstrap = abandoned
			workspaceReset = workspaceReset || aligned
			if workspaceReset {
				reason = ""
			} else if abandoned != nil {
				reason = RewindSkipNoCheckpoint
			}
		}
	}

	inclusive := rewindPoint.Role == "user"
	deleted, err := s.deleteMessagesFrom(
		persistCtx, sessionID, rewindPoint.CreatedAt, rewindPoint.ID, inclusive,
	)
	if err != nil {
		if workspaceReset {
			return nil, fail(fmt.Errorf("session rewind: delete messages after workspace reset: %w", err))
		}
		return nil, fail(fmt.Errorf("session rewind: delete messages: %w", err))
	}

	// Deleting the snapshot is the one step of the bootstrap handover that
	// cannot be undone, so it waits until the truncate has actually landed.
	// Everything above it is a DB write the next rewind attempt can redo.
	s.releaseAbandonedForkSnapshot(persistCtx, source, abandonedBootstrap)

	s.cleanupDeleted(persistCtx, source.TenantID, sessionID, deleted)

	logger.Infof(ctx,
		"[SessionRewind] session=%s rewind_point=%s deleted=%d workspace_reset=%v reason=%s",
		sessionID, rewindPoint.ID, len(deleted), workspaceReset, reason)

	return &RewindResult{
		DeletedMessages: len(deleted),
		WorkspaceReset:  workspaceReset,
		Reason:          reason,
	}, nil
}

// keptCheckpointHistory returns the messages that survive the cut, in the
// shape latestReachableCheckpoint and hasAssistantMessage read them.
//
// Only assistant turns carry a SandboxCheckpoint and only assistant turns
// decide between "reset to a SHA", "empty-reset" and ErrRewindNoCheckpoint,
// so a store that can list just those is asked for just those. The fallback
// reads the full prefix, which is correct but loads every message body and
// artifact row in the session to answer a question about a handful of rows.
func (s *SessionRewindService) keptCheckpointHistory(
	ctx context.Context, sessionID string, rewindPoint *types.Message,
) ([]*types.Message, error) {
	var (
		kept []*types.Message
		err  error
	)
	if lister, ok := s.messages.(rewindCheckpointLister); ok {
		kept, err = lister.ListAssistantCheckpointsUpTo(
			ctx, sessionID, rewindPoint.CreatedAt, rewindPoint.ID,
		)
	} else {
		kept, err = s.messages.ListMessagesBySessionUpTo(
			ctx, sessionID, rewindPoint.CreatedAt, rewindPoint.ID,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("session rewind: load history: %w", err)
	}
	return historyThroughForkPoint(kept, rewindPoint), nil
}

func hasWorkspaceSnapshot(cp *types.SandboxCheckpoint) bool {
	return cp != nil && (cp.WorkspaceRevision != "" || cp.WorkspaceEmpty)
}

func latestReachableRewindCheckpoint(history []*types.Message) *types.SandboxCheckpoint {
	for i := len(history) - 1; i >= 0; i-- {
		msg := history[i]
		if msg == nil || msg.Role != "assistant" {
			continue
		}
		cp := msg.SandboxCheckpoint
		if cp != nil && !cp.BackgroundActive && (strings.TrimSpace(cp.CommitSHA) != "" || hasPersistentWorkspace(cp)) {
			return cp
		}
	}
	return nil
}

type rewindTarget struct {
	turn             webTurnIdentity
	ws               *SessionWorkspaceService
	kept             *types.SandboxCheckpoint
	keptIndex        int
	keptInvalid      bool
	seenInKept       bool
	touchedInDeleted bool
}

func invalidWorkspaceCheckpoint(cp *types.SandboxCheckpoint) bool {
	return hasPersistentWorkspace(cp) && (cp.WorkspaceScopeKey == forkCopiedWorkspaceScope || cp.WorkspaceScopeKey == unavailableWorkspaceScope || !hasWorkspaceSnapshot(cp) || (cp.WorkspaceEmpty && cp.WorkspaceRevision != ""))
}

// The full history selects affected scopes. Only the retained prefix can
// supply a restore point. Reauthorize each distinct candidate before use.
func (s *SessionRewindService) rewindTargets(ctx context.Context, source *types.Session, history []*types.Message) ([]*rewindTarget, error) {
	d := s.workspace
	var all []*types.Message
	var err error
	if lister, ok := s.messages.(rewindCheckpointLister); ok {
		all, err = lister.ListAssistantCheckpointsUpTo(ctx, source.ID, time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), "")
	} else {
		all, err = s.messages.GetRecentMessagesBySession(ctx, source.ID, -1)
	}
	if err != nil {
		return nil, err
	}
	byTurn := make(map[webTurnIdentity]*rewindTarget)
	byScope := make(map[string]*rewindTarget)
	var targets []*rewindTarget
	open := func(cp *types.SandboxCheckpoint) (*rewindTarget, error) {
		turn, err := d.checkpointIdentity(ctx, source, cp)
		if err != nil {
			return nil, err
		}
		if cp == nil && !hasNamedSandboxConfig(turn.Pin.ConfigID) {
			return nil, nil
		}
		if turn.AgentID == "" || turn.Pin.IsZero() {
			return nil, ErrWorkspaceUnavailable
		}
		target := byTurn[turn]
		if target == nil {
			ws, scope, err := OpenSessionWorkspace(withWebWorkspaceTurn(ctx, turn), d.db, d.files, d.resolver)
			if err != nil {
				return nil, err
			}
			key := workspaceScopeDigest(scope)
			target = byScope[key]
			if target == nil {
				target = &rewindTarget{turn: turn, ws: ws, keptIndex: -1}
				byScope[key] = target
				targets = append(targets, target)
			}
			byTurn[turn] = target
		}
		if cp != nil && cp.WorkspaceScopeKey != "" && cp.WorkspaceScopeKey != unavailableWorkspaceScope && byScope[cp.WorkspaceScopeKey] != target {
			return nil, ErrRewindSandboxReplaced
		}
		return target, nil
	}
	keptIDs := make(map[string]bool, len(history))
	lastUnknown, lastComplete := -1, -1
	for i, msg := range history {
		if msg == nil || msg.Role != "assistant" {
			continue
		}
		keptIDs[msg.ID] = true
		cp := msg.SandboxCheckpoint
		if !hasPersistentWorkspace(cp) {
			continue
		}
		if cp.WorkspaceScopeKey == forkCopiedWorkspaceScope || (cp.WorkspaceScopeKey == unavailableWorkspaceScope && cp.WorkspaceAgentID == "") {
			lastUnknown = i
			continue
		}
		target, err := open(cp)
		if err != nil {
			return nil, err
		}
		target.seenInKept = true
		// A later complete snapshot supersedes a failure only for its own scope.
		if invalidWorkspaceCheckpoint(cp) {
			target.kept, target.keptIndex, target.keptInvalid = nil, i, true
		} else if !cp.BackgroundActive {
			target.kept, target.keptIndex, target.keptInvalid = cp, i, false
			lastComplete = i
		}
	}
	for _, msg := range all {
		if msg == nil || msg.Role != "assistant" || keptIDs[msg.ID] || !hasPersistentWorkspace(msg.SandboxCheckpoint) {
			continue
		}
		cp := msg.SandboxCheckpoint
		if cp.WorkspaceScopeKey == forkCopiedWorkspaceScope {
			continue
		}
		if cp.WorkspaceScopeKey == unavailableWorkspaceScope && cp.WorkspaceAgentID == "" {
			return nil, ErrRewindNoCheckpoint
		}
		target, err := open(cp)
		if err != nil {
			return nil, err
		}
		target.touchedInDeleted = true
	}
	if lastUnknown >= 0 && lastUnknown >= lastComplete {
		return nil, ErrRewindNoCheckpoint
	}
	hasPersistentHistory := len(targets) > 0
	if last := source.LastRequestState; source.OwnerAuthSource == types.AuthSourceWeb && last != nil && last.AgentEnabled && last.AgentID != "" {
		// A newly selected agent can have files without a completed turn.
		enabled, err := d.workspaceEligibility(ctx, source.TenantID)
		if err != nil {
			return nil, err
		}
		if enabled {
			active, err := open(nil)
			if err != nil {
				return nil, err
			}
			if !hasPersistentHistory && active != nil && latestReachableCheckpoint(history) != nil {
				// Enabling persistence does not migrate an existing Git tree.
				// Without a retained Git commit, keep the manifest reset path
				// (including a rewind to the first prompt of an unopened fork).
				head, err := active.ws.manifest(withWebWorkspaceTurn(ctx, active.turn), active.ws.scope, "")
				if err != nil {
					return nil, err
				}
				if head == nil || len(head.Files) == 0 {
					return nil, nil
				}
			}
		}
	}
	restore := targets[:0]
	for _, target := range targets {
		if target.keptInvalid {
			return nil, ErrRewindNoCheckpoint
		}
		// A background-only retained history is not evidence of an empty
		// workspace. Leave it alone unless a deleted turn requires a restore.
		if (target.seenInKept && target.kept == nil) || (lastUnknown >= 0 && target.keptIndex < lastUnknown) {
			if target.touchedInDeleted {
				return nil, ErrRewindNoCheckpoint
			}
			continue
		}
		restore = append(restore, target)
	}
	return restore, nil
}

// Only Git checkpoints copied from before the fork predate this session's
// manifest. A missing snapshot in a later turn is still an error.
func inheritedGitCheckpoint(source *types.Session, history []*types.Message, cp *types.SandboxCheckpoint) bool {
	if source == nil || source.ParentSessionID == "" || cp == nil || cp.CommitSHA == "" || cp.WorkspaceScopeKey != "" || hasWorkspaceSnapshot(cp) {
		return false
	}
	for _, msg := range history {
		if msg != nil && msg.SandboxCheckpoint == cp {
			return msg.SessionID == source.ID && (source.CreatedAt.IsZero() || !msg.CreatedAt.After(source.CreatedAt))
		}
	}
	return false
}

type appliedRewind struct {
	target     *rewindTarget
	plan       *WorkspaceCommit
	prevRev    string
	appliedRev string
}

// Use the same commit path as RestoreRevision, but keep the preflight's
// ExpectedRevision. Replanning here would accept a concurrent writer's head.
func (ws *SessionWorkspaceService) commitRewind(ctx context.Context, plan *WorkspaceCommit) (*WorkspaceManifest, error) {
	ws.writes.Lock()
	defer ws.writes.Unlock()
	if err := ws.check(ctx, ws.scope); err != nil {
		return nil, err
	}
	return ws.store.Commit(webOwnerContext(ctx), ws.scope, *plan)
}

// Restores append immutable revisions. Compensate in reverse order and
// never roll a newer, independent edit back over a failed rewind.
func rollbackApplied(ctx context.Context, applied []appliedRewind) error {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), workspaceResetTimeout)
	defer cancel()
	var failures []error
	for i := len(applied) - 1; i >= 0; i-- {
		a := applied[i]
		call := withWebWorkspaceTurn(cleanup, a.target.turn)
		ws := a.target.ws
		head, plan, err := ws.prepareRestore(call, ws.scope, a.prevRev)
		if err == nil {
			if head == nil || head.RevisionID != a.appliedRev {
				err = ErrWorkspaceConflict
			} else if plan != nil {
				_, err = ws.commitRewind(call, plan)
			}
		}
		if err != nil {
			failures = append(failures, fmt.Errorf("session rewind: compensate workspace %s: %w", ws.scope.AgentID, err))
		}
	}
	return errors.Join(failures...)
}

type rewindRollback func(context.Context) error

func (s *SessionRewindService) restorePersistent(ctx context.Context, source *types.Session, id string, history []*types.Message, targets []*rewindTarget) (bool, RewindSkipReason, rewindRollback, error) {
	sid := source.ID
	l := lockWebSession(sid)
	defer l.release(sid)
	if err := l.reconcileRemoteRecovery(ctx, s.activity, interfaces.SessionRef{TenantID: source.TenantID, SessionID: sid}); err != nil {
		return false, "", nil, err
	}
	if l.active != 0 || l.unsaved || l.tainted {
		return false, "", nil, ErrRewindSourceBusy
	}
	if err := s.rejectIfBusy(ctx, sid); err != nil {
		return false, "", nil, err
	}
	cp := latestReachableRewindCheckpoint(history)
	inherited := inheritedGitCheckpoint(source, history, cp)
	if id != "" && cp == nil && hasAssistantMessage(history) {
		return false, "", nil, ErrRewindNoCheckpoint
	}
	if id != "" && cp != nil && cp.CommitSHA != "" && id != cp.SandboxID && !hasWorkspaceSnapshot(cp) {
		return false, "", nil, ErrRewindSandboxReplaced
	}
	work, cancel := context.WithTimeout(ctx, workspaceResetTimeout)
	defer cancel()
	var gitScope string
	plans := make([]appliedRewind, 0, len(targets))
	for _, target := range targets {
		if target.seenInKept && target.kept == nil {
			return false, "", nil, ErrRewindNoCheckpoint
		}
		call := withWebWorkspaceTurn(work, target.turn)
		ws := target.ws
		// The same preflight as VerifyRestore also gives us the exact head
		// and tells us whether RestoreRevision would be a no-op.
		head, plan, err := ws.prepareRestore(call, ws.scope, target.revision())
		if err != nil {
			return false, "", nil, err
		}
		var prev string
		if head != nil && len(head.Files) > 0 {
			if target.kept == nil && hasAssistantMessage(history) && !hasWorkspaceSnapshot(cp) && !inherited {
				return false, "", nil, ErrRewindNoCheckpoint
			}
			prev = head.RevisionID
		}
		if plan != nil {
			plans = append(plans, appliedRewind{target: target, plan: plan, prevRev: prev})
		}
		if (cp != nil && target.kept == cp) || (inherited && len(targets) == 1) {
			last := source.LastRequestState
			if (last == nil || !last.AgentEnabled || last.AgentID == target.turn.AgentID) && (l.scope.AgentID == "" || l.scope == ws.scope) {
				gitScope = workspaceScopeDigest(ws.scope)
			}
		}
	}
	// Commit every authorized scope before touching the container. Only
	// successful mutations belong in the compensation list.
	var baseline *WorkspaceManifest
	applied := make([]appliedRewind, 0, len(plans))
	fail := func(err error) (bool, RewindSkipReason, rewindRollback, error) {
		return false, "", nil, errors.Join(err, rollbackApplied(work, applied))
	}
	for _, a := range plans {
		target := a.target
		ws := target.ws
		restored, err := ws.commitRewind(withWebWorkspaceTurn(work, target.turn), a.plan)
		if err != nil {
			return fail(err)
		}
		if restored != nil {
			a.appliedRev = restored.RevisionID
			applied = append(applied, a)
		}
		if len(targets) == 1 && l.scope == ws.scope {
			baseline = restored
		}
	}
	if id != "" {
		var err error
		matchingGit := cp != nil && cp.CommitSHA != "" && cp.SandboxID == id
		switch {
		case matchingGit && gitScope != "":
			err = resetWorkspaceToScopedCommit(work, s.sandbox, sid, cp.CommitSHA, id, gitScope)
			// A prior manifest-only rewind may have pruned this auxiliary
			// commit. Only verified persistent snapshots can replace it.
			if errors.Is(err, errWorkspaceCommitMissing) && hasWorkspaceSnapshot(cp) {
				err = resetManagedWorkspaceToEmpty(work, s.sandbox, sid, id)
			}
		case matchingGit && !hasPersistentWorkspace(cp):
			// The retained turn predates persistent snapshots. All manifest
			// targets were preflighted above, so the Git tree is authoritative.
			err = resetWorkspaceToCommit(work, s.sandbox, sid, cp.CommitSHA, id)
		default:
			err = resetManagedWorkspaceToEmpty(work, s.sandbox, sid, id)
		}
		if errors.Is(err, errWorkspaceCommitMissing) {
			return fail(ErrRewindNoCheckpoint)
		}
		if err != nil {
			return fail(err)
		}
	}
	if err := l.clearRecovery(ctx, s.activity, interfaces.SessionRef{TenantID: source.TenantID, SessionID: sid}); err != nil {
		return fail(err)
	}
	l.base, l.lookup, l.unresolved, l.staleAliases, l.unsaved = baseline, nil, nil, nil, false
	var rollback rewindRollback
	if len(applied) > 0 {
		rollback = func(call context.Context) error {
			call = WithSessionWorkspaceShares(types.WithSessionID(call, sid), s.workspace.shares)
			return rollbackApplied(call, applied)
		}
	}
	return true, "", rollback, nil
}

func (t *rewindTarget) revision() string {
	if t.kept == nil {
		return ""
	}
	return t.kept.WorkspaceRevision
}

func (s *SessionRewindService) resetWorkspaceIfPossible(
	ctx context.Context, source *types.Session, currentID string, history []*types.Message,
) (bool, RewindSkipReason, rewindRollback, error) {
	sessionID := source.ID
	// Reject an incomplete snapshot before any Git fallback, including
	// when persistence is no longer enabled or there is no live sandbox.
	if invalidWorkspaceCheckpoint(latestReachableRewindCheckpoint(history)) {
		return false, "", nil, ErrRewindNoCheckpoint
	}
	persistent := s.workspace != nil && s.workspace.db != nil && types.HasDirectWebPrincipal(ctx) && !types.IsIMSandboxTurn(ctx)
	if persistent {
		isolated, err := isIsolatedWebWorkspaceLayout(ctx, s.sandbox, sessionID)
		if err != nil {
			return false, "", nil, fmt.Errorf("session rewind: workspace layout: %w", err)
		}
		persistent = isolated
	}
	if persistent {
		call := WithSessionWorkspaceShares(types.WithSessionID(ctx, sessionID), s.workspace.shares)
		targets, err := s.rewindTargets(call, source, history)
		if err != nil {
			return false, "", nil, err
		}
		if len(targets) > 0 {
			return s.restorePersistent(call, source, currentID, history, targets)
		}
	}
	if currentID == "" {
		return false, RewindSkipNoSandbox, nil, nil
	}
	checkpoint := latestReachableCheckpoint(history)
	if checkpoint == nil {
		if hasAssistantMessage(history) {
			return false, "", nil, ErrRewindNoCheckpoint
		}
		if err := s.rejectIfBusy(ctx, sessionID); err != nil {
			return false, "", nil, err
		}
		workCtx, cancel := context.WithTimeout(ctx, workspaceResetTimeout)
		defer cancel()
		if err := resetWorkspaceToEmpty(workCtx, s.sandbox, sessionID, currentID); err != nil {
			if errors.Is(err, errWorkspaceCommitMissing) {
				// Checked before git touched any file: nothing changed.
				return false, "", nil, ErrRewindNoCheckpoint
			}
			return false, "", nil, fmt.Errorf("session rewind: reset workspace: %w", err)
		}
		return true, "", nil, nil
	}
	if currentID != checkpoint.SandboxID {
		return false, "", nil, ErrRewindSandboxReplaced
	}

	// Re-check immediately before git reset --hard. The entry check is a
	// cheap reject; a turn can start while we look up the checkpoint.
	if err := s.rejectIfBusy(ctx, sessionID); err != nil {
		return false, "", nil, err
	}

	workCtx, cancel := context.WithTimeout(ctx, workspaceResetTimeout)
	defer cancel()
	if err := resetWorkspaceToCommit(
		workCtx, s.sandbox, sessionID, checkpoint.CommitSHA, checkpoint.SandboxID,
	); err != nil {
		if errors.Is(err, errWorkspaceCommitMissing) {
			// Checked before git touched any file: nothing changed.
			return false, "", nil, ErrRewindNoCheckpoint
		}
		return false, "", nil, fmt.Errorf("session rewind: reset workspace: %w", err)
	}
	return true, "", nil, nil
}

func (s *SessionRewindService) deleteMessagesFrom(
	ctx context.Context, sessionID string, boundary time.Time, boundaryID string, inclusive bool,
) ([]*types.Message, error) {
	if s == nil || s.messages == nil {
		return nil, nil
	}
	var lastErr error
	for attempt := 1; attempt <= rewindDeleteAttempts; attempt++ {
		deleted, err := s.messages.DeleteMessagesFrom(
			ctx, sessionID, boundary, boundaryID, inclusive,
		)
		if err == nil {
			return deleted, nil
		}
		lastErr = err
		if attempt == rewindDeleteAttempts {
			break
		}
		timer := time.NewTimer(rewindDeleteRetryWait)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				<-timer.C
			}
			return nil, err
		case <-timer.C:
		}
	}
	return nil, lastErr
}

func (s *SessionRewindService) lockRewind(ctx context.Context, sessionID string) (context.Context, func(), error) {
	unlockGate, err := s.busyGate.TryLockRewind(sessionID)
	if err != nil {
		return nil, nil, ErrRewindSourceBusy
	}
	workCtx := ctx
	unlockPort := func() {}
	if s.sandbox != nil {
		locked, unlock, err := s.sandbox.TryLockRewind(ctx, sessionID)
		if err != nil {
			unlockGate()
			if errors.Is(err, sandbox.ErrSessionRewindLocked) ||
				errors.Is(err, sandbox.ErrSessionTurnActive) ||
				errors.Is(err, sandbox.ErrSessionWorkspaceBusy) ||
				errors.Is(err, sandbox.ErrSessionWorkActive) ||
				errors.Is(err, ErrRewindSourceBusy) {
				return nil, nil, ErrRewindSourceBusy
			}
			return nil, nil, fmt.Errorf("session rewind: lock session: %w", err)
		}
		if unlock != nil {
			unlockPort = unlock
		}
		if locked != nil {
			workCtx = locked
		}
	}
	return workCtx, func() {
		unlockPort()
		unlockGate()
	}, nil
}

// rejectIfBackgroundActive refuses while background work is live in the
// session. On Web the rewind lock refuses as well (tryLockRewindScript); this
// check is what covers Lite, which has no turn leases, and where rewind would
// truncate the conversation a pending completion notice still refers to.
func (s *SessionRewindService) rejectIfBackgroundActive(ctx context.Context, source *types.Session) error {
	if s.activity == nil {
		return nil
	}
	live, err := s.activity.List(ctx, interfaces.SessionRef{TenantID: source.TenantID, SessionID: source.ID})
	if err != nil {
		return fmt.Errorf("session rewind: check background work: %w", err)
	}
	if len(live) > 0 {
		return ErrRewindSourceBusy
	}
	return nil
}

func (s *SessionRewindService) rejectIfBusy(ctx context.Context, sessionID string) error {
	if s.liveRuns != nil {
		liveID, _, err := s.liveRuns.GetLiveRun(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("session rewind: check live run: %w", err)
		}
		if strings.TrimSpace(liveID) != "" {
			return ErrRewindSourceBusy
		}
	}
	if err := s.rejectIfIncompleteTurn(ctx, sessionID); err != nil {
		return err
	}
	if s.sandbox == nil {
		return nil
	}
	busy, turnErr := s.sandbox.HasActiveTurn(ctx, sessionID)
	if turnErr != nil {
		return fmt.Errorf("session rewind: check turn state: %w", turnErr)
	}
	if busy {
		return ErrRewindSourceBusy
	}
	return nil
}

func (s *SessionRewindService) rejectIfIncompleteTurn(ctx context.Context, sessionID string) error {
	if s.messages == nil {
		return nil
	}
	if finder, ok := s.messages.(rewindIncompleteFinder); ok {
		busy, err := finder.SessionHasIncompleteAssistant(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("session rewind: check incomplete turn: %w", err)
		}
		if busy {
			return ErrRewindSourceBusy
		}
		return nil
	}
	msgs, err := s.messages.GetRecentMessagesBySession(ctx, sessionID, rewindIncompleteLookback)
	if err != nil {
		return fmt.Errorf("session rewind: check incomplete turn: %w", err)
	}
	for _, msg := range msgs {
		if msg != nil && msg.Role == "assistant" && !msg.RunEnded() {
			return ErrRewindSourceBusy
		}
	}
	return nil
}

// syncPendingForkBootstrap keeps an unopened fork's lazy sandbox in line with
// the conversation just truncated. ForkBootstrap.CommitSHA is applied the
// first time the session provisions a sandbox; leaving the fork-point SHA
// after an earlier rewind would boot the workspace ahead of the remaining
// messages. No remaining checkpoint means the next sandbox should be ordinary,
// same as forking at the first user message.
//
// A non-nil abandoned return is the bootstrap that was just cleared; its
// snapshot is still alive and the caller releases it once the truncate has
// landed. Clearing the column here and freeing the snapshot later keeps the
// whole handover redoable while the conversation can still fail to delete.
func (s *SessionRewindService) syncPendingForkBootstrap(
	ctx context.Context, session *types.Session, kept []*types.Message,
) (aligned bool, abandoned *types.ForkBootstrap, err error) {
	if s == nil || session == nil || session.ForkBootstrap == nil || session.ForkBootstrap.Consumed() {
		return false, nil, nil
	}
	pending := *session.ForkBootstrap
	checkpoint := latestReachableCheckpoint(kept)
	if checkpoint == nil || strings.TrimSpace(checkpoint.CommitSHA) == "" {
		if err := s.sessions.UpdateForkBootstrap(ctx, session.ID, nil); err != nil {
			return false, nil, fmt.Errorf("session rewind: clear fork bootstrap: %w", err)
		}
		session.ForkBootstrap = nil
		return false, &pending, nil
	}
	sha := strings.TrimSpace(checkpoint.CommitSHA)
	if !gitSHAPattern.MatchString(sha) {
		return false, nil, fmt.Errorf("session rewind: invalid checkpoint sha %q", truncateForLog(sha))
	}
	if sha == strings.TrimSpace(pending.CommitSHA) {
		return true, nil, nil
	}
	pending.CommitSHA = sha
	if err := s.sessions.UpdateForkBootstrap(ctx, session.ID, &pending); err != nil {
		return false, nil, fmt.Errorf("session rewind: retarget fork bootstrap: %w", err)
	}
	session.ForkBootstrap = &pending
	return true, nil, nil
}

// releaseAbandonedForkSnapshot frees the snapshot behind a bootstrap that
// syncPendingForkBootstrap cleared. It runs after the messages are gone
// because the delete is irreversible: dropping the snapshot first and then
// failing to truncate would leave the fork with no workspace to boot from
// while its whole transcript is still there.
func (s *SessionRewindService) releaseAbandonedForkSnapshot(
	ctx context.Context, session *types.Session, pending *types.ForkBootstrap,
) {
	if s == nil || session == nil || pending == nil {
		return
	}
	view := *session
	view.ForkBootstrap = pending
	releaseForkSnapshotOnDelete(ctx, s.sessions, s.snapshots, &view)
}

// deleteSuggestions drops the follow-up questions hanging off the deleted
// messages, in one statement when the store can batch. A long rewind deletes
// hundreds of messages and the rewind lock is held for all of it.
func (s *SessionRewindService) deleteSuggestions(
	ctx context.Context, tenantID uint64, sessionID string, ids []string,
) {
	if s.suggestions == nil {
		return
	}
	if batch, ok := s.suggestions.(rewindSuggestionBatchCleaner); ok {
		if err := batch.DeleteByMessageIDs(ctx, tenantID, sessionID, ids); err != nil {
			logger.Warnf(ctx, "[SessionRewind] delete suggestions for session %s: %v", sessionID, err)
		}
		return
	}
	for _, id := range ids {
		if err := s.suggestions.DeleteByMessageID(ctx, tenantID, sessionID, id); err != nil {
			logger.Warnf(ctx, "[SessionRewind] delete suggestions for message %s: %v", id, err)
		}
	}
}

func (s *SessionRewindService) cleanupDeleted(
	ctx context.Context, tenantID uint64, sessionID string, deleted []*types.Message,
) {
	ids := make([]string, 0, len(deleted))
	for _, msg := range deleted {
		if msg == nil || msg.ID == "" {
			continue
		}
		ids = append(ids, msg.ID)
		if s.knowledge != nil && strings.TrimSpace(msg.KnowledgeID) != "" {
			s.knowledge.DeleteMessageKnowledge(ctx, msg.KnowledgeID)
		}
	}
	if len(ids) == 0 {
		return
	}
	s.deleteSuggestions(ctx, tenantID, sessionID, ids)
	if dropper, ok := s.liveRuns.(rewindStreamDropper); ok {
		if err := dropper.DropMessageStreams(ctx, sessionID, ids); err != nil {
			logger.Warnf(ctx, "[SessionRewind] drop streams for session %s: %v", sessionID, err)
		}
	}
	janitor, ok := s.messages.(rewindArtifactJanitor)
	if !ok {
		return
	}
	records, err := janitor.ListLiveArtifactsByMessageIDs(ctx, sessionID, ids)
	if err != nil {
		logger.Warnf(ctx, "[SessionRewind] list artifacts for session %s: %v", sessionID, err)
		return
	}
	refs := make([]types.ArtifactRef, 0, len(records))
	for _, row := range records {
		if row.MessageID == "" || row.Position < 0 {
			continue
		}
		refs = append(refs, types.ArtifactRef{MessageID: row.MessageID, Position: row.Position})
	}
	if len(refs) == 0 {
		return
	}
	if _, err := janitor.SoftDeleteSessionArtifacts(ctx, sessionID, refs, time.Now()); err != nil {
		logger.Warnf(ctx, "[SessionRewind] tombstone artifacts for session %s: %v", sessionID, err)
	}
}
