package handler

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type stubStorageBindingKnowledgeService struct {
	interfaces.KnowledgeService
	total int64
	calls int
}

func (s *stubStorageBindingKnowledgeService) ListPagedKnowledgeByKnowledgeBaseID(
	_ context.Context, _ string, page *types.Pagination, _ types.KnowledgeListFilter,
) (*types.PageResult, error) {
	s.calls++
	return types.NewPageResult(s.total, page, []*types.Knowledge{}), nil
}

// SetKBModelConfig sends only model IDs. Saving it must not pin a default
// provider or overwrite the backend projection on an existing knowledge base.
//
//nolint:staticcheck // Compatibility coverage deliberately exercises deprecated COS fields.
func TestUpdateKBConfigPreservesOmittedStorage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	t.Setenv("STORAGE_ALLOW_LIST", "local")
	cases := []struct {
		name      string
		provider  *types.StorageProviderConfig
		legacy    types.StorageConfig
		backendID string
		fields    string
	}{
		{name: "legacy provider", provider: &types.StorageProviderConfig{Provider: "oss"}},
		{name: "concrete backend", provider: &types.StorageProviderConfig{Provider: "oss"}, backendID: "backend-oss"},
		{
			name: "explicit empty fields", provider: &types.StorageProviderConfig{Provider: "oss"},
			fields: `,"storageProvider":"","storageBackendId":""`,
		},
		{
			name: "whitespace fields", provider: &types.StorageProviderConfig{Provider: "oss"},
			fields: `,"storageProvider":"  ","storageBackendId":"  "`,
		},
		{name: "unchanged retired instance", provider: &types.StorageProviderConfig{Provider: "oss"}, backendID: "old", fields: `,"storageBackendId":" old ","storageProvider":" OSS "`},
		{name: "unchanged retired instance ID alone", provider: &types.StorageProviderConfig{Provider: "cos"}, backendID: "old", fields: `,"storageBackendId":"old"`},
		{name: "unchanged retired provider", provider: &types.StorageProviderConfig{Provider: "oss"}, fields: `,"storageProvider":" OSS "`},
		{name: "tenant default remains unpinned"},
		{name: "legacy cos config", legacy: types.StorageConfig{Provider: "cos", BucketName: "existing-bucket"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			kb := &types.KnowledgeBase{
				ID: "kb-1", TenantID: 7, SummaryModelID: "m-old",
				StorageProviderConfig: tc.provider, StorageConfig: tc.legacy,
			}
			if tc.backendID != "" {
				kb.StorageBackendID = &tc.backendID
			}
			before, err := json.Marshal(kb.StorageProviderConfig)
			require.NoError(t, err)
			provider := kb.GetStorageProvider()
			repo := &stubInitializationKBRepo{}
			knowledge := &stubStorageBindingKnowledgeService{total: 3}
			models := &stubTenantStampModelService{getModelByID: func(context.Context, string) (*types.Model, error) {
				return &types.Model{ID: "m-new", TenantID: 7}, nil
			}}
			h := &InitializationHandler{
				kbService: &stubInitializationKBService{kb: kb}, kbRepository: repo,
				modelService: models, knowledgeService: knowledge,
			}
			recorder := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(recorder)
			c.Params = gin.Params{{Key: "kbId", Value: kb.ID}}
			req := httptest.NewRequest(http.MethodPut, "/api/v1/initialization/config/kb-1",
				strings.NewReader(`{"llmModelId":"m-new"`+tc.fields+`}`))
			req.Header.Set("Content-Type", "application/json")
			c.Request = req.WithContext(types.WithCaller(req.Context(), types.Caller{
				TenantID: 7, UserID: "owner", Role: types.TenantRoleOwner,
			}))

			h.UpdateKBConfig(c)

			require.Empty(t, c.Errors)
			require.Equal(t, http.StatusOK, recorder.Code)
			require.NotNil(t, repo.updated)
			require.Equal(t, "m-new", repo.updated.SummaryModelID)
			after, err := json.Marshal(repo.updated.StorageProviderConfig)
			require.NoError(t, err)
			require.Equal(t, string(before), string(after), "model-only updates must preserve the stored projection")
			require.Equal(t, provider, repo.updated.GetStorageProvider())
			require.Equal(t, tc.legacy, repo.updated.StorageConfig)
			if tc.backendID == "" {
				require.Nil(t, repo.updated.StorageBackendID)
			} else {
				require.Equal(t, tc.backendID, *repo.updated.StorageBackendID)
			}
			require.Zero(t, knowledge.calls, "omitted storage must not enter the migration check")
		})
	}
}

