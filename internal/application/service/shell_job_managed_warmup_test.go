package service

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

func TestManagedExecutionWarmup(t *testing.T) {
	for _, scenario := range []string{"cold", "bound", "cancelled", "cancel-during-lookup", "cancel-during-probe", "failed", "killed", "unavailable", "unhealthy", "unbound"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			ref := interfaces.SessionRef{TenantID: 7, SessionID: "session"}
			var calls int
			svc := &ShellJobService{}
			svc.boundSandbox = func(ctx context.Context, sid string) (string, bool) {
				require.Equal(t, ref.SessionID, sid)
				require.Equal(t, ref.TenantID, types.MustTenantIDFromContext(ctx))
				if scenario == "cancel-during-lookup" {
					cancel()
				}
				if scenario == "bound" || (calls > 0 && scenario != "unbound") {
					return "binding", true
				}
				return "", false
			}
			svc.remoteExec = func(ctx context.Context, sid, cmd string, opts sandbox.ShellExecOptions) (*sandbox.ExecuteResult, error) {
				calls++
				require.Equal(t, ref.SessionID, sid)
				require.Equal(t, "true", cmd)
				require.Empty(t, opts.WorkDir)
				switch scenario {
				case "failed":
					return &sandbox.ExecuteResult{ExitCode: 1}, nil
				case "killed":
					return &sandbox.ExecuteResult{Killed: true}, nil
				case "unavailable":
					return nil, nil
				case "unhealthy":
					return &sandbox.ExecuteResult{Error: "internal diagnostic"}, nil
				case "cancel-during-probe":
					cancel()
					require.ErrorIs(t, ctx.Err(), context.Canceled)
				}
				return &sandbox.ExecuteResult{}, nil
			}
			if scenario == "cancelled" {
				cancel()
			}
			id, err := svc.ensureBoundSandbox(ctx, ref)
			switch scenario {
			case "cold", "bound":
				require.NoError(t, err)
				require.Equal(t, "binding", id)
			case "cancelled", "cancel-during-lookup", "cancel-during-probe":
				require.ErrorIs(t, err, context.Canceled)
				require.Empty(t, id)
			default:
				require.Error(t, err)
				require.NotContains(t, err.Error(), "internal diagnostic")
				require.Empty(t, id)
			}
			if scenario == "bound" || scenario == "cancelled" || scenario == "cancel-during-lookup" {
				require.Zero(t, calls)
			} else {
				require.Equal(t, 1, calls)
			}
		})
	}
}
