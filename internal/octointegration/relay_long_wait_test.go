package octointegration

import (
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// TestIsolatedRealOver300Seconds is the opt-in wall-clock companion to the
// controlled-clock CI tests. It uses only the in-process relay fixture and
// never connects to a real IM channel, provider or database.
//
// Run with: OCTO_ISOLATED_LONG_WAIT=1 go test ./internal/octointegration -run TestIsolatedRealOver300Seconds -count=1 -timeout=7m
func TestIsolatedRealOver300Seconds(t *testing.T) {
	if os.Getenv("OCTO_ISOLATED_LONG_WAIT") != "1" {
		t.Skip("set OCTO_ISOLATED_LONG_WAIT=1 to run the real >300s isolated wait")
	}
	s, f, o := singleFixture(t)
	started := time.Now()
	step, err := s.StartSingleRelayWithWait(t.Context(), 1, o, "original", time.Time{}, 300*time.Second)
	require.NoError(t, err)
	require.Equal(t, "waiting", step.Status)
	time.Sleep(301 * time.Second)
	require.GreaterOrEqual(t, time.Since(started), 301*time.Second)
	result, err := s.ResumeSingleRelay(t.Context(), 1, o, step.TurnID)
	require.NoError(t, err)
	require.Equal(t, "timeout", result.Status)
	require.Empty(t, f.deliveries)
}
