package octointegration

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayRouteDeregexAndSlashOptOutRegressions(t *testing.T) {
	t.Run("natural_language_not_blocked_by_local_only_regex", func(t *testing.T) {
		for _, q := range []string{
			"请分别咨询 ADM、魔方 Pro、以及 Mixreach 的差异",
			"请分别咨询 ADM、魔方 Pro，和 Mixreach 的口径",
			"ask ADM, 魔方 Pro, and Mixreach",
			"请分别咨询：ADM、魔方 Pro 和 Mixreach",
			"请咨询：ADM 和 Mixreach",
			"ADM 和 Mixreach 的口径有什么差别，问一下",
			"不要问其他人，ADM 和 Mixreach 怎么配置",
		} {
			require.False(t, relayLocalOnly(q), q)
		}
	})

	t.Run("explicit_slash_commands_remain_deterministic", func(t *testing.T) {
		for _, q := range []string{"/local ADM", "/solo", "/no-external"} {
			require.True(t, relayLocalOnly(q), q)
		}
	})

	t.Run("legacy_explicit_strategy_normalizes_to_auto", func(t *testing.T) {
		require.Equal(t, "auto", NormalizeExpertStrategy("explicit"))
		require.Equal(t, "local_only", NormalizeExpertStrategy("local_only"))
	})
}
