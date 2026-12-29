package pggraph_test

import (
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
)

// Drive the actual Wiki repository, including metadata-only writes and both
// delete identities. A link failure must undo the Wiki change and version.
func TestWikiRepositoryGraphTransaction(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testRepositoryTransaction(t, sqlite.Open(":memory:")) })
	t.Run("postgres", func(t *testing.T) {
		dsn := os.Getenv("PGGRAPH_TEST_DSN")
		if dsn == "" {
			t.Skip("set PGGRAPH_TEST_DSN to an isolated PostgreSQL database")
		}
		testRepositoryTransaction(t, postgres.Open(dsn))
	})
}

func testRepositoryTransaction(t *testing.T, driver gorm.Dialector) {
	db, err := gorm.Open(driver)
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	if db.Name() == "postgres" {
		schema := "pggraph_" + strings.ReplaceAll(uuid.NewString(), "-", "")
		require.NoError(t, db.Exec("CREATE SCHEMA "+schema).Error)
		t.Cleanup(func() { require.NoError(t, db.Exec("DROP SCHEMA "+schema+" CASCADE").Error) })
		require.NoError(t, db.Exec("SET search_path TO "+schema).Error)
	}
	require.NoError(t, db.AutoMigrate(&types.WikiPage{}))
	require.NoError(t, db.Exec(`
 CREATE TABLE knowledge_bases(id TEXT PRIMARY KEY,tenant_id INTEGER,deleted_at TIMESTAMP, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE);
 INSERT INTO knowledge_bases(id,tenant_id) VALUES('kb',1);
 CREATE TABLE graph_entities(tenant_id INTEGER,knowledge_base_id TEXT,canonical_name TEXT,wiki_page_id TEXT);
 INSERT INTO graph_entities VALUES(1,'kb','acme',NULL),(1,'kb','beta',NULL),(2,'other','acme','foreign');`).Error)
	ctx := t.Context()
	repo := repository.NewWikiPageRepository(db)
	check := func(acme, beta string) {
		t.Helper()
		var got []string
		require.NoError(t, db.Raw("SELECT COALESCE(wiki_page_id,'') FROM graph_entities ORDER BY tenant_id,canonical_name").Scan(&got).Error)
		require.Equal(t, []string{acme, beta, "foreign"}, got)
	}
	p := &types.WikiPage{ID: "p", KnowledgeBaseID: "kb", TenantID: 1, Title: "Acme", Slug: "entity/acme", PageType: "entity", Status: "draft"}
	_, created, err := repo.GetOrCreate(ctx, p)
	require.NoError(t, err)
	require.True(t, created)
	check("", "")
	require.NoError(t, repo.PublishDraftPage(ctx, 1, "kb", "p", p.Slug))
	check("p", "")
	p.Status = "published"
	p.Title = "Beta"
	if db.Name() == "postgres" {
		require.NoError(t, db.Exec(`CREATE FUNCTION fail_write() RETURNS trigger AS $$ BEGIN RAISE EXCEPTION 'link failure'; END; $$ LANGUAGE plpgsql;
  CREATE TRIGGER fail_link BEFORE UPDATE ON graph_entities FOR EACH ROW EXECUTE FUNCTION fail_write()`).Error)
	} else {
		require.NoError(t, db.Exec(`CREATE TRIGGER fail_link BEFORE UPDATE ON graph_entities BEGIN SELECT RAISE(ABORT,'link failure'); END`).Error)
	}
	version := p.Version
	require.ErrorContains(t, repo.Update(ctx, p), "link failure")
	require.Equal(t, version, p.Version)
	stored, err := repo.GetByID(ctx, p.ID)
	require.NoError(t, err)
	require.Equal(t, "Acme", stored.Title)
	check("p", "")
	drop := "DROP TRIGGER fail_link"
	if db.Name() == "postgres" {
		drop += " ON graph_entities"
	}
	require.NoError(t, db.Exec(drop).Error)
	require.NoError(t, repo.UpdateWithRevision(ctx, p, nil))
	check("", "p")
	p.Status = "archived"
	require.NoError(t, repo.UpdateMeta(ctx, p))
	check("", "")
	p.Status = "published"
	require.NoError(t, repo.Update(ctx, p))
	check("", "p")
	require.NoError(t, repo.DeleteByID(ctx, p.ID))
	check("", "")
	for _, id := range []string{"q", "r"} {
		p := &types.WikiPage{ID: id, KnowledgeBaseID: "kb", TenantID: 1, Title: "Acme", Slug: id, PageType: "entity", Status: "published"}
		require.NoError(t, repo.Create(ctx, p))
	}
	check("q", "")
	require.NoError(t, repo.Delete(ctx, "kb", "q"))
	check("r", "")
	require.NoError(t, repo.DeleteByKnowledgeBaseID(ctx, 1, "kb"))
	check("", "")
}
