package service

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

const (
	rewindSHA1 = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rewindSHA2 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

type fakeRewindSandboxPort struct {
	boundID            string
	bound              bool
	activeTurn         bool
	activeTurnErr      error
	busyAfterCalls     int
	hasActiveTurnCalls int
	runner             *fakeShellRunner
	execBlock          func()
	rewindMu           sync.Mutex
	rewindHeld         bool
	lockErr            error
	resetLockMarker    any
}

type rewindLockMarker struct{}

func newFakeRewindPort() *fakeRewindSandboxPort {
	return &fakeRewindSandboxPort{
		boundID: "sbx-1",
		bound:   true,
		runner:  &fakeShellRunner{result: &sandbox.ExecuteResult{ExitCode: 0}},
	}
}

var _ SessionRewindSandboxPort = (*fakeRewindSandboxPort)(nil)

func (f *fakeRewindSandboxPort) BoundSandboxID(context.Context, string) (string, bool) {
	return f.boundID, f.bound
}

func (f *fakeRewindSandboxPort) HasActiveTurn(context.Context, string) (bool, error) {
	f.hasActiveTurnCalls++
	if f.activeTurnErr != nil {
		return false, f.activeTurnErr
	}
	if f.busyAfterCalls > 0 && f.hasActiveTurnCalls > f.busyAfterCalls {
		return true, nil
	}
	return f.activeTurn, nil
}

func (f *fakeRewindSandboxPort) TryLockRewind(ctx context.Context, _ string) (context.Context, func(), error) {
	if f.lockErr != nil {
		return nil, nil, f.lockErr
	}
	f.rewindMu.Lock()
	defer f.rewindMu.Unlock()
	if f.rewindHeld {
		return nil, nil, ErrRewindSourceBusy
	}
	f.rewindHeld = true
	return context.WithValue(ctx, rewindLockMarker{}, true), func() {
		f.rewindMu.Lock()
		f.rewindHeld = false
		f.rewindMu.Unlock()
	}, nil
}

func (f *fakeRewindSandboxPort) ExecShellCommandWithOptions(
	ctx context.Context, sessionID, command string, opts sandbox.ShellExecOptions,
) (*sandbox.ExecuteResult, error) {
	if ctx != nil {
		f.resetLockMarker = ctx.Value(rewindLockMarker{})
	}
	return f.ExecShellCommand(ctx, sessionID, command, opts.WorkDir, opts.Timeout, opts.Env)
}

func (f *fakeRewindSandboxPort) ExecShellCommand(
	ctx context.Context, sessionID, command, workDir string,
	timeout time.Duration, env map[string]string,
) (*sandbox.ExecuteResult, error) {
	if f.execBlock != nil {
		f.execBlock()
	}
	if f.runner == nil {
		return &sandbox.ExecuteResult{ExitCode: 0}, nil
	}
	return f.runner.ExecShellCommand(ctx, sessionID, command, workDir, timeout, env)
}

type fakeLiveRunReader struct {
	assistantID string
}

func (f *fakeLiveRunReader) GetLiveRun(context.Context, string) (string, string, error) {
	if f == nil {
		return "", "", nil
	}
	return f.assistantID, "req", nil
}

type fakeRewindStream struct {
	fakeLiveRunReader
	dropped []string
}

func (f *fakeRewindStream) DropMessageStreams(_ context.Context, _ string, messageIDs []string) error {
	f.dropped = append(f.dropped, messageIDs...)
	return nil
}

func rewindCompletedTurn(userID, assistantID, sandboxID, sha string, offset time.Duration) []*types.Message {
	turn := checkpointedTurn(userID, assistantID, sandboxID, sha, offset)
	turn[1].IsCompleted = true
	return turn
}

func newRewindFixture(t *testing.T, port SessionRewindSandboxPort, messages []*types.Message) (
	*SessionRewindService, *fakeMessageStore,
) {
	t.Helper()
	sessions := newFakeSessionStore(&types.Session{
		ID: "src", TenantID: 1, UserID: "u1", Title: "原会话", SandboxConfigID: "cfg-1",
	})
	msgs := newFakeMessageStore(messages)
	return NewSessionRewindService(sessions, msgs, port, nil, nil), msgs
}

func TestRewindUserPointDeletesItselfAndResetsToPreviousAssistant(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn1, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Empty(t, got.Reason)
	require.NotNil(t, msgs.lastDeleteInclusive)
	require.True(t, *msgs.lastDeleteInclusive)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
	require.Len(t, port.runner.calls, 1)
	require.Contains(t, port.runner.calls[0], rewindSHA1)
	require.NotContains(t, port.runner.calls[0], rewindSHA2)
}

func TestRewindAssistantPointKeepsItselfAndResetsToItsCheckpoint(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn1, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "a-1")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Empty(t, got.Reason)
	require.NotNil(t, msgs.lastDeleteInclusive)
	require.False(t, *msgs.lastDeleteInclusive)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
	require.Len(t, port.runner.calls, 1)
	require.Contains(t, port.runner.calls[0], rewindSHA1)
}

func TestRewindIncompleteAssistantPointIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	turn[1].IsCompleted = false
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, turn)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "a-1")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindActiveTurnIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.activeTurn = true
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindSystemRoleIsRejected(t *testing.T) {
	msg := &types.Message{
		ID: "sys-1", SessionID: "src", Role: "system", CreatedAt: forkBase,
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, []*types.Message{msg})

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "sys-1")

	require.ErrorIs(t, err, ErrRewindMessageRole)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func TestRewindForeignUserIsNotFound(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, turn)

	got, err := svc.Rewind(context.Background(), 1, "other", "src", "u-1")

	require.ErrorIs(t, err, ErrRewindSessionNotFound)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func TestRewindNoSandboxDeletesMessagesWithoutShell(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", Content: "retry",
		CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.bound = false
	port.boundID = ""
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
	require.False(t, got.WorkspaceReset)
	require.Equal(t, RewindSkipNoSandbox, got.Reason)
	require.Empty(t, port.runner.calls)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
}

func TestRewindNoCheckpointOnLiveSandboxDoesNotDeleteMessages(t *testing.T) {
	history := []*types.Message{
		{ID: "u-1", SessionID: "src", Role: "user", CreatedAt: forkBase},
		{
			ID: "a-1", SessionID: "src", Role: "assistant", IsCompleted: true,
			CreatedAt: forkBase.Add(time.Second),
		},
		{ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second)},
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, history)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindNoCheckpoint)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
	require.Equal(t, []string{"u-1", "a-1", "u-2"}, messageIDs(msgs.messages))
}

func TestRewindReplacedSandboxDoesNotDeleteMessages(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-old", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.boundID = "sbx-new"
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSandboxReplaced)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2"}, messageIDs(msgs.messages))
	require.Empty(t, port.runner.calls)
}

func TestRewindResetFailureDoesNotDeleteMessages(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.runner.err = errors.New("sandbox unreachable")
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.Error(t, err)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2"}, messageIDs(msgs.messages))
	require.True(t, strings.Contains(err.Error(), "sandbox unreachable") ||
		strings.Contains(err.Error(), "workspace reset"))
}

