package core

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/types"
)

// checkpointOps is the smallest NodeOps that can drive runSync: every node is
// already at its recorded edit time, so nothing is ever fetched.
type checkpointOps struct {
	nodes []string
}

func (o *checkpointOps) List(
	context.Context, *Client, string,
) ([]string, error, error) {
	return o.nodes, nil, nil
}

func (o *checkpointOps) Token(n string) string    { return n }
func (o *checkpointOps) Title(n string) string    { return n }
func (o *checkpointOps) ObjType(_ string) string  { return "doc" }
func (o *checkpointOps) EditTime(_ string) string { return "100" }

func (o *checkpointOps) Fetch(
	context.Context, *Client, string, string,
) ([]*types.FetchedItem, error) {
	panic("an unchanged tree must not fetch")
}

func (o *checkpointOps) ListFailureItems(string, error) []types.FetchedItem { return nil }
func (o *checkpointOps) ResourceNoun() string                               { return "nodes" }
func (o *checkpointOps) EmptyResourceIDsError() string                      { return "none" }
func (o *checkpointOps) LogTag() string                                     { return "[test]" }

func (o *checkpointOps) DecodeCursorTimes(m map[string]interface{}) map[string]map[string]string {
	raw, ok := m[checkpointCursorKey].(map[string]string)
	if !ok {
		return nil
	}
	return map[string]map[string]string{"r": raw}
}

func (o *checkpointOps) EncodeCursor(times map[string]map[string]string, lastSync time.Time) *types.SyncCursor {
	return &types.SyncCursor{
		ConnectorCursor: map[string]interface{}{
			// Copy: the engine keeps mutating its map after Checkpoint returns.
			checkpointCursorKey: cloneTimes(times["r"]),
			"last_sync":         lastSync.Format(time.RFC3339),
		},
	}
}

const checkpointCursorKey = "times"

func cloneTimes(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// checkpointHandler records the last cursor handed to Checkpoint.
type checkpointHandler struct {
	checkpoint *types.SyncCursor
	emitted    int
	failure    error
}

func (h *checkpointHandler) Emit(context.Context, types.FetchedItem) error {
	h.emitted++
	return nil
}

func (h *checkpointHandler) Checkpoint(_ context.Context, cursor *types.SyncCursor) error {
	h.checkpoint = cursor
	return h.failure
}

// A round where every node is already at its recorded edit time is the normal
// incremental case after a quiet period. It must still checkpoint the cursor:
// otherwise the next run starts from the previous snapshot and re-fetches the
// whole tree.
func TestStreamCheckpointsARoundThatSkipsEveryNode(t *testing.T) {
	nodeCount := FeishuStreamCheckpointInterval + 1
	nodes := make([]string, 0, nodeCount)
	previous := make(map[string]string, nodeCount)
	for i := 0; i < nodeCount; i++ {
		name := fmt.Sprintf("node%d", i)
		nodes = append(nodes, name)
		previous[name] = "100"
	}

	ops := &checkpointOps{nodes: nodes}
	cfg := &types.DataSourceConfig{ResourceIDs: []string{"r"}}
	cursor := ops.EncodeCursor(map[string]map[string]string{"r": previous}, time.Now())
	h := &checkpointHandler{}

	next, err := FetchStreamEngine(context.Background(), nil, cfg, cursor, h, ops)
	if err != nil {
		t.Fatalf("FetchStreamEngine() error = %v", err)
	}
	if h.emitted != 0 {
		t.Fatalf("emitted %d items for an unchanged tree, want 0", h.emitted)
	}
	if h.checkpoint == nil {
		t.Fatal("a fully skipped round must still checkpoint the cursor")
	}
	// The checkpoint fires at the interval boundary, so it covers the nodes
	// processed so far — not necessarily the whole round. What matters is that
	// a round with no fetches still persisted progress at all.
	got := ops.DecodeCursorTimes(h.checkpoint.ConnectorCursor)["r"]
	if len(got) == 0 {
		t.Fatal("checkpoint recorded no nodes")
	}
	if len(got) > nodeCount {
		t.Fatalf("checkpoint kept %d nodes, more than the %d listed", len(got), nodeCount)
	}
	for k, v := range got {
		if previous[k] != v {
			t.Fatalf("checkpoint[%q] = %q, want %q", k, v, previous[k])
		}
	}
	if next == nil {
		t.Fatal("FetchStreamEngine() returned a nil cursor")
	}
}

var _ datasource.StreamHandler = (*checkpointHandler)(nil)

func TestStreamCheckpointTerminationStopsUnchangedRound(t *testing.T) {
	nodes := make([]string, FeishuStreamCheckpointInterval+1)
	previous := make(map[string]string, len(nodes))
	for i := range nodes {
		nodes[i] = fmt.Sprintf("node%d", i)
		previous[nodes[i]] = "100"
	}
	ops := &checkpointOps{nodes: nodes}
	cfg := &types.DataSourceConfig{ResourceIDs: []string{"r"}}
	cursor := ops.EncodeCursor(map[string]map[string]string{"r": previous}, time.Now())
	h := &checkpointHandler{failure: errors.New("terminated")}
	next, err := FetchStreamEngine(context.Background(), nil, cfg, cursor, h, ops)
	if !errors.Is(err, h.failure) || next != nil || h.emitted != 0 {
		t.Fatalf("checkpoint failure lost: next=%v err=%v emitted=%d", next, err, h.emitted)
	}
}
