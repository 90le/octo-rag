package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEffectiveCollaborationPolicyDefaultsAndLegacy(t *testing.T) {
	t.Run("new web defaults are unlimited", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "web",
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
			},
		})
		require.NoError(t, err)
		require.Equal(t, int64(0), resolution.View.TimeoutSeconds.Value)
		require.Equal(t, PolicyStateUnlimited, resolution.View.TimeoutSeconds.State)
		require.Equal(t, PolicySourceSystemDefault, resolution.View.TimeoutSeconds.Source)
		require.Equal(t, int64(4), resolution.View.MaxConcurrency.Value)
		require.Equal(t, PolicyStateDefault, resolution.View.TokenLimit.State)
		require.Equal(t, PolicyStateDefault, resolution.View.ModelCallLimit.State)
		require.Equal(t, PolicyStateDefault, resolution.View.CostLimit.State)
		require.False(t, resolution.View.RequiresReview)
		require.Equal(t, 4, resolution.Config.MaxConcurrency)
		require.Zero(t, resolution.Config.TimeoutSeconds)
		require.True(t, resolution.Config.PolicySources[CollaborationFieldTimeoutSeconds] != "")
	})

	t.Run("legacy web omission remains 600 and 3 wide", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "web",
			Agent:   &CollaborationConfig{Mode: CollaborationModeAuto},
		})
		require.NoError(t, err)
		require.Equal(t, int64(600), resolution.View.TimeoutSeconds.Value)
		require.Equal(t, PolicyStateLimited, resolution.View.TimeoutSeconds.State)
		require.Equal(t, PolicySourceLegacyAuto, resolution.View.TimeoutSeconds.Source)
		require.True(t, resolution.View.TimeoutSeconds.RequiresReview)
		require.Equal(t, int64(3), resolution.View.MaxConcurrency.Value)
		require.Equal(t, PolicySourceLegacyAuto, resolution.View.MaxConcurrency.Source)
		require.True(t, resolution.View.RequiresReview)
		require.Contains(t, resolution.View.Differences, CollaborationPolicyDifference{
			Field: CollaborationFieldTimeoutSeconds, Stored: "0/unset",
			Effective: "600", Reason: "legacy_auto_600",
		})
		require.Equal(t, 3, resolution.Config.MaxConcurrency)
		require.Equal(t, 600, resolution.Config.TimeoutSeconds)
	})

	t.Run("legacy explicit timeout is not widened", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "im",
			Agent:   &CollaborationConfig{Mode: CollaborationModeAuto, TimeoutSeconds: 600},
		})
		require.NoError(t, err)
		require.Equal(t, int64(600), resolution.View.TimeoutSeconds.Value)
		require.Equal(t, int64(600), resolution.View.TimeoutSeconds.StoredValue)
		require.True(t, resolution.View.TimeoutSeconds.RequiresReview)
		require.Empty(t, resolution.View.Differences)
	})

	t.Run("v14 explicit unlimited is distinct from omission", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "im",
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				TimeoutSeconds: 0, PolicyExplicit: []string{CollaborationFieldTimeoutSeconds},
			},
		})
		require.NoError(t, err)
		require.Equal(t, PolicyStateUnlimited, resolution.View.TimeoutSeconds.State)
		require.Equal(t, PolicySourceAgent, resolution.View.TimeoutSeconds.Source)
		require.False(t, resolution.View.RequiresReview)
		require.Zero(t, resolution.View.TimeoutSeconds.Value)
	})

	t.Run("unknown malformed metadata fails closed", func(t *testing.T) {
		_, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "web",
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				PolicyExplicit: []string{"unknown_field"},
			},
		})
		require.Error(t, err)
	})
}