func TestRewindCanceledRequestStillDeletesAfterReset(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	got, err := svc.Rewind(ctx, 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.NotNil(t, got)
	require.Equal(t, 1, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Len(t, port.runner.calls, 1)
	require.Equal(t, 1, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
}

func TestRewindTurnStartingBeforeResetIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.busyAfterCalls = 1
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.GreaterOrEqual(t, port.hasActiveTurnCalls, 2)
	require.Empty(t, port.runner.calls)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2"}, messageIDs(msgs.messages))
}

func TestRewindTurnStartingBeforeDeleteWhenSkippingWorkspaceIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.bound = false
	port.boundID = ""
	port.busyAfterCalls = 1
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.GreaterOrEqual(t, port.hasActiveTurnCalls, 2)
	require.Empty(t, port.runner.calls)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2"}, messageIDs(msgs.messages))
}

func TestRewindRejectsEmptyOwnerSession(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	port := newFakeRewindPort()
	sessions := newFakeSessionStore(&types.Session{
		ID: "src", TenantID: 1, UserID: "", Title: "租户会话",
	})
	msgs := newFakeMessageStore(turn)
	svc := NewSessionRewindService(sessions, msgs, port, nil, nil)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.ErrorIs(t, err, ErrRewindSessionNotFound)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindRejectsEmptyCaller(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, turn)

	got, err := svc.Rewind(context.Background(), 1, "", "src", "u-1")

	require.ErrorIs(t, err, ErrRewindSessionNotFound)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindMessageFromOtherSessionIsNotFound(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	foreign := &types.Message{
		ID: "foreign", SessionID: "other", Role: "user", CreatedAt: forkBase,
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, foreign))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "foreign")

	require.ErrorIs(t, err, ErrRewindMessageNotFound)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindFirstUserMessageClearsConversationWithoutCheckpoint(t *testing.T) {
	history := []*types.Message{
		{ID: "u-1", SessionID: "src", Role: "user", Content: "hello", CreatedAt: forkBase},
		{
			ID: "a-1", SessionID: "src", Role: "assistant", IsCompleted: true,
			CreatedAt: forkBase.Add(time.Second),
			SandboxCheckpoint: &types.SandboxCheckpoint{
				SandboxID: "sbx-1", CommitSHA: rewindSHA1, CommittedAt: forkBase.Add(time.Second),
			},
		},
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, history)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Empty(t, got.Reason)
	require.Len(t, port.runner.calls, 1)
	require.Contains(t, port.runner.calls[0], "commit-tree")
	require.Contains(t, port.runner.calls[0], "reset --hard")
	require.Contains(t, port.runner.calls[0], "clean -fdx")
	require.NotContains(t, port.runner.calls[0], `find "$WORK_TREE"`)
	require.Empty(t, msgs.messages)
}

func TestRewindWalksToEarlierCheckpointWhenLatestAssistantHasNone(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := []*types.Message{
		{ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second)},
		{
			ID: "a-2", SessionID: "src", Role: "assistant", IsCompleted: true,
			CreatedAt: forkBase.Add(11 * time.Second),
		},
		{ID: "u-3", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(20 * time.Second)},
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn1, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-3")

	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Len(t, port.runner.calls, 1)
	require.Contains(t, port.runner.calls[0], rewindSHA1)
	require.Equal(t, []string{"u-1", "a-1", "u-2", "a-2"}, messageIDs(msgs.messages))
}

func TestRewindLiveRunIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))
	svc.liveRuns = &fakeLiveRunReader{assistantID: "a-live"}

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindIncompleteTurnPastOldestPageIsBusy(t *testing.T) {
	history := make([]*types.Message, 0, 1001)
	for i := 0; i < 1000; i++ {
		history = append(history, &types.Message{
			ID:        fmt.Sprintf("old-%04d", i),
			SessionID: "src",
			Role:      "user",
			CreatedAt: forkBase.Add(time.Duration(i) * time.Millisecond),
		})
	}
	history = append(history, &types.Message{
		ID: "late-a", SessionID: "src", Role: "assistant", IsCompleted: false,
		CreatedAt: forkBase.Add(time.Second),
	})
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, history)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "old-0000")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindRetriesDeleteAfterWorkspaceReset(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))
	msgs.deleteFromFailTimes = 2

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Equal(t, 3, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
}

func TestRewindCleansArtifactsAndStreamsForDeletedMessages(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	later[1].Artifacts = types.MessageArtifacts{{URL: "blob://a2", FileName: "out.txt"}}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, later...))
	streams := &fakeRewindStream{}
	svc.liveRuns = streams

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "a-1")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.Equal(t, []types.ArtifactRef{{MessageID: "a-2", Position: 0}}, msgs.tombstoned)
	require.Equal(t, []string{"u-2", "a-2"}, streams.dropped)
}

func TestRewindIncompleteLaterTurnIsBusy(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := []*types.Message{
		{ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second)},
		{
			ID: "a-2", SessionID: "src", Role: "assistant", IsCompleted: false,
			CreatedAt: forkBase.Add(11 * time.Second),
		},
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func pendingForkBootstrap(sha string) *types.ForkBootstrap {
	return &types.ForkBootstrap{
		SnapshotID:      "snap-1",
		CommitSHA:       sha,
		SourceSandboxID: "sbx-1",
		CreatedAt:       forkBase,
	}
}

func newUnopenedForkRewindFixture(
	t *testing.T, messages []*types.Message, bootstrap *types.ForkBootstrap,
) (*SessionRewindService, *fakeSessionStore, *fakeMessageStore, *fakeRewindSandboxPort) {
	t.Helper()
	port := newFakeRewindPort()
	port.bound = false
	port.boundID = ""
	sessions := newFakeSessionStore(&types.Session{
		ID: "src", TenantID: 1, UserID: "u1", Title: "分支",
		SandboxConfigID: "cfg-1", ForkBootstrap: bootstrap,
	})
	msgs := newFakeMessageStore(messages)
	svc := NewSessionRewindService(sessions, msgs, port, nil, nil)
	return svc, sessions, msgs, port
}

func TestRewindUnopenedForkRetargetsBootstrapToKeptCheckpoint(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	svc, sessions, msgs, port := newUnopenedForkRewindFixture(
		t, append(turn1, later...), pendingForkBootstrap(rewindSHA2),
	)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Empty(t, got.Reason)
	require.Empty(t, port.runner.calls)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
	require.NotNil(t, sessions.source.ForkBootstrap)
	require.Equal(t, rewindSHA1, sessions.source.ForkBootstrap.CommitSHA)
	require.Equal(t, "snap-1", sessions.source.ForkBootstrap.SnapshotID)
	require.Equal(t, "sbx-1", sessions.source.ForkBootstrap.SourceSandboxID)
	require.False(t, sessions.source.ForkBootstrap.Consumed())
	require.False(t, sessions.bootstrapCleared)
}

func TestRewindUnopenedForkWalksToEarlierCheckpoint(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := []*types.Message{
		{ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second)},
		{
			ID: "a-2", SessionID: "src", Role: "assistant", IsCompleted: true,
			CreatedAt: forkBase.Add(11 * time.Second),
		},
		{ID: "u-3", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(20 * time.Second)},
	}
	svc, sessions, msgs, port := newUnopenedForkRewindFixture(
		t, append(turn1, later...), pendingForkBootstrap(rewindSHA2),
	)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-3")

	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
	require.True(t, got.WorkspaceReset)
	require.Empty(t, got.Reason)
	require.Empty(t, port.runner.calls)
	require.Equal(t, []string{"u-1", "a-1", "u-2", "a-2"}, messageIDs(msgs.messages))
	require.NotNil(t, sessions.source.ForkBootstrap)
	require.Equal(t, rewindSHA1, sessions.source.ForkBootstrap.CommitSHA)
}

