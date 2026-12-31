package octo

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	applogger "github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/migrations"
	"github.com/gin-gonic/gin"
	"github.com/golang-migrate/migrate/v4"
	sqlitemigrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const testSystemAESKey = "01234567890123456789012345678901"

func TestMain(m *testing.M) {
	// Pin SYSTEM_AES_KEY and Gin test mode once at package startup so tests do
	// not mutate process globals and can run safely under t.Parallel().
	gin.SetMode(gin.TestMode)
	if os.Getenv("LOG_LEVEL") == "" {
		applogger.SetLogLevel(applogger.LevelError)
	}
	_ = os.Setenv("SYSTEM_AES_KEY", testSystemAESKey)
	os.Exit(m.Run())
}

var testSQLiteSeq atomic.Uint64

// openFastMemorySQLite opens a unique in-memory SQLite database suitable for
// pure unit and integration tests without disk fsync overhead.
// Tests that explicitly verify crash/restart reopen semantics via disk paths
// must continue using real disk SQLite files.
func openFastMemorySQLite(t *testing.T, silent bool) *gorm.DB {
	t.Helper()
	dsn := fmt.Sprintf("file:octo_mem_%d?mode=memory&cache=shared&_busy_timeout=5000&_txlock=immediate", testSQLiteSeq.Add(1))
	cfg := &gorm.Config{}
	if silent {
		cfg.Logger = logger.Default.LogMode(logger.Silent)
	}
	db, err := gorm.Open(sqlite.Open(dsn), cfg)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() {
		_ = sqlDB.Close()
	})
	return db
}

func extractSQLiteMasterDDL(db *gorm.DB) (string, error) {
	var stmts []string
	err := db.Raw(`
		SELECT sql FROM sqlite_master
		WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%'
		ORDER BY CASE type
			WHEN 'table' THEN 0
			WHEN 'view' THEN 1
			WHEN 'index' THEN 2
			WHEN 'trigger' THEN 3
			ELSE 4
		END, rowid
	`).Scan(&stmts).Error
	if err != nil {
		return "", err
	}
	return "BEGIN;\n" + strings.Join(stmts, ";\n") + ";\nCOMMIT;", nil
}

func applyCachedDDL(t *testing.T, db *gorm.DB, script string) {
	t.Helper()
	sqlDB, err := db.DB()
	require.NoError(t, err)
	_, err = sqlDB.Exec(script)
	require.NoError(t, err)
}

var (
	relayFlowSchemaOnce sync.Once
	relayFlowDDL        string
	relayFlowSchemaErr  error

	relayFlowDiskOnce  sync.Once
	relayFlowDiskBytes []byte
	relayFlowDiskErr   error

	teamDBSchemaOnce sync.Once
	teamDBDDL        string
	teamDBSchemaErr  error

	durableInboxSchemaOnce sync.Once
	durableInboxDDL        string
	durableInboxSchemaErr  error

	relaySourceSchemaOnce sync.Once
	relaySourceDDL        string
	relaySourceSchemaErr  error

	overflowSchemaOnce sync.Once
	overflowDDL        string
	overflowSchemaErr  error

	relayRuntimeSQLOnce sync.Once
	relayRuntimeSQL     string
	relayRuntimeSQLErr  error
)

