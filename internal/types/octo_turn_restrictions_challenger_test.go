package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoTurnRestrictionsChabieFalsePositiveRegression(t *testing.T) {
	for _, q := range []string{
		"ADM 和 Mixreach 的口径有什么差别，咨询一下",
		"这两个产品有天壤之别，咨询一下 ADM",
	} {
		noInternal, noExternal := OctoTurnRestrictions(q)
		require.False(t, noInternal, q)
		require.False(t, noExternal, q)
	}
}