func TestEffectiveCollaborationPolicyTakeStrictestAndPreserveSources(t *testing.T) {
	agent := &CollaborationConfig{
		Mode: CollaborationModeRequired, MaxConcurrency: 4, TimeoutSeconds: 1200,
		ModelCallLimit: 120, TokenLimit: 5_000_000, CostLimitMicros: 900_000, CostCurrency: "USD",
		PolicyVersion: CollaborationPolicyVersion,
	}
	channel := &CollaborationConfig{
		Mode: CollaborationModeAuto, MaxConcurrency: 2, TimeoutSeconds: 600,
		ModelCallLimit: 100, TokenLimit: 6_000_000, CostLimitMicros: 1_000_000, CostCurrency: "USD",
		PolicyVersion: CollaborationPolicyVersion,
	}
	turn := &CollaborationConfig{
		ModelCallLimit: 80, PolicyVersion: CollaborationPolicyVersion,
		PolicyExplicit: []string{CollaborationFieldModelCallLimit},
	}
	resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
		Surface: "im", Agent: agent, Channel: channel, Turn: turn,
		MainTaskDeadline: time.Time{},
	})
	require.NoError(t, err)
	require.Equal(t, int64(80), resolution.View.ModelCallLimit.Value)
	require.Equal(t, PolicySourceTurn, resolution.View.ModelCallLimit.Source)
	require.Equal(t, int64(5_000_000), resolution.View.TokenLimit.Value)
	require.Equal(t, PolicySourceAgent, resolution.View.TokenLimit.Source)
	require.Equal(t, int64(900_000), resolution.View.CostLimit.Value)
	require.Equal(t, PolicySourceAgent, resolution.View.CostLimit.Source)
	require.Equal(t, int64(600), resolution.View.TimeoutSeconds.Value)
	require.Equal(t, PolicySourceChannel, resolution.View.TimeoutSeconds.Source)
	require.Equal(t, int64(2), resolution.View.MaxConcurrency.Value)
	require.Equal(t, PolicySourceChannel, resolution.View.MaxConcurrency.Source)
	require.Equal(t, 80, resolution.Config.ModelCallLimit)
	require.Equal(t, int64(5_000_000), resolution.Config.TokenLimit)
	require.Equal(t, int64(900_000), resolution.Config.CostLimitMicros)
	require.True(t, resolution.View.ChildInheritsPolicy)
	require.True(t, resolution.View.ChildPermissionsIntersect)
	require.Equal(t, PolicyStateUnlimited, resolution.View.MainTaskDeadline.State)
	require.Equal(t, int64(600), resolution.View.ExternalReplyWait.Value)
}

func TestEffectiveCollaborationWebDeploymentCapAndCurrencyConflict(t *testing.T) {
	resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
		Surface: "web", DeploymentModelCallLimit: 100,
		Agent: &CollaborationConfig{
			Mode: CollaborationModeAuto, ModelCallLimit: 120,
			PolicyVersion: CollaborationPolicyVersion,
		},
	})
	require.NoError(t, err)
	require.Equal(t, int64(100), resolution.View.ModelCallLimit.Value)
	require.Equal(t, PolicySourceDeployment, resolution.View.ModelCallLimit.Source)
	require.True(t, resolution.View.ModelCallLimit.Overridden)
	require.Contains(t, resolution.View.Differences, CollaborationPolicyDifference{
		Field: CollaborationFieldModelCallLimit, Stored: "120", Effective: "100", Reason: "deployment_cap",
	})
	require.Equal(t, 100, resolution.Config.ModelCallLimit)

	agent := &CollaborationConfig{
		Mode: CollaborationModeAuto, CostLimitMicros: 100, CostCurrency: "CNY",
		PolicyVersion: CollaborationPolicyVersion,
	}
	channel := &CollaborationConfig{
		Mode: CollaborationModeAuto, CostLimitMicros: 200, CostCurrency: "USD",
		PolicyVersion: CollaborationPolicyVersion,
	}
	_, err = ResolveCollaborationPolicy(CollaborationPolicyInput{Surface: "im", Agent: agent, Channel: channel})
	require.Error(t, err)
}

