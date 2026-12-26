package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoTurnRestrictions(t *testing.T) {
	// Natural language strings must NEVER trigger regex-based blocks.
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
		"别忘了把最新口径同步一下",
		"特别说明一下外部产品的限制",
		"不要问外部，还是先帮我确认一下吧",
		"别咨询外部",
		"别把这份数据转发给外部",
		"不要问其他人",
		"别问其他人",
		"仅查本地",
		"关闭内部协作",
		"不要使用多智能体",
		"不要使用多智能体，但可以直接咨询外部产品",
		"do not use multiple agents",
		"请帮我看下 /local 这个目录怎么配置",
	} {
		noInternal, noExternal := OctoTurnRestrictions(q)
		require.False(t, noInternal, "expected noInternal=false for NL %q", q)
		require.False(t, noExternal, "expected noExternal=false for NL %q", q)
	}

	// Explicit leading slash commands set restriction bits deterministically.
	slashCases := []struct {
		question   string
		noInternal bool
		noExternal bool
	}{
		{question: "/local", noInternal: true, noExternal: true},
		{question: "  /local 请查一下当前知识库", noInternal: true, noExternal: true},
		{question: "/local@bot 请问这个怎么配置", noInternal: true, noExternal: true},
		{question: "/LOCAL@MyBot\n总结一下文档", noInternal: true, noExternal: true},
		{question: "/solo 自己回答这个问题", noInternal: true, noExternal: true},
		{question: "/solo@bot 自己回答这个问题", noInternal: true, noExternal: true},
		{question: "/no-external 请在内部对比两个方案", noInternal: false, noExternal: true},
		{question: "/no-external@bot 请在内部对比两个方案", noInternal: false, noExternal: true},
		{question: "/no-internal 帮我问一下外部产品", noInternal: true, noExternal: false},
		{question: "/no-internal@bot 请问外部产品差异", noInternal: true, noExternal: false},
		{question: "/local@ 请勿匹配空 bot 后缀", noInternal: false, noExternal: false},
		{question: "/local@bot/path 请勿匹配含路径斜杠", noInternal: false, noExternal: false},
		{question: "/localize 请勿匹配前缀相近的未知命令", noInternal: false, noExternal: false},
		{question: "/help", noInternal: false, noExternal: false},
	}
	for _, tc := range slashCases {
		noInternal, noExternal := OctoTurnRestrictions(tc.question)
		require.Equal(t, tc.noInternal, noInternal, tc.question)
		require.Equal(t, tc.noExternal, noExternal, tc.question)

		parsed := ParseTurnRestrictions(tc.question)
		require.Equal(t, TurnRestrictions{NoInternal: tc.noInternal, NoExternal: tc.noExternal}, parsed, tc.question)
	}
}

func TestStripTurnRestrictionPrefix(t *testing.T) {
	cases := []struct {
		name        string
		question    string
		wantRest    string
		wantMatched bool
	}{
		{name: "bare local", question: "/local", wantRest: "", wantMatched: true},
		{name: "local with text", question: "  /local   请问怎么配置  ", wantRest: "请问怎么配置", wantMatched: true},
		{name: "local with @bot", question: "/local@bot 请问怎么配置", wantRest: "请问怎么配置", wantMatched: true},
		{name: "solo with @bot", question: "/solo@octo_bot 总结一下", wantRest: "总结一下", wantMatched: true},
		{name: "no-external with @bot", question: "/no-external@bot 仅内部检索", wantRest: "仅内部检索", wantMatched: true},
		{name: "no-internal with @bot", question: "/no-internal@bot 请问外部产品", wantRest: "请问外部产品", wantMatched: true},
		{name: "unmatched slash command", question: "/help 查看帮助", wantRest: "/help 查看帮助", wantMatched: false},
		{name: "empty bot suffix", question: "/local@ 请问", wantRest: "/local@ 请问", wantMatched: false},
		{name: "plain prose preserves spacing", question: "  普通问题  ", wantRest: "  普通问题  ", wantMatched: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rest, matched := StripTurnRestrictionPrefix(tc.question)
			require.Equal(t, tc.wantMatched, matched)
			require.Equal(t, tc.wantRest, rest)
		})
	}
}

func TestApplyTurnRestrictionFlags(t *testing.T) {
	cases := []struct {
		name           string
		noInternal     bool
		noExternal     bool
		localOnly      bool
		optOutInternal bool
		optOutExternal bool
		wantInternal   bool
		wantExternal   bool
	}{
		{name: "all false", wantInternal: false, wantExternal: false},
		{name: "localOnly forces both", localOnly: true, wantInternal: true, wantExternal: true},
		{name: "optOutInternal only", optOutInternal: true, wantInternal: true, wantExternal: false},
		{name: "optOutExternal only", optOutExternal: true, wantInternal: false, wantExternal: true},
		{name: "existing plus optOut", noInternal: true, optOutExternal: true, wantInternal: true, wantExternal: true},
		{name: "slash external plus localOnly", noExternal: true, localOnly: true, wantInternal: true, wantExternal: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotInternal, gotExternal := ApplyTurnRestrictionFlags(
				tc.noInternal, tc.noExternal, tc.localOnly, tc.optOutInternal, tc.optOutExternal,
			)
			require.Equal(t, tc.wantInternal, gotInternal)
			require.Equal(t, tc.wantExternal, gotExternal)

			applied := (TurnRestrictions{NoInternal: tc.noInternal, NoExternal: tc.noExternal}).
				Apply(tc.localOnly, tc.optOutInternal, tc.optOutExternal)
			require.Equal(t, TurnRestrictions{NoInternal: tc.wantInternal, NoExternal: tc.wantExternal}, applied)
		})
	}
}
