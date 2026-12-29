package file

import (
	"context"
	"os"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWorkspaceFreeBytesAvailability(t *testing.T) {
	local := &localFileService{baseDir: t.TempDir()}
	free, err := local.WorkspaceFreeBytes(context.Background())
	if err != nil || free <= 0 {
		t.Fatalf("local workspace capacity = %d, err=%v", free, err)
	}
	wrapped := &resourceCatalogFileService{inner: NewBackendScopedFileService("named", local)}
	if !wrapped.SupportsWorkspaceObjects() {
		t.Fatal("named local workspace unavailable")
	}
	unsupported := &resourceCatalogFileService{inner: NewBackendScopedFileService("named-s3", &s3FileService{})}
	if _, err := unsupported.WorkspaceFreeBytes(t.Context()); err == nil {
		t.Fatal("S3 must not report workspace capacity")
	}
	catalogFree, err := wrapped.WorkspaceFreeBytes(context.Background())
	if err != nil || catalogFree <= 0 {
		t.Fatalf("catalog workspace capacity = %d, err=%v", catalogFree, err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := wrapped.WorkspaceFreeBytes(cancelled); err == nil {
		t.Fatal("cancelled capacity query must fail")
	}
}

func TestWorkspaceWritable(t *testing.T) {
	local := &localFileService{baseDir: t.TempDir()}
	wrapped := &resourceCatalogFileService{inner: NewBackendScopedFileService("named", local)}
	ctx := t.Context()
	require.NoError(t, local.WorkspaceWritable(ctx))
	require.NoError(t, wrapped.WorkspaceWritable(ctx))
	entries, err := os.ReadDir(local.baseDir)
	require.NoError(t, err)
	require.Empty(t, entries)

	unsupported := &resourceCatalogFileService{inner: NewBackendScopedFileService("named-s3", &s3FileService{})}
	require.Error(t, unsupported.WorkspaceWritable(ctx))
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	require.ErrorIs(t, local.WorkspaceWritable(cancelled), context.Canceled)
	require.ErrorIs(t, wrapped.WorkspaceWritable(cancelled), context.Canceled)

	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		require.NoError(t, os.Chmod(local.baseDir, 0o500))
		t.Cleanup(func() { require.NoError(t, os.Chmod(local.baseDir, 0o700)) })
		require.ErrorIs(t, wrapped.WorkspaceWritable(ctx), os.ErrPermission)
	}
}