func TestEffectiveCollaborationDeadlineIsDisplayOnly(t *testing.T) {
	deadline := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
		Surface: "im", Agent: &CollaborationConfig{Mode: CollaborationModeAuto, PolicyVersion: 1},
		MainTaskDeadline: deadline, MainTaskDeadlineSource: PolicySourceLegacy,
	})
	require.NoError(t, err)
	require.Equal(t, PolicyStateLimited, resolution.View.MainTaskDeadline.State)
	require.Equal(t, deadline, resolution.View.MainTaskDeadline.Deadline)
	require.Equal(t, PolicySourceLegacy, resolution.View.MainTaskDeadline.Source)
	require.Zero(t, resolution.View.TimeoutSeconds.Value)
}

func TestEffectiveCollaborationExternalBatchAndTurnCalls(t *testing.T) {
	t.Run("defaults to 3 and 16 when omitted", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface: "im",
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
			},
		})
		require.NoError(t, err)
		require.Equal(t, DefaultExternalMaxBatch, resolution.Config.ExternalMaxBatch)
		require.Equal(t, DefaultExternalMaxTurnCalls, resolution.Config.ExternalMaxTurnCalls)
		require.Equal(t, int64(3), resolution.View.ExternalMaxBatch.Value)
		require.Equal(t, PolicyStateDefault, resolution.View.ExternalMaxBatch.State)
		require.Equal(t, PolicySourceSystemDefault, resolution.View.ExternalMaxBatch.Source)
		require.Equal(t, int64(16), resolution.View.ExternalMaxTurnCalls.Value)
		require.Equal(t, PolicyStateDefault, resolution.View.ExternalMaxTurnCalls.State)
		require.Equal(t, PolicySourceSystemDefault, resolution.View.ExternalMaxTurnCalls.Source)
		require.True(t, ValidCollaborationPolicyField(CollaborationFieldExternalMaxBatch))
		require.True(t, ValidCollaborationPolicyField(CollaborationFieldExternalMaxTurnCalls))
	})

	t.Run("resolves and overrides across global channel agent and turn", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:                        "im",
			DeploymentExternalMaxBatch:     7,
			DeploymentExternalMaxTurnCalls: 28,
			Channel: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxBatch: 5, ExternalMaxTurnCalls: 24,
			},
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxBatch: 6, ExternalMaxTurnCalls: 20,
			},
			Turn: &CollaborationConfig{
				ExternalMaxBatch: 4, ExternalMaxTurnCalls: 26, // Turn narrows batch 5->4, cannot widen turn calls 20->26
			},
		})
		require.NoError(t, err)
		require.Equal(t, 4, resolution.Config.ExternalMaxBatch)
		require.Equal(t, 20, resolution.Config.ExternalMaxTurnCalls)
		require.Equal(t, int64(4), resolution.View.ExternalMaxBatch.Value)
		require.Equal(t, PolicySourceTurn, resolution.View.ExternalMaxBatch.Source)
		require.True(t, resolution.View.ExternalMaxBatch.Overridden)
		require.Equal(t, int64(20), resolution.View.ExternalMaxTurnCalls.Value)
		require.Equal(t, PolicySourceAgent, resolution.View.ExternalMaxTurnCalls.Source)
		require.False(t, resolution.View.ExternalMaxTurnCalls.Overridden)

		// Deployment cap overrides channel & agent when stricter.
		capped, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:                        "im",
			DeploymentExternalMaxBatch:     2,
			DeploymentExternalMaxTurnCalls: 10,
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxBatch: 6, ExternalMaxTurnCalls: 24,
			},
		})
		require.NoError(t, err)
		require.Equal(t, 2, capped.Config.ExternalMaxBatch)
		require.Equal(t, 10, capped.Config.ExternalMaxTurnCalls)
		require.Equal(t, PolicySourceDeployment, capped.View.ExternalMaxBatch.Source)
		require.True(t, capped.View.ExternalMaxBatch.Overridden)
		require.True(t, capped.View.ExternalMaxTurnCalls.Overridden)
	})

	t.Run("bounds ExternalMaxTurnCalls by MaxIterations minus 1", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:       "im",
			MaxIterations: 10,
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxBatch: 6, ExternalMaxTurnCalls: 24,
			},
		})
		require.NoError(t, err)
		require.Equal(t, 6, resolution.Config.ExternalMaxBatch)
		require.Equal(t, 9, resolution.Config.ExternalMaxTurnCalls)
		require.Equal(t, int64(9), resolution.View.ExternalMaxTurnCalls.Value)
		require.True(t, resolution.View.ExternalMaxTurnCalls.Overridden)
		require.Contains(t, resolution.View.Differences, CollaborationPolicyDifference{
			Field: CollaborationFieldExternalMaxTurnCalls, Stored: "24", Effective: "9", Reason: "max_iterations_cap",
		})

		// Default 16 is also bounded when MaxIterations is small (minimum 1).
		tight, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:       "im",
			MaxIterations: 2,
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
			},
		})
		require.NoError(t, err)
		require.Equal(t, 1, tight.Config.ExternalMaxTurnCalls)

		// UnlimitedMaxIterations does not clamp below configured/default value.
		unbounded, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:       "im",
			MaxIterations: UnlimitedMaxIterations,
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxTurnCalls: 24,
			},
		})
		require.NoError(t, err)
		require.Equal(t, 24, unbounded.Config.ExternalMaxTurnCalls)
	})

	t.Run("preserves ExternalMaxBatch and ExternalMaxTurnCalls when mode is off", func(t *testing.T) {
		resolution, err := ResolveCollaborationPolicy(CollaborationPolicyInput{
			Surface:       "im",
			MaxIterations: 15,
			Channel: &CollaborationConfig{
				Mode: CollaborationModeOff, PolicyVersion: CollaborationPolicyVersion,
				MaxConcurrency: 3, TimeoutSeconds: 120,
				ExternalMaxBatch: 6, ExternalMaxTurnCalls: 24,
			},
			Agent: &CollaborationConfig{
				Mode: CollaborationModeAuto, PolicyVersion: CollaborationPolicyVersion,
				ExternalMaxBatch: 5, ExternalMaxTurnCalls: 20,
			},
		})
		require.NoError(t, err)
		require.NotNil(t, resolution.Config)
		require.Equal(t, CollaborationModeOff, resolution.Config.Mode)
		require.Zero(t, resolution.Config.MaxConcurrency)
		require.Zero(t, resolution.Config.TimeoutSeconds)
		require.Empty(t, resolution.Config.Members)
		require.Equal(t, 5, resolution.Config.ExternalMaxBatch)
		require.Equal(t, 14, resolution.Config.ExternalMaxTurnCalls)
		require.Equal(t, int64(5), resolution.View.ExternalMaxBatch.Value)
		require.Equal(t, int64(14), resolution.View.ExternalMaxTurnCalls.Value)
		require.Equal(t, PolicyStateOff, resolution.View.Mode.State)
	})

	t.Run("rejects out of range external batch and turn calls", func(t *testing.T) {
		for _, bad := range []*CollaborationConfig{
			{Mode: CollaborationModeAuto, ExternalMaxBatch: -1},
			{Mode: CollaborationModeAuto, ExternalMaxBatch: 9},
			{Mode: CollaborationModeAuto, ExternalMaxTurnCalls: -1},
			{Mode: CollaborationModeAuto, ExternalMaxTurnCalls: 33},
		} {
			_, err := ResolveCollaborationPolicy(CollaborationPolicyInput{Surface: "im", Agent: bad})
			require.Error(t, err)
			_, err = ResolveCollaborationPolicy(CollaborationPolicyInput{Surface: "im", Channel: bad})
			require.Error(t, err)
			_, err = ResolveCollaborationPolicy(CollaborationPolicyInput{Surface: "im", Turn: bad})
			require.Error(t, err)
		}
	})
}
