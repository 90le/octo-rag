package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The op records the parse attempt whose finalizing counter owns its slot,
// so a consumer can tell an op that outlived a reparse from a current one.
func TestNewWikiIngestPendingOpRecordsAttempt(t *testing.T) {
	tests := []struct {
		name string
		ctx  context.Context
		want int
	}{
		{"attempt from context", withAttempt(context.Background(), 5), 5},
		{"no attempt", context.Background(), 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pendingOp, err := newWikiIngestPendingOp(test.ctx, 7, "kb-1", "knowledge-1")
			require.NoError(t, err)
			var op WikiPendingOp
			require.NoError(t, json.Unmarshal(pendingOp.Payload, &op))
			assert.Equal(t, test.want, op.Attempt)
		})
	}
}

// An op from a superseded attempt must not drain: reparse zeroed that
// attempt's counter, so the drain would release a slot of the new run and
// promote it before its own enrichment finished.
func TestWikiProgressSettleSkipsSupersededAttempt(t *testing.T) {
	tests := []struct {
		name         string
		attempt      int
		wantFinalize bool
	}{
		{name: "superseded attempt", attempt: 1},
		{name: "current attempt", attempt: 2, wantFinalize: true},
		{name: "op queued before attempts were recorded", attempt: 0, wantFinalize: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := queuedWikiProgressRepo(t, test.attempt)
			svc := &wikiIngestService{pendingRepo: repo, progressRepo: repo, spanTracker: newAttemptTracker(2)}
			ctx := context.Background()
			_, ids, progress, err := svc.claimWikiProgressBatch(ctx, WikiIngestPayload{TenantID: 7, KnowledgeBaseID: "kb-1"}, 1)
			require.NoError(t, err)
			require.NoError(t, progress.settle(ctx, svc, ids))
			assert.Equal(t, []bool{test.wantFinalize}, repo.finalized)
		})
	}
}

func TestWikiIngestReleasesOpsWhenModelUnusableOnFinalAttempt(t *testing.T) {
	payload, err := json.Marshal(WikiIngestPayload{TenantID: 7, KnowledgeBaseID: "kb-1"})
	require.NoError(t, err)
	buildErr := errors.New("base URL rejected by SSRF guard")
	tests := []struct {
		name    string
		retried int
		wantErr bool
	}{
		{name: "final attempt", retried: 3},
		{name: "retry remains", retried: 1, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			pending := queuedWikiProgressRepo(t, 0)
			svc := &wikiIngestService{
				kbService: &wikiGuardKBService{kb: &types.KnowledgeBase{
					ID: "kb-1", IndexingStrategy: types.IndexingStrategy{WikiEnabled: true},
					WikiConfig: &types.WikiConfig{SynthesisModelID: "m-1"},
				}},
				modelService: &wikiUnavailableModelService{err: buildErr},
				pendingRepo:  pending,
				progressRepo: pending,
			}
			ctx := types.WithTaskRetryMetadata(context.Background(), test.retried, 3)

			err := svc.ProcessWikiIngest(ctx, asynq.NewTask(types.TypeWikiIngest, payload))

			if test.wantErr {
				require.ErrorIs(t, err, buildErr)
				assert.Empty(t, pending.failed)
				require.Len(t, pending.released, 1)
				assert.Equal(t, "k-1", pending.released[0].KnowledgeID)
				assert.Empty(t, pending.drained)
				return
			}
			require.NoError(t, err)
			assert.Empty(t, pending.drained)
			require.Len(t, pending.failed, 1)
			assert.Equal(t, "k-1", pending.failed[0].KnowledgeID)
			assert.Empty(t, pending.released)
		})
	}
}

func TestWikiIngestJoinsClaimAndFinalizeErrorsBeforeUnlock(t *testing.T) {
	repo := queuedWikiProgressRepo(t, 0)
	modelErr := errors.New("temporary model lookup failure")
	repo.releaseErr = errors.New("claim release failed")
	finalizeErr := errors.New("finalize queue unavailable")
	svc := &wikiIngestService{
		kbService: &wikiGuardKBService{kb: &types.KnowledgeBase{
			ID: "kb-1", IndexingStrategy: types.IndexingStrategy{WikiEnabled: true},
			WikiConfig: &types.WikiConfig{SynthesisModelID: "m-1"},
		}},
		modelService: &wikiUnavailableModelService{err: modelErr},
		pendingRepo:  repo, progressRepo: repo, task: &wikiGuardTaskQueue{},
	}
	repo.checkFinalize = func() error {
		assert.Equal(t, 2, repo.releaseCalls, "retry and release must both run before finalize")
		_, locked := svc.liteLocks.Load("kb-1")
		assert.True(t, locked)
		return finalizeErr
	}
	payload, err := json.Marshal(WikiIngestPayload{TenantID: 7, KnowledgeBaseID: "kb-1"})
	require.NoError(t, err)
	err = svc.ProcessWikiIngest(context.Background(), asynq.NewTask(types.TypeWikiIngest, payload))
	require.ErrorIs(t, err, modelErr)
	require.ErrorIs(t, err, repo.releaseErr)
	require.ErrorIs(t, err, finalizeErr)
	_, locked := svc.liteLocks.Load("kb-1")
	require.False(t, locked)
}

type panickingKnowledgeService struct {
	interfaces.KnowledgeService
}

func (panickingKnowledgeService) GetKnowledgeByIDOnly(context.Context, string) (*types.Knowledge, error) {
	panic("unexpected nil row")
}

// errgroup does not recover panics: one escaping a map worker crashed the
// process before the batch settled its claims, and the op hit the same panic
// on every claim. As an error it goes through the fail_count budget instead.
func TestMapOneDocumentRecoveredTurnsPanicIntoError(t *testing.T) {
	svc := &wikiIngestService{knowledgeSvc: panickingKnowledgeService{}}

	result, updates, err := svc.mapOneDocumentRecovered(context.Background(), nil,
		WikiIngestPayload{TenantID: 7, KnowledgeBaseID: "kb-1"},
		WikiPendingOp{Op: WikiOpIngest, KnowledgeID: "k-1"}, nil)

	require.ErrorContains(t, err, "panicked")
	assert.Nil(t, result)
	assert.Nil(t, updates)
}
