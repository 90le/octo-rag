package container

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// The registry wiring test supplies a legacy audit service. Engine construction
// must not call it now that no driver consumes the audit sink.
type fakeAuditSvc struct{ interfaces.AuditLogService }

func TestHistoricalVectorStoresRemainReadableButCannotStart(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.Exec(`CREATE TABLE vector_stores (
 id TEXT PRIMARY KEY, engine_type TEXT, connection_config BLOB, index_config BLOB, deleted_at DATETIME)`).Error)
	factory := NewEngineFactory(db)

	for _, kind := range []types.RetrieverEngineType{
		types.ElasticsearchRetrieverEngineType, types.OpenSearchRetrieverEngineType,
		types.DorisRetrieverEngineType, types.QdrantRetrieverEngineType,
		types.WeaviateRetrieverEngineType, types.TencentVectorDBRetrieverEngineType,
	} {
		require.NoError(t, db.Exec("INSERT INTO vector_stores (id,engine_type,connection_config,index_config) VALUES (?,?,?,?)",
			string(kind), kind, []byte(`{"password":"test","api_key":"test","host":"example.invalid"}`), []byte(`{"index_name":"legacy"}`)).Error)
		var row types.VectorStore
		require.NoError(t, db.First(&row, "id = ?", string(kind)).Error)
		response := types.NewVectorStoreResponse(&row, types.StoreSourceUser, false)
		require.Equal(t, kind, response.EngineType)
		require.Equal(t, "legacy", response.IndexConfig.IndexName)
		require.Equal(t, "example.invalid", response.ConnectionConfig.Host)
		require.Equal(t, types.RedactedSecretPlaceholder, response.ConnectionConfig.Password)
		require.Equal(t, types.RedactedSecretPlaceholder, response.ConnectionConfig.APIKey)
		svc, err := factory(context.Background(), row)
		if err == nil || svc != nil {
			t.Errorf("factory accepted %s", kind)
		}
	}
}
