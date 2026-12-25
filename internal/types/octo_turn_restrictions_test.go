package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoTurnRestrictions(t *testing.T) {
	for _, q := range []string{
		"请分别咨询 ADM、魔方 Pro 和 Mixreach 的口径",
		"使用delegate_agent工具，分别咨询 ADM、魔方 Pro 和 Mixreach 的差异",
		"请分别问 ADM 和 Mixreach 的区别",
		"请分别联系 ADM 与 魔方 Pro",
		"请特别咨询一下 ADM 和 Mixreach",
		"请个别询问 ADM 的口径",
		"这不是分别咨询一下吗",
		"请分别把 ADM 和 Mixreach 的口径对比一下",
		"请分别使用多智能体咨询 ADM 和 Mixreach",
	} {
		noInternal, noExternal := OctoTurnRestrictions(q)
		require.False(t, noInternal, "expected noInternal=false for %q", q)
		require.False(t, noExternal, "expected noExternal=false for %q", q)
	}

	cases := []struct {
		question   string
		noInternal bool
		noExternal bool
	}{
		{question: "别咨询外部", noInternal: false, noExternal: true},
		{question: "别把这份数据转发给外部", noInternal: false, noExternal: true},
		{question: "不要问其他人", noInternal: true, noExternal: true},
		{question: "别问其他人", noInternal: true, noExternal: true},
		{question: "仅查本地", noInternal: false, noExternal: true},
		{question: "关闭内部协作", noInternal: true, noExternal: false},
		{question: "不要使用多智能体", noInternal: true, noExternal: true},
		{question: "不要使用多智能体，但可以直接咨询外部产品", noInternal: true, noExternal: false},
	}
	for _, tc := range cases {
		noInternal, noExternal := OctoTurnRestrictions(tc.question)
		require.Equal(t, tc.noInternal, noInternal, tc.question)
		require.Equal(t, tc.noExternal, noExternal, tc.question)
	}
}