func TestRewindUnopenedForkAbandonsBootstrapWhenNoCheckpointRemains(t *testing.T) {
	history := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	svc, sessions, msgs, port := newUnopenedForkRewindFixture(
		t, history, pendingForkBootstrap(rewindSHA1),
	)
	snapshots := &fakeSnapshotDeleter{}
	svc.snapshots = snapshots

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.NoError(t, err)
	require.Equal(t, 2, got.DeletedMessages)
	require.False(t, got.WorkspaceReset)
	require.Equal(t, RewindSkipNoCheckpoint, got.Reason)
	require.Empty(t, port.runner.calls)
	require.Empty(t, msgs.messages)
	require.True(t, sessions.bootstrapCleared)
	require.Nil(t, sessions.source.ForkBootstrap)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.Empty(t, sessions.leases)
}

func TestRewindUnopenedForkKeepsSharedSnapshotWhenAbandoningBootstrap(t *testing.T) {
	history := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	svc, sessions, _, _ := newUnopenedForkRewindFixture(
		t, history, pendingForkBootstrap(rewindSHA1),
	)
	sessions.unconsumed = []*types.Session{{
		ID: "sibling", TenantID: 1,
		ForkBootstrap: pendingForkBootstrap(rewindSHA1),
	}}
	snapshots := &fakeSnapshotDeleter{}
	svc.snapshots = snapshots

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.NoError(t, err)
	require.True(t, sessions.bootstrapCleared)
	require.Empty(t, snapshots.deleted, "nested unopened sibling still needs the snapshot")
	require.Empty(t, sessions.leases)
	require.Equal(t, 2, got.DeletedMessages)
}

func TestRewindConsumedBootstrapIsLeftAloneWhenSandboxGone(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	consumedAt := forkBase.Add(time.Minute)
	bootstrap := pendingForkBootstrap(rewindSHA2)
	bootstrap.ConsumedAt = &consumedAt
	svc, sessions, _, port := newUnopenedForkRewindFixture(t, append(turn1, later...), bootstrap)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, RewindSkipNoSandbox, got.Reason)
	require.Empty(t, port.runner.calls)
	require.False(t, sessions.bootstrapCleared)
	require.NotNil(t, sessions.source.ForkBootstrap)
	require.Equal(t, rewindSHA2, sessions.source.ForkBootstrap.CommitSHA)
	require.True(t, sessions.source.ForkBootstrap.Consumed())
	require.Nil(t, sessions.updatedBootstrap)
}

func TestRewindLiveSandboxDoesNotRewritePendingBootstrap(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	sessions := newFakeSessionStore(&types.Session{
		ID: "src", TenantID: 1, UserID: "u1", Title: "分支",
		ForkBootstrap: pendingForkBootstrap(rewindSHA2),
	})
	msgs := newFakeMessageStore(append(turn1, later...))
	svc := NewSessionRewindService(sessions, msgs, port, nil, nil)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.True(t, got.WorkspaceReset)
	require.Contains(t, port.runner.calls[0], rewindSHA1)
	require.Nil(t, sessions.updatedBootstrap)
	require.Equal(t, rewindSHA2, sessions.source.ForkBootstrap.CommitSHA)
}

func TestRewindUnopenedForkBootstrapUpdateFailureDoesNotDeleteMessages(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	svc, sessions, msgs, port := newUnopenedForkRewindFixture(
		t, append(turn1, later...), pendingForkBootstrap(rewindSHA2),
	)
	sessions.updateErr = errors.New("db down")

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.Error(t, err)
	require.Nil(t, got)
	require.Contains(t, err.Error(), "db down")
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2", "a-2"}, messageIDs(msgs.messages))
	require.Empty(t, port.runner.calls)
	require.Equal(t, rewindSHA2, sessions.source.ForkBootstrap.CommitSHA)
}

func TestRewindUnopenedForkRejectsInvalidCheckpointSHA(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", "not-a-git-object-name", 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	svc, sessions, msgs, port := newUnopenedForkRewindFixture(
		t, append(turn1, later...), pendingForkBootstrap(rewindSHA2),
	)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.Error(t, err)
	require.Nil(t, got)
	require.Contains(t, err.Error(), "invalid")
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1", "u-2", "a-2"}, messageIDs(msgs.messages))
	require.Empty(t, port.runner.calls)
	require.Equal(t, rewindSHA2, sessions.source.ForkBootstrap.CommitSHA)
	require.Nil(t, sessions.updatedBootstrap)
}

func TestRewindBlocksLocalSendWithoutSandbox(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	port.bound = false
	port.boundID = ""
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))
	gate := NewSessionBusyGate()
	svc.busyGate = gate
	sessionSvc := &sessionService{busyGate: gate}

	_, release, err := sessionSvc.holdSandboxTurn(context.Background(), "src", "")
	require.NoError(t, err)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")
	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)

	release()
	got, err = svc.Rewind(context.Background(), 1, "u1", "src", "u-2")
	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
}

func TestRewindConcurrentSecondIsBusy(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	started := make(chan struct{})
	unblock := make(chan struct{})
	var blocked atomic.Int32
	port.execBlock = func() {
		if blocked.Add(1) == 1 {
			close(started)
			<-unblock
		}
	}
	svc, msgs := newRewindFixture(t, port, append(turn1, later...))

	done := make(chan struct{})
	var firstErr error
	go func() {
		defer close(done)
		_, firstErr = svc.Rewind(context.Background(), 1, "u1", "src", "u-2")
	}()
	<-started

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "a-1")
	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)

	close(unblock)
	<-done
	require.NoError(t, firstErr)
	require.Equal(t, 1, msgs.deleteFromCalls)
}

func TestRewindLockIsSharedAcrossServiceInstances(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	history := append(turn1, later...)
	port := newFakeRewindPort()
	started := make(chan struct{})
	unblock := make(chan struct{})
	var blocked atomic.Int32
	port.execBlock = func() {
		if blocked.Add(1) == 1 {
			close(started)
			<-unblock
		}
	}
	svc1, _ := newRewindFixture(t, port, history)
	svc2, msgs2 := newRewindFixture(t, port, append([]*types.Message(nil), history...))

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = svc1.Rewind(context.Background(), 1, "u1", "src", "u-2")
	}()
	<-started

	got, err := svc2.Rewind(context.Background(), 1, "u1", "src", "a-1")
	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs2.deleteFromCalls)

	close(unblock)
	<-done
}

func TestRewindUnopenedForkBootstrapClearFailureDoesNotDeleteMessages(t *testing.T) {
	history := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	svc, sessions, msgs, _ := newUnopenedForkRewindFixture(
		t, history, pendingForkBootstrap(rewindSHA1),
	)
	sessions.clearErr = errors.New("db down")

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.Error(t, err)
	require.Nil(t, got)
	require.Contains(t, err.Error(), "db down")
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
	require.NotNil(t, sessions.source.ForkBootstrap)
	require.False(t, sessions.bootstrapCleared)
}

