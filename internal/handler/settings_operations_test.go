package handler

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/datasource"
	"github.com/Tencent/WeKnora/internal/im"
	websearch "github.com/Tencent/WeKnora/internal/infrastructure/web_search"
	"github.com/Tencent/WeKnora/internal/middleware"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func settingsTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "settings.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

func initProviderTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	require.NoError(t, db.AutoMigrate(&types.WebSearchProviderEntity{}))
	require.NoError(t, db.Exec("CREATE TABLE tenants (id INTEGER PRIMARY KEY, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("INSERT INTO tenants (id) VALUES (1), (2)").Error)
}

func settingsRequest(router http.Handler, method, path, body string) *httptest.ResponseRecorder {
	req := withDSCtx(httptest.NewRequest(method, path, strings.NewReader(body)), 1)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	return w
}

func TestSearchProviderPatchPreservesParametersAndDefault(t *testing.T) {
	utils.SetSSRFWhitelistFromRaw("127.0.0.1")
	t.Cleanup(utils.ResetSSRFWhitelistForTest)
	db := settingsTestDB(t)
	initProviderTables(t, db)
	repo := repository.NewWebSearchProviderRepository(db)
	svc := service.NewWebSearchProviderService(repo)
	ctx := context.Background()
	original := &types.WebSearchProviderEntity{
		ID:          "search",
		TenantID:    1,
		Name:        "Search",
		Description: "Old",
		Provider:    types.WebSearchProviderTypeDuckDuckGo,
		IsDefault:   true,
		Parameters: types.WebSearchProviderParameters{
			APIKey:      "secret",
			EngineID:    "engine",
			BaseURL:     "https://example.org",
			ProxyURL:    "http://127.0.0.1:3128",
			ExtraConfig: map[string]string{"locale": "zh"},
		},
	}
	require.NoError(t, repo.Create(ctx, original))
	registry := websearch.NewRegistry()
	registry.Add(websearch.Spec{
		Type: "duckduckgo",
		Search: func(params types.WebSearchProviderParameters) (interfaces.WebSearcher, error) {
			return nil, fmt.Errorf("upstream echoed credential: %s", params.APIKey)
		},
	})
	h := NewWebSearchProviderHandler(repo, svc, registry)
	router := gin.New()
	router.Use(
		middleware.ErrorHandler(),
		func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)); c.Next() },
	)
	router.PATCH("/providers/:id", h.PatchProvider)
	router.POST("/providers/:id/test", h.TestProviderByID)
	tested := settingsRequest(router, "POST", "/providers/search/test", "")
	require.Equal(t, 200, tested.Code)
	require.Contains(t, tested.Body.String(), `"success":false`)
	require.NotContains(t, tested.Body.String(), "secret")
	for _, body := range []string{`{"name":"Renamed"}`, `{"description":"","is_default":false}`} {
		response := settingsRequest(router, "PATCH", "/providers/search", body)
		require.Equal(t, 200, response.Code, response.Body.String())
		require.NotContains(t, response.Body.String(), "secret")
	}
	saved, err := repo.GetByID(ctx, 1, "search")
	require.NoError(t, err)
	require.Equal(t, "Renamed", saved.Name)
	require.Empty(t, saved.Description)
	require.False(t, saved.IsDefault)
	require.Equal(t, original.Parameters, saved.Parameters)
	for _, body := range []string{`{}`, `{"name":" "}`} {
		require.Equal(t, 400, settingsRequest(router, "PATCH", "/providers/search", body).Code)
	}
	foreign := *original
	foreign.ID = "foreign"
	foreign.TenantID = 2
	require.NoError(t, repo.Create(ctx, &foreign))
	require.Equal(t, 404, settingsRequest(router, "PATCH", "/providers/foreign", `{"is_default":true}`).Code)
	// Validation must finish before a default is cleared.
	require.NoError(t, repo.Update(ctx, original))
	invalid := &types.WebSearchProviderEntity{
		ID:       "invalid",
		TenantID: 1,
		Name:     "Missing key",
		Provider: types.WebSearchProviderTypeGoogle,
	}
	require.NoError(t, repo.Create(ctx, invalid))
	require.Equal(t, 400, settingsRequest(router, "PATCH", "/providers/invalid", `{"is_default":true}`).Code)
	current, err := repo.GetDefault(ctx, 1)
	require.NoError(t, err)
	require.Equal(t, "search", current.ID)
}

