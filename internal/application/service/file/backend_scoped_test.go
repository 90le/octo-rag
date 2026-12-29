package file

import (
	"context"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBackendScopedLocalURLRetainsBackendID(t *testing.T) {
	t.Setenv("SYSTEM_SIGNING_KEY", "")
	t.Setenv("SYSTEM_AES_KEY", "0123456789abcdef0123456789abcdef")
	inner := NewLocalFileService(t.TempDir(), "https://weknora.example.com/base")
	svc := NewBackendScopedFileService("backend-local-a", inner)

	path, err := svc.SaveBytes(context.Background(), []byte("hello"), 7, "exports/image.txt", false)
	require.NoError(t, err)
	assert.Contains(t, path, "storage://backend-local-a/local://")

	signed, err := svc.GetFileURL(context.Background(), path)
	require.NoError(t, err)
	u, err := url.Parse(signed)
	require.NoError(t, err)
	assert.Equal(t, path, u.Query().Get("file_path"))

	reader, err := svc.GetFile(context.Background(), path)
	require.NoError(t, err)
	defer reader.Close()
	data, err := io.ReadAll(reader)
	require.NoError(t, err)
	assert.Equal(t, "hello", string(data))
}

func TestNamedLocalWorkspaceIsolation(t *testing.T) {
	ctx := t.Context()
	local := &localFileService{baseDir: t.TempDir()}
	wrap := func(id string) *resourceCatalogFileService {
		return &resourceCatalogFileService{inner: NewBackendScopedFileService(id, local), catalog: &catalogStub{}}
	}
	a, b := wrap("backend-a"), wrap("backend-b")
	require.True(t, a.SupportsWorkspaceObjects())
	require.Equal(t, "backend-a", a.WorkspaceBackendID())
	require.Empty(t, a.WorkspaceStoreKey(false))
	volume := a.WorkspaceStoreKey(true)
	require.Regexp(t, "^[0-9a-f]{64}$", volume)
	require.NotEmpty(t, b.WorkspaceStoreKey(false))
	require.NotEqual(t, volume, b.WorkspaceStoreKey(false))
	require.NotEqual(t, volume, local.WorkspaceStoreKey(false))
	require.NotEqual(t, b.WorkspaceStoreKey(false), local.WorkspaceStoreKey(false))
	key := uuid.NewString()
	bare := "local://7/workspace/" + key
	scoped := "storage://backend-a/" + bare
	require.Equal(t, scoped, a.WorkspaceObjectPath(7, key))
	require.Empty(t, a.WorkspaceObjectPath(0, key))
	require.Empty(t, a.WorkspaceObjectPath(7, "../bad"))
	_, err := b.CreateWorkspaceObject(ctx, 7, volume, key)
	require.ErrorIs(t, err, os.ErrInvalid)
	writer, err := a.CreateWorkspaceObject(ctx, 7, volume, key)
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.ErrorIs(t, b.RemoveWorkspaceObject(ctx, 7, volume, key), os.ErrInvalid)
	for _, path := range []string{bare, scoped} {
		_, err := b.GetFile(ctx, path)
		require.ErrorContains(t, err, "storage backend mismatch")
		_, err = b.inner.GetFileURL(ctx, path)
		require.ErrorContains(t, err, "storage backend mismatch")
		_, err = b.inner.CopyFile(ctx, path, 7, "dst")
		require.ErrorContains(t, err, "storage backend mismatch")
		require.ErrorContains(t, b.inner.DeleteFile(ctx, path), "storage backend mismatch")
	}
	_, err = local.GetFile(ctx, scoped)
	require.ErrorIs(t, err, os.ErrInvalid)
	reader, err := a.GetFile(ctx, scoped)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
	require.NoError(t, os.WriteFile(filepath.Join(local.baseDir, workspaceVolumeMarker), []byte(uuid.NewString()), 0o600))
	require.NotEmpty(t, a.WorkspaceStoreKey(false))
	require.NotEqual(t, volume, a.WorkspaceStoreKey(false))
	require.ErrorIs(t, a.RemoveWorkspaceObject(ctx, 7, volume, key), os.ErrInvalid)
	freshKey := uuid.NewString()
	_, err = a.CreateWorkspaceObject(ctx, 7, volume, freshKey)
	require.ErrorIs(t, err, os.ErrInvalid)
	require.NoFileExists(t, filepath.Join(local.baseDir, "7", "workspace", freshKey))
	require.FileExists(t, filepath.Join(local.baseDir, "7", "workspace", key))
}

func TestUnsupportedNamedWorkspace(t *testing.T) {
	local := &localFileService{baseDir: t.TempDir()}
	for _, id := range []string{"", ".", "..", "a:b", "a/b", "a\\b", "a\x00b", " a", "b "} {
		driver := &backendScopedFileService{backendID: id, inner: local}
		require.False(t, driver.SupportsWorkspaceObjects(), "%q", id)
		require.Empty(t, driver.WorkspaceStoreKey(true))
	}
	require.Empty(t, local.WorkspaceStoreKey(false))
	s3 := &backendScopedFileService{backendID: "s3", inner: &s3FileService{}}
	for _, drv := range []workspaceDriver{s3, &resourceCatalogFileService{inner: s3}} {
		require.False(t, drv.SupportsWorkspaceObjects())
		require.Empty(t, drv.WorkspaceBackendID())
		require.Empty(t, drv.WorkspaceStoreKey(true))
		key := uuid.NewString()
		require.Empty(t, drv.WorkspaceObjectPath(7, key))
		_, err := drv.CreateWorkspaceObject(t.Context(), 7, "volume", key)
		require.ErrorIs(t, err, os.ErrInvalid)
		require.ErrorIs(t, drv.RemoveWorkspaceObject(t.Context(), 7, "volume", key), os.ErrInvalid)
	}
}