func TestRewindRunsTheResetInsideTheLockWindow(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	svc, _ := newRewindFixture(t, port, append(turn1, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.True(t, got.WorkspaceReset)
	require.Equal(t, true, port.resetLockMarker)
}

func TestRewindReportsBusyWhenTheSessionCannotBeTakenExclusively(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	port := newFakeRewindPort()
	port.lockErr = sandbox.ErrSessionWorkspaceBusy
	svc, msgs := newRewindFixture(t, port, append(turn1, later...))

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Empty(t, port.runner.calls)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func TestRewindRefusesACheckpointMissingFromTheSessionRepository(t *testing.T) {
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	port := newFakeRewindPort()
	port.runner.result = &sandbox.ExecuteResult{ExitCode: 3}
	svc, msgs := newRewindFixture(t, port, turn)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "a-1")

	require.ErrorIs(t, err, ErrRewindNoCheckpoint)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func messageIDs(messages []*types.Message) []string {
	ids := make([]string, 0, len(messages))
	for _, m := range messages {
		if m != nil {
			ids = append(ids, m.ID)
		}
	}
	return ids
}

// Clearing the bootstrap column is redoable; deleting the snapshot behind it
// is not. A truncate that never lands must leave the fork something to boot
// from, otherwise the retry finds the whole transcript and no workspace.
func TestRewindKeepsForkSnapshotWhenDeleteFails(t *testing.T) {
	history := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	svc, sessions, msgs, _ := newUnopenedForkRewindFixture(
		t, history, pendingForkBootstrap(rewindSHA1),
	)
	snapshots := &fakeSnapshotDeleter{}
	svc.snapshots = snapshots
	msgs.deleteFromErr = errors.New("db down")

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-1")

	require.Error(t, err)
	require.Nil(t, got)
	require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
	require.Empty(t, snapshots.deleted,
		"the snapshot must survive a truncate that did not happen")
	require.True(t, sessions.bootstrapCleared)
	require.Equal(t, pendingForkBootstrap(rewindSHA1), sessions.source.ForkBootstrap)
	require.Equal(t, sessions.source.ForkBootstrap, sessions.updatedBootstrap)
}

func rewindBusyFixture(t *testing.T) (*SessionRewindService, *fakeMessageStore, *fakeRewindSandboxPort) {
	t.Helper()
	turn := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	laterUser := &types.Message{
		ID: "u-2", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(10 * time.Second),
	}
	port := newFakeRewindPort()
	svc, msgs := newRewindFixture(t, port, append(turn, laterUser))
	return svc, msgs, port
}

func TestRewindLiveBackgroundWorkIsBusy(t *testing.T) {
	svc, msgs, port := rewindBusyFixture(t)
	svc.activity = liveActivityRegistry(t, interfaces.SessionRef{TenantID: 1, SessionID: "src"})

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
	require.Empty(t, port.runner.calls)
}

func TestRewindBackgroundWorkElsewhereIsNotBusy(t *testing.T) {
	svc, _, _ := rewindBusyFixture(t)
	svc.activity = liveActivityRegistry(t,
		interfaces.SessionRef{TenantID: 1, SessionID: "other"},
		interfaces.SessionRef{TenantID: 2, SessionID: "src"},
	)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.NoError(t, err)
	require.Equal(t, 1, got.DeletedMessages)
}

func TestRewindBackgroundLookupFailureIsAnError(t *testing.T) {
	svc, msgs, _ := rewindBusyFixture(t)
	svc.activity = failingActivityRegistry{err: errors.New("redis down")}

	_, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrRewindSourceBusy)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func TestRewindLockRefusedByBackgroundWorkIsBusy(t *testing.T) {
	svc, msgs, port := rewindBusyFixture(t)
	port.lockErr = sandbox.ErrSessionWorkActive

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-2")

	require.ErrorIs(t, err, ErrRewindSourceBusy)
	require.Nil(t, got)
	require.Equal(t, 0, msgs.deleteFromCalls)
}

func TestRewindSkipsCheckpointTakenWhileBackgroundWorkRan(t *testing.T) {
	turn1 := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
	turn2 := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
	turn2[1].SandboxCheckpoint.BackgroundActive = true
	laterUser := &types.Message{
		ID: "u-3", SessionID: "src", Role: "user", CreatedAt: forkBase.Add(20 * time.Second),
	}
	port := newFakeRewindPort()
	messages := append(append(turn1, turn2...), laterUser)
	svc, msgs := newRewindFixture(t, port, messages)

	got, err := svc.Rewind(context.Background(), 1, "u1", "src", "u-3")

	require.NoError(t, err)
	require.True(t, got.WorkspaceReset)
	require.Len(t, port.runner.calls, 1)
	require.Contains(t, port.runner.calls[0], rewindSHA1)
	require.NotContains(t, port.runner.calls[0], rewindSHA2)
	require.Equal(t, []string{"u-1", "a-1", "u-2", "a-2"}, messageIDs(msgs.messages))
}

func TestRewindToEarlierAnswerAfterAbortedTurn(t *testing.T) {
	for _, state := range []string{
		types.MessageRunStateFailed, types.MessageRunStateCancelled,
		types.MessageRunStateAwaitingInput, "", "unknown",
	} {
		t.Run(state, func(t *testing.T) {
			first := rewindCompletedTurn("u-1", "a-1", "sbx-1", rewindSHA1, 0)
			later := rewindCompletedTurn("u-2", "a-2", "sbx-1", rewindSHA2, 10*time.Second)
			later[1].IsCompleted, later[1].RunState = false, state
			port := newFakeRewindPort()
			svc, msgs := newRewindFixture(t, port, append(first, later...))
			// Force the recent-message fallback. The repository test exercises SQL.
			svc.messages = struct{ rewindMessageStore }{msgs}
			got, err := svc.Rewind(t.Context(), 1, "u1", "src", "a-1")
			if state != types.MessageRunStateFailed && state != types.MessageRunStateCancelled {
				require.ErrorIs(t, err, ErrRewindSourceBusy)
				require.Empty(t, port.runner.calls)
				require.Zero(t, msgs.deleteFromCalls)
				return
			}
			require.NoError(t, err)
			require.Equal(t, 2, got.DeletedMessages)
			require.True(t, got.WorkspaceReset)
			require.Equal(t, []string{"u-1", "a-1"}, messageIDs(msgs.messages))
			require.Len(t, port.runner.calls, 1)
			require.Contains(t, port.runner.calls[0], rewindSHA1)
		})
	}
}

func TestSessionRewindPersistentTurns(t *testing.T) {
	for _, mode := range []string{"direct", "mixed", "empty", "wrong-scope", "missing", "git-only"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, m, _ := webToolsFixture(t)
			require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).Updates(map[string]any{"sandbox_config_id": "", "agent_config": nil}).Error)
			ctx = withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: "agent", Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
			w := s.webTools(ctx, webSID, &types.AgentConfig{}, m)
			cp := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil)
			require.True(t, cp.Checkpoint(ctx, webSID, "", "empty").WorkspaceEmpty)
			first := rewindCompletedTurn("u1", "a1", "", "", 0)
			second := rewindCompletedTurn("u2", "a2", "", "", time.Minute)
			const file = "/workspace/a.md"
			for i, pair := range [][]*types.Message{first, second} {
				pair[0].SessionID, pair[1].SessionID = webSID, webSID
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte(fmt.Sprintf("v%d", i+1))))
				pair[1].SandboxCheckpoint = cp.Checkpoint(ctx, webSID, "", pair[1].ID)
				require.NotEmpty(t, pair[1].SandboxCheckpoint.WorkspaceRevision)
			}
			require.Zero(t, m.starts)
			port := newFakeRewindPort()
			port.bound = mode == "mixed"
			if port.bound {
				_, err := w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
				require.NoError(t, err)
				require.Equal(t, "v2", m.files[file])
				port.execBlock = func() { clear(m.files) }
			}
			target := "a1"
			switch mode {
			case "empty":
				target = "u1"
			case "wrong-scope":
				first[1].SandboxCheckpoint.WorkspaceScopeKey = "different"
			case "missing":
				first[1].SandboxCheckpoint = nil
			case "git-only":
				first[1].SandboxCheckpoint = &types.SandboxCheckpoint{CommitSHA: rewindSHA1}
			}
			msgs := newFakeMessageStore(append(first, second...))
			sessions := newFakeSessionStore(&types.Session{ID: webSID, TenantID: 7, UserID: "operator", OwnerAuthSource: types.AuthSourceWeb})
			service := NewSessionRewindService(sessions, msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			plain := context.WithValue(ctx, types.WebWorkspaceTurnContextKey, nil)
			_, err := service.Rewind(plain, 7, "operator", webSID, target)
			if mode == "missing" || mode == "wrong-scope" || mode == "git-only" {
				if mode == "wrong-scope" {
					require.ErrorIs(t, err, ErrRewindSandboxReplaced)
				} else {
					require.ErrorIs(t, err, ErrRewindNoCheckpoint)
				}
				require.Len(t, msgs.messages, 4)
				return
			}
			require.NoError(t, err)
			data, err := w.ReadSessionFile(ctx, webSID, file)
			if mode == "empty" {
				require.Error(t, err)
				entries, err := w.ListSessionFiles(ctx, webSID, "/workspace")
				require.NoError(t, err)
				require.Empty(t, entries)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "v1", string(data))
			if mode == "mixed" {
				require.Len(t, port.runner.calls, 1)
			}
			_, err = w.ExecShellCommand(ctx, webSID, "true", "", time.Minute, nil)
			require.NoError(t, err)
			require.Equal(t, "v1", m.files[file])
		})
	}
}

