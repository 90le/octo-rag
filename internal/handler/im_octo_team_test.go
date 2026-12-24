package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestOctoTeamChannelEditorRoundTrip(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testHandlerAESKey)
	const tenant = uint64(83)
	t.Run("sqlite", func(t *testing.T) {
		router, svc, db := setupIMHandlerTestEnv(t, tenant, "local-agent")
		require.NoError(t, db.AutoMigrate(&im.ChannelRuntimeEvent{}))
		require.NoError(t, db.Exec(`CREATE TABLE im_channel_sessions (
			id TEXT, tenant_id INTEGER, im_channel_id TEXT, platform TEXT, deleted_at DATETIME)`).Error)
		require.NoError(t, db.Exec(`CREATE TABLE audit_logs (
			tenant_id INTEGER, action TEXT, target_type TEXT, target_id TEXT, target_user_id TEXT, outcome TEXT)`).Error)
		migration, err := os.ReadFile("../../migrations/sqlite/000052_im_channel_web_owners.up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(migration)).Error)
		checkOctoTeamChannelEditor(t, router, svc, db, tenant)
	})
	t.Run("postgres", func(t *testing.T) {
		db := newOctoTeamPostgresFixture(t)
		router, svc, _ := setupIMHandlerWithDB(t, db, tenant, "local-agent")
		checkOctoTeamChannelEditor(t, router, svc, db, tenant)
	})
}

func newOctoTeamPostgresFixture(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("WEKNORA_REPOSITORY_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set WEKNORA_REPOSITORY_TEST_POSTGRES_DSN for the isolated PostgreSQL channel editor test")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		SkipDefaultTransaction: true, Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatal("could not open the disposable PostgreSQL repository test database")
	}
	pool, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	// Everything, including the private schema, rolls back with the test.
	tx := db.Begin()
	require.NoError(t, tx.Error)
	t.Cleanup(func() { require.NoError(t, tx.Rollback().Error) })
	schema := "octo_team_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	require.NoError(t, tx.Exec("CREATE SCHEMA "+schema).Error)
	require.NoError(t, tx.Exec("SET LOCAL search_path TO "+schema).Error)
	// Keep the trigger's UUID helper local, without installing a database
	// extension or adding a shared schema to the fixture's search path.
	require.NoError(t, tx.Exec(`
		CREATE FUNCTION uuid_generate_v4() RETURNS UUID LANGUAGE SQL VOLATILE AS 'SELECT gen_random_uuid()';
		CREATE TABLE im_channels (
			id TEXT PRIMARY KEY, tenant_id BIGINT NOT NULL, agent_id TEXT NOT NULL, platform TEXT NOT NULL,
			name TEXT, enabled BOOLEAN, mode TEXT, output_mode TEXT, locale TEXT, knowledge_base_id TEXT,
			bot_identity TEXT, session_mode TEXT, credentials JSONB NOT NULL,
			created_at TIMESTAMPTZ, updated_at TIMESTAMPTZ, deleted_at TIMESTAMPTZ);
		CREATE TABLE im_channel_sessions (
			id TEXT, tenant_id BIGINT, im_channel_id TEXT, platform TEXT, deleted_at TIMESTAMPTZ);
		CREATE TABLE audit_logs (
			tenant_id BIGINT, action TEXT, target_type TEXT, target_id TEXT, target_user_id TEXT, outcome TEXT);
		CREATE TABLE im_channel_runtime_events (
			channel_id TEXT, tenant_id BIGINT, event_type TEXT, created_at TIMESTAMPTZ);
	`).Error)
	migration, err := os.ReadFile("../../migrations/versioned/000134_im_channel_web_owners.up.sql")
	require.NoError(t, err)
	require.NoError(t, tx.Exec(string(migration)).Error)
	return tx
}

