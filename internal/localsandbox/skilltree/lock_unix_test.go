//go:build unix

package skilltree

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Another Lite process holding the lock is mid-install; its version dir stays.
func TestSweepSkipsASkillLockedElsewhere(t *testing.T) {
	tree := newTree(t)
	installing, _ := tree.NewVersion("pdf")
	unlock, err := tree.Lock("pdf")
	require.NoError(t, err)

	require.NoError(t, tree.Sweep())
	require.DirExists(t, installing)

	unlock()
	require.NoError(t, tree.Sweep())
	require.NoDirExists(t, installing)
}
