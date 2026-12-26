package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoTurnRestrictionsChabieFalsePositiveRegression(t *testing.T) {
	for _, q := range []string{
		"ADM 和 Mixreach 的口径有什么差别，咨询一下",
		"这两个产品有天壤之别，咨询一下 ADM",
		"别忘了同时对比这两个版本",
		"特别注意不要遗漏外部产品的配额说明",
		"localonly 这个词在普通句子里不应触发拦截",
	} {
		noInternal, noExternal := OctoTurnRestrictions(q)
		require.False(t, noInternal, q)
		require.False(t, noExternal, q)
	}

	// Structured flags override deterministically without depending on NL regexes.
	base := ParseTurnRestrictions("ADM 和 Mixreach 的口径有什么差别，咨询一下")
	require.Equal(t, TurnRestrictions{}, base)
	require.Equal(t, TurnRestrictions{NoInternal: true, NoExternal: true}, base.Apply(true, false, false))
	require.Equal(t, TurnRestrictions{NoInternal: false, NoExternal: true}, base.Apply(false, false, true))
	require.Equal(t, TurnRestrictions{NoInternal: true, NoExternal: false}, base.Apply(false, true, false))
}