func TestDataSourceSyncPatchPersistsFalseAndManualSchedule(t *testing.T) {
	db := settingsTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}))
	repo := repository.NewDataSourceRepository(db)
	scheduler := datasource.NewScheduler(repo, nil, nil)
	kb := &stubKBServiceForDS{getByID: func(context.Context, string) (*types.KnowledgeBase, error) {
		return &types.KnowledgeBase{ID: "kb", TenantID: 1}, nil
	}}
	svc := service.NewDataSourceService(repo, nil, nil, kb, nil, nil, scheduler, nil, nil, nil, nil)
	original := &types.DataSource{
		ID:               "ds",
		TenantID:         1,
		KnowledgeBaseID:  "kb",
		Name:             "Docs",
		Type:             "test-source",
		Status:           types.DataSourceStatusPaused,
		SyncSchedule:     "0 0 * * * *",
		SyncMode:         "incremental",
		ConflictStrategy: "overwrite",
		SyncDeletions:    true,
		Config: types.JSON(`{
  "type": "test-source",
  "credentials": {
    "auth_headers": "saved-secret"
  },
  "resource_ids": [
    "old"
  ],
  "settings": {
    "path": "docs",
    "nested": {
      "keep": true
    }
  }
}`),
	}
	require.NoError(t, repo.Create(context.Background(), original))
	h := NewDataSourceHandler(svc, kb)
	router := newDataSourceTestRouter(h)
	router.PATCH("/datasource/:id/sync-settings", h.PatchSyncSettings)
	response := settingsRequest(
		router,
		"PATCH",
		"/datasource/ds/sync-settings",
		`{"sync_schedule":"","sync_deletions":false}`,
	)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.NotContains(t, response.Body.String(), "saved-secret")
	saved, err := repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.Empty(t, saved.SyncSchedule)
	require.False(t, saved.SyncDeletions)
	require.Equal(t, types.DataSourceStatusPaused, saved.Status)
	require.Equal(t, original.Name, saved.Name)
	require.JSONEq(t, string(original.Config), string(saved.Config))
	require.Zero(t, scheduler.EntryCount(), "patch must not resume a paused source")
	for _, body := range []string{
		`{}`,
		`{"sync_schedule":"0 9 * * *"}`,
		`{"sync_mode":"bad"}`,
		`{"conflict_strategy":"bad"}`,
		`{"resource_ids":[]}`,
		`{"resource_ids":["x","x"]}`,
	} {
		response = settingsRequest(router, "PATCH", "/datasource/ds/sync-settings", body)
		require.Equal(t, 400, response.Code, response.Body.String())
	}
	saved, err = repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.Empty(t, saved.SyncSchedule)
	response = settingsRequest(router, "PATCH", "/datasource/ds/sync-settings", `{
  "sync_schedule": "CRON_TZ=Asia/Shanghai 0 0 9 * * *",
  "sync_mode": "full",
  "conflict_strategy": "skip"
}`)
	require.Equal(t, 200, response.Code, response.Body.String())
	saved, err = repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.Equal(t, "CRON_TZ=Asia/Shanghai 0 0 9 * * *", saved.SyncSchedule)
	require.Equal(t, "full", saved.SyncMode)
	require.Equal(t, "skip", saved.ConflictStrategy)
	require.False(t, saved.SyncDeletions)
}

func TestResourceSelectionPatchKeepsConnectorSettings(t *testing.T) {
	original := &types.DataSource{Config: types.JSON(`{
  "type": "test-source",
  "credentials": {
    "token": "secret"
  },
  "resource_ids": [
    "old"
  ],
  "settings": {
    "deep": {
      "keep": true
    }
  }
}`)}
	var patch PatchDataSourceSyncRequest
	require.NoError(t, json.Unmarshal([]byte(`{"resource_ids":["a","b"]}`), &patch))
	updated, err := patch.apply(original)
	require.NoError(t, err)
	require.JSONEq(
		t,
		`{"type":"test-source","resource_ids":["a","b"],"settings":{"deep":{"keep":true}}}`,
		string(updated.Config),
	)
	require.Contains(t, string(original.Config), "secret", "input must not be mutated")
	// The service merges the stored credential instead of accepting one from this patch.
}

type searchBindingRepo struct {
	interfaces.WebSearchProviderRepository
	tenant uint64
}