type stubStorageBindingResolver struct {
	interfaces.StorageBackendResolver
	backend *types.StorageBackend
	err     error
	calls   int
}

func (s *stubStorageBindingResolver) ResolveBackend(
	_ context.Context, _ *types.Tenant, _, _ string,
) (*types.StorageBackend, error) {
	s.calls++
	return s.backend, s.err
}

func TestApplyKBStorageBindingExplicitRequests(t *testing.T) {
	cases := []struct {
		name         string
		request      KBModelConfigRequest
		allowed      string
		backend      *types.StorageBackend
		resolveErr   error
		oldBackend   string
		fileCount    int64
		wantProvider string
		wantBackend  string
		wantError    bool
	}{
		{
			name: "explicit local", request: KBModelConfigRequest{StorageProvider: "local"},
			allowed: "local", wantProvider: "local",
		},
		{
			name: "normalized provider", request: KBModelConfigRequest{StorageProvider: " S3 "},
			allowed: "s3", wantProvider: "s3",
		},
		{
			name: "provider disallowed", request: KBModelConfigRequest{StorageProvider: "cos"},
			allowed: "local", wantError: true,
		},
		{
			name: "switch to retired backend", request: KBModelConfigRequest{StorageBackendID: "new"}, allowed: "oss,local",
			backend: &types.StorageBackend{ID: "new", Provider: "oss"}, oldBackend: "old", wantError: true,
		},
		{
			name: "retired provider even when listed", request: KBModelConfigRequest{StorageProvider: "minio"}, allowed: "minio", wantError: true,
		},
		{
			name: "provider change with files", request: KBModelConfigRequest{StorageProvider: "s3"}, allowed: "s3", fileCount: 1, wantError: true,
		},
		{
			name: "backend added with files", request: KBModelConfigRequest{StorageBackendID: "new"}, allowed: "s3", backend: &types.StorageBackend{ID: "new", Provider: "s3"}, fileCount: 1, wantError: true,
		},
		{
			name: "mismatched provider", request: KBModelConfigRequest{StorageBackendID: "old", StorageProvider: "cos"}, oldBackend: "old", allowed: "s3", backend: &types.StorageBackend{ID: "old", Provider: "s3"}, wantError: true,
		},
		{
			name: "backend only", request: KBModelConfigRequest{StorageBackendID: "backend-new"}, allowed: "s3",
			backend:      &types.StorageBackend{ID: "backend-new", Provider: "s3"},
			wantProvider: "s3", wantBackend: "backend-new",
		},
		{
			name: "backend unavailable", request: KBModelConfigRequest{StorageBackendID: "backend-new"},
			allowed:    "local",
			resolveErr: stderrors.New("unavailable"), wantError: true,
		},
		{
			name: "backend migration with files", request: KBModelConfigRequest{StorageBackendID: "backend-new"},
			allowed: "s3", backend: &types.StorageBackend{ID: "backend-new", Provider: "s3"},
			oldBackend: "backend-old", fileCount: 1, wantError: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STORAGE_ALLOW_LIST", tc.allowed)
			kb := &types.KnowledgeBase{ID: "kb-1", StorageProviderConfig: &types.StorageProviderConfig{Provider: "oss"}}
			if tc.oldBackend != "" {
				kb.StorageBackendID = &tc.oldBackend
			}
			resolver := &stubStorageBindingResolver{backend: tc.backend, err: tc.resolveErr}
			h := &InitializationHandler{
				storageResolver: resolver, knowledgeService: &stubStorageBindingKnowledgeService{total: tc.fileCount},
			}
			err := h.applyKBStorageBinding(context.Background(), kb, kb.ID, &tc.request)
			if tc.wantError {
				var appErr *apperrors.AppError
				require.ErrorAs(t, err, &appErr)
				require.Equal(t, http.StatusBadRequest, appErr.HTTPCode)
				require.Equal(t, "oss", kb.GetStorageProvider())
				if tc.oldBackend == "" {
					require.Nil(t, kb.StorageBackendID)
				} else {
					require.Equal(t, tc.oldBackend, *kb.StorageBackendID)
				}
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.wantProvider, kb.GetStorageProvider())
			if tc.wantBackend != "" {
				require.Equal(t, tc.wantBackend, *kb.StorageBackendID)
				require.Equal(t, 1, resolver.calls)
			} else {
				require.Zero(t, resolver.calls)
			}
		})
	}
}

