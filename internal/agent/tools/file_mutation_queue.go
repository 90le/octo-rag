package tools

// Serialize mutations that target the same sandbox file.
//
// write_sandbox_file in append mode and edit_sandbox_file are both
// read-modify-write. Backend CAS fences other replicas where supported.
// When the model emits several tool calls in one response the
// engine may run them concurrently, and two calls touching one path then read
// the same bytes and the second write silently discards the first — the failure
// looks like the model's own output going missing, which is unfalsifiable from
// the logs.
//
// Serialize per path, so unrelated files still run concurrently. A global lock
// would be correct too, but it would erase the point of parallel tool calls
// for the workload that uses them most.

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// sandboxFileMutationEpoch counts completed sandbox file mutations across the
// process. read_file caches a downloaded file to serve pages from, and
// this is what lets that cache notice a write.
//
// Stat alone is not enough to detect a change: a same-length replacement
// (flipping a digit, say) leaves the size identical, and mtime resolution is
// one second on some backends, so an edit and a re-read in the same second can
// look untouched. A counter cannot miss that.
//
// It is global rather than per path, which over-invalidates — writing file B
// drops a cached file A. That costs one re-download in a case that barely
// happens (paging a file while writing another) and buys a counter that needs
// no bookkeeping and cannot grow.
// maxSessionMutationEpochs bounds the per-session epoch map size. When exceeded,
// globalEpoch is incremented and the map resets so every session's effective
// epoch strictly increases with zero collision or unbounded growth.
const maxSessionMutationEpochs = 4096

type sessionMutationEpochTracker struct {
	mu       sync.RWMutex
	global   uint64
	sessions map[string]uint64
}

var sandboxMutationEpochs = &sessionMutationEpochTracker{
	sessions: make(map[string]uint64),
}

// sandboxMutationEpoch reads the current mutation epoch for sessionID so
// read_file caches only invalidate on mutations to the same session (or global
// session-less mutations).
func sandboxMutationEpoch(sessionID string) uint64 {
	sandboxMutationEpochs.mu.RLock()
	epoch := sandboxMutationEpochs.global
	if sessionID != "" {
		epoch += sandboxMutationEpochs.sessions[sessionID]
	}
	sandboxMutationEpochs.mu.RUnlock()
	return epoch
}

// noteSandboxMutation invalidates read_file's workspace download cache for the
// given session. Empty sessionID advances the global epoch for all sessions.
func noteSandboxMutation(sessionID string) {
	sandboxMutationEpochs.mu.Lock()
	if sessionID == "" {
		sandboxMutationEpochs.global++
	} else {
		if _, exists := sandboxMutationEpochs.sessions[sessionID]; !exists && len(sandboxMutationEpochs.sessions) >= maxSessionMutationEpochs {
			sandboxMutationEpochs.global++
			clear(sandboxMutationEpochs.sessions)
		}
		sandboxMutationEpochs.sessions[sessionID]++
	}
	sandboxMutationEpochs.mu.Unlock()
}

type fileMutationQueue struct {
	mu    sync.Mutex
	locks map[string]*fileMutationLock
}

type fileMutationLock struct {
	held chan struct{}
	// refs keeps the entry alive while callers are queued on it, so the map
	// does not accumulate one lock per file ever written in the process.
	refs int
}

var sandboxFileMutations = &fileMutationQueue{locks: map[string]*fileMutationLock{}}

// lockFile blocks until this key is free and returns the release function.
func (q *fileMutationQueue) lockFile(key string) func() {
	return q.acquire(context.Background(), key)
}

// A cancelled worker must not wait for a stalled sibling's remote I/O.
func (q *fileMutationQueue) acquire(ctx context.Context, key string) func() {
	q.mu.Lock()
	entry, ok := q.locks[key]
	if !ok {
		entry = &fileMutationLock{held: make(chan struct{}, 1)}
		q.locks[key] = entry
	}
	entry.refs++
	q.mu.Unlock()

	drop := func() {
		q.mu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(q.locks, key)
		}
		q.mu.Unlock()
	}
	select {
	case entry.held <- struct{}{}:
		return func() { <-entry.held; drop() }
	case <-ctx.Done():
		drop()
		return nil
	}
}

// lockSandboxFile serializes mutations to one file within one session. Paths
// are already cleaned and absolute by the time callers reach this. Releasing
// the lock marks the mutation done, which is what invalidates read caches.
func lockSandboxFile(sessionID, filePath string) func() {
	return lockSandboxFileContext(context.Background(), sessionID, filePath)
}