func (r *searchBindingRepo) GetByID(
	_ context.Context,
	tenant uint64,
	id string,
) (*types.WebSearchProviderEntity, error) {
	r.tenant = tenant
	if id == "known" {
		return &types.WebSearchProviderEntity{ID: id, TenantID: tenant}, nil
	}
	return nil, nil
}

func TestAgentSearchBindingPatch(t *testing.T) {
	repo := &searchBindingRepo{}
	agent := patchTestAgent()
	agent.Config.WebSearchEnabled = false
	backing := &agentAvatarRepository{agent: agent}
	response := servePatchWith(
		t,
		backing,
		`{"web_search_provider_id":"known"}`,
		&CustomAgentHandler{webSearchProviders: repo},
	)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Equal(t, uint64(1), repo.tenant)
	require.Equal(t, "known", backing.agent.Config.WebSearchProviderID)
	require.False(t, backing.agent.Config.WebSearchEnabled)
	response = servePatchWith(
		t,
		backing,
		`{"web_search_provider_id":"foreign"}`,
		&CustomAgentHandler{webSearchProviders: repo},
	)
	require.Equal(t, 400, response.Code, response.Body.String())
	require.Equal(t, "known", backing.agent.Config.WebSearchProviderID)
	response = servePatchWith(
		t,
		backing,
		`{"web_search_provider_id":"","web_search_enabled":true}`,
		&CustomAgentHandler{webSearchProviders: repo},
	)
	require.Equal(t, 200, response.Code, response.Body.String())
	require.Empty(t, backing.agent.Config.WebSearchProviderID)
	require.True(t, backing.agent.Config.WebSearchEnabled)
}

// Interleave a credential rotation after the handler's read, before its write.
type rotatingSearchProviderRepo struct {
	interfaces.WebSearchProviderRepository
	rotated bool
}

func (r *rotatingSearchProviderRepo) GetByID(
	ctx context.Context,
	tenant uint64,
	id string,
) (*types.WebSearchProviderEntity, error) {
	provider, err := r.WebSearchProviderRepository.GetByID(ctx, tenant, id)
	if err == nil && provider != nil && !r.rotated {
		r.rotated = true
		rotated := *provider
		rotated.Parameters.APIKey = "rotated-secret"
		rotated.Description = "Concurrent description"
		if err := r.Update(ctx, &rotated); err != nil {
			return nil, err
		}
	}
	return provider, err
}

func TestSearchProviderPatchDoesNotUndoCredentialRotation(t *testing.T) {
	db := settingsTestDB(t)
	initProviderTables(t, db)
	base := repository.NewWebSearchProviderRepository(db)
	original := &types.WebSearchProviderEntity{
		ID:         "search",
		TenantID:   1,
		Name:       "Before",
		Provider:   types.WebSearchProviderTypeDuckDuckGo,
		Parameters: types.WebSearchProviderParameters{APIKey: "old-secret"},
	}
	require.NoError(t, base.Create(context.Background(), original))
	repo := &rotatingSearchProviderRepo{WebSearchProviderRepository: base}
	h := NewWebSearchProviderHandler(repo, service.NewWebSearchProviderService(repo), nil)
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)); c.Next() })
	router.PATCH("/providers/:id", h.PatchProvider)
	response := settingsRequest(router, "PATCH", "/providers/search", `{"name":"After"}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	saved, err := base.GetByID(context.Background(), 1, "search")
	require.NoError(t, err)
	require.Equal(t, "After", saved.Name)
	require.Equal(t, "rotated-secret", saved.Parameters.APIKey)
	require.Equal(t, "Concurrent description", saved.Description)
}

type interleavedDataSourceService struct {
	interfaces.DataSourceService
	afterRead func()
}

func (s *interleavedDataSourceService) GetDataSource(ctx context.Context, id string) (*types.DataSource, error) {
	ds, err := s.DataSourceService.GetDataSource(ctx, id)
	if err == nil && s.afterRead != nil {
		s.afterRead()
		s.afterRead = nil
	}
	return ds, err
}

func TestDataSourceSyncPatchPreservesConcurrentPauseAndProgress(t *testing.T) {
	db := settingsTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}))
	repo := repository.NewDataSourceRepository(db)
	scheduler := datasource.NewScheduler(repo, nil, nil)
	kb := &stubKBServiceForDS{getByID: func(context.Context, string) (*types.KnowledgeBase, error) {
		return &types.KnowledgeBase{ID: "kb", TenantID: 1}, nil
	}}
	original := &types.DataSource{
		ID: "ds", TenantID: 1, KnowledgeBaseID: "kb", Name: "Docs", Type: "test-source",
		Status: types.DataSourceStatusActive, SyncSchedule: "0 0 * * * *", SyncMode: "incremental",
		Config:         types.JSON(`{"type":"test-source","settings":{"path":"docs"}}`),
		LastSyncCursor: types.JSON(`{"position":"old"}`),
	}
	require.NoError(t, repo.Create(context.Background(), original))
	base := service.NewDataSourceService(repo, nil, nil, kb, nil, nil, scheduler, nil, nil, nil, nil)
	svc := &interleavedDataSourceService{DataSourceService: base, afterRead: func() {
		require.NoError(t, db.Model(&types.DataSource{}).Where("id = ?", "ds").Updates(map[string]any{
			"status": types.DataSourceStatusPaused, "last_sync_cursor": types.JSON(`{"position":"new"}`),
			"sync_schedule": "",
		}).Error)
	}}
	h := NewDataSourceHandler(svc, kb)
	router := newDataSourceTestRouter(h)
	router.PATCH("/datasource/:id/sync-settings", h.PatchSyncSettings)
	response := settingsRequest(router, "PATCH", "/datasource/ds/sync-settings", `{"sync_mode":"full"}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	saved, err := repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.Equal(t, "full", saved.SyncMode)
	require.Empty(t, saved.SyncSchedule)
	require.Equal(t, types.DataSourceStatusPaused, saved.Status)
	require.JSONEq(t, `{"position":"new"}`, string(saved.LastSyncCursor))
	require.Zero(t, scheduler.EntryCount())
}

