package database

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/golang-migrate/migrate/v4"
	sqlite3migrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/stretchr/testify/require"
)

// versionedSQLiteTables is the set of tables that SQLite migrations must
// create to stay in sync with the versioned (PostgreSQL) migrations:
// 000041 task queue, 000053 system settings, 000055 processing spans,
// 000063 knowledge multi-tags, 000103 message artifacts.
var versionedSQLiteTables = []string{
	"graph_entities", "graph_entity_mentions", "graph_relations", "graph_relation_evidence",
	"octo_workspace_heads", "octo_workspace_revisions", "octo_workspace_claims", "octo_workspace_deliveries",
	"octo_workspace_usage", "octo_workspace_writes",
	"local_source_spaces", "local_source_roots", "local_source_registry_state", "local_source_file_states",
	"octo_knowledge_issues", "octo_knowledge_issue_events", "octo_knowledge_contacts", "octo_knowledge_proposals",
	"octo_message_inbox", "octo_file_deliveries", "octo_scope_knowledge_grants",
	"octo_task_refs", "octo_task_controls",
	"octo_quality_reviews", "octo_quality_settings", "octo_quality_attempts",
	"octo_report_schedules", "octo_report_runs", "octo_report_run_deliveries",
	"octo_card_bindings", "octo_card_events", "octo_card_event_cursors",
	"octo_scopes",
	"octo_connections", "octo_open_knowledge_policies", "octo_open_knowledge_files",
	"octo_original_pickups", "octo_original_pickup_users", "octo_original_batches",
	"octo_relay_targets", "octo_relay_threads", "octo_relay_turns",
	"octo_expert_policies", "octo_relay_target_revisions",
	"octo_scope_bindings",
	"memory_extraction_sessions",
	"task_pending_ops",
	"wiki_ingest_plans",
	"wiki_ingest_page_progress", "wiki_ingest_results",
	"task_dead_letters",
	"datasource_restart_recovery_runs",
	"github_document_sync_runs", "github_document_sync_items",
	"system_settings",
	"model_catalog_configs",
	"chunk_images",
	"knowledge_processing_spans",
	"knowledge_tag_relations",
	"fork_snapshot_leases",
	"mcp_endpoints",
	"mcp_metadata",
	"message_artifacts",
	"tenant_skills",
	"tenant_skill_snapshots",
	"tenant_skill_catalog",
	"tenant_user_env_vars",
	"agent_prompts",
	"agent_run_suspensions",
	"credential_vault_items",
	"agent_collaborations", "agent_collaboration_payloads", "agent_collaboration_children",
	"agent_grants",
	"automations",
	"automation_runs",
	"notifications",
	"session_sandbox_assignments",
	"sandbox_user_machines",
	"octo_skill_collections",
}

