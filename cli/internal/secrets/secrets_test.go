package secrets

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/testutil"
)

func TestFileStore_RoundTrip(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)

	_, err = s.Get("prod", "access")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrNotFound))

	require.NoError(t, s.Set("prod", "access", "secret-value"))
	got, err := s.Get("prod", "access")
	require.NoError(t, err)
	assert.Equal(t, "secret-value", got)

	require.NoError(t, s.Delete("prod", "access"))
	_, err = s.Get("prod", "access")
	require.True(t, errors.Is(err, ErrNotFound))

	require.NoError(t, s.Delete("prod", "access"), "Delete on missing must be a no-op")
}

func TestFileStore_FileMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file mode bits don't map to Windows ACLs; 0600 invariant is Unix-only")
	}
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	require.NoError(t, s.Set("prod", "access", "v"))

	st, err := os.Stat(s.path("prod", "access"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), st.Mode().Perm(), "secrets must be 0600")
}

func TestFileStore_NamespaceIsolation(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	require.NoError(t, s.Set("prod", "access", "P"))
	require.NoError(t, s.Set("staging", "access", "S"))

	got, _ := s.Get("prod", "access")
	assert.Equal(t, "P", got)
	got, _ = s.Get("staging", "access")
	assert.Equal(t, "S", got)
}

func TestFileStore_Ref(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	ref := s.Ref("prod", "access")
	// Ref is RFC 8089: scheme + slash-normalized path. On Windows the path
	// starts with a drive letter (file:///C:/...); on Unix file:///home/...
	assert.True(t, strings.HasPrefix(ref, "file:///"), "expected file:/// scheme, got %q", ref)
	assert.Contains(t, ref, "/prod/access")
}

func TestMemStore_RoundTripAndRef(t *testing.T) {
	s := NewMemStore()
	_, err := s.Get("p", "k")
	require.ErrorIs(t, err, ErrNotFound)
	require.NoError(t, s.Set("p", "k", "v"))
	got, err := s.Get("p", "k")
	require.NoError(t, err)
	assert.Equal(t, "v", got)
	assert.Equal(t, "mem://p/k", s.Ref("p", "k"))
	require.NoError(t, s.Delete("p", "k"))
	_, err = s.Get("p", "k")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestFileStoreTokenPairMigratesLegacySlotsAndDeletesCleanly(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	for _, key := range []string{"access", "refresh", "api_key"} {
		require.NoError(t, s.Set("demo", key, "old-"+key))
	}
	require.NoError(t, s.SetTokenPair("demo", "new-access", "new-refresh"))
	reopened, err := NewFileStore()
	require.NoError(t, err)
	for _, key := range []string{"access", "refresh"} {
		got, err := reopened.Get("demo", key)
		require.NoError(t, err)
		require.Equal(t, "new-"+key, got)
		require.NoFileExists(t, s.path("demo", key))
	}
	info, err := os.Stat(s.path("demo", pairFile))
	require.NoError(t, err)
	if runtime.GOOS != "windows" {
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	}
	require.NoError(t, s.SetTokenPair("demo", "next-access", "next-refresh"))
	require.NoError(t, s.Delete("demo", "access"))
	_, err = s.Get("demo", "access")
	require.ErrorIs(t, err, ErrNotFound)
	refresh, err := s.Get("demo", "refresh")
	require.NoError(t, err)
	require.Equal(t, "next-refresh", refresh)
	require.NoError(t, s.Delete("demo", "refresh"))
	require.NoFileExists(t, s.path("demo", pairFile))
	api, err := s.Get("demo", "api_key")
	require.NoError(t, err)
	require.Equal(t, "old-api_key", api)
}

func TestFileStoreFailedCommitPreservesLegacyFilesAndCleansTemp(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	for _, key := range []string{"access", "refresh"} {
		require.NoError(t, s.Set("demo", key, "old-"+key))
	}
	// A directory in place of the destination must fail before migration,
	// including when tests run with elevated filesystem privileges.
	require.NoError(t, os.Mkdir(s.path("demo", pairFile), 0o700))
	require.Error(t, s.SetTokenPair("demo", "new-access", "new-refresh"))
	files, err := filepath.Glob(s.path("demo", pairFile+".tmp.*"))
	require.NoError(t, err)
	require.Empty(t, files)
	for _, key := range []string{"access", "refresh"} {
		raw, err := os.ReadFile(s.path("demo", key))
		require.NoError(t, err)
		require.Equal(t, "old-"+key, string(raw))
		_, err = s.Get("demo", key)
		require.Error(t, err, "an unreadable canonical file must not fall back to a stale slot")
	}
}

func TestDeleteTokenPairRemovesCorruptFileWithoutDecoding(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	require.NoError(t, s.SetTokenPair("demo", "old-access", "old-refresh"))
	require.NoError(t, s.Set("demo", "api_key", "unrelated"))
	require.NoError(t, os.WriteFile(s.path("demo", pairFile), []byte("{"), 0o600))
	for _, key := range []string{"access", "refresh"} {
		require.NoError(t, os.WriteFile(s.path("demo", key), []byte("legacy"), 0o600))
	}
	require.NoError(t, s.DeleteTokenPair("demo"))
	require.NoError(t, s.DeleteTokenPair("demo"))
	for _, key := range []string{"access", "refresh", pairFile} {
		require.NoFileExists(t, s.path("demo", key))
	}
	got, err := s.Get("demo", "api_key")
	require.NoError(t, err)
	require.Equal(t, "unrelated", got)
}

func TestDeleteTokenPairCannotReactivateLegacyCredential(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	require.NoError(t, s.SetTokenPair("demo", "current-access", "current-refresh"))
	dir := s.path("demo", "refresh")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "block"), nil, 0o600))
	require.Error(t, s.DeleteTokenPair("demo"))
	got, err := s.Get("demo", "refresh")
	require.NoError(t, err)
	require.Equal(t, "current-refresh", got)
}

func TestTokenPairCleanupFailurePreservesAccount(t *testing.T) {
	testutil.XDGTempDir(t)
	s, err := NewFileStore()
	require.NoError(t, err)
	require.NoError(t, s.SetTokenPair("demo", "old-access", "old-refresh"))
	dir := s.path("demo", "refresh")
	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "block"), nil, 0o600))
	require.Error(t, s.SetTokenPair("demo", "replacement-access", "replacement-refresh"))
	reopened, err := NewFileStore()
	require.NoError(t, err)
	for _, key := range []string{"access", "refresh"} {
		got, err := reopened.Get("demo", key)
		require.NoError(t, err)
		require.Equal(t, "old-"+key, got)
	}
}