func TestDataSourceResourcePatchRejectsConcurrentConfigChange(t *testing.T) {
	db := settingsTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}))
	repo := repository.NewDataSourceRepository(db)
	scheduler := datasource.NewScheduler(repo, nil, nil)
	kb := &stubKBServiceForDS{getByID: func(context.Context, string) (*types.KnowledgeBase, error) {
		return &types.KnowledgeBase{ID: "kb", TenantID: 1}, nil
	}}
	original := &types.DataSource{
		ID: "ds", TenantID: 1, KnowledgeBaseID: "kb", Type: "test-source",
		Status: types.DataSourceStatusPaused,
		Config: types.JSON(`{"type":"test-source","resource_ids":["old"],"settings":{"version":"old"}}`),
	}
	require.NoError(t, repo.Create(context.Background(), original))
	base := service.NewDataSourceService(repo, nil, nil, kb, nil, nil, scheduler, nil, nil, nil, nil)
	newConfig := types.JSON(`{"type":"test-source","resource_ids":["other"],"settings":{"version":"new"}}`)
	svc := &interleavedDataSourceService{DataSourceService: base, afterRead: func() {
		require.NoError(t, db.Model(&types.DataSource{}).Where("id = ?", "ds").Update("config", newConfig).Error)
	}}
	router := newDataSourceTestRouter(NewDataSourceHandler(svc, kb))
	h := NewDataSourceHandler(svc, kb)
	router.PATCH("/datasource/:id/sync-settings", h.PatchSyncSettings)
	response := settingsRequest(router, "PATCH", "/datasource/ds/sync-settings", `{"resource_ids":["requested"]}`)
	require.Equal(t, http.StatusConflict, response.Code, response.Body.String())
	saved, err := repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.JSONEq(t, string(newConfig), string(saved.Config))
	// A fresh retry updates the selection and keeps the latest connector settings.
	response = settingsRequest(router, "PATCH", "/datasource/ds/sync-settings", `{"resource_ids":["requested"]}`)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	saved, err = repo.FindByID(context.Background(), "ds")
	require.NoError(t, err)
	require.JSONEq(
		t,
		`{"type":"test-source","credentials":null,"resource_ids":["requested"],"settings":{"version":"new"}}`,
		string(saved.Config),
	)
}

func TestSearchProviderPatchRollsBackDefaultWhenTargetDisappears(t *testing.T) {
	db := settingsTestDB(t)
	initProviderTables(t, db)
	repo := repository.NewWebSearchProviderRepository(db)
	ctx := context.Background()
	original := &types.WebSearchProviderEntity{ID: "current", TenantID: 1, Name: "Current", IsDefault: true}
	require.NoError(t, repo.Create(ctx, original))
	err := repo.PatchSettings(
		ctx,
		&types.WebSearchProviderEntity{ID: "deleted", TenantID: 1, IsDefault: true},
		[]string{"is_default"},
	)
	require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	current, err := repo.GetDefault(ctx, 1)
	require.NoError(t, err)
	require.NotNil(t, current)
	require.Equal(t, "current", current.ID)
}

