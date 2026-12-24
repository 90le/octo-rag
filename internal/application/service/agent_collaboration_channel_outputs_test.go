package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// TestReadChannelTaskOutputs checks the exact delegated message and its file version.
func TestReadChannelTaskOutputs(t *testing.T) {
	f := newChannelTestTurn(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	scope := f.scope
	// Both BeforeCreate hooks allocate identifiers. Bind every reference to
	// the persisted IDs, just as a worker with a committed child file must.
	child := &types.Session{TenantID: scope.TenantID, UserID: scope.UserID, Kind: types.SessionKindAgentDelegated}
	require.NoError(t, db.Create(child).Error)
	message := &types.Message{SessionID: child.ID, Role: "assistant", IsCompleted: true}
	require.NoError(t, db.Create(message).Error)
	data := []byte{0, 1, 2, 3, 255}
	file := types.MessageArtifact{URL: "original", FileName: "same.pdf", ContentHash: artifactContentHash(data), FileSize: int64(len(data))}
	files := types.MessageArtifacts{file}
	records := types.NewMessageArtifactRecords(child.ID, message.ID, files)
	require.NoError(t, db.Create(&records).Error)
	result := collaboration.Result{MessageID: message.ID, Artifacts: files}
	payload, err := json.Marshal(map[string]any{"result": result, "session_id": child.ID})
	require.NoError(t, err)
	g := collaboration.Group{
		Scope: scope, Status: "completed", LocalOwner: "owner",
		Members: []*collaboration.Member{{Name: "research", SessionID: child.ID, Runs: []*collaboration.Run{{ID: message.ID, State: "succeeded", Result: result}}}},
		Events:  []collaboration.Event{{RunID: message.ID, From: "research", Kind: "succeeded", Content: string(payload)}},
	}
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Create(&collaboration.Record{ID: scope.ID, SessionID: scope.SessionID, UserID: scope.UserID, TenantID: scope.TenantID, Version: 1, Data: string(raw), Status: g.Status}).Error)
	read := func() ([]ChannelTaskOutput, error) {
		return ReadChannelTaskOutputs(f.ctx, db, scope.SessionID, scope.ID)
	}
	outputs, err := read()
	require.NoError(t, err)
	require.Len(t, outputs, 1)
	require.Len(t, outputs[0].Files, 1)
	source := outputs[0].Files[0]
	require.Equal(t, "original", source.URL)
	store := &fakeFileService{}
	collector := NewArtifactCollector(nil, store, nil, nil, ArtifactCollectorConfig{})
	ctx := types.WithSessionID(f.ctx, scope.SessionID)
	parent, err := collector.CopyChannelArtifact(ctx, scope.SessionID, scope.ID, scope.TenantID, source, data, f.capability.Reauthorize)
	require.NoError(t, err)
	require.NotEqual(t, file.URL, parent.URL)
	require.Equal(t, file.ContentHash, parent.ContentHash)
	require.Equal(t, data, store.saved[parent.URL])
	_, err = collector.CopyChannelArtifact(ctx, scope.SessionID, scope.ID, scope.TenantID, source, []byte("other"), f.capability.Reauthorize)
	require.ErrorIs(t, err, collaboration.ErrScope)
	f.revoked.Store(true)
	_, err = read()
	require.ErrorIs(t, err, collaboration.ErrScope)
	f.revoked.Store(false)
	for _, query := range []string{
		"UPDATE sessions SET tenant_id=8",
		"UPDATE sessions SET user_id='other'",
		"UPDATE sessions SET kind=''",
		"UPDATE messages SET is_completed=false",
		"UPDATE message_artifacts SET url='other'",
		"UPDATE message_artifacts SET position=1",
		"UPDATE message_artifacts SET deleted_at=CURRENT_TIMESTAMP",
		"UPDATE message_artifacts SET created_at='2001-01-01'",
	} {
		tx := db.Begin()
		require.NoError(t, tx.Exec(query).Error)
		_, err = ReadChannelTaskOutputs(f.ctx, tx, scope.SessionID, scope.ID)
		require.NoError(t, tx.Rollback().Error)
		require.ErrorIs(t, err, collaboration.ErrScope, query)
	}

	// A live displaced attempt still owns execution resources even if status
	// was persisted as completed. No terminal output can be projected until
	// its lease ends.
	g.Members[0].Runs = append([]*collaboration.Run{{
		ID: "draining-old", State: "interrupted", DrainingOwner: "old-owner", Lease: time.Now().Add(time.Minute),
	}}, g.Members[0].Runs...)
	raw, err = json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Model(&collaboration.Record{}).Where("id = ?", scope.ID).
		Updates(map[string]any{"version": 2, "data": string(raw)}).Error)
	_, err = read()
	require.ErrorIs(t, err, collaboration.ErrScope)

	g.Members[0].Runs[0].Lease = time.Now().Add(-time.Minute)
	raw, err = json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Model(&collaboration.Record{}).Where("id = ?", scope.ID).
		Updates(map[string]any{"version": 3, "data": string(raw)}).Error)
	outputs, err = read()
	require.NoError(t, err, "an expired drain no longer blocks terminal output projection")
	require.Len(t, outputs, 1)
}

