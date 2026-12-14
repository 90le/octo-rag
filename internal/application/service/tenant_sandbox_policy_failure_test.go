package service

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/stretchr/testify/require"
)

type managedExecutionPolicy struct {
	unavailable bool
}

func (p *managedExecutionPolicy) WorkspaceScriptsDisabled(context.Context, uint64) (bool, error) {
	if p.unavailable {
		return false, errors.New("policy storage unavailable")
	}
	return false, nil
}

func TestManagedExecutionUnavailablePolicy(t *testing.T) {
	for _, scenario := range []string{"named", "existing", "host"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			pin := NewSessionSandboxPinner(newPinTestDB(t))
			original := SandboxPin{}
			if scenario == "existing" {
				original = SandboxPin{ConfigID: "assigned", TenantID: 7}
				_, err := pin.Pin(ctx, "s-1", original)
				require.NoError(t, err)
			}
			requested := "other"
			if scenario == "host" {
				requested = ""
			}
			policy := &managedExecutionPolicy{unavailable: true}
			resolve := func() (sandbox.Manager, SandboxPin) {
				mgr, selected, err := resolveSandboxForExecution(ctx, fakeResolver{typ: sandbox.SandboxTypeDocker}, stubHostManager{}, pin,
					7, "s-1", requested, policy, withLiteHostSandbox(stubHostManager{}))
				require.NoError(t, err)
				return mgr, selected
			}
			mgr, _ := resolve()
			require.Equal(t, sandbox.SandboxTypeDisabled, mgr.GetType())
			stored, err := pin.Read(ctx, "s-1")
			require.NoError(t, err)
			require.Equal(t, original, stored, "a failed policy lookup must not bind, replace or clear a workspace")
			policy.unavailable = false
			mgr, selected := resolve()
			switch scenario {
			case "host":
				require.Equal(t, sandbox.SandboxTypeHost, mgr.GetType())
				require.True(t, selected.IsZero())
			case "existing":
				require.Equal(t, sandbox.SandboxTypeDocker, mgr.GetType())
				require.Equal(t, original, selected)
			case "named":
				require.Equal(t, sandbox.SandboxTypeDocker, mgr.GetType())
				require.Equal(t, requested, selected.ConfigID)
			}
		})
	}
}