func lockSandboxFileContext(ctx context.Context, sessionID, filePath string) func() {
	return sandboxFileMutations.lockSession(ctx, sessionID, filePath)
}

func (q *fileMutationQueue) lockSession(ctx context.Context, sessionID, filePath string) func() {
	if q == nil {
		q = sandboxFileMutations
	}
	release := q.acquire(ctx, sessionID+"\x00"+filePath)
	if release == nil {
		return nil
	}
	return func() {
		noteSandboxMutation(sessionID)
		release()
	}
}

func resolveSandboxSessionID(ctx context.Context) string {
	if parent := types.SharedSandboxSessionIDFromContext(ctx); parent != "" {
		return parent
	}
	return resolveSessionID(ctx)
}

// Recheck after queueing and again after any read-modify-write I/O.
func sharedMutationAllowed(ctx context.Context, sid string) error {
	if err := types.CheckSharedSandboxCaller(ctx); err != nil {
		return err
	}
	if types.SharedSandboxSessionIDFromContext(ctx) == "" || !types.IsIMSandboxTurn(ctx) {
		return nil
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || grant.SessionID != sid || grant.AllowFileDelivery || (!grant.AllowShell && !grant.AllowProject) ||
		grant.TurnBarrier == nil || grant.TurnBarrier.WorkerStop().Err() != nil || grant.Revalidate(ctx) != nil {
		return types.ErrIMSandboxDenied
	}
	return nil
}

func sandboxSHA256(data []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func sandboxConflict(expected string, data []byte) *types.ToolResult {
	if expected == "" {
		return nil
	}
	actual := sandboxSHA256(data)
	if strings.EqualFold(expected, actual) {
		return nil
	}
	return sandboxConflictResult(actual)
}

func sandboxConflictResult(actual string) *types.ToolResult {
	return &types.ToolResult{
		Error: "file was modified concurrently; current sha256=" + actual + ", re-read before retrying",
		Data:  map[string]any{"sha256": actual},
	}
}

// SandboxFileContext routes legacy file adapters that read ToolExecContext.
// Never mutate the engine's metadata or use this context for the transcript.
func SandboxFileContext(ctx context.Context) context.Context {
	sid := resolveSandboxSessionID(ctx)
	if sid == "" || types.SharedSandboxSessionIDFromContext(ctx) == "" {
		return ctx
	}
	if meta, ok := ToolExecFromContext(ctx); ok && meta != nil {
		scoped := *meta
		scoped.SessionID = sid
		ctx = WithToolExecContext(ctx, &scoped)
	}
	return types.WithSessionID(ctx, sid)
}

const sandboxMutationAttempts = 5

func writeSandboxVersion(ctx context.Context, sink SandboxFileSink, sid, file string, content []byte, previous string, explicit bool) error {
	// The project adapter carries its verified previous digest itself.
	if project, ok := sink.(*projectToolFile); ok {
		return project.WriteSessionWorkspaceFile(ctx, sid, file, content)
	}
	shared := types.SharedSandboxSessionIDFromContext(ctx) != ""
	required := explicit || shared
	writer, ok := sink.(sandbox.AtomicSessionFileWriter)
	if !ok && required {
		return errors.New("sandbox: shared or conditional writes require an atomic file writer")
	}
	if ok {
		err := writer.WriteSessionWorkspaceFileIfMatch(ctx, sid, file, content, previous)
		if !errors.Is(err, sandbox.ErrSandboxCASUnsupported) || required {
			return err
		}
		// Only a known missing interpreter guarantees that nothing was written.
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	// Legacy single-session stores can still write without a precondition.
	return sink.WriteSessionWorkspaceFile(ctx, sid, file, content)
}

// A project adapter caches the verified body only for one attempt.
func resetSandboxVersion(sink SandboxFileSink) {
	if project, ok := sink.(*projectToolFile); ok {
		project.previous = ""
		project.current = nil
	}
}

func currentSandboxConflict(ctx context.Context, sink SandboxFileSink, sid, file string) *types.ToolResult {
	resetSandboxVersion(sink)
	if stat, err := sink.StatSessionFile(ctx, sid, file); err == nil && stat != nil && stat.Type == sandbox.RemoteEntryFile && stat.Size <= maxSandboxFileBytes {
		if data, err := sink.ReadSessionFile(ctx, sid, file); err == nil && len(data) <= maxSandboxFileBytes {
			return sandboxConflictResult(sandboxSHA256(data))
		}
	}
	return &types.ToolResult{Error: "file was modified concurrently; re-read before retrying"}
}
