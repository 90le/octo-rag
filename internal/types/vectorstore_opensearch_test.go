package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIndexConfig_OpenSearchFieldsOmittedForOtherEngines(t *testing.T) {
	t.Run("omitted when unset", func(t *testing.T) {
		b, err := json.Marshal(IndexConfig{IndexName: "weknora", NumberOfShards: 4})
		require.NoError(t, err)
		s := string(b)
		assert.NotContains(t, s, "hnsw_m")
		assert.NotContains(t, s, "hnsw_ef_construction")
		assert.NotContains(t, s, "hnsw_ef_search")
		assert.NotContains(t, s, "knn_engine")
	})

	t.Run("present when set", func(t *testing.T) {
		b, err := json.Marshal(IndexConfig{
			HNSWM:              24,
			HNSWEFConstruction: 200,
			HNSWEFSearch:       128,
			KNNEngine:          "faiss",
		})
		require.NoError(t, err)
		s := string(b)
		assert.Contains(t, s, `"hnsw_m":24`)
		assert.Contains(t, s, `"hnsw_ef_construction":200`)
		assert.Contains(t, s, `"hnsw_ef_search":128`)
		assert.Contains(t, s, `"knn_engine":"faiss"`)
	})
}