func relayRuntimeMigrationSQL(t *testing.T) string {
	t.Helper()
	relayRuntimeSQLOnce.Do(func() {
		raw, err := os.ReadFile("../../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
		if err != nil {
			relayRuntimeSQLErr = err
			return
		}
		relayRuntimeSQL = string(raw)
	})
	require.NoError(t, relayRuntimeSQLErr)
	return relayRuntimeSQL
}

func initRelayFlowSchema(db *gorm.DB) error {
	if err := db.AutoMigrate(
		&Inbox{}, &oi.Scope{}, &oi.Connection{}, &oi.Binding{},
		&oi.KnowledgeManagementGrant{}, &types.CustomAgent{}, &types.AuditLog{},
		&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{},
	); err != nil {
		return err
	}
	for _, name := range []string{
		"000051_octo_file_deliveries",
		"000084_octo_relay",
		"000085_octo_relay_rule",
		"000087_octo_relay_runtime",
		"000088_octo_expert_policies",
		"000095_octo_relay_target_revisions",
		"000105_octo_relay_request_timing",
	} {
		script, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		if err != nil {
			return err
		}
		if err := db.Exec(string(script)).Error; err != nil {
			return err
		}
	}
	for _, stmt := range []string{
		`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, credentials TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
	} {
		if err := db.Exec(stmt).Error; err != nil {
			return err
		}
	}
	return nil
}

func cachedRelayFlowDDL(t *testing.T) string {
	t.Helper()
	relayFlowSchemaOnce.Do(func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			relayFlowSchemaErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			relayFlowSchemaErr = err
			return
		}
		defer func() { _ = sqlDB.Close() }()
		if err := initRelayFlowSchema(db); err != nil {
			relayFlowSchemaErr = err
			return
		}
		relayFlowDDL, relayFlowSchemaErr = extractSQLiteMasterDDL(db)
	})
	require.NoError(t, relayFlowSchemaErr)
	return relayFlowDDL
}

func openRelayFlowDiskDB(t *testing.T) *gorm.DB {
	t.Helper()
	relayFlowDiskOnce.Do(func() {
		dir, err := os.MkdirTemp("", "octo-relay-flow-tpl-*")
		if err != nil {
			relayFlowDiskErr = err
			return
		}
		defer func() { _ = os.RemoveAll(dir) }()
		tplPath := filepath.Join(dir, "flow.db")
		db, err := gorm.Open(sqlite.Open(tplPath+"?_synchronous=OFF"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			relayFlowDiskErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			relayFlowDiskErr = err
			return
		}
		if err := initRelayFlowSchema(db); err != nil {
			_ = sqlDB.Close()
			relayFlowDiskErr = err
			return
		}
		if err := sqlDB.Close(); err != nil {
			relayFlowDiskErr = err
			return
		}
		relayFlowDiskBytes, relayFlowDiskErr = os.ReadFile(tplPath)
	})
	require.NoError(t, relayFlowDiskErr)
	file := filepath.Join(t.TempDir(), "flow.db")
	require.NoError(t, os.WriteFile(file, relayFlowDiskBytes, 0o600))
	db, err := gorm.Open(sqlite.Open(file+"?_busy_timeout=5000&_synchronous=OFF"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	return db
}

func cachedTeamDBDDL(t *testing.T) string {
	t.Helper()
	teamDBSchemaOnce.Do(func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			teamDBSchemaErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			teamDBSchemaErr = err
			return
		}
		defer func() { _ = sqlDB.Close() }()
		driver, err := sqlitemigrate.WithInstance(sqlDB, &sqlitemigrate.Config{})
		if err != nil {
			teamDBSchemaErr = err
			return
		}
		source, err := iofs.New(migrations.SQLiteFS, "sqlite")
		if err != nil {
			teamDBSchemaErr = err
			return
		}
		m, err := migrate.NewWithInstance("iofs", source, "sqlite3", driver)
		if err != nil {
			teamDBSchemaErr = err
			return
		}
		if err := m.Up(); err != nil {
			teamDBSchemaErr = err
			return
		}
		teamDBDDL, teamDBSchemaErr = extractSQLiteMasterDDL(db)
	})
	require.NoError(t, teamDBSchemaErr)
	return teamDBDDL
}

func cachedDurableInboxDDL(t *testing.T) string {
	t.Helper()
	durableInboxSchemaOnce.Do(func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			durableInboxSchemaErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			durableInboxSchemaErr = err
			return
		}
		defer func() { _ = sqlDB.Close() }()
		if err := db.AutoMigrate(&Inbox{}, &fileDeliveryEntry{}); err != nil {
			durableInboxSchemaErr = err
			return
		}
		durableInboxDDL, durableInboxSchemaErr = extractSQLiteMasterDDL(db)
	})
	require.NoError(t, durableInboxSchemaErr)
	return durableInboxDDL
}

func cachedRelaySourceDDL(t *testing.T) string {
	t.Helper()
	relaySourceSchemaOnce.Do(func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			relaySourceSchemaErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			relaySourceSchemaErr = err
			return
		}
		defer func() { _ = sqlDB.Close() }()
		if err := db.AutoMigrate(&Inbox{}, &oi.Scope{}, &oi.Binding{}, &oi.Connection{}, &oi.KnowledgeManagementGrant{}); err != nil {
			relaySourceSchemaErr = err
			return
		}
		relaySourceDDL, relaySourceSchemaErr = extractSQLiteMasterDDL(db)
	})
	require.NoError(t, relaySourceSchemaErr)
	return relaySourceDDL
}

func cachedOverflowDDL(t *testing.T) string {
	t.Helper()
	overflowSchemaOnce.Do(func() {
		db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
		if err != nil {
			overflowSchemaErr = err
			return
		}
		sqlDB, err := db.DB()
		if err != nil {
			overflowSchemaErr = err
			return
		}
		defer func() { _ = sqlDB.Close() }()
		if err := db.AutoMigrate(&Inbox{}, &fileDeliveryEntry{}, &octobusiness.Contact{}); err != nil {
			overflowSchemaErr = err
			return
		}
		if err := db.Exec(`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, platform TEXT, name TEXT, enabled BOOLEAN, credentials TEXT, updated_at DATETIME, deleted_at DATETIME)`).Error; err != nil {
			overflowSchemaErr = err
			return
		}
		overflowDDL, overflowSchemaErr = extractSQLiteMasterDDL(db)
	})
	require.NoError(t, overflowSchemaErr)
	return overflowDDL
}

// applyFastRelayTimings configures zero/millisecond timer overrides on a test
// Adapter without altering production defaults.
func applyFastRelayTimings(a *Adapter) {
	a.setSegmentDelayForTest(0)
	a.setRelaySettleWaitForTest(time.Millisecond)
	a.setRelaySinglePollBoundsForTest(5*time.Millisecond, 25*time.Millisecond)
	a.setRelayMemberPollBoundsForTest(5*time.Millisecond, 25*time.Millisecond)
	a.setRelaySeqBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})
	a.setRelayGapBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond})
	a.setReadBackoffsForTest([]time.Duration{time.Millisecond, time.Millisecond, time.Millisecond})
}