// versionedSQLiteColumns maps each existing table to the columns that the
// versioned migrations add and the SQLite baseline was missing.
var versionedSQLiteColumns = map[string][]string{
	"graph_entity_mentions": {"entity_name", "chunk_content_revision"}, // 000108
	"agent_collaborations":  {"parent_message_id", "runtime_data", "compacted"},
	// 000078: durable Wiki plans, page receipts and the worker fencing token.
	"wiki_ingest_results": {"checkpoint", "model_calls", "reported_calls", "tokens"},
	"wiki_ingest_plans":   {"source_attempt", "payload", "lock_waits"},
	"task_pending_ops":    {"claim_epoch"},
	"wiki_ingest_page_progress": {
		"attempts", "correction", "handed_off", "applied", "effects_done", "page_id",
		"page_version", "changed", "old_out_links", "new_out_links",
	},

	"automations":           {"model_id"},                                                  // 000076
	"automation_runs":       {"execution_duration_ms"},                                     // 000075
	"model_catalog_configs": {"version", "overlay", "history", "updated_by", "updated_at"}, // 000031
	"octo_scopes":           {"allow_public_web", "member_questions_enabled"},
	"octo_relay_targets":    {"rule_json"},
	"octo_relay_claims":     {"confirmed_at"},
	"octo_relay_turns":      {"wait_seconds", "confirmed_at"},
	"octo_expert_policies":  {"external_revision"},
	"octo_connections":      {"verified_identity", "open_knowledge_revision"},                                                            // 000045
	"workspace_policies":    {"tenant_id", "revision", "settings", "updated_by", "reason", "updated_at"},                                 // 000098
	"octo_card_events":      {"event_key", "event_id", "state"},                                                                          // 000050
	"memory_subjects":       {"extraction_state"},                                                                                        // 000094
	"memory_items":          {"replaces_id"},                                                                                             // 000094
	"tenants":               {"api_principal_config", "assistant_config", "default_settings"},                                            // 000083
	"users":                 {"is_system_admin"},                                                                                         // 000053
	"knowledges":            {"pending_subtasks_count", "profile", "octo_lifecycle", "octo_content_revision", "active_parse_generation"}, // 000056, 000101, 000111
	"knowledge_bases":       {"profile_config", "generated_profile", "im_visibility", "im_visibility_updated_at"},                        // 000101
	// 000034/085/097/105/147
	"messages": {"attachments", "usage", "sandbox_checkpoint", "context_checkpoint", "run_state"},
	"sessions": {
		"kind",
		"parent_session_id", "forked_from_message_id", "fork_bootstrap", // 000097
		"sandbox_config_tenant_id", // 000027
		"host_workspace_dir",       // 000029
		"owner_auth_source",        // 000071
	},
	"tenant_invitations":          {"token", "accepted_count"},                                   // 000054
	"embed_channels":              {"allow_memory"},                                              // 000060
	"im_channels":                 {"locale"},                                                    // 000030
	"chunks":                      {"source_locators", "parse_generation"},                       // 000033, 000111
	"mcp_oauth_tokens":            {"principal_type", "principal_id"},                            // 000064
	"mcp_tool_approvals":          {"enabled", "risk", "observed_risk"},                          // 000091, 000151
	"mcp_services":                {"usage_instructions"},                                        // 000092
	"message_artifacts":           {"deleted_at"},                                                // 000107
	"data_sources":                {"restart_recovery_lease_id", "restart_recovery_lease_until"}, // 000046
	"session_sandbox_assignments": {"released_at", "cleanup_due_at"},                             // 000072
	"tenant_skills": {
		"envs", "served", "catalog_id", "install_session_id", "install_message_id",
	}, // 000028
	"tenant_skill_snapshots": {"planned_name"}, // 000028
	"tenant_user_env_vars": {
		"principal_type", "principal_id", "sandbox_config_id", "skill_id", "name", "value",
	}, // 000028
	"octo_issue_remediations": {"verification_mode", "updated_at"},
	"octo_report_schedules":   {"sender_channel_id", "delivery_targets_json", "scope_filter_json"},
	"octo_message_inbox":      {"progress_seq", "ack_digest", "team_claim_id", "reply_plan_state"}, // 000113
}

const expectedSQLiteMigrationVersion = 113

func TestSQLiteMigrationsUpgradeKBIMVisibility(t *testing.T) {
	chdirAndRestore(t, sqliteRepoRoot(t))
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "visibility.db"))
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://migrations/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	require.NoError(t, m.Migrate(109))
	const insert = "INSERT INTO knowledge_bases(id,tenant_id,name,embedding_model_id,summary_model_id) VALUES (?,1,'Fixture','embed','summary')"
	_, err = db.Exec(insert, "existing")
	require.NoError(t, err)
	require.NoError(t, m.Steps(1))
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, 110, version)
	require.False(t, dirty)
	_, err = db.Exec(insert, "new")
	require.NoError(t, err)
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM knowledge_bases WHERE im_visibility='restricted' AND im_visibility_updated_at IS NULL AND name='Fixture'").Scan(&count))
	require.Equal(t, 2, count)
	require.NoError(t, m.Steps(-1))
	require.False(t, sqliteColumnExists(t, db, "knowledge_bases", "im_visibility"))
	require.False(t, sqliteColumnExists(t, db, "knowledge_bases", "im_visibility_updated_at"))
	require.False(t, sqliteIndexExists(t, db, "idx_kb_tenant_im_visibility"))
	require.NoError(t, db.QueryRow("SELECT count(*) FROM knowledge_bases WHERE name='Fixture'").Scan(&count))
	require.Equal(t, 2, count)
}