func TestValidateMultimodalStorageProvider(t *testing.T) {
	for _, provider := range []string{"local", " S3 ", "", "cos", "minio", "tos", "ks3", "oss", "obs", "unknown"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("STORAGE_ALLOW_LIST", "")
			req := &InitializationRequest{}
			require.NoError(t, json.Unmarshal([]byte(`{"multimodal":{"enabled":true,"vlm":{"modelName":"vlm","baseUrl":"https://vlm.example"}}}`), req))
			req.Multimodal.StorageType = provider
			err := new(InitializationHandler).validateMultimodalConfig(t.Context(), req)
			switch provider {
			case "local", " S3 ", "":
				require.NoError(t, err)
				require.Equal(t, strings.ToLower(strings.TrimSpace(provider)), req.Multimodal.StorageType)
				if provider != " S3 " {
					return
				}
				t.Setenv("STORAGE_ALLOW_LIST", "local")
				err = new(InitializationHandler).validateMultimodalConfig(t.Context(), req)
			}
			var appErr *apperrors.AppError
			require.ErrorAs(t, err, &appErr)
			require.Equal(t, http.StatusBadRequest, appErr.HTTPCode)
			require.ErrorContains(t, err, "unsupported or disabled")
		})
	}
}

func TestInitializeByKBRejectsRetiredStorageBeforeModelWrites(t *testing.T) {
	for _, provider := range []string{"cos", "minio"} {
		t.Run(provider, func(t *testing.T) {
			t.Setenv("STORAGE_ALLOW_LIST", provider)
			kb := &types.KnowledgeBase{ID: "kb-1", TenantID: 7}
			repo := &stubInitializationKBRepo{}
			handler := &InitializationHandler{kbService: &stubInitializationKBService{kb: kb}, kbRepository: repo}
			req := newTenantStampRequest()
			req.LLM.BaseURL = ""
			req.Embedding.BaseURL = ""
			req.DocumentSplitting.ChunkSize = 512
			req.DocumentSplitting.Separators = []string{"\n"}
			req.Multimodal.Enabled = true
			req.Multimodal.StorageType = provider
			body, err := json.Marshal(req)
			require.NoError(t, err)
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/initialization/initialize/kb-1", strings.NewReader(string(body)))
			c.Request.Header.Set("Content-Type", "application/json")
			c.Request = c.Request.WithContext(types.WithCaller(c.Request.Context(), types.Caller{TenantID: 7, UserID: "owner", Role: types.TenantRoleOwner}))
			c.Params = gin.Params{{Key: "kbId", Value: kb.ID}}
			handler.InitializeByKB(c)
			require.Len(t, c.Errors, 1)
			var appErr *apperrors.AppError
			require.ErrorAs(t, c.Errors[0].Err, &appErr)
			require.Equal(t, http.StatusBadRequest, appErr.HTTPCode)
			require.ErrorContains(t, appErr, "unsupported or disabled")
			require.Nil(t, repo.updated)
		})
	}
}

func TestApplyKBStorageBindingProviderOnlyPreservesConcreteInstance(t *testing.T) {
	t.Setenv("STORAGE_ALLOW_LIST", "s3")
	for _, tc := range []struct {
		name  string
		total int64
	}{{"empty", 0}, {"with files", 3}} {
		t.Run(tc.name, func(t *testing.T) {
			id := "backend-s3-1"
			kb := &types.KnowledgeBase{ID: "kb", StorageBackendID: &id, StorageProviderConfig: &types.StorageProviderConfig{Provider: "s3"}}
			knowledge := &stubStorageBindingKnowledgeService{total: tc.total}
			resolver := &stubStorageBindingResolver{}
			handler := &InitializationHandler{storageResolver: resolver, knowledgeService: knowledge}
			for _, provider := range []string{"s3", " S3 "} {
				err := handler.applyKBStorageBinding(t.Context(), kb, kb.ID, &KBModelConfigRequest{StorageProvider: provider})
				require.NoError(t, err)
				require.Same(t, &id, kb.StorageBackendID)
				require.Equal(t, "backend-s3-1", *kb.StorageBackendID)
				require.Equal(t, "s3", kb.GetStorageProvider())
			}
			require.Zero(t, knowledge.calls)
			require.Zero(t, resolver.calls)
		})
	}
}
