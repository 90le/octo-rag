package service

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/datasource"
	werrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type urlFailingIngestSink struct {
	*ingestAckKnowledgeService
	urlErr error
}

func (s *urlFailingIngestSink) CreateKnowledgeFromURL(
	_ context.Context, _, _, _, _ string, _ *bool, _ string, _ []string, _ string,
	_ *types.KnowledgeProcessOverrides,
) (*types.Knowledge, error) {
	if s.urlErr != nil {
		return nil, s.urlErr
	}
	return &types.Knowledge{ID: "url-created"}, nil
}

// Verifies permanent per-item validation rejections (illegal filename/folder,
// invalid URL, malformed JSON replacement, unsupported file URL) stay visible
// with specific codes and advance the cursor without blocking other items.
func TestProcessSync_PermanentValidationRejectionsAdvanceCursor(t *testing.T) {
	cases := []struct {
		name     string
		item     types.FetchedItem
		failure  error
		wantCode string
	}{
		{
			name: "invalid filename validation",
			item: types.FetchedItem{
				ExternalID: "blocked", Title: "bad<script>.png",
				FileName: "dir/bad<script>.png", Content: []byte("png"),
			},
			failure:  werrors.NewValidationError("文件名包含非法字符"),
			wantCode: "invalid_item_name",
		},
		{
			name:     "invalid URL",
			item:     types.FetchedItem{ExternalID: "blocked", Title: "Bad Link", URL: "https://example.invalid"},
			failure:  ErrInvalidURL,
			wantCode: "invalid_url",
		},
		{
			name: "invalid JSON content on replace",
			item: types.FetchedItem{
				ExternalID: "blocked", Title: "config.json",
				FileName: "dir/config.json", Content: []byte("{bad"),
			},
			failure: fmt.Errorf(
				"%w: %w", errInvalidJSONContent, werrors.NewBadRequestError("JSON 文件内容无效，请检查格式"),
			),
			wantCode: "invalid_json_content",
		},
		{
			name: "unsupported file URL extension",
			item: types.FetchedItem{
				ExternalID: "blocked", Title: "clip.mp4",
				FileName: "clip.mp4", URL: "https://example.com/clip.mp4",
			},
			wantCode: "unsupported_file_type",
		},
	}

	for _, tc := range cases {
		for _, streaming := range []bool{false, true} {
			for _, onlyRejected := range []bool{false, true} {
				name := fmt.Sprintf("%s/stream=%v/only=%v", tc.name, streaming, onlyRejected)
				t.Run(name, func(t *testing.T) {
					h := newIngestAckHarness(t, streaming)
					h.connector.items[1] = tc.item
					if onlyRejected {
						h.connector.items = h.connector.items[1:2]
					}
					h.sink.failure = tc.failure
					h.svc.knowledgeService = &urlFailingIngestSink{
						ingestAckKnowledgeService: h.sink,
						urlErr:                    tc.failure,
					}

					require.NoError(t, h.svc.ProcessSync(context.Background(), h.task))
					log := h.syncLogRepo.logs[h.syncLogID]
					assert.Equal(t, types.SyncLogStatusPartial, log.Status)
					assert.Equal(t, types.DataSourceStatusActive, h.ds.Status)
					assert.Equal(t, 1, log.ItemsFailed)
					assert.Equal(t, len(h.connector.items)-1, log.ItemsCreated)

					res, err := log.ParseResult()
					require.NoError(t, err)
					require.Len(t, res.Errors, 1)
					assert.Equal(t, tc.wantCode, res.Errors[0].Code)

					cursor, err := h.ds.ParseSyncCursor()
					require.NoError(t, err)
					assert.Equal(t, len(h.connector.items), ingestAckOffset(cursor))
				})
			}
		}
	}
}

// Each file advances independently. Only an acknowledged file is eligible
// for the unchanged fast path on subsequent runs.
type isolatedFileStream struct{ *ingestAckConnector }

func (*isolatedFileStream) IsolatesItemIngestFailures() bool { return true }

func (s *isolatedFileStream) FetchStream(
	ctx context.Context, _ *types.DataSourceConfig, cursor *types.SyncCursor, h datasource.StreamHandler,
) (*types.SyncCursor, error) {
	next := &types.SyncCursor{ConnectorCursor: map[string]interface{}{}}
	for _, item := range s.items {
		path := item.FileName
		if cursor != nil && cursor.ConnectorCursor[path] == "v1" {
			datasource.RecordUnchangedItem(h)
		} else if err := h.Emit(ctx, item); err != nil {
			if errors.Is(err, datasource.ErrItemIngestFailed) {
				continue
			}
			return nil, err
		}
		next.ConnectorCursor[path] = "v1"
	}
	return next, h.Checkpoint(ctx, next)
}

