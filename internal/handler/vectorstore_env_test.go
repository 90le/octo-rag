package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type emptyVectorStoreRepo struct {
	interfaces.VectorStoreRepository
}

func (emptyVectorStoreRepo) List(context.Context, uint64) ([]*types.VectorStore, error) {
	return nil, nil
}

func TestVectorStoreEnvDrivers(t *testing.T) {
	h := NewVectorStoreHandler(emptyVectorStoreRepo{}, nil)
	r := gin.New()
	stores := r.Group("/vector-stores", func(c *gin.Context) {
		c.Set(types.TenantIDContextKey.String(), uint64(1))
	})
	stores.GET("", h.ListStores)
	stores.GET("/:id", h.GetStore)
	stores.DELETE("/:id", h.DeleteStore)

	request := func(t *testing.T, method, path string, status int) []byte {
		t.Helper()
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, "/vector-stores"+path, nil))
		require.Equal(t, status, w.Code)
		require.NotContains(t, w.Body.String(), "secret")
		return w.Body.Bytes()
	}

	t.Run("retired drivers are hidden", func(t *testing.T) {
		t.Setenv("RETRIEVE_DRIVER", "milvus,qdrant")
		t.Setenv("MILVUS_ADDRESS", "vectors.example")
		t.Setenv("MILVUS_USERNAME", "tester")
		t.Setenv("MILVUS_PASSWORD", "secret")
		t.Setenv("QDRANT_API_KEY", "secret")
		body := request(t, http.MethodGet, "", http.StatusOK)
		require.JSONEq(t, `{"success":true,"data":[]}`, string(body))
		for _, id := range []string{"__env_milvus__", "__env_qdrant__"} {
			request(t, http.MethodGet, "/"+id, http.StatusNotFound)
		}
	})

	t.Run("built-in drivers are read-only", func(t *testing.T) {
		t.Setenv("RETRIEVE_DRIVER", "postgres,sqlite")
		var list struct{ Data []types.VectorStoreResponse }
		require.NoError(t, json.Unmarshal(request(t, http.MethodGet, "", http.StatusOK), &list))
		require.Len(t, list.Data, 2)
		for i, engine := range []types.RetrieverEngineType{types.PostgresRetrieverEngineType, types.SQLiteRetrieverEngineType} {
			id := "__env_" + string(engine) + "__"
			store := list.Data[i]
			require.Equal(t, id, store.ID)
			require.Equal(t, engine, store.EngineType)
			require.Equal(t, "env", store.Source)
			require.True(t, store.ReadOnly)

			var detail struct{ Data types.VectorStoreResponse }
			require.NoError(t, json.Unmarshal(request(t, http.MethodGet, "/"+id, http.StatusOK), &detail))
			require.Equal(t, store, detail.Data)
			body := request(t, http.MethodDelete, "/"+id, http.StatusBadRequest)
			require.Contains(t, string(body), "cannot be modified")
		}
	})
}
