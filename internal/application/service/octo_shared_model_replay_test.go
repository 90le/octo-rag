//go:build cgo && sqlite_fts5

package service

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Use the production registry, SQLite index, fusion and publication checks.
// Inject only the provider response and the per-library access fault.
type isolatedReplaySources struct {
	*replayKnowledge
	mu      sync.Mutex
	failure error
}

func (s *isolatedReplaySources) HybridSearch(ctx context.Context, id string, p types.SearchParams) ([]*types.SearchResult, error) {
	// The existing replay fixture stores diagnostic counters on the service.
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failure != nil {
		for _, kb := range p.KnowledgeBaseIDs {
			if kb == "media" {
				return nil, s.failure
			}
		}
		if id == "media" {
			return nil, s.failure
		}
	}
	return s.replayKnowledge.HybridSearch(ctx, id, p)
}

func TestOctoSharedModelSearchReplay(t *testing.T) {
	svc := newReplayKnowledge(t)
	svc.add(t, "geo", "geo-v2", "同一版面上的共享示例")
	svc.add(t, "media", "media-v1", "同一版面上的共享示例")
	svc.docs["geo-v2"].CustomMetadata = types.JSON(`{"version":"v2","status":"active"}`)
	svc.docs["media-v1"].CustomMetadata = types.JSON(`{"version":"v1","status":"expired"}`)
	targets := types.SearchTargets{
		{KnowledgeBaseID: "geo", TenantID: 1, Type: types.SearchTargetTypeKnowledgeBase},
		{KnowledgeBaseID: "media", TenantID: 1, Type: types.SearchTargetTypeKnowledgeBase},
	}
	for _, tc := range []struct {
		name, status, quality string
		failure               error
	}{
		{"shared wording", "ok", "retrieved", nil},
		{"revoked", "denied", "retrieval_warning", apperrors.NewForbiddenError("protected library title")},
		{"timeout", "error", "retrieval_warning", context.DeadlineExceeded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kb := &isolatedReplaySources{replayKnowledge: svc, failure: tc.failure}
			registry := tools.NewToolRegistry()
			registry.RegisterTool(octobusiness.TrackRetrieval(tools.NewSearchKnowledgeTool(kb, nil, nil, targets, nil, nil)))
			ctx := octobusiness.WithRetrievalTrace(t.Context())
			result, err := registry.ExecuteTool(ctx, tools.ToolSearchKnowledge, json.RawMessage(`{"query":"共享示例","mode":"semantic","limit":30}`))
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			require.Equal(t, map[string]string{"geo": "ok", "media": tc.status}, result.Data["retrieval_status"])
			found := map[string]any{}
			for _, row := range result.Data["results"].([]map[string]any) {
				id := row["knowledge_id"].(string)
				require.NotContains(t, []string{"draft", "offline"}, id)
				found[id] = row["effective_status"]
				if tc.failure != nil {
					require.Equal(t, "geo", row["knowledge_base_id"])
				}
			}
			require.Equal(t, "active", found["geo-v2"])
			if tc.failure == nil {
				require.Equal(t, "expired", found["media-v1"])
			}
			raw, err := json.Marshal(result)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "protected library title")
			require.NotContains(t, string(raw), "5 个工作日 草稿")
			require.NotContains(t, string(raw), "5 个工作日 下架")
			octobusiness.RecordQualityTurn(ctx, nil, false)
			var q octobusiness.QualityTurn
			require.NoError(t, json.Unmarshal([]byte(octobusiness.EncodedQualityTurn(ctx)), &q))
			require.Equal(t, tc.quality, q.Status)
		})
	}
}