func TestSessionRewindRetiredTargetBeforeReset(t *testing.T) {
	ctx, s, _, w := webToolsFixture(t)
	ws, scope := w.ws, w.ws.scope
	first, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("old")})
	require.NoError(t, err)
	current, err := ws.WriteFile(ctx, scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("new")})
	require.NoError(t, err)
	require.NoError(t, s.db.Model(&workspaceRevision{}).Where("id=?", first.RevisionID).UpdateColumn("retired_at", time.Now()).Error)
	turn := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
	turn[1].SandboxCheckpoint.WorkspaceRevision = first.RevisionID
	later := rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)
	history := append(turn, later...)
	for _, msg := range history {
		msg.SessionID = webSID
	}
	port := newFakeRewindPort()
	msgs := newFakeMessageStore(history)
	var source types.Session
	require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
	svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
	_, err = svc.Rewind(ctx, 7, "operator", webSID, "a1")
	require.Error(t, err)
	require.Empty(t, port.runner.calls)
	require.Len(t, msgs.messages, 4)
	head, err := ws.manifest(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, current.RevisionID, head.RevisionID)
}

func TestSessionRewindInheritedGit(t *testing.T) {
	for _, own := range []bool{false, true} {
		ctx, s, _, w := webToolsFixture(t)
		var source types.Session
		require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
		source.ParentSessionID = "parent"
		source.ForkedFromMessageID = "point"
		source.CreatedAt = forkBase.Add(time.Minute)
		inherited := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
		// Only genuine Git-only turns retain an inherited Git restore point.
		copies := copyMessagesInto(webSID, inherited)
		require.Equal(t, inherited[1].SandboxCheckpoint, copies[1].SandboxCheckpoint)
		if own {
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/after.md", []byte("later")))
		}
		later := rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, 2*time.Minute)
		for _, msg := range later {
			msg.SessionID = webSID
		}
		port := newFakeRewindPort()
		msgs := newFakeMessageStore(append(copies, later...))
		svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
		_, err := svc.Rewind(ctx, 7, "operator", webSID, copies[1].ID)
		require.NoError(t, err)
		require.Len(t, port.runner.calls, 1)
		require.Contains(t, port.runner.calls[0], rewindSHA1)
		entries, err := w.ListSessionFiles(ctx, webSID, "/workspace")
		require.NoError(t, err)
		require.Empty(t, entries)
		require.Len(t, msgs.messages, 2)
	}
}

func TestSessionRewindUnopenedPersistentFork(t *testing.T) {
	ctx, agents, _, w := webToolsFixture(t)
	var source types.Session
	require.NoError(t, agents.db.First(&source, "id=?", webSID).Error)
	source.ParentSessionID = "parent"
	source.ForkBootstrap = pendingForkBootstrap(rewindSHA2)
	first := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
	later := rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)
	history := append(first, later...)
	for _, msg := range history {
		msg.SessionID = webSID
	}
	sessions := newFakeSessionStore(&source)
	msgs := newFakeMessageStore(history)
	port := newFakeRewindPort()
	port.bound, port.boundID = false, ""
	svc := NewSessionRewindService(sessions, msgs, port, nil, nil).WithWorkspace(agents.db, agents.fileService, nil, nil)
	snapshots := &fakeSnapshotDeleter{}
	svc.snapshots = snapshots
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/later.md", []byte("after fork")))
	got, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
	require.NoError(t, err)
	require.True(t, got.WorkspaceReset)
	require.Equal(t, rewindSHA1, sessions.source.ForkBootstrap.CommitSHA)
	require.Empty(t, snapshots.deleted)
	got, err = svc.Rewind(ctx, 7, "operator", webSID, "u1")
	require.NoError(t, err)
	require.True(t, got.WorkspaceReset)
	require.Nil(t, sessions.source.ForkBootstrap)
	require.Empty(t, msgs.messages)
	require.Equal(t, []string{"snap-1"}, snapshots.deleted)
	require.Empty(t, port.runner.calls)
}

type sharedRewindPort struct{ *fakeRewindSandboxPort }

func (*sharedRewindPort) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	return sandbox.UserWorkspaceLayout("0f8fad5b-d9cb-469f-a165-70867728950e")
}

