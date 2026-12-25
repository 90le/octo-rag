package octointegration

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRelayRouteExplicitMultiTargetRegressions(t *testing.T) {
	adm := RelayRule{Name: "ADM"}
	mofang := RelayRule{Name: "魔方 Pro"}
	mixreach := RelayRule{Name: "Mixreach"}

	t.Run("oxford_comma_and_adjacent_delimiters", func(t *testing.T) {
		for _, q := range []string{
			"请分别咨询 ADM、魔方 Pro、以及 Mixreach 的差异",
			"请分别咨询 ADM、魔方 Pro，和 Mixreach 的口径",
			"ask ADM, 魔方 Pro, and Mixreach",
		} {
			require.True(t, requestedExpert(&adm, q), q)
			require.True(t, requestedExpert(&mofang, q), q)
			require.True(t, requestedExpert(&mixreach, q), q)
		}
	})

	t.Run("colon_after_consult_verb", func(t *testing.T) {
		for _, q := range []string{
			"请分别咨询：ADM、魔方 Pro 和 Mixreach",
			"请咨询：ADM 和 Mixreach",
		} {
			require.True(t, requestedExpert(&adm, q), q)
			require.True(t, requestedExpert(&mixreach, q), q)
		}
	})

	t.Run("relay_local_only_chabie_false_positive", func(t *testing.T) {
		require.False(t, relayLocalOnly("ADM 和 Mixreach 的口径有什么差别，问一下"))
	})
}
