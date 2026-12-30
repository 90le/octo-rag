package sandbox

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestWriteSessionInputFileRebindsAfterTheContainerVanishes(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	client.vanishOnFirstMakeDir = true
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	err = mgr.WriteSessionInputFile(ctx, "session-a", SessionInputRoot+"/note.txt", []byte("hi"))
	require.NoError(t, err)

	client.mu.Lock()
	defer client.mu.Unlock()
	require.Equal(t, 2, client.createCount)
	require.Len(t, client.writeFiles, 1)
	require.Equal(t, SessionInputRoot+"/note.txt", client.writeFiles[0].path)
	require.Equal(t, []byte("hi"), client.writeFiles[0].content)
}

func TestWriteSessionInputFileKeepsTheBindingWhenThePathIsMissing(t *testing.T) {
	client := newFakeRemoteClient(SandboxTypeDocker)
	client.missingPathMakeDir = true
	cfg := DefaultConfig()
	cfg.DockerImage = "tpl-test"
	mgr, err := NewSessionBoundManager(SessionBoundManagerConfig{
		Config:          cfg,
		Client:          client,
		Store:           NewMemorySessionSandboxBindingStore(),
		Checker:         &fakeSessionExistenceChecker{exists: true},
		SkipHealthProbe: true,
	})
	require.NoError(t, err)

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))
	err = mgr.WriteSessionInputFile(ctx, "session-a", SessionInputRoot+"/note.txt", []byte("hi"))
	require.Error(t, err)

	client.mu.Lock()
	defer client.mu.Unlock()
	require.Equal(t, 1, client.createCount)
	require.Empty(t, client.writeFiles)
}

func TestIMWriteSessionInputDoesNotDropInspectedBinding(t *testing.T) {
	mgr, client := newSessionManagerExecTestHarness(t)
	const sid = "session-a"
	ctx := terminalTestContext()
	handle, err := mgr.resolveSession(ctx, sid)
	require.NoError(t, err)
	ctx = WithIMExpectedSandbox(types.WithIMKnowledgeScope(ctx, nil), sid, handle.ID())
	client.vanishOnFirstMakeDir = true
	err = mgr.WriteSessionInputFile(ctx, sid, SessionInputRoot+"/note.txt", []byte("hi"))
	require.ErrorContains(t, err, "container vanished")
	binding, err := mgr.bindings.Get(ctx, SessionSandboxKey{TenantID: 10000, SessionID: sid})
	require.NoError(t, err)
	require.NotNil(t, binding)
	require.Equal(t, handle.ID(), binding.SandboxID)
	creates, _, _, _, _ := client.counts()
	require.Equal(t, 1, creates)
}