func checkOctoTeamChannelEditor(t *testing.T, router *gin.Engine, svc *im.Service, db *gorm.DB, tenant uint64) {
	t.Helper()
	const list = "/agents/local-agent/im-channels"

	bad := doIMJSONRequest(t, router, http.MethodPost, list, `{
		"platform":"octo","enabled":false,"credentials":{"account_id":"local","bot_uid":"local-bot",
		"collaboration":{"max_concurrency":5}}}`, tenant)
	require.Equal(t, http.StatusBadRequest, bad.Code)
	created := doIMJSONRequest(t, router, http.MethodPost, list, `{
		"platform":"octo","enabled":false,"credentials":{"account_id":"local","bot_uid":"local-bot",
		"collaboration":{"mode":"off","show_names":false,"show_tools":false,"progress_card":false,"allow_admin_stop":false}}}`, tenant)
	require.Equal(t, http.StatusOK, created.Code, created.Body.String())
	assertNoIMSecretLeak(t, created.Body.String())
	var body struct {
		Data im.IMChannelSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(created.Body.Bytes(), &body))
	require.NotEmpty(t, body.Data.ID)
	require.NoError(t, db.Exec(`INSERT INTO im_channel_sessions VALUES ('mapping', ?, ?, 'octo', NULL)`,
		tenant, body.Data.ID).Error)
	require.NoError(t, db.Exec(`INSERT INTO im_channel_web_owners (id,tenant_id,im_channel_id,web_user_id)
		VALUES ('owner', ?, ?, 'user')`, tenant, body.Data.ID).Error)
	initial, err := svc.GetChannelByIDAndTenant(body.Data.ID, tenant)
	require.NoError(t, err)
	require.NotEmpty(t, initial.OwnerIdentityGeneration)
	path := "/im-channels/" + body.Data.ID
	update := func(input string, want int) {
		t.Helper()
		response := doIMJSONRequest(t, router, http.MethodPut, path, input, tenant)
		require.Equal(t, want, response.Code, response.Body.String())
		assertNoIMSecretLeak(t, response.Body.String(), "untrusted", "outside")
	}
	read := func() im.OctoTeamPolicy {
		t.Helper()
		ch, err := svc.GetChannelByIDAndTenant(body.Data.ID, tenant)
		require.NoError(t, err)
		require.False(t, ch.Enabled)
		require.Equal(t, "octo:local-bot", ch.BotIdentity)
		require.Equal(t, initial.OwnerIdentityGeneration, ch.OwnerIdentityGeneration)
		return im.OctoTeamPolicyFor(ch)
	}
	off := im.OctoTeamPolicy{Mode: "off", MaxConcurrency: 4, TimeoutSeconds: 0}
	require.Equal(t, off, read())
	// An editor predating team settings must not opt the channel back in.
	update(`{"credentials":{"account_id":"local","bot_uid":"local-bot"}}`, http.StatusOK)
	require.Equal(t, off, read())
	update(`{"credentials":{"collaboration":{"timeout_seconds":0}}}`, http.StatusOK)
	require.Equal(t, off, read(), "explicit unlimited timeout must preserve the disabled policy")
	update(`{"credentials":{"collaboration":{"mode":"untrusted","members":[{"name":"outside"}]}}}`, http.StatusBadRequest)
	update(`{"credentials":{"collaboration":null}}`, http.StatusBadRequest)
	require.Equal(t, off, read())

	update(`{"credentials":{"collaboration":{"mode":"required","max_concurrency":2,"timeout_seconds":3600}}}`, http.StatusOK)
	on := im.OctoTeamPolicy{Mode: "required", MaxConcurrency: 2, TimeoutSeconds: 3600}
	require.Equal(t, on, read())
	update(`{"credentials":{"account_id":"local","bot_uid":"local-bot","auto_recover_on_kick":false,
		"collaboration":{"show_names":true}}}`, http.StatusOK)
	on.ShowNames = true
	require.Equal(t, on, read())
	var raw []byte
	require.NoError(t, db.Raw("SELECT credentials FROM im_channels WHERE id = ?", body.Data.ID).Row().Scan(&raw))
	var stored struct {
		Team     im.OctoTeamPolicy `json:"collaboration"`
		Recovery *bool             `json:"auto_recover_on_kick"`
	}
	require.NoError(t, json.Unmarshal(raw, &stored))
	require.NotNil(t, stored.Recovery)
	require.False(t, *stored.Recovery)
	require.True(t, strings.HasPrefix(stored.Team.Mode, utils.EncPrefix))
	// Changing DM access along with collaboration still requires the DM preview.
	update(`{"credentials":{"account_id":"local","bot_uid":"local-bot","allowed_dm_uids":["outside"],
		"collaboration":{"mode":"auto"}}}`, http.StatusConflict)
	require.Equal(t, on, read())
	foreign := doIMJSONRequest(t, router, http.MethodPut, path, `{"credentials":{"collaboration":{"mode":"off"}}}`, tenant+1)
	require.Equal(t, http.StatusNotFound, foreign.Code)
	require.Equal(t, on, read())
	var active int64
	require.NoError(t, db.Table("im_channel_sessions").Where("im_channel_id = ? AND deleted_at IS NULL", body.Data.ID).Count(&active).Error)
	require.EqualValues(t, 1, active)
	require.NoError(t, db.Table("im_channel_web_owners").Where("im_channel_id = ? AND deleted_at IS NULL", body.Data.ID).Count(&active).Error)
	require.EqualValues(t, 1, active)

	for _, role := range []types.TenantRole{types.TenantRoleAdmin, types.TenantRoleViewer} {
		request := httptest.NewRequest(http.MethodGet, list, nil)
		ctx := context.WithValue(request.Context(), types.TenantIDContextKey, tenant)
		request = request.WithContext(context.WithValue(ctx, types.TenantRoleContextKey, role))
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		require.Equal(t, http.StatusOK, response.Code)
		assertNoIMSecretLeak(t, response.Body.String())
		if role == types.TenantRoleViewer {
			require.NotContains(t, response.Body.String(), "collaboration")
			continue
		}
		var channels struct {
			Data []struct {
				Public struct {
					Team im.OctoTeamPolicy `json:"collaboration"`
				} `json:"public_config"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &channels))
		require.Len(t, channels.Data, 1)
		require.Equal(t, on, channels.Data[0].Public.Team)
	}
	// Only an actual replacement of the bot must retire the old binding.
	update(`{"credentials":{"account_id":"local","bot_uid":"replacement","collaboration":{"mode":"off"}}}`, http.StatusOK)
	replaced, err := svc.GetChannelByIDAndTenant(body.Data.ID, tenant)
	require.NoError(t, err)
	require.NotEqual(t, initial.OwnerIdentityGeneration, replaced.OwnerIdentityGeneration)
	require.NoError(t, db.Table("im_channel_session_identity_retirements").Where("im_channel_id = ?", body.Data.ID).Count(&active).Error)
	require.EqualValues(t, 1, active)
	require.NoError(t, db.Table("im_channel_web_owners").Where("im_channel_id = ? AND deleted_at IS NULL", body.Data.ID).Count(&active).Error)
	require.Zero(t, active)

	revision := replaced.UpdatedAt.UTC().Format(time.RFC3339Nano)
	conflict := doIMJSONRequest(t, router, http.MethodPut, path, `{
		"expected_revision":"stale",
		"credentials":{"collaboration":{"policy_version":1,"mode":"required","max_concurrency":2,"timeout_seconds":0}}}`, tenant)
	require.Equal(t, http.StatusConflict, conflict.Code)
	explicit := doIMJSONRequest(t, router, http.MethodPut, path, `{
		"expected_revision":"`+revision+`",
		"credentials":{"collaboration":{"policy_version":1,"mode":"required","max_concurrency":2,"timeout_seconds":0}}}`, tenant)
	require.Equal(t, http.StatusOK, explicit.Code, explicit.Body.String())
	updatedChannel, err := svc.GetChannelByIDAndTenant(body.Data.ID, tenant)
	require.NoError(t, err)
	upgraded := im.OctoTeamPolicyFor(updatedChannel)
	require.Equal(t, types.CollaborationPolicyVersion, upgraded.PolicyVersion)
	require.Equal(t, types.CollaborationModeRequired, upgraded.Mode)
	require.Equal(t, 2, upgraded.MaxConcurrency)
	require.Zero(t, upgraded.TimeoutSeconds)
	require.Contains(t, upgraded.PolicyExplicit, types.CollaborationFieldTimeoutSeconds)
	require.Equal(t, 0, updatedChannel.UpdatedAt.Nanosecond()%1000,
		"PostgreSQL/SQLite revisions are returned at microsecond precision")
	newRevision := updatedChannel.UpdatedAt.UTC().Format(time.RFC3339Nano)
	require.NotEqual(t, revision, newRevision)
	// Replaying the prior revision must not overwrite the newer policy.
	staleReplay := doIMJSONRequest(t, router, http.MethodPut, path, `{
		"expected_revision":"`+revision+`",
		"credentials":{"collaboration":{"policy_version":1,"mode":"auto","max_concurrency":3,"timeout_seconds":60}}}`, tenant)
	require.Equal(t, http.StatusConflict, staleReplay.Code)
	afterReplay, err := svc.GetChannelByIDAndTenant(body.Data.ID, tenant)
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeRequired, im.OctoTeamPolicyFor(afterReplay).Mode)
	nextRevision := doIMJSONRequest(t, router, http.MethodPut, path, `{
		"expected_revision":"`+newRevision+`",
		"credentials":{"collaboration":{"mode":"auto","max_concurrency":3,"timeout_seconds":60}}}`, tenant)
	require.Equal(t, http.StatusOK, nextRevision.Code, nextRevision.Body.String())
}
