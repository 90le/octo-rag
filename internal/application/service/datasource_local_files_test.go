package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/datasource/connector/localfolder"
	"github.com/Tencent/WeKnora/internal/datasource/snapshot"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type wrappedLocalFileConnector struct{ *localfolder.Connector }

func TestLocalDocumentHandlerLimitsCallbacksToDocumentStreams(t *testing.T) {
	other := &recordingStreamConnector{}
	h := &streamSyncHandler{ds: &types.DataSource{Type: other.Type()}}
	sink, err := h.forConnector(other)
	require.NoError(t, err)
	require.Same(t, h, sink)
	_, hasLocalState := sink.(datasource.OutcomeStreamHandler)
	require.False(t, hasLocalState)

	local := localfolder.NewConnector()
	h.ds.Type = localfolder.Type
	_, err = h.forConnector(local)
	require.ErrorContains(t, err, "document source unavailable")
	cfg := &types.DataSourceConfig{Settings: map[string]any{"mode": "source"}}
	h.guard = &syncAccessGuard{ds: h.ds, config: cfg}
	_, err = h.forConnector(local)
	require.ErrorContains(t, err, "document source unavailable")

	cfg.Settings["mode"] = "documents"
	// A streaming adapter that omits the state methods must not get a
	// fallback to a different connector in the registry.
	_, err = h.forConnector(struct{ datasource.StreamingConnector }{local})
	require.ErrorContains(t, err, "local folder connector unavailable")

	ds := &types.DataSource{ID: "docs", Type: localfolder.Type, TenantID: 7, KnowledgeBaseID: "kb"}
	svc := &DataSourceService{dsRepo: newKBDeleteDSRepo("kb", ds)}
	_, err = svc.ListLocalFileStates(types.WithExecutionTenant(context.Background(), 7), ds.ID, "", 0)
	require.ErrorContains(t, err, "document source unavailable")
}

func newLocalDocumentStream(t *testing.T) (*syncGuardFixture, datasource.OutcomeStreamHandler) {
	t.Helper()
	f := newSyncGuardFixture(t)
	for _, migration := range []string{"000049_local_source_file_states.up.sql", "000060_local_source_file_mod_time.up.sql"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/" + migration)
		require.NoError(t, err)
		require.NoError(t, f.db.Exec(string(sql)).Error)
	}
	f.cfg.Settings["mode"] = "documents"
	config, err := f.cfg.ToJSON()
	require.NoError(t, err)
	f.ds.Config = config
	require.NoError(t, f.db.Model(&types.DataSource{}).Where("id = ?", f.ds.ID).Update("config", config).Error)
	wrapped := wrappedLocalFileConnector{f.local}
	require.NoError(t, f.svc.connectorRegistry.Register(wrapped))
	h := &streamSyncHandler{
		svc: f.svc, ds: f.ds, syncLog: f.log, result: &types.SyncResult{},
		guard:    &syncAccessGuard{svc: f.svc, ds: f.ds, config: f.cfg},
		runGuard: &syncRunGuard{svc: f.svc, syncLogID: f.log.ID},
	}
	sink, err := h.forConnector(wrapped)
	require.NoError(t, err)
	local, ok := sink.(datasource.OutcomeStreamHandler)
	require.True(t, ok)
	return f, local
}