// TestExecuteChannelWorkerArtifactCapture covers executeChannelWorker capture rules:
// persisted child artifacts are verified and attached, whereas mismatched sessions,
// oversized batches (>5), and unpersisted references are rejected.
func TestExecuteChannelWorkerArtifactCapture(t *testing.T) {
	f := newChannelTestTurn(t)
	s := f.service
	db := s.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))

	child := &types.Session{ID: "child-worker-1", TenantID: f.scope.TenantID, UserID: f.scope.UserID, Kind: types.SessionKindAgentDelegated}
	require.NoError(t, db.Create(child).Error)
	msg := &types.Message{ID: "worker-run-1", SessionID: child.ID, Role: "assistant", IsCompleted: true}
	require.NoError(t, db.Create(msg).Error)

	data := []byte("excel-worker-payload")
	persisted := types.MessageArtifact{
		URL: "resource://worker-blob-1", FileName: "report.xlsx",
		ContentHash: artifactContentHash(data), FileSize: int64(len(data)), CreatedAt: time.Now().UTC(),
	}
	records := types.NewMessageArtifactRecords(child.ID, msg.ID, types.MessageArtifacts{persisted})
	require.NoError(t, db.Create(&records).Error)

	saved := &delegatedConfig{
		Agent:     types.CustomAgent{ID: "a", TenantID: 7, Config: types.CustomAgentConfig{ModelID: "chat"}},
		Inherited: &inheritedAgentConfig{},
	}
	work := collaboration.Work{
		Scope:  f.scope,
		Member: collaboration.Member{Name: "research", SessionID: child.ID},
		Run:    collaboration.Run{ID: msg.ID, Query: "summarize"},
	}
	binding := &collaboration.Binding{Runtime: s.Runtime, Scope: f.scope, Child: &work}

	emit := func(eventSessionID string, artifacts types.MessageArtifacts) (collaboration.Result, error) {
		s.sessions = &collaborationSessions{run: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
			return bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete, SessionID: req.Session.ID,
				Data: event.AgentCompleteData{
					SessionID:   eventSessionID,
					FinalAnswer: "子任务已完成分析。",
					Artifacts:   artifacts,
				},
			})
		}}
		return s.executeChannelWorker(f.ctx, binding, saved, nil)
	}

	// 1. Valid persisted child artifact is captured and verified.
	res, err := emit(child.ID, types.MessageArtifacts{persisted})
	require.NoError(t, err)
	require.Equal(t, msg.ID, res.MessageID)
	require.Len(t, res.Artifacts, 1)
	require.Equal(t, persisted.ContentHash, res.Artifacts[0].ContentHash)

	// 2. Mismatched session ID in completion event is rejected.
	_, err = emit("other-session", types.MessageArtifacts{persisted})
	require.ErrorIs(t, err, errChannelWorker)

	// 3. Batch exceeding 5 artifacts is rejected.
	tooMany := make(types.MessageArtifacts, 6)
	for i := range tooMany {
		tooMany[i] = persisted
	}
	_, err = emit(child.ID, tooMany)
	require.ErrorIs(t, err, errChannelWorker)

	// 4. Forged/unpersisted artifact fails verifiedChannelFiles DB verification.
	forged := persisted
	forged.URL = "resource://forged-blob"
	_, err = emit(child.ID, types.MessageArtifacts{forged})
	require.ErrorIs(t, err, collaboration.ErrScope)
}