func TestSessionRewindSharedGitFailure(t *testing.T) {
	ctx, s, _, _ := webToolsFixture(t)
	var source types.Session
	require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
	port := &sharedRewindPort{newFakeRewindPort()}
	turn := rewindCompletedTurn("u", "a", "", "", 0)
	for _, msg := range turn {
		msg.SessionID = webSID
	}
	// Also cover sessions stamped by an older server after Git failed.
	for _, cp := range []*types.SandboxCheckpoint{nil, {WorkspaceEmpty: true}} {
		turn[1].SandboxCheckpoint = cp
		msgs := newFakeMessageStore(turn)
		svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
		_, err := svc.Rewind(ctx, 7, "operator", webSID, "a")
		require.ErrorIs(t, err, ErrRewindNoCheckpoint)
		require.Empty(t, port.runner.calls)
		require.Len(t, msgs.messages, 2)
	}
}

func TestSessionRewindPersistentCheckpointAfterQA(t *testing.T) {
	for _, mode := range []string{"incomplete", "after-qa"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, w := webToolsFixture(t)
			const file = "/workspace/a.md"
			first := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
			later := rewindCompletedTurn("u2", "a2", "", "", time.Minute)
			history := append(first, later...)
			for _, msg := range history {
				msg.SessionID = webSID
			}
			cp := first[1].SandboxCheckpoint
			cp.WorkspaceScopeKey = workspaceScopeDigest(w.ws.scope)
			cp.WorkspaceAgentID, cp.WorkspaceConfigID, cp.WorkspaceConfigTenantID = "agent", "cfg", 7
			if mode == "after-qa" {
				v, err := w.ws.WriteFile(ctx, w.ws.scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte("first")})
				require.NoError(t, err)
				cp.WorkspaceRevision = v.RevisionID
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte("later")))
				require.NoError(t, s.db.Model(&types.Session{}).Where("id=?", webSID).UpdateColumn("agent_config", &types.SessionLastRequestState{AgentEnabled: false}).Error)
			}
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			require.NotEmpty(t, source.SandboxConfigID)
			if mode == "after-qa" {
				require.NotNil(t, source.LastRequestState)
				require.False(t, source.LastRequestState.AgentEnabled)
			}
			port := newFakeRewindPort()
			msgs := newFakeMessageStore(history)
			svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			_, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
			if mode == "incomplete" {
				require.ErrorIs(t, err, ErrRewindNoCheckpoint)
				require.Empty(t, port.runner.calls)
				require.Len(t, msgs.messages, 4)
				return
			}
			require.NoError(t, err)
			require.Len(t, port.runner.calls, 1)
			body, err := w.ReadSessionFile(withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: "agent", Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}}), webSID, file)
			require.NoError(t, err)
			require.Equal(t, "first", string(body))
		})
	}
}

type failedLayoutRewindPort struct{ *fakeRewindSandboxPort }

func (*failedLayoutRewindPort) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	return sandbox.WorkspaceLayout{}, context.DeadlineExceeded
}

func TestSessionRewindLayoutError(t *testing.T) {
	ctx, s, _, w := webToolsFixture(t)
	var source types.Session
	require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
	require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte("latest")))
	for _, bound := range []bool{false, true} {
		port := &failedLayoutRewindPort{newFakeRewindPort()}
		port.bound = bound
		history := append(rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0), rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)...)
		for _, msg := range history {
			msg.SessionID = webSID
		}
		history[1].SandboxCheckpoint.WorkspaceEmpty = true
		msgs := newFakeMessageStore(history)
		svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
		_, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Len(t, msgs.messages, 4)
		require.Empty(t, port.runner.calls)
		got, err := w.ReadSessionFile(ctx, webSID, "/workspace/a.md")
		require.NoError(t, err)
		require.Equal(t, "latest", string(got))
	}
}

type checkedRewindFailure struct{ *fakeRewindSandboxPort }

func (*checkedRewindFailure) BoundSandboxIDChecked(context.Context, string) (string, bool, error) {
	return "", false, context.DeadlineExceeded
}

func TestSessionRewindBindingFailure(t *testing.T) {
	for _, persistent := range []bool{false, true} {
		ctx, s, _, w := webToolsFixture(t)
		var source types.Session
		require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
		history := append(rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0), rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)...)
		for _, msg := range history {
			msg.SessionID = webSID
		}
		port := &checkedRewindFailure{newFakeRewindPort()}
		msgs := newFakeMessageStore(history)
		svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil)
		if persistent {
			svc.WithWorkspace(s.db, s.fileService, nil, nil)
			history[1].SandboxCheckpoint.WorkspaceEmpty = true
			require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte("latest")))
		}
		_, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Empty(t, port.runner.calls)
		require.Len(t, msgs.messages, 4)
		if persistent {
			data, err := w.ReadSessionFile(ctx, webSID, "/workspace/a.md")
			require.NoError(t, err)
			require.Equal(t, "latest", string(data))
		}
	}
}

