//go:build !unix

package skilltree

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/localsandbox"
)

// lock_other.go validates the name but does not serialize installers.
// Never expose the host installer without a cross-process lock.
func TestNoFileLockRequiresUnavailableHostBackend(t *testing.T) {
	backend, err := localsandbox.NewBackend()
	require.ErrorIs(t, err, localsandbox.ErrUnsupportedPlatform)
	require.Nil(t, backend)

	tree := newTree(t)
	_, err = tree.Lock("../pdf")
	require.ErrorIs(t, err, ErrInvalidName)
	_, ok, err := tree.tryLock("../pdf")
	require.ErrorIs(t, err, ErrInvalidName)
	require.False(t, ok)

	// Only sweep an abandoned install after its owner has released it.
	unlock, err := tree.Lock("pdf")
	require.NoError(t, err)
	abandoned, err := tree.NewVersion("pdf")
	require.NoError(t, err)
	require.DirExists(t, abandoned)
	unlock()
	require.NoError(t, tree.Sweep())
	require.NoDirExists(t, abandoned)
}
