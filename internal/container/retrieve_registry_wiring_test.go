package container

import (
	"strings"
	"testing"

	"go.uber.org/dig"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service/retriever"
	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// TestRetrieveEngineRegistryWiring checks that the container can still build
// the retrieval engine registry, and that what it builds can rebuild a missing
// store engine.
//
// The registry depends on the vector store repository and the engine factory,
// and the engine factory must not in turn depend on the registry. A cycle or a
// missing provider surfaces only when the process starts, so it is worth
// pinning here rather than discovering it at deploy time. The nil check at the
// end is the part that matters: a registry resolved without those two
// dependencies still satisfies the interface and still serves lookups, so it
// would pass every other test while silently never rebuilding anything.
func TestRetrieveEngineRegistryWiring(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "")
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open in-mem db: %v", err)
	}

	c := dig.New()
	provide := func(constructor interface{}) {
		t.Helper()
		if err := c.Provide(constructor); err != nil {
			t.Fatalf("provide: %v", err)
		}
	}
	provide(func() *gorm.DB { return db })
	provide(func() *config.Config { return &config.Config{} })
	provide(func() interfaces.AuditLogService { return &fakeAuditSvc{} })
	provide(repository.NewVectorStoreRepository)
	provide(NewEngineFactory)
	provide(initRetrieveEngineRegistry)

	err = c.Invoke(func(registry interfaces.RetrieveEngineRegistry) {
		concrete, ok := registry.(*retriever.RetrieveEngineRegistry)
		if !ok {
			t.Fatalf("expected *retriever.RetrieveEngineRegistry, got %T", registry)
		}
		if len(registry.GetAllRetrieveEngineServices()) != 0 {
			t.Error("retrieval extension registered without configuration")
		}
		if !concrete.CanRebuildStores() {
			t.Error("registry was built without the dependencies it needs to rebuild a store engine")
		}
	})
	if err != nil {
		t.Fatalf("container could not build the registry: %v", err)
	}
}

// No external service or credentials are required for the storage default.
// Explicit broken storage must never silently redirect files to another service.
func TestOptionalStorageSelection(t *testing.T) {
	t.Setenv("STORAGE_TYPE", "")
	t.Setenv("LOCAL_STORAGE_BASE_DIR", t.TempDir())
	cfg := &config.Config{}
	if storage, err := initRawFileService(cfg); err != nil || storage == nil {
		t.Fatalf("local storage not available: %v", err)
	}
	t.Setenv("STORAGE_TYPE", "minio")
	t.Setenv("MINIO_ENDPOINT", "")
	if storage, err := initRawFileService(cfg); err == nil || storage != nil {
		t.Fatal("explicitly misconfigured storage must fail")
	}
}

func TestRegistryRejectsRetiredOnlyDeployment(t *testing.T) {
	t.Setenv("RETRIEVE_DRIVER", "qdrant")
	registry, err := initRetrieveEngineRegistry(nil, nil, nil)
	if registry != nil || err == nil || !strings.Contains(err.Error(), "qdrant") || !strings.Contains(err.Error(), "postgres, milvus, sqlite") {
		t.Fatalf("expected unsupported driver error, got %v", err)
	}
}