func TestLocalArchiveSyncRechecksOnlyOnExplicitRetry(t *testing.T) {
	for _, tc := range []struct {
		name, trigger string
		full, retry   bool
	}{
		{"incremental", "schedule", false, false},
		{"manual", "manual", false, true},
		{"full", "schedule", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, h := newLocalDocumentStream(t)
			f.ds.SyncMode = types.SyncModeIncremental
			path := strings.TrimSuffix(f.filename, "README.md") + "report.pptx"
			require.NoError(t, os.Rename(f.filename, path))
			data, err := os.ReadFile(path)
			require.NoError(t, err)
			stamp := time.Now().Add(-time.Hour)
			require.NoError(t, os.Chtimes(path, stamp, stamp))
			sum := sha256.Sum256(data)
			hash := hex.EncodeToString(sum[:])
			require.NoError(t, h.RecordState(f.ctx, types.LocalSourceFileState{
				Path: "report.pptx", Selection: snapshot.Selection(f.cfg), Status: "failed",
				Reason: localfolder.CorruptArchive, SourceVersion: hash,
			}))
			_, ks, _, _ := preparedFixture()
			ks.failed = true
			ks.parseError = "Incomplete ZIP archive"
			f.svc.knowledgeService = ks
			f.svc.tenantRepo = &processSyncTenantRepo{tenant: &types.Tenant{ID: f.ds.TenantID}}
			f.svc.tagService = &processSyncTagService{}
			err = f.svc.processSyncStreaming(f.ctx, f.local, f.ds, f.log, f.cfg,
				types.DataSourceSyncPayload{Trigger: tc.trigger, ForceFull: tc.full}, false, nil)
			require.NoError(t, err)
			require.Equal(t, tc.retry, len(ks.r.events) > 0)
			require.Equal(t, types.DataSourceStatusActive, f.ds.Status)
			require.Zero(t, f.log.ItemsSkipped)
			require.Contains(t, string(f.log.Result), localfolder.CorruptArchive)
			if tc.name == "incremental" {
				require.Equal(t, types.SyncLogStatusSuccess, f.log.Status)
				require.Zero(t, f.log.ItemsFailed)
				res, parseErr := f.log.ParseResult()
				require.NoError(t, parseErr)
				require.Equal(t, 1, res.QuarantinedCount)
			} else {
				require.Equal(t, types.SyncLogStatusPartial, f.log.Status)
				require.Equal(t, 1, f.log.ItemsTotal)
				require.Equal(t, 1, f.log.ItemsFailed)
			}
		})
	}
}

func TestLocalDocumentHandlerRechecksScope(t *testing.T) {
	f, h := newLocalDocumentStream(t)
	selection := snapshot.Selection(f.cfg)
	state := types.LocalSourceFileState{
		TenantID: 99, DataSourceID: "untrusted",
		Selection: selection, Path: "doc.pdf", Status: "failed",
	}
	require.NoError(t, h.RecordState(f.ctx, state))
	known, err := h.KnownStates(f.ctx, selection)
	require.NoError(t, err)
	require.Len(t, known, 1)
	require.Equal(t, f.ds.TenantID, known[0].TenantID)
	require.Equal(t, f.ds.ID, known[0].DataSourceID)
	page, err := f.svc.ListLocalFileStates(f.ctx, f.ds.ID, "failed", 0)
	require.NoError(t, err)
	require.Equal(t, known, page.Items)
	_, err = f.svc.ListLocalFileStates(types.WithExecutionTenant(f.ctx, 2), f.ds.ID, "", 0)
	require.Error(t, err)

	cancelled, cancel := context.WithCancel(f.ctx)
	cancel()
	require.ErrorIs(t, h.RecordState(cancelled, state), context.Canceled)
	state.Selection = strings.Repeat("a", 64)
	require.ErrorIs(t, h.RecordState(f.ctx, state), errSyncAccessChanged)
	_, err = h.KnownStates(f.ctx, state.Selection)
	require.ErrorIs(t, err, errSyncAccessChanged)
	_, err = f.roots.Update(f.ctx, f.ds.TenantID, "root", "Product source", false)
	require.NoError(t, err)
	state.Selection = selection
	require.ErrorIs(t, h.RecordState(f.ctx, state), errSyncAccessChanged)
	_, err = h.KnownStates(f.ctx, selection)
	require.ErrorIs(t, err, errSyncAccessChanged)
}

func TestLocalDocumentHandlerChecksConcurrentWorkersAndTerminalLog(t *testing.T) {
	f, h := newLocalDocumentStream(t)
	selection := snapshot.Selection(f.cfg)
	const workers = 4
	done := make(chan error, workers)
	for i := range workers {
		go func() {
			done <- h.RecordState(f.ctx, types.LocalSourceFileState{
				Selection: selection, Path: fmt.Sprintf("file-%d", i), Status: "failed",
			})
		}()
	}
	for range workers {
		require.NoError(t, <-done)
	}
	known, err := h.KnownStates(f.ctx, selection)
	require.NoError(t, err)
	require.Len(t, known, workers)
	f.log.Status = types.SyncLogStatusCanceled
	require.NoError(t, f.svc.syncLogRepo.UpdateResult(f.ctx, f.log))
	_, err = h.KnownStates(f.ctx, selection)
	require.ErrorIs(t, err, errSyncRunTerminated)
	require.ErrorIs(t, h.RecordState(f.ctx, known[0]), errSyncRunTerminated)
}
