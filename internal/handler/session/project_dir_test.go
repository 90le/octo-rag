package session

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMatchApprovedDirAcceptsOnlyApprovedAbsolutePaths(t *testing.T) {
	base := t.TempDir()
	dir, other := filepath.Join(base, "My Project"), filepath.Join(base, "Other")
	sep := string(filepath.Separator)
	approved := []string{dir, " " + other + sep + " ", ""}

	got, ok := MatchApprovedDir(dir, approved)
	require.True(t, ok)
	require.Equal(t, dir, got)

	got, ok = MatchApprovedDir("  "+dir+sep+"  ", approved)
	require.True(t, ok, "trailing separator and padding must still match")
	require.Equal(t, dir, got)

	got, ok = MatchApprovedDir(other, approved)
	require.True(t, ok, "an approved entry is cleaned before comparison")
	require.Equal(t, other, got)

	for _, bad := range []string{
		"",
		"relative/dir",
		filepath.Join(dir, "nested"),
		filepath.Join(base, "Unapproved"),
	} {
		_, ok := MatchApprovedDir(bad, approved)
		require.False(t, ok, bad)
	}
}

func TestMatchApprovedDirRejectsEverythingWithoutApprovals(t *testing.T) {
	_, ok := MatchApprovedDir(t.TempDir(), nil)
	require.False(t, ok)
}
