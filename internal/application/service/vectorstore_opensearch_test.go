package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

func TestRetiredVectorStoresCannotConnect(t *testing.T) {
	for _, kind := range []types.RetrieverEngineType{
		types.MilvusRetrieverEngineType, types.ElasticsearchRetrieverEngineType, types.OpenSearchRetrieverEngineType,
		types.DorisRetrieverEngineType, types.QdrantRetrieverEngineType,
		types.WeaviateRetrieverEngineType, types.TencentVectorDBRetrieverEngineType,
	} {
		svc := &vectorStoreService{}
		cc := types.ConnectionConfig{Addr: "localhost:19530", Host: "localhost"}
		if _, err := svc.TestRawConnection(context.Background(), kind, cc); err == nil {
			t.Errorf("raw probe accepted %s", kind)
		}
		if _, err := svc.TestConnection(context.Background(), kind, cc); err == nil {
			t.Errorf("stored probe accepted %s", kind)
		}
		if err := svc.CreateStore(context.Background(), &types.VectorStore{Name: "retired", TenantID: 1, EngineType: kind, ConnectionConfig: cc}); err == nil {
			t.Errorf("created %s", kind)
		}
	}
}
