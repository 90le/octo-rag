package container

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestEngineFactoryRejectsRetiredStore(t *testing.T) {
	engine, err := NewEngineFactory(nil)(t.Context(), types.VectorStore{EngineType: types.MilvusRetrieverEngineType})
	require.ErrorContains(t, err, "milvus")
	require.Nil(t, engine)
}
