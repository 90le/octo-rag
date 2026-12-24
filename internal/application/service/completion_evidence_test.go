package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/stretchr/testify/require"
)

func TestCompletionEvidenceRecheckedBeforeUpload(t *testing.T) {
	src := &fakeSandboxSource{
		entries:  map[string][]sandbox.RemoteDirEntry{"s": {{Name: "a.html", Path: "/workspace/output/a.html", Type: sandbox.RemoteEntryFile, Size: 2}}},
		contents: map[string][]byte{"/workspace/output/a.html": []byte("ok")},
	}
	fs := &fakeFileService{}
	c := newTestCollector(src, &fakeStore{}, fs, 1<<20)
	ctx := event.WithCompletionEvidence(t.Context())
	revoked := false
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{RequiresEvidence: true, RecheckEvidence: func(context.Context) error {
		if revoked {
			return event.ErrCompletionEvidence
		}
		return nil
	}})
	got, err := c.CollectWithNotify(ctx, "s", "m", 42, "/workspace/output", func(int) { revoked = true })
	require.ErrorIs(t, err, event.ErrCompletionEvidence)
	require.True(t, revoked)
	require.Empty(t, fs.saved)
	require.Empty(t, got)
}