func TestSQLiteMigrationsCreateVersionedSchema(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "fresh.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db := openSQLiteDB(t, dbPath)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)
	assertSQLiteMatchesPostgresSchema(t, db)

	for _, table := range retiredBrowserAuthTables {
		require.False(t, sqliteTableExists(t, db, table), "retired table %s must be absent", table)
	}
	require.False(t, sqliteIndexExists(t, db, "browser_pairings_expiry"), "retired pairing index must be absent")

	for _, table := range versionedSQLiteTables {
		require.Truef(t, sqliteTableExists(t, db, table), "SQLite migrations must create table %s", table)
	}
	for table, columns := range versionedSQLiteColumns {
		for _, column := range columns {
			require.Truef(
				t,
				sqliteColumnExists(t, db, table, column),
				"SQLite migrations must add column %s.%s",
				table,
				column,
			)
		}
	}

	require.True(t, sqliteIndexExists(t, db, "idx_messages_session_created_id"),
		"SQLite migrations must add the session/created_at index") // 000106
	require.True(t, sqliteIndexExists(t, db, "idx_messages_live_attachments"),
		"SQLite migrations must index live user message references")
	for _, index := range []string{"graph_entities_wiki_page", "idx_wiki_pages_fusion_title", "idx_wiki_pages_fusion_slug", "idx_wiki_pages_fusion_unicode_title", "idx_wiki_pages_fusion_unicode_slug"} {
		require.True(t, sqliteIndexExists(t, db, index), index)
	} // 000109
	require.True(t, sqliteIndexExists(t, db, "idx_kb_tenant_im_visibility"))
	require.True(t, sqliteIndexExists(t, db, "idx_chunks_tenant_knowledge_parse_generation"))
	for _, index := range []string{"idx_octo_inbox_team_claim", "idx_octo_inbox_ack_digest", "idx_octo_inbox_progress_seq"} {
		require.True(t, sqliteIndexExists(t, db, index), index)
	} // 000113
	assertSQLiteAgentHistoryQueriesUseTheIndex(t, db)

	var catalogVersion int
	var catalogOverlay string
	catalogRow := db.QueryRow("SELECT version, overlay FROM model_catalog_configs WHERE id = 1")
	require.NoError(t, catalogRow.Scan(&catalogVersion, &catalogOverlay))
	require.Zero(t, catalogVersion)
	require.JSONEq(t, `{"providers":{}}`, catalogOverlay)

	assertSQLiteShareLinkInvitationsWork(t, db)
	assertSQLiteMCPOAuthPrincipalUpsertWorks(t, db)
	require.False(t, sqliteColumnExists(t, db, "knowledges", "tag_id"),
		"SQLite migrations must drop legacy knowledges.tag_id after multi-tag migration")
}