func TestSessionRewindAllAgentWorkspaces(t *testing.T) {
	for _, mode := range []string{"keep-first", "keep-second", "background-only", "background-deleted", "revoked", "retired", "commit-failure", "reset-failure", "legacy-container"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, _ := webToolsFixture(t)
			other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "second", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
			require.NoError(t, s.db.Create(other).Error)
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			turnCtx := func(id string) context.Context {
				return withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: id, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
			}
			first, second := turnCtx("agent"), turnCtx(other.ID)
			cp := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil)
			var history []*types.Message
			write := func(call context.Context, file, body string) *SessionWorkspaceService {
				ws, scope, err := OpenSessionWorkspace(call, s.db, s.fileService, nil)
				require.NoError(t, err)
				_, err = ws.WriteFile(call, scope, SessionWorkspaceWriteRequest{RelPath: file, Data: []byte(body)})
				require.NoError(t, err)
				n := len(history)/2 + 1
				pair := rewindCompletedTurn(fmt.Sprintf("u%d", n), fmt.Sprintf("a%d", n), "", "", time.Duration(n)*time.Minute)
				pair[0].SessionID, pair[1].SessionID = webSID, webSID
				pair[1].SandboxCheckpoint = cp.Checkpoint(call, webSID, "", pair[1].ID)
				require.NotEmpty(t, pair[1].SandboxCheckpoint.WorkspaceRevision)
				history = append(history, pair...)
				return ws
			}
			a := write(first, "a.md", "v1")
			b := write(second, "b.md", "second")
			if mode == "background-only" || mode == "background-deleted" {
				history[1].SandboxCheckpoint.BackgroundActive = true
			}
			if mode == "background-only" {
				write(second, "b.md", "new")
			} else {
				write(first, "a.md", "v2")
			}
			target := "a2"
			switch mode {
			case "keep-first":
				target = "a1"
			case "revoked":
				target = "a1"
				require.NoError(t, s.db.Delete(other).Error)
			case "commit-failure", "reset-failure", "legacy-container":
				write(second, "b.md", "new")
				if mode == "commit-failure" {
					require.NoError(t, s.db.Exec(fmt.Sprintf(`CREATE TRIGGER reject_second_restore BEFORE INSERT ON octo_workspace_revisions
WHEN NEW.scope_key = '%s' BEGIN SELECT RAISE(ABORT, 'second restore rejected'); END`, workspaceScopeDigest(b.scope))).Error)
				}
			case "retired":
				write(second, "b.md", "new")
				require.NoError(t, s.db.Model(&workspaceRevision{}).Where("id=?", history[3].SandboxCheckpoint.WorkspaceRevision).UpdateColumn("retired_at", time.Now()).Error)
			}
			port := newFakeRewindPort()
			switch mode {
			case "reset-failure":
				port.runner.err = context.DeadlineExceeded
			case "legacy-container":
				port.runner.result.ExitCode = exitUntaggedLegacyWorkspace
			}
			msgs := newFakeMessageStore(history)
			svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			_, err := svc.Rewind(ctx, 7, "operator", webSID, target)
			if mode == "background-deleted" {
				require.ErrorIs(t, err, ErrRewindNoCheckpoint)
				require.Len(t, msgs.messages, len(history))
				require.Empty(t, port.runner.calls)
				headA, e := a.manifest(first, a.scope, "")
				require.NoError(t, e)
				require.Equal(t, history[5].SandboxCheckpoint.WorkspaceRevision, headA.RevisionID)
				headB, e := b.manifest(second, b.scope, "")
				require.NoError(t, e)
				require.Equal(t, history[3].SandboxCheckpoint.WorkspaceRevision, headB.RevisionID)
				return
			}
			if mode == "legacy-container" {
				require.ErrorIs(t, err, ErrWorkspaceConflict)
				require.Zero(t, msgs.deleteFromCalls)
				require.Len(t, port.runner.calls, 1)
				require.Contains(t, port.runner.calls[0], "exit 75")
			}
			if mode == "commit-failure" || mode == "reset-failure" || mode == "legacy-container" {
				require.Error(t, err)
				require.Len(t, msgs.messages, len(history))
				if mode == "commit-failure" {
					require.ErrorContains(t, err, "second restore rejected")
					require.Empty(t, port.runner.calls)
				} else {
					require.Len(t, port.runner.calls, 1)
				}
				headA, e := a.manifest(first, a.scope, "")
				require.NoError(t, e)
				require.Equal(t, history[5].SandboxCheckpoint.WorkspaceRevision, headA.BaseRevision)
				require.Equal(t, digestOf("v2"), headA.Files[0].SHA256)
				headB, e := b.manifest(second, b.scope, "")
				require.NoError(t, e)
				require.Equal(t, digestOf("new"), headB.Files[0].SHA256)
				return
			}
			if mode == "revoked" || mode == "retired" {
				require.Error(t, err)
				require.Len(t, msgs.messages, len(history))
				require.Empty(t, port.runner.calls)
				head, e := a.manifest(first, a.scope, "")
				require.NoError(t, e)
				require.Equal(t, history[5].SandboxCheckpoint.WorkspaceRevision, head.RevisionID)
				return
			}
			require.NoError(t, err)
			require.Len(t, port.runner.calls, 1)
			head, err := a.manifest(first, a.scope, "")
			require.NoError(t, err)
			if mode == "background-only" {
				require.Equal(t, history[1].SandboxCheckpoint.WorkspaceRevision, head.RevisionID)
				require.Len(t, msgs.messages, 4)
			}
			require.Equal(t, digestOf("v1"), head.Files[0].SHA256)
			head, err = b.manifest(second, b.scope, "")
			require.NoError(t, err)
			if target == "a1" {
				require.Empty(t, head.Files)
			} else {
				require.Equal(t, digestOf("second"), head.Files[0].SHA256)
			}
		})
	}
}

func TestSessionRewindLegacyGitFiles(t *testing.T) {
	for _, mode := range []string{"git-only", "mixed-empty", "mixed-files", "replaced"} {
		t.Run(mode, func(t *testing.T) {
			ctx, s, _, w := webToolsFixture(t)
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			require.True(t, source.LastRequestState.AgentEnabled)
			require.True(t, hasNamedSandboxConfig(source.SandboxConfigID))
			first := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
			second := rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)
			if mode != "git-only" {
				if mode == "mixed-files" {
					require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/added.md", []byte("new")))
				}
				second[1].SandboxCheckpoint = NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil).Checkpoint(ctx, webSID, "", "a2")
				require.True(t, hasWorkspaceSnapshot(second[1].SandboxCheckpoint))
			}
			history := append(first, second...)
			for _, msg := range history {
				msg.SessionID = webSID
			}
			port := newFakeRewindPort()
			if mode == "replaced" {
				port.boundID = "replacement"
			}
			msgs := newFakeMessageStore(history)
			svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			result, err := svc.Rewind(ctx, 7, "operator", webSID, "a1")
			switch mode {
			case "mixed-files":
				require.ErrorIs(t, err, ErrRewindNoCheckpoint)
			case "replaced":
				require.ErrorIs(t, err, ErrRewindSandboxReplaced)
			default:
				require.NoError(t, err)
				require.True(t, result.WorkspaceReset)
				require.Len(t, port.runner.calls, 1)
				require.Contains(t, port.runner.calls[0], "git_ws reset --hard "+rewindSHA1)
				require.NotContains(t, port.runner.calls[0], `git_ws reset --hard "$empty"`)
				require.Len(t, msgs.messages, 2)
				return
			}
			require.Empty(t, port.runner.calls)
			require.Len(t, msgs.messages, 4)
		})
	}
}

func TestSessionRewindUnavailableHistory(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		failed, boundary        int
		unattributed, wantError bool
	}{
		{"superseded", 1, 2, false, false},
		{"superseded-unknown", 1, 2, true, false},
		{"removed", 2, 1, false, false},
		{"invalid-boundary", 2, 2, false, true},
		{"unknown-boundary", 2, 2, true, true},
		{"removed-unknown", 2, 1, true, true},
		{"other-agent-not-superseded", 1, 2, false, true},
		{"unknown-before-other-deletion", 1, 2, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, s, _, w := webToolsFixture(t)
			var source types.Session
			require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
			cp := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil)
			var history []*types.Message
			const file = "/workspace/notes.md"
			for i := 1; i <= 3; i++ {
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, file, []byte(fmt.Sprintf("v%d", i))))
				pair := rewindCompletedTurn(fmt.Sprintf("u%d", i), fmt.Sprintf("a%d", i), "", "", time.Duration(i)*time.Minute)
				pair[0].SessionID, pair[1].SessionID = webSID, webSID
				snap := cp.Checkpoint(ctx, webSID, "", pair[1].ID)
				require.NotEmpty(t, snap.WorkspaceRevision)
				if i == tc.failed {
					snap.WorkspaceScopeKey = unavailableWorkspaceScope
					snap.WorkspaceRevision = ""
					if tc.unattributed {
						snap.WorkspaceAgentID = ""
					}
				}
				pair[1].SandboxCheckpoint = snap
				history = append(history, pair...)
			}
			if tc.name == "other-agent-not-superseded" || tc.name == "unknown-before-other-deletion" {
				other := &types.CustomAgent{ID: "agent-b", TenantID: 7, Name: "other", Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"}}
				require.NoError(t, s.db.Create(other).Error)
				if tc.unattributed {
					call := withWebWorkspaceTurn(ctx, webTurnIdentity{SessionID: webSID, AgentID: other.ID, Pin: SandboxPin{ConfigID: "cfg", TenantID: 7}})
					history[5].SandboxCheckpoint = cp.Checkpoint(call, webSID, "", "a3")
					require.True(t, history[5].SandboxCheckpoint.WorkspaceEmpty)
				} else {
					history[1].SandboxCheckpoint.WorkspaceAgentID = other.ID
				}
			}
			port := newFakeRewindPort()
			msgs := newFakeMessageStore(history)
			svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
			_, err := svc.Rewind(ctx, 7, "operator", webSID, fmt.Sprintf("a%d", tc.boundary))
			want := tc.boundary
			if tc.wantError {
				require.ErrorIs(t, err, ErrRewindNoCheckpoint)
				require.Empty(t, port.runner.calls)
				want = 3
			} else {
				require.NoError(t, err)
				require.Len(t, port.runner.calls, 1)
			}
			require.Len(t, msgs.messages, 2*want)
			got, err := w.ReadSessionFile(ctx, webSID, file)
			require.NoError(t, err)
			require.Equal(t, fmt.Sprintf("v%d", want), string(got))
		})
	}
}

