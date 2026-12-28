package session

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type imageUploadSink struct {
	interfaces.FileService
	writes int
}

// SaveBytes records which backend received the image.
func (s *imageUploadSink) SaveBytes(context.Context, []byte, uint64, string, bool) (string, error) {
	s.writes++
	return "resource://saved", nil
}

type imageUploadResolver struct {
	interfaces.StorageBackendResolver
	sink     *imageUploadSink
	err      error
	calls    int
	resolved string
}

// ResolveFileService represents a workspace storage selection.
func (r *imageUploadResolver) ResolveFileService(_ context.Context, _ *types.Tenant, _ string, provider, _ string) (interfaces.FileService, string, error) {
	r.calls++
	if r.err != nil {
		return nil, "", r.err
	}
	if r.resolved != "" {
		return r.sink, r.resolved, nil
	}
	return r.sink, provider, nil
}

func TestSaveImageAttachmentsRejectsRetiredProviders(t *testing.T) {
	for _, provider := range []string{" COS ", "minio", "oss", "obs", "ks3", "tos"} {
		t.Run(provider, func(t *testing.T) {
			global := &imageUploadSink{}
			resolver := &imageUploadResolver{sink: &imageUploadSink{}}
			h := Handler{fileService: global, storageResolver: resolver}
			for _, fromTenant := range []bool{false, true} {
				selected := provider
				tenant := &types.Tenant{ID: 7}
				if fromTenant {
					selected = ""
					tenant.StorageEngineConfig = &types.StorageEngineConfig{DefaultProvider: provider}
				}
				ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, tenant)
				images := []ImageAttachment{{Data: "data:image/png;base64,YQ=="}}
				require.ErrorContains(t, h.saveImageAttachments(ctx, images, 7, selected), "unsupported image storage provider:")
				require.Empty(t, images[0].URL)
			}
			require.Zero(t, global.writes)
			require.Equal(t, 1, resolver.calls, "only an implicit provider can consult the workspace default")
		})
	}
}

func TestSaveImageAttachmentsRoutesOnlyToSelectedStorage(t *testing.T) {
	ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, &types.Tenant{ID: 7})
	for _, provider := range []string{"", "local", " S3 "} {
		global := &imageUploadSink{}
		selected := &imageUploadSink{}
		h := Handler{fileService: global}
		if provider != "" {
			h.storageResolver = &imageUploadResolver{sink: selected}
		}
		images := []ImageAttachment{{Data: "data:image/png;base64,YQ=="}}
		require.NoError(t, h.saveImageAttachments(ctx, images, 7, provider))
		require.Equal(t, "resource://saved", images[0].URL)
		if provider == "" {
			require.Equal(t, 1, global.writes)
		} else {
			require.Zero(t, global.writes)
			require.Equal(t, 1, selected.writes)
		}
	}
	global := &imageUploadSink{}
	h := Handler{fileService: global, storageResolver: &imageUploadResolver{err: errors.New("secret")}}
	images := []ImageAttachment{{Data: "data:image/png;base64,YQ=="}}
	err := h.saveImageAttachments(ctx, images, 7, "s3")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret")
	h.storageResolver = nil
	require.Error(t, h.saveImageAttachments(ctx, images, 7, "s3"))
	require.Zero(t, global.writes)
}

func TestSaveImageAttachmentsPrefersConcreteWorkspaceDefault(t *testing.T) {
	for _, provider := range []string{"local", "s3"} {
		t.Run(provider, func(t *testing.T) {
			id := "default-" + provider
			tenant := &types.Tenant{ID: 7, DefaultStorageBackendID: &id, StorageEngineConfig: &types.StorageEngineConfig{DefaultProvider: "cos"}}
			ctx := context.WithValue(t.Context(), types.TenantInfoContextKey, tenant)
			global := &imageUploadSink{}
			resolver := &imageUploadResolver{sink: &imageUploadSink{}, resolved: provider}
			h := Handler{fileService: global, storageResolver: resolver}
			images := []ImageAttachment{{Data: "data:image/png;base64,YQ=="}}
			require.NoError(t, h.saveImageAttachments(ctx, images, 7, ""))
			require.Equal(t, "resource://saved", images[0].URL)
			require.Equal(t, 1, resolver.sink.writes)
			require.ErrorContains(t, h.saveImageAttachments(ctx, images, 7, "cos"), "unsupported image storage provider")
			require.Equal(t, 1, resolver.calls)
			resolver.err = errors.New("connection failed")
			require.Error(t, h.saveImageAttachments(ctx, images, 7, ""))
			h.storageResolver = nil
			require.Error(t, h.saveImageAttachments(ctx, images, 7, ""))
			require.Zero(t, global.writes)
		})
	}
}
