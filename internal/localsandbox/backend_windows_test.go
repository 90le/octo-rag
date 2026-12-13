//go:build windows

package localsandbox

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Native path validation is shared with the adapters. It does not supply
// the OS isolation required to enable a Windows execution backend.
func TestWindowsBackendRemainsUnavailable(t *testing.T) {
	backend, err := NewBackend()
	require.ErrorIs(t, err, ErrUnsupportedPlatform)
	require.Nil(t, backend)
}