func TestRetiredIMChannelsRemainDeletable(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testHandlerAESKey)
	router, svc, db := setupIMHandlerTestEnv(t, 1, "agent")
	router.DELETE("/im-channels/:id", NewIMHandler(svc).DeleteIMChannel)
	const list = "/agents/agent/im-channels"
	platforms := []string{"dingtalk", "mattermost", "qqbot", "slack", "telegram", "wechat", "yunzhijia"}
	for _, platform := range platforms {
		require.NoError(t, db.Exec(
			"INSERT INTO im_channels (id, tenant_id, agent_id, platform, enabled) VALUES (?, 1, 'agent', ?, 1)",
			platform, platform).Error)
	}
	require.NoError(t, svc.LoadAndStartChannels())
	response := settingsRequest(router, "GET", list, "")
	require.Equal(t, http.StatusOK, response.Code)
	for _, platform := range platforms {
		require.Contains(t, response.Body.String(), platform)
		url := "/im-channels/" + platform
		for _, r := range []*httptest.ResponseRecorder{
			settingsRequest(router, "POST", list, fmt.Sprintf(`{"platform":%q}`, platform)),
			settingsRequest(router, "PUT", url, `{"enabled":true}`),
			settingsRequest(router, "POST", url+"/toggle", ""),
		} {
			require.Equal(t, http.StatusBadRequest, r.Code, r.Body.String())
			require.Contains(t, r.Body.String(), "unsupported")
		}
		require.Equal(t, http.StatusOK, settingsRequest(router, "DELETE", url, "").Code)
		_, err := svc.GetChannelByIDAndTenant(platform, 1)
		require.ErrorIs(t, err, gorm.ErrRecordNotFound)
	}
}