// TestSQLiteMigrationsUpgradeForkLiteNumbering covers a Lite database created
// under the fork's 0.8.0 numbering: version 28, its Octo objects already
// present, and none of the objects upstream v0.8.3 added as 17-36. Those 20
// versions sit below the recorded number, so the upgrade has to rewind the
// numbering before replaying; otherwise the database comes up without the
// session-fork, message-artifact, skill and connector tables.
func TestSQLiteMigrationsUpgradeForkLiteNumbering(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	dbPath := filepath.Join(t.TempDir(), "fork-080.db")
	opts := MigrationOptions{SQLiteDBPath: dbPath}

	opts.MigrationsDir = filepath.Join(buildForkLiteMigrationRoot(t, repoRoot), "migrations", "sqlite")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))

	db := openSQLiteDB(t, dbPath)
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, forkLiteLegacyMaxVersion, version)
	require.False(t, dirty)
	_, err := db.Exec(`INSERT INTO octo_scopes
		(id, tenant_id, account_id, group_id, display_name, sync_status, created_at, updated_at)
		VALUES ('legacy-scope', 1, 'acct', 'group', 'Legacy chat', 'verified', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	opts.MigrationsDir = ""
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", opts))

	db = openSQLiteDB(t, dbPath)
	version, dirty = sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, version)
	require.False(t, dirty)
	assertSQLiteMatchesPostgresSchema(t, db)

	for _, table := range versionedSQLiteTables {
		require.Truef(t, sqliteTableExists(t, db, table), "upgraded Lite DB must have table %s", table)
	}
	for table, columns := range versionedSQLiteColumns {
		for _, column := range columns {
			require.Truef(t, sqliteColumnExists(t, db, table, column),
				"upgraded Lite DB must have column %s.%s", table, column)
		}
	}

	var displayName, syncStatus string
	require.NoError(t, db.QueryRow(
		"SELECT display_name, sync_status FROM octo_scopes WHERE id = 'legacy-scope'",
	).Scan(&displayName, &syncStatus))
	require.Equal(t, "Legacy chat", displayName)
	require.Equal(t, "verified", syncStatus)
}

// buildForkLiteMigrationRoot reproduces the Lite migration set the fork
// shipped with v0.8.0: upstream 0-16, then its Octo slots under 17-28.
func buildForkLiteMigrationRoot(t *testing.T, repoRoot string) string {
	t.Helper()
	dest := copySQLiteMigrationsThrough(t, repoRoot, forkLiteSharedTailVersion)
	srcDir := filepath.Join(repoRoot, "migrations", "sqlite")
	destDir := filepath.Join(dest, "migrations", "sqlite")

	entries, err := os.ReadDir(srcDir)
	require.NoError(t, err)
	renamed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		var version int
		_, scanErr := fmt.Sscanf(name, "%d_", &version)
		require.NoError(t, scanErr, "sqlite migration filename %s", name)
		// Only the fork's original 0.8.0 slots belonged to the legacy range;
		// later migrations must be applied normally after the upgrade.
		if version < 37 || version > forkLiteLegacyMaxVersion+20 {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(srcDir, name))
		require.NoError(t, readErr)
		legacy := fmt.Sprintf("%06d_%s", version-20, name[7:])
		require.NoError(t, os.WriteFile(filepath.Join(destDir, legacy), data, 0o600))
		renamed++
	}
	require.Equal(t, forkLiteLegacyMaxVersion-forkLiteSharedTailVersion, renamed,
		"every Octo slot must land in the legacy range")
	return dest
}

func TestSQLiteMigrationsUpgradeV4PreservesData(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)

	// Build a legacy v4 migration root (000000_init .. 000004_memory) so we
	// can prove the new migrations upgrade an existing Lite database without
	// replaying the baseline.
	legacyRoot := copySQLiteMigrationsV4(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "upgrade.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
		SQLiteDBPath:  dbPath,
		MigrationsDir: filepath.Join(legacyRoot, "migrations", "sqlite"),
	}))

	db := openSQLiteDB(t, dbPath)
	versionBefore, dirtyBefore := sqliteMigrationState(t, db)
	require.Equal(t, 4, versionBefore)
	require.False(t, dirtyBefore)
	_, err := db.Exec("INSERT INTO tenants (name, business) VALUES (?, ?)", "upgrade-sentinel", "migration-test")
	require.NoError(t, err)
	_, err = db.Exec(
		"INSERT INTO knowledges (id, tenant_id, knowledge_base_id, type, title, source, tag_id) "+
			"VALUES (?, 1, ?, 'document', 'tagged-doc', 'manual', ?)",
		"legacy-knowledge-1", "legacy-kb-1", "legacy-tag-1",
	)
	require.NoError(t, err)

	// Run the full migration set from the repo root.
	chdirAndRestore(t, repoRoot)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db = openSQLiteDB(t, dbPath)
	versionAfter, dirtyAfter := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, versionAfter)
	require.False(t, dirtyAfter)

	for _, table := range versionedSQLiteTables {
		require.Truef(t, sqliteTableExists(t, db, table), "upgraded SQLite DB must have table %s", table)
	}
	for table, columns := range versionedSQLiteColumns {
		for _, column := range columns {
			require.Truef(
				t,
				sqliteColumnExists(t, db, table, column),
				"upgraded SQLite DB must have column %s.%s",
				table,
				column,
			)
		}
	}

	var sentinelName string
	require.NoError(t, db.QueryRow("SELECT name FROM tenants WHERE business = ?", "migration-test").Scan(&sentinelName))
	require.Equal(t, "upgrade-sentinel", sentinelName)

	var relationCount int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM knowledge_tag_relations WHERE knowledge_id = ? AND tag_id = ?",
		"legacy-knowledge-1", "legacy-tag-1",
	).Scan(&relationCount))
	require.Equal(t, 1, relationCount)
	require.False(t, sqliteColumnExists(t, db, "knowledges", "tag_id"))
}

func TestSQLiteMigrationsUpgradeV16AddsSessionForkColumns(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)

	legacyRoot := copySQLiteMigrationsThrough(t, repoRoot, 16)

	dbPath := filepath.Join(t.TempDir(), "upgrade-v16.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
		SQLiteDBPath:  dbPath,
		MigrationsDir: filepath.Join(legacyRoot, "migrations", "sqlite"),
	}))

	db := openSQLiteDB(t, dbPath)
	versionBefore, dirtyBefore := sqliteMigrationState(t, db)
	require.Equal(t, 16, versionBefore)
	require.False(t, dirtyBefore)
	require.False(t, sqliteColumnExists(t, db, "sessions", "parent_session_id"))
	require.False(t, sqliteColumnExists(t, db, "sessions", "forked_from_message_id"))
	require.False(t, sqliteColumnExists(t, db, "sessions", "fork_bootstrap"))
	require.False(t, sqliteColumnExists(t, db, "messages", "sandbox_checkpoint"))

	chdirAndRestore(t, repoRoot)
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{SQLiteDBPath: dbPath}))

	db = openSQLiteDB(t, dbPath)
	versionAfter, dirtyAfter := sqliteMigrationState(t, db)
	require.Equal(t, expectedSQLiteMigrationVersion, versionAfter)
	require.False(t, dirtyAfter)
	for _, column := range versionedSQLiteColumns["sessions"] {
		require.Truef(
			t,
			sqliteColumnExists(t, db, "sessions", column),
			"upgraded SQLite DB must have column sessions.%s",
			column,
		)
	}
	require.True(t, sqliteColumnExists(t, db, "messages", "sandbox_checkpoint"))
}

func TestSQLiteMigrationsUpgradeExpertPolicies(t *testing.T) {
	chdirAndRestore(t, sqliteRepoRoot(t))
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "experts.db"))
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://migrations/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	require.NoError(t, m.Migrate(87))
	_, err = db.Exec(`INSERT INTO octo_relay_claims
		(tenant_id, kind, request_key, target_id, revision, child, receipt)
		VALUES (1, 'question', 'request', 'expert', 3, 'thread', 'sent')`)
	require.NoError(t, err)
	require.NoError(t, m.Steps(1))
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, 88, version)
	require.False(t, dirty)
	var count int
	require.NoError(t, db.QueryRow("SELECT count(*) FROM octo_expert_policies").Scan(&count))
	require.Zero(t, count)

	const insert = `INSERT INTO octo_expert_policies (tenant_id,kind,owner_id,mode,target_ids,strategy,revision)
		VALUES (?, ?, 'same-id', 'selected', ?, ?, 1)`
	for _, row := range [][]any{
		{1, "agent", `["expert"]`, "explicit"},
		{1, "scope", `["expert"]`, "inherit"},
		{2, "agent", `["expert"]`, "local_first"},
	} {
		_, err = db.Exec(insert, row...)
		require.NoError(t, err)
	}
	for _, row := range [][]any{
		{1, "agent", `["other"]`, "joint"},
		{2, "scope", `["expert"]`, "joint"},
		{2, "scope", `{}`, "inherit"},
	} {
		_, err = db.Exec(insert, row...)
		require.Error(t, err)
	}

	require.NoError(t, m.Steps(-1))
	require.False(t, sqliteTableExists(t, db, "octo_expert_policies"))
	require.NoError(t, m.Steps(1))
	require.NoError(t, db.QueryRow("SELECT count(*) FROM octo_relay_claims WHERE receipt = 'sent'").Scan(&count))
	require.Equal(t, 1, count)
}

// The allocation migration must come back off cleanly: both tables disappear,
// and applying it again restores them including the partial indexes.
func TestSQLiteSandboxAllocationMigrationRollsBack(t *testing.T) {
	repoRoot := sqliteRepoRoot(t)
	chdirAndRestore(t, repoRoot)

	dbPath := filepath.Join(t.TempDir(), "down.db")
	sqlDB, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	driver, err := sqlite3migrate.WithInstance(sqlDB, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://migrations/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })

	// Pin this test to the allocation migration even after newer migrations land.
	const allocationVersion = 72
	require.NoError(t, m.Migrate(allocationVersion))
	version, dirty := sqliteMigrationState(t, sqlDB)
	require.Equal(t, allocationVersion, version)
	require.False(t, dirty)
	for _, table := range []string{"session_sandbox_assignments", "sandbox_user_machines"} {
		require.Truef(t, sqliteTableExists(t, sqlDB, table), "up must create %s", table)
	}
	require.True(t, sqliteIndexExists(t, sqlDB, "idx_session_sandbox_assignments_live_machine"))
	require.True(t, sqliteIndexExists(t, sqlDB, "idx_session_sandbox_assignments_cleanup_due"))
	require.True(t, sqliteIndexExists(t, sqlDB, "idx_sandbox_user_machines_empty"))
	require.NoError(t, m.Steps(-1))
	version, dirty = sqliteMigrationState(t, sqlDB)
	require.Equal(t, allocationVersion-1, version)
	require.False(t, dirty)
	for _, table := range []string{"session_sandbox_assignments", "sandbox_user_machines"} {
		require.Falsef(t, sqliteTableExists(t, sqlDB, table), "down must drop %s", table)
	}
	require.True(t, sqliteColumnExists(t, sqlDB, "sessions", "owner_auth_source"),
		"rolling back the allocation tables keeps the owner source of 000071")

	require.NoError(t, m.Steps(1))
	version, dirty = sqliteMigrationState(t, sqlDB)
	require.Equal(t, allocationVersion, version)
	require.False(t, dirty)
	require.True(t, sqliteTableExists(t, sqlDB, "session_sandbox_assignments"))
	require.True(t, sqliteTableExists(t, sqlDB, "sandbox_user_machines"))
	require.True(t, sqliteIndexExists(t, sqlDB, "idx_session_sandbox_assignments_live_machine"))
}

func sqliteRepoRoot(t *testing.T) string {
	t.Helper()
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)
	return repoRoot
}

func chdirAndRestore(t *testing.T, dir string) {
	t.Helper()
	previousDir, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() { _ = os.Chdir(previousDir) })
}

func openSQLiteDB(t *testing.T, dbPath string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", dbPath)
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func sqliteMigrationState(t *testing.T, db *sql.DB) (version int, dirty bool) {
	t.Helper()
	require.NoError(t, db.QueryRow("SELECT version, dirty FROM schema_migrations").Scan(&version, &dirty))
	return version, dirty
}

func sqliteTableExists(t *testing.T, db *sql.DB, table string) bool {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?",
		table,
	).Scan(&n))
	return n == 1
}

// assertSQLiteAgentHistoryQueriesUseTheIndex checks the two per-turn agent
// history queries walk idx_messages_session_created_id in order instead of
// sorting every message of the session.
func assertSQLiteAgentHistoryQueriesUseTheIndex(t *testing.T, db *sql.DB) {
	t.Helper()
	for name, query := range map[string]string{
		"backwards page": `SELECT * FROM messages WHERE session_id = 's'
			AND (created_at < '2026-01-01' OR (created_at = '2026-01-01' AND id < 'x'))
			AND deleted_at IS NULL ORDER BY created_at DESC, id DESC LIMIT 200`,
		"newest checkpoint": `SELECT id FROM messages WHERE session_id = 's' AND role = 'assistant'
			AND context_checkpoint IS NOT NULL AND deleted_at IS NULL
			ORDER BY created_at DESC, id DESC LIMIT 1`,
	} {
		rows, err := db.Query("EXPLAIN QUERY PLAN " + query)
		require.NoError(t, err, name)
		var plan strings.Builder
		for rows.Next() {
			var id, parent, unused int
			var detail string
			require.NoError(t, rows.Scan(&id, &parent, &unused, &detail), name)
			plan.WriteString(detail + "\n")
		}
		require.NoError(t, rows.Err(), name)
		require.NoError(t, rows.Close(), name)
		require.Contains(t, plan.String(), "idx_messages_session_created_id", "%s plan:\n%s", name, plan.String())
		require.NotContains(t, plan.String(), "TEMP B-TREE", "%s must not sort:\n%s", name, plan.String())
	}
}

func sqliteIndexExists(t *testing.T, db *sql.DB, index string) bool {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = ?",
		index,
	).Scan(&n))
	return n == 1
}

func sqliteColumnExists(t *testing.T, db *sql.DB, table, column string) bool {
	t.Helper()
	var n int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM pragma_table_info(?) WHERE name = ?",
		table,
		column,
	).Scan(&n))
	return n == 1
}

func assertSQLiteShareLinkInvitationsWork(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec("INSERT INTO tenants (name, business) VALUES (?, ?)", "share-link-tenant", "share-link-test")
	require.NoError(t, err)

	expiresAt := "2099-01-01 00:00:00"
	shareLinkInsert := "INSERT INTO tenant_invitations " +
		"(tenant_id, invitee_user_id, token, role, status, expires_at) " +
		"VALUES (1, '', ?, 'member', 'pending', ?)"
	_, err = db.Exec(shareLinkInsert, "token-a", expiresAt)
	require.NoError(t, err)
	_, err = db.Exec(shareLinkInsert, "token-b", expiresAt)
	require.NoError(t, err)

	var count int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM tenant_invitations WHERE tenant_id = 1 AND invitee_user_id = '' AND status = 'pending'",
	).Scan(&count))
	require.Equal(t, 2, count)
}

func assertSQLiteMCPOAuthPrincipalUpsertWorks(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(
		"INSERT INTO mcp_services (id, tenant_id, name, transport_type) VALUES (?, 1, 'svc', 'http')",
		"svc-migration-1",
	)
	require.NoError(t, err)

	tokenInsertPrefix := "INSERT INTO mcp_oauth_tokens " +
		"(id, tenant_id, user_id, service_id, principal_type, principal_id, access_token) "
	_, err = db.Exec(
		tokenInsertPrefix +
			"VALUES ('tok-1', 1, 'u1', 'svc-migration-1', 'web_user', 'u1', 'token-1')",
	)
	require.NoError(t, err)

	_, err = db.Exec(
		tokenInsertPrefix +
			"VALUES ('tok-2', 1, 'u1', 'svc-migration-1', 'web_user', 'u1', 'token-2') " +
			"ON CONFLICT(tenant_id, principal_type, principal_id, service_id) " +
			"DO UPDATE SET access_token = excluded.access_token",
	)
	require.NoError(t, err)

	var accessToken string
	require.NoError(t, db.QueryRow(
		"SELECT access_token FROM mcp_oauth_tokens "+
			"WHERE tenant_id = 1 AND principal_type = 'web_user' "+
			"AND principal_id = 'u1' AND service_id = 'svc-migration-1'",
	).Scan(&accessToken))
	require.Equal(t, "token-2", accessToken)

	var rowCount int
	require.NoError(t, db.QueryRow(
		"SELECT COUNT(*) FROM mcp_oauth_tokens WHERE tenant_id = 1 AND service_id = 'svc-migration-1'",
	).Scan(&rowCount))
	require.Equal(t, 1, rowCount)
}

func copySQLiteMigrationsV4(t *testing.T, repoRoot string) string {
	t.Helper()
	return copySQLiteMigrationsThrough(t, repoRoot, 4)
}

func copySQLiteMigrationsThrough(t *testing.T, repoRoot string, maxVersion int) string {
	t.Helper()
	dest := t.TempDir()
	srcDir := filepath.Join(repoRoot, "migrations", "sqlite")
	destDir := filepath.Join(dest, "migrations", "sqlite")
	require.NoError(t, os.MkdirAll(destDir, 0o755))

	entries, err := os.ReadDir(srcDir)
	require.NoError(t, err)
	copied := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		var version int
		_, scanErr := fmt.Sscanf(name, "%d_", &version)
		require.NoError(t, scanErr, "sqlite migration filename %s", name)
		if version > maxVersion {
			continue
		}
		data, readErr := os.ReadFile(filepath.Join(srcDir, name))
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(destDir, name), data, 0o600))
		copied++
	}
	require.Greater(t, copied, 0)
	return dest
}

func TestSQLiteSessionKindBackfillAndRollback(t *testing.T) {
	const sessionKindVersion = 65
	repoRoot := sqliteRepoRoot(t)
	dbPath := filepath.Join(t.TempDir(), "session-kind.db")
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
		SQLiteDBPath:  dbPath,
		MigrationsDir: stageSQLiteMigrationsUpTo(t, sessionKindVersion-1),
	}))
	db := openSQLiteDB(t, dbPath)
	configs := []any{
		nil, "invalid JSON", `{"agent_id":"builtin-weknora-assistant"}`, `{}`, `null`, `[]`,
		`{"agent_id":"another-agent"}`, `{"agent_id":`,
	}
	for i, config := range configs {
		_, err := db.Exec("INSERT INTO sessions (id, tenant_id, agent_config) VALUES (?, 1, ?)", fmt.Sprint(i), config)
		require.NoError(t, err)
	}
	require.NoError(t, RunMigrationsWithOptions("sqlite3://unused", MigrationOptions{
		SQLiteDBPath:  dbPath,
		MigrationsDir: stageSQLiteMigrationsUpTo(t, sessionKindVersion),
	}))
	for i := range configs {
		var kind string
		require.NoError(t, db.QueryRow("SELECT kind FROM sessions WHERE id = ?", fmt.Sprint(i)).Scan(&kind))
		if i == 2 {
			require.Equal(t, "assistant", kind)
		} else {
			require.Empty(t, kind)
		}
	}
	require.True(t, sqliteIndexExists(t, db, "idx_sessions_tenant_kind_user_updated"))
	down, err := os.ReadFile(filepath.Join(repoRoot, "migrations", "sqlite", fmt.Sprintf("%06d_session_kind.down.sql", sessionKindVersion)))
	require.NoError(t, err)
	_, err = db.Exec(string(down))
	require.NoError(t, err)
	require.False(t, sqliteColumnExists(t, db, "sessions", "kind"))
	require.False(t, sqliteIndexExists(t, db, "idx_sessions_tenant_kind_user_updated"))
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*) FROM sessions").Scan(&count))
	require.Equal(t, len(configs), count)
}

func TestSQLiteMigrationsUpgradeKnowledgeParseGeneration(t *testing.T) {
	chdirAndRestore(t, sqliteRepoRoot(t))
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "generation.db"))
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://migrations/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	require.NoError(t, m.Migrate(110))
	_, err = db.Exec(`INSERT INTO knowledges(id,tenant_id,knowledge_base_id,type,title,source) VALUES ('doc',1,'kb','file','existing','source')`)
	require.NoError(t, err)
	_, err = db.Exec(`INSERT INTO chunks(id,tenant_id,knowledge_base_id,knowledge_id,content,chunk_index,start_at,end_at)
 VALUES ('chunk',1,'kb','doc','body',0,0,4)`)
	require.NoError(t, err)
	require.NoError(t, m.Steps(1))
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, 111, version)
	require.False(t, dirty)
	const idx = "idx_chunks_tenant_knowledge_parse_generation"
	require.True(t, sqliteIndexExists(t, db, idx))
	const fixture = " FROM knowledges k JOIN chunks c ON k.id=c.knowledge_id WHERE k.title='existing' AND c.content='body'"
	var active, generation int64
	require.NoError(t, db.QueryRow("SELECT k.active_parse_generation,c.parse_generation"+fixture).Scan(&active, &generation))
	require.Zero(t, active)
	require.Zero(t, generation)
	require.NoError(t, m.Steps(-1))
	version, dirty = sqliteMigrationState(t, db)
	require.Equal(t, 110, version)
	require.False(t, dirty)
	require.False(t, sqliteColumnExists(t, db, "knowledges", "active_parse_generation"))
	require.False(t, sqliteColumnExists(t, db, "chunks", "parse_generation"))
	require.False(t, sqliteIndexExists(t, db, idx))
	var count int
	require.NoError(t, db.QueryRow("SELECT COUNT(*)"+fixture).Scan(&count))
	require.Equal(t, 1, count)
}

func TestSQLiteMigrationsUpgradeOctoInboxHotColumns(t *testing.T) {
	chdirAndRestore(t, sqliteRepoRoot(t))
	db := openSQLiteDB(t, filepath.Join(t.TempDir(), "inbox-hot-columns.db"))
	driver, err := sqlite3migrate.WithInstance(db, &sqlite3migrate.Config{})
	require.NoError(t, err)
	m, err := migrate.NewWithDatabaseInstance("file://migrations/sqlite", "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	require.NoError(t, m.Migrate(112))
	_, err = db.Exec(`INSERT INTO octo_message_inbox(channel_id,message_id,tenant_id,input,state)
 VALUES ('ch','msg-legacy',1,'{"MessageID":"msg-legacy"}','processing')`)
	require.NoError(t, err)
	require.NoError(t, m.Steps(1))
	version, dirty := sqliteMigrationState(t, db)
	require.Equal(t, 113, version)
	require.False(t, dirty)
	for _, col := range []string{"progress_seq", "ack_digest", "team_claim_id", "reply_plan_state"} {
		require.True(t, sqliteColumnExists(t, db, "octo_message_inbox", col), col)
	}
	for _, idx := range []string{"idx_octo_inbox_team_claim", "idx_octo_inbox_ack_digest", "idx_octo_inbox_progress_seq"} {
		require.True(t, sqliteIndexExists(t, db, idx), idx)
	}
	var progressSeq int64
	var ackDigest, teamClaimID, replyPlanState string
	require.NoError(t, db.QueryRow(
		`SELECT progress_seq, ack_digest, team_claim_id, reply_plan_state FROM octo_message_inbox WHERE channel_id='ch' AND message_id='msg-legacy'`,
	).Scan(&progressSeq, &ackDigest, &teamClaimID, &replyPlanState))
	require.Zero(t, progressSeq)
	require.Empty(t, ackDigest)
	require.Empty(t, teamClaimID)
	require.Empty(t, replyPlanState)
	require.NoError(t, m.Steps(-1))
	version, dirty = sqliteMigrationState(t, db)
	require.Equal(t, 112, version)
	require.False(t, dirty)
	for _, col := range []string{"progress_seq", "ack_digest", "team_claim_id", "reply_plan_state"} {
		require.False(t, sqliteColumnExists(t, db, "octo_message_inbox", col), col)
	}
	for _, idx := range []string{"idx_octo_inbox_team_claim", "idx_octo_inbox_ack_digest", "idx_octo_inbox_progress_seq"} {
		require.False(t, sqliteIndexExists(t, db, idx), idx)
	}
	var preserved int
	require.NoError(t, db.QueryRow(`SELECT COUNT(*) FROM octo_message_inbox WHERE channel_id='ch' AND message_id='msg-legacy'`).Scan(&preserved))
	require.Equal(t, 1, preserved)
}
