package service

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

func TestChannelCollaborationTextRevision(t *testing.T) {
	f, g := newSpecialistTurn(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	store := &fakeFileService{}
	collector := NewArtifactCollector(nil, store, nil, nil, ArtifactCollectorConfig{})
	var revoked atomic.Bool
	input := types.MessageAttachment{FileName: "input.txt", FileSize: 6, Content: "sample"}
	grant := ChannelTextRevision{TenantID: 7, SessionID: "parent", Member: g.Name, AgentID: g.AgentID, InputHash: artifactContentHash([]byte(input.Content)), RevisionInput: func(context.Context) (types.MessageAttachment, error) {
		if revoked.Load() {
			return types.MessageAttachment{}, collaboration.ErrScope
		}
		return input, nil
	}}
	parent := f.ctx
	f.ctx = WithChannelTextRevision(parent, collector, grant)
	workers := make(chan channelWorkerObservation, 2)
	f.service.Bind(&collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		o := f.observe(ctx, req)
		workers <- o
		if o.err != nil {
			return o.err
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "<revised_text>revised version</revised_text>"}})
	}})
	turn := f.attach(t)
	f.service.Runtime.Tick(f.ctx)
	for range 2 {
		obs := receiveChannelWorker(t, workers)
		require.NoError(t, obs.err)
		if collaboration.FromContext(obs.ctx).Child.Member.Name == "research" {
			require.Len(t, obs.req.Attachments, 1)
			require.Equal(t, "sample", obs.req.Attachments[0].Content)
		} else {
			require.Empty(t, obs.req.Attachments)
		}
	}
	require.Eventually(t, func() bool {
		group, err := f.service.Runtime.Store.Read(f.ctx, f.scope)
		return err == nil && len(group.Events) == 2
	}, 6*time.Second, 10*time.Millisecond)
	_, err := turn.parent.Poll(f.ctx)
	require.NoError(t, err)
	_, err = turn.parent.BeforeFinish(f.ctx)
	require.NoError(t, err)
	read := func(c context.Context) ([]ChannelTaskOutput, error) {
		return ReadChannelTaskOutputs(c, db, f.scope.SessionID, f.scope.ID)
	}
	out, err := read(f.ctx)
	require.NoError(t, err)
	require.Len(t, out, 1)
	require.Len(t, out[0].Files, 1)
	file := out[0].Files[0]
	require.Empty(t, file.SourcePath)
	require.Equal(t, "revised version", string(store.saved[file.URL]))
	require.Equal(t, artifactContentHash([]byte("revised version")), file.ContentHash)
	_, err = read(parent)
	require.ErrorIs(t, err, collaboration.ErrScope)
	revoked.Store(true)
	_, err = read(f.ctx)
	require.ErrorIs(t, err, collaboration.ErrScope)
}

func TestChannelCollaborationTextRevisionInvalidInput(t *testing.T) {
	for _, answer := range []string{"no document", "<revised_text>partial", "<revised_text></revised_text>", "<revised_text>resource://private</revised_text>", "<revised_text>a</revised_text><revised_text>b</revised_text>"} {
		_, ok := revisedText(answer)
		require.False(t, ok)
	}
	for _, modify := range []func(*types.MessageAttachment){
		func(a *types.MessageAttachment) { a.URL = "file://untrusted" },
		func(a *types.MessageAttachment) { a.IsTruncated = true },
		func(a *types.MessageAttachment) { a.FileName = "../test.txt" },
		func(a *types.MessageAttachment) { a.FileName = "script.sh" },
		func(a *types.MessageAttachment) { a.FileSize = 7 },
		func(a *types.MessageAttachment) { a.Content = "edited" },
	} {
		input := types.MessageAttachment{FileName: "sample.txt", FileSize: 6, Content: "sample"}
		g := ChannelTextRevision{OutputName: "revision.txt", InputHash: artifactContentHash([]byte(input.Content)), RevisionInput: func(context.Context) (types.MessageAttachment, error) { return input, nil }}
		modify(&input)
		r := &channelRevision{ChannelTextRevision: g}
		_, err := r.read(t.Context())
		require.ErrorIs(t, err, collaboration.ErrScope)
	}
}