func TestRetiredSourcesRemainDeletable(t *testing.T) {
	db := settingsTestDB(t)
	require.NoError(t, db.AutoMigrate(&types.DataSource{}, &types.SyncLog{}))
	repo := repository.NewDataSourceRepository(db)
	logs := repository.NewSyncLogRepository(db)
	scheduler := service.NewDataSourceScheduler(repo, logs, nil)
	kb := &stubKBServiceForDS{getByID: func(context.Context, string) (*types.KnowledgeBase, error) {
		return &types.KnowledgeBase{ID: "kb", TenantID: 1}, nil
	}}
	svc := service.NewDataSourceService(repo, logs, nil, kb, nil,
		datasource.NewConnectorRegistry(), scheduler, nil, nil, nil, nil)
	h := NewDataSourceHandler(svc, kb)
	router := newDataSourceTestRouter(h)
	router.POST("/datasource", h.CreateDataSource)
	router.GET("/datasource", h.ListDataSources)
	router.PUT("/datasource/:id", h.UpdateDataSource)
	router.POST("/datasource/:id/sync", h.ManualSync)
	router.POST("/datasource/:id/resume", h.ResumeDataSource)
	credentials := NewDataSourceCredentialsHandler(svc, kb)
	router.PUT("/datasource/:id/credentials", credentials.Put)
	router.DELETE("/datasource/:id/credentials/:field", credentials.DeleteField)
	router.POST("/datasource/:id/validate", h.ValidateConnection)
	router.POST("/datasource/validate-credentials", h.ValidateCredentials)
	router.DELETE("/datasource/:id", h.DeleteDataSource)
	sources := []string{
		"feishu", "feishu_drive", "lark", "lark_drive", "dingtalk", "confluence", "nextcloud",
		"ima", "yuque", "rss", "seafile", "notion", "gitlab",
	}
	ctx := context.Background()
	for _, kind := range sources {
		config, err := (&types.DataSourceConfig{
			Type: kind, Credentials: map[string]interface{}{"token": "legacy-secret"},
			Settings: map[string]interface{}{"keep": "value"}, ResourceIDs: []string{"saved"},
		}).ToJSON()
		require.NoError(t, err)
		require.NoError(t, repo.Create(ctx, &types.DataSource{
			ID: kind, Type: kind, TenantID: 1, KnowledgeBaseID: "kb",
			Status: types.DataSourceStatusActive, SyncSchedule: "0 0 0 * * *", Config: config,
		}))
	}
	require.NoError(t, repo.Create(ctx, &types.DataSource{
		ID: "active-github", Type: "github", TenantID: 1, KnowledgeBaseID: "kb",
		Status: types.DataSourceStatusActive, SyncSchedule: "0 0 0 1 1 *", Config: types.JSON(`{}`),
	}))
	require.NoError(t, scheduler.Start(ctx))
	t.Cleanup(scheduler.Stop)
	require.Equal(t, 1, scheduler.EntryCount(), "only GitHub should be scheduled")
	response := settingsRequest(router, "GET", "/datasource?kb_id=kb", "")
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	for _, kind := range sources {
		require.Contains(t, response.Body.String(), kind)
		url := "/datasource/" + kind
		_, err := svc.ManualSync(ctx, kind)
		require.ErrorIs(t, err, types.ErrUnsupportedDataSourceType)
		for _, r := range []*httptest.ResponseRecorder{
			settingsRequest(router, "POST", "/datasource", fmt.Sprintf(`{"knowledge_base_id":"kb","type":%q}`, kind)),
			settingsRequest(router, "PUT", url, `{"type":"github"}`),
			settingsRequest(router, "PUT", url+"/credentials", `{"credentials":{"token":"new-secret"}}`),
			settingsRequest(router, "POST", url+"/sync", ""),
			settingsRequest(router, "POST", url+"/resume", ""),
			settingsRequest(router, "POST", url+"/validate", ""),
			settingsRequest(router, "POST", "/datasource/validate-credentials",
				fmt.Sprintf(`{"type":%q,"credentials":{"token":"private"}}`, kind)),
		} {
			require.Equal(t, http.StatusBadRequest, r.Code, r.Body.String())
			require.JSONEq(t, `{"error":"unsupported data source type"}`, r.Body.String())
		}
		_, err = svc.UpdateDataSourceCredentials(ctx, kind, map[string]interface{}{"token": "new-secret"})
		require.ErrorIs(t, err, types.ErrUnsupportedDataSourceType)
		saved, err := repo.FindByID(ctx, kind)
		require.NoError(t, err)
		cfg, err := saved.ParseConfig()
		require.NoError(t, err)
		require.Equal(t, "legacy-secret", cfg.Credentials["token"])
		for range 2 {
			wipe := settingsRequest(router, "DELETE", url+"/credentials/credentials", "")
			require.Equal(t, http.StatusNoContent, wipe.Code, wipe.Body.String())
			saved, err = repo.FindByID(ctx, kind)
			require.NoError(t, err)
			var stored types.DataSourceConfig
			require.NoError(t, json.Unmarshal(saved.Config, &stored))
			require.Nil(t, stored.Credentials)
			require.Equal(t, "value", stored.Settings["keep"])
			require.Equal(t, []string{"saved"}, stored.ResourceIDs)
		}
		require.Equal(t, http.StatusNoContent, settingsRequest(router, "DELETE", url, "").Code)
		_, err = repo.FindByID(ctx, kind)
		require.ErrorIs(t, err, datasource.ErrDataSourceNotFound)
	}
}

func TestRetiredIMCallbackRejectsBeforeAdapterStartup(t *testing.T) {
	router, svc, db := setupIMHandlerTestEnv(t, 1, "agent")
	router.POST("/callback/:channel_id", NewIMHandler(svc).IMCallback)
	require.NoError(t, db.Exec(
		"INSERT INTO im_channels (id, tenant_id, agent_id, platform, enabled) VALUES ('legacy',1,'agent','slack',1)",
	).Error)
	started := false
	svc.RegisterAdapterFactory("slack", func(context.Context, *im.IMChannel, func(context.Context, *im.IncomingMessage) error) (im.Adapter, context.CancelFunc, error) {
		started = true
		return nil, nil, fmt.Errorf("unexpected startup")
	})
	response := settingsRequest(router, "POST", "/callback/legacy", "{}")
	require.Equal(t, http.StatusForbidden, response.Code, response.Body.String())
	require.JSONEq(t, `{"error":"channel platform is no longer supported"}`, response.Body.String())
	require.False(t, started)
	require.Equal(t, http.StatusNotFound, settingsRequest(router, "POST", "/callback/missing", "{}").Code)
}