func TestDataSourceStreamIsolatesSingleItemIngestFailure(t *testing.T) {
	h := newIngestAckHarness(t, true)
	const bad, good = "/docs/a_bad.png", "/docs/b_ok.pdf"
	h.connector.items = []types.FetchedItem{
		{ExternalID: "blocked", FileName: bad, Content: []byte("png")},
		{ExternalID: "ok", FileName: good, Content: []byte("ok pdf")},
	}
	require.NoError(t, h.svc.connectorRegistry.Register(&isolatedFileStream{h.connector}))
	h.sink.failure = errors.New("storage backend rejected png")
	run := func() (*types.SyncLog, map[string]interface{}) {
		t.Helper()
		h.syncLogRepo.logs[h.syncLogID].Status = types.SyncLogStatusRunning
		h.sink.attempted = nil
		require.NoError(t, h.svc.ProcessSync(context.Background(), h.task))
		cursor, err := h.ds.ParseSyncCursor()
		require.NoError(t, err)
		require.NotNil(t, cursor)
		return h.syncLogRepo.logs[h.syncLogID], cursor.ConnectorCursor
	}
	first, files := run()
	assert.Equal(t, types.SyncLogStatusPartial, first.Status)
	assert.Equal(t, types.DataSourceStatusActive, h.ds.Status)
	assert.Equal(t, 1, first.ItemsCreated)
	assert.Equal(t, 1, first.ItemsFailed)
	assert.NotEmpty(t, files[good])
	assert.NotContains(t, files, bad)
	assert.True(t, h.sink.stored["ok"])

	quiet, files := run()
	require.Equal(t, types.DataSourceStatusActive, h.ds.Status)
	require.Equal(t, types.SyncLogStatusPartial, quiet.Status)
	require.Equal(t, 1, quiet.ItemsFailed)
	require.Equal(t, 1, quiet.ItemsTotal)
	require.NotContains(t, files, bad)
	require.Equal(t, []string{"blocked"}, h.sink.attempted)

	h.sink.failure = nil
	recovered, files := run()
	assert.Equal(t, types.SyncLogStatusSuccess, recovered.Status)
	assert.Equal(t, 1, recovered.ItemsTotal)
	assert.Equal(t, 1, recovered.ItemsCreated)
	require.Equal(t, []string{"blocked"}, h.sink.attempted)
	require.True(t, h.sink.stored["blocked"])
	assert.Equal(t, "v1", files[bad])
	assert.Equal(t, "v1", files[good])
}

func TestStreamIsolationHonorsCircuitBreakerAndQuota(t *testing.T) {
	h := newIngestAckHarness(t, true)
	h.sink.failure = errors.New("storage offline")
	handler := newStreamHandler(h.svc, h.ds, &types.SyncResult{}, h.syncLogRepo.logs[h.syncLogID])
	handler.isolateItemFailures = true
	ctx := context.Background()
	for round := 0; round < 2; round++ {
		if round > 0 {
			require.NoError(t, handler.Emit(ctx, h.connector.items[0]))
		}
		for i := 1; i < maxConsecutiveIsolatedIngestFailures; i++ {
			require.ErrorIs(t, handler.Emit(ctx, h.connector.items[1]), datasource.ErrItemIngestFailed)
		}
	}
	err := handler.Emit(ctx, h.connector.items[1])
	require.ErrorIs(t, err, h.sink.failure)
	require.NotErrorIs(t, err, datasource.ErrItemIngestFailed)
	require.ErrorIs(t, handler.Checkpoint(ctx, ingestAckCursor(1)), h.sink.failure)

	h.sink.failure = types.NewStorageQuotaExceededError()
	handler = newStreamHandler(h.svc, h.ds, &types.SyncResult{}, h.syncLogRepo.logs[h.syncLogID])
	handler.isolateItemFailures = true
	err = handler.Emit(ctx, h.connector.items[1])
	require.ErrorIs(t, err, h.sink.failure)
	require.NotErrorIs(t, err, datasource.ErrItemIngestFailed)
	require.Equal(t, "storage_quota_exceeded", handler.result.Errors[0].Code)
}
