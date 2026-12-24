package collaboration

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// Keep the four T0420 policy-provenance baseline inputs while checking the
// unlimited new-turn defaults and explicit tightening. Stored positive limits
// are characterized separately in the model budget regression tests.
func TestPolicyBaselineStoredDefaultsAndTightening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		local   bool
		timeout int
	}{
		{"octo-im-omitted", true, 0},
		{"octo-im-explicit", true, 600},
		{"web-omitted", false, 0},
		{"web-explicit", false, 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, scope := testStore(t)
			ctx := t.Context()
			r := New(s, nil)
			acquire, configure := r.AcquireParent, r.Configure
			if tc.local {
				scope.UserID, scope.ID = "local", "team"
				acquire, configure = r.AcquireLocalParent, r.ConfigureLocal
			}
			parent, err := acquire(ctx, scope)
			require.NoError(t, err)
			cfg := &types.CollaborationConfig{Mode: types.CollaborationModeAuto, TimeoutSeconds: tc.timeout}
			require.NoError(t, configure(ctx, scope, parent.ParentOwner, cfg))
			require.Equal(t, tc.timeout, cfg.TimeoutSeconds)
			initial := read(t, s, scope)
			require.Equal(t, tc.timeout, initial.Config.TimeoutSeconds, "omitted timeout stays unlimited")
			require.True(t, initial.Deadline.IsZero(), "team timeout never becomes a root deadline")
			require.False(t, initial.RootStartedAt.IsZero(), "root start remains telemetry only")
			if tc.local {
				require.Equal(t, 4, r.groupLimit(initial))
				require.Nil(t, initial.ModelAccount)
			} else {
				require.Equal(t, 3, r.groupLimit(initial))
				require.NotNil(t, initial.ModelAccount)
				require.Zero(t, initial.ModelAccount.Limit)
				require.Zero(t, initial.EntryReserve)
			}

			cfg.TimeoutSeconds = 90
			r.WebModelLimit, r.EntryReserve = 9, 3
			require.NoError(t, configure(ctx, scope, parent.ParentOwner, cfg))
			cfg.TimeoutSeconds = 1200
			r.WebModelLimit, r.EntryReserve = 100, 1
			require.NoError(t, configure(ctx, scope, parent.ParentOwner, cfg))
			stored := read(t, s, scope)
			require.Equal(t, 90, stored.Config.TimeoutSeconds)
			require.True(t, stored.Deadline.IsZero(), "member policy tightening never creates a root deadline")
			if tc.local {
				require.Nil(t, stored.ModelAccount)
			} else {
				require.Equal(t, 9, stored.ModelAccount.Limit)
				require.Equal(t, 3, stored.EntryReserve)
			}
		})
	}
}