func TestSessionRewindPrunedAuxiliaryGit(t *testing.T) {
	ctx, s, _, w := webToolsFixture(t)
	var source types.Session
	require.NoError(t, s.db.First(&source, "id=?", webSID).Error)
	var history []*types.Message
	checkpoint := NewWorkspaceCheckpointer(nil).WithWorkspace(s.db, s.fileService, nil, nil)
	const path = "/workspace/a.md"
	for i := 1; i <= 3; i++ {
		require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, path, []byte(fmt.Sprintf("v%d", i))))
		pair := rewindCompletedTurn(fmt.Sprintf("u%d", i), fmt.Sprintf("a%d", i), "", "", time.Duration(i)*time.Minute)
		pair[0].SessionID, pair[1].SessionID = webSID, webSID
		cp := checkpoint.Checkpoint(ctx, webSID, "", pair[1].ID)
		if i == 1 {
			cp.SandboxID, cp.CommitSHA = "sbx-1", rewindSHA1
		}
		pair[1].SandboxCheckpoint = cp
		history = append(history, pair...)
	}
	port := newFakeRewindPort()
	port.execBlock = func() {
		port.runner.result.ExitCode = 0
		if len(port.runner.calls) == 1 {
			port.runner.result.ExitCode = exitCommitMissing
		}
	}
	msgs := newFakeMessageStore(history)
	svc := NewSessionRewindService(newFakeSessionStore(&source), msgs, port, nil, nil).WithWorkspace(s.db, s.fileService, nil, nil)
	for _, i := range []int{2, 1} {
		_, err := svc.Rewind(ctx, 7, "operator", webSID, fmt.Sprintf("a%d", i))
		require.NoError(t, err)
		got, err := w.ReadSessionFile(ctx, webSID, path)
		require.NoError(t, err)
		require.Equal(t, fmt.Sprintf("v%d", i), string(got))
	}
	require.Len(t, msgs.messages, 2)
	require.Len(t, port.runner.calls, 3)
	require.Contains(t, port.runner.calls[1], rewindSHA1)
	require.Contains(t, port.runner.calls[2], `git_ws reset --hard "$empty"`)
}

func TestSessionRewindPreparedCommitRejectsConcurrentEdit(t *testing.T) {
	ctx, _, _, w := webToolsFixture(t)
	ws := w.ws
	write := func(body string) SessionWorkspaceWriteResult {
		head, err := ws.WriteFile(ctx, ws.scope, SessionWorkspaceWriteRequest{RelPath: "a.md", Data: []byte(body)})
		require.NoError(t, err)
		return head
	}
	first := write("first")
	write("second")
	_, plan, err := ws.prepareRestore(ctx, ws.scope, first.RevisionID)
	require.NoError(t, err)
	require.NotNil(t, plan)
	latest := write("concurrent")
	_, err = ws.commitRewind(ctx, plan)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	head, err := ws.manifest(ctx, ws.scope, "")
	require.NoError(t, err)
	require.Equal(t, latest.RevisionID, head.RevisionID)
}

func TestSessionRewindCompensatesAfterPersistentReset(t *testing.T) {
	for _, mode := range []string{"bootstrap", "delete", "retarget-delete", "clear-delete", "restore-error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, agents, _, w := webToolsFixture(t)
			var source types.Session
			require.NoError(t, agents.db.First(&source, "id=?", webSID).Error)
			first := rewindCompletedTurn("u1", "a1", "sbx-1", rewindSHA1, 0)
			later := rewindCompletedTurn("u2", "a2", "sbx-1", rewindSHA2, time.Minute)
			cp := NewWorkspaceCheckpointer(nil).WithWorkspace(agents.db, agents.fileService, nil, nil)
			for _, pair := range [][]*types.Message{first, later} {
				pair[0].SessionID, pair[1].SessionID = webSID, webSID
				require.NoError(t, w.WriteSessionWorkspaceFile(ctx, webSID, "/workspace/a.md", []byte(pair[1].ID)))
				snapshot := cp.Checkpoint(ctx, webSID, "", pair[1].ID)
				require.NotEmpty(t, snapshot.WorkspaceRevision)
				snapshot.SandboxID, snapshot.CommitSHA = "sbx-1", pair[1].SandboxCheckpoint.CommitSHA
				pair[1].SandboxCheckpoint = snapshot
			}
			msgs := newFakeMessageStore(append(first, later...))
			port := newFakeRewindPort()
			original := pendingForkBootstrap(rewindSHA2)
			original.SourceAgentID = "agent"
			if mode != "delete" {
				source.ParentSessionID = "parent"
				copyOfOriginal := *original
				source.ForkBootstrap = &copyOfOriginal
				port.bound, port.boundID = false, ""
			}
			store := newFakeSessionStore(&source)
			failure := errors.New("metadata write failed")
			restoreFailure := errors.New("bootstrap restore failed")
			if mode == "restore-error" {
				store.updateErr = restoreFailure
			}
			if mode == "bootstrap" {
				store.updateErr = failure
			} else {
				msgs.deleteFromErr = failure
			}
			svc := NewSessionRewindService(store, msgs, port, nil, nil).WithWorkspace(agents.db, agents.fileService, nil, nil)
			point := "a1"
			if mode == "clear-delete" || mode == "restore-error" {
				point = "u1"
			}
			_, err := svc.Rewind(ctx, 7, "operator", webSID, point)
			require.ErrorIs(t, err, failure)
			switch mode {
			case "retarget-delete", "clear-delete":
				require.Equal(t, original, store.updatedBootstrap)
				require.Equal(t, original, source.ForkBootstrap)
				require.Equal(t, mode == "clear-delete", store.bootstrapCleared)
			case "restore-error":
				require.ErrorIs(t, err, restoreFailure)
				require.Nil(t, source.ForkBootstrap)
			}
			require.Len(t, msgs.messages, 4)
			if mode == "bootstrap" {
				require.Zero(t, msgs.deleteFromCalls)
			} else {
				require.Equal(t, rewindDeleteAttempts, msgs.deleteFromCalls)
			}
			head, err := w.ws.manifest(ctx, w.ws.scope, "")
			require.NoError(t, err)
			require.Equal(t, later[1].SandboxCheckpoint.WorkspaceRevision, head.BaseRevision)
			require.Equal(t, digestOf("a2"), head.Files[0].SHA256)
		})
	}
}
