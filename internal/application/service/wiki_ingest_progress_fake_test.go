package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// A single-document queue for tests that stop before Map. Unexpected page
// operations fail the test via the embedded interfaces. SQLite covers receipts.
type fakeWikiIngestProgressRepo struct {
	interfaces.TaskPendingOpsRepository
	interfaces.WikiIngestProgressRepository
	mu                   sync.Mutex
	row                  *types.TaskPendingOp
	attempts             int
	failed, released     []types.WikiProgressClaim
	finalized            []bool
	drained, discarded   []string
	drainErr, releaseErr error
	releaseCalls         int
	checkFinalize        func() error
	tenantDeleted        bool
}

func queuedWikiProgressRepo(t *testing.T, attempt int) *fakeWikiIngestProgressRepo {
	t.Helper()
	row, err := newWikiIngestPendingOp(withAttempt(context.Background(), attempt), 7, "kb-1", "k-1")
	require.NoError(t, err)
	row.ID = 1
	return &fakeWikiIngestProgressRepo{row: row}
}

func (r *fakeWikiIngestProgressRepo) ClaimBatch(ctx context.Context, task, scope, kb string, _ int, stale time.Time) ([]*types.TaskPendingOp, error) {
	return r.ClaimKnowledge(ctx, task, scope, kb, "", stale)
}

func (r *fakeWikiIngestProgressRepo) ClaimKnowledge(_ context.Context, task, scope, kb, kid string, stale time.Time) ([]*types.TaskPendingOp, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	row := r.row
	if row == nil || row.TaskType != task || row.Scope != scope || row.ScopeID != kb ||
		(kid != "" && row.DedupKey != kid) || (row.ClaimedAt != nil && !row.ClaimedAt.Before(stale)) {
		return nil, nil
	}
	now := time.Now()
	row.ClaimedAt = &now
	row.ClaimEpoch++
	copyRow := *row
	return []*types.TaskPendingOp{&copyRow}, nil
}

func (r *fakeWikiIngestProgressRepo) PendingCount(_ context.Context, task, scope, kb string) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if task == wikiFinalizeTaskType && r.checkFinalize != nil {
		return 0, r.checkFinalize()
	}
	if r.row != nil && r.row.TaskType == task && r.row.Scope == scope && r.row.ScopeID == kb {
		return 1, nil
	}
	return 0, nil
}

func (r *fakeWikiIngestProgressRepo) LoadWikiIngestPlan(context.Context, types.WikiProgressClaim) (*types.WikiIngestPlanState, error) {
	return &types.WikiIngestPlanState{}, nil
}

func (r *fakeWikiIngestProgressRepo) ReserveWikiAttempt(_ context.Context, _ types.WikiProgressClaim, limit int) (int, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.attempts++
	return r.attempts, r.attempts <= limit, nil
}

func (r *fakeWikiIngestProgressRepo) owns(c types.WikiProgressClaim) bool {
	return r.row != nil && r.row.ClaimedAt != nil && r.row.ID == c.PendingOpID && r.row.ClaimEpoch == c.Epoch
}

func (r *fakeWikiIngestProgressRepo) ReleaseWikiIngestClaims(_ context.Context, claims []types.WikiProgressClaim) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.releaseCalls++
	if r.releaseErr != nil {
		return r.releaseErr
	}
	for _, c := range claims {
		if r.owns(c) {
			r.released = append(r.released, c)
			r.row.ClaimedAt = nil
		}
	}
	return nil
}

func (r *fakeWikiIngestProgressRepo) FailWikiIngestClaim(_ context.Context, c types.WikiProgressClaim, _ string, _ *types.WikiIngestPlanState) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.owns(c) {
		return false, nil
	}
	r.failed = append(r.failed, c)
	r.row = nil
	return true, nil
}

func (r *fakeWikiIngestProgressRepo) SettleWikiIngestClaim(_ context.Context, c types.WikiProgressClaim, finalize, discard bool) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.owns(c) {
		return false, nil
	}
	if !discard {
		r.finalized = append(r.finalized, finalize)
	}
	r.row = nil
	return true, nil
}

func (r *fakeWikiIngestProgressRepo) DrainWikiIngest(_ context.Context, kb string, _ time.Time) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.drained = append(r.drained, kb)
	if r.drainErr != nil || r.row == nil || r.row.ScopeID != kb || r.row.Op != WikiOpIngest {
		return nil, r.drainErr
	}
	id := r.row.DedupKey
	r.row = nil
	return []string{id}, nil
}

func (r *fakeWikiIngestProgressRepo) DiscardUnclaimed(_ context.Context, task, scope, kb, op string, _ time.Time) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.discarded = append(r.discarded, task+"|"+scope+"|"+kb+"|"+op)
	if r.row != nil && r.row.Op == op && r.row.ScopeID == kb && r.row.ClaimedAt == nil {
		r.row = nil
	}
	return nil
}

func (r *fakeWikiIngestProgressRepo) HasActiveTenant(context.Context, uint64) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.tenantDeleted, nil
}

func (r *fakeWikiIngestProgressRepo) DeleteByScope(_ context.Context, scope, kb string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.row != nil && r.row.Scope == scope && r.row.ScopeID == kb {
		r.row = nil
	}
	return nil
}
