package handler

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/assert"
)

type envConnectionTestService struct {
	interfaces.VectorStoreService
	engine types.RetrieverEngineType
	config types.ConnectionConfig
	called bool
}

func (s *envConnectionTestService) TestConnection(
	_ context.Context, engine types.RetrieverEngineType, config types.ConnectionConfig,
) (string, error) {
	s.called, s.engine, s.config = true, engine, config
	return "test-version", nil
}

func TestMilvusEnvStoreConnectionSettings(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "milvus,qdrant")
	t.Setenv("MILVUS_ADDRESS", "vectors.example:19530")
	t.Setenv("MILVUS_USERNAME", "tester")
	t.Setenv("MILVUS_PASSWORD", "secret")
	t.Setenv("QDRANT_API_KEY", "secret")
	for _, id := range []string{"__env_milvus__", "__env_qdrant__"} {
		t.Run(id, func(t *testing.T) {
			svc := &envConnectionTestService{}
			h := NewVectorStoreHandler(nil, svc)
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Request = httptest.NewRequest(http.MethodPost, "/vector-stores/"+id+"/test", nil)
			c.Params = gin.Params{{Key: "id", Value: id}}
			c.Set(types.TenantIDContextKey.String(), uint64(1))
			h.TestStoreByID(c)
			assert.NotContains(t, w.Body.String(), "secret")
			if id == "__env_qdrant__" {
				assert.Equal(t, http.StatusNotFound, w.Code)
				assert.False(t, svc.called)
				return
			}
			assert.Equal(t, http.StatusOK, w.Code)
			assert.True(t, svc.called)
			assert.Equal(t, types.MilvusRetrieverEngineType, svc.engine)
			assert.Equal(t, types.ConnectionConfig{Addr: "vectors.example:19530", Username: "tester", Password: "secret"}, svc.config)
		})
	}
}
