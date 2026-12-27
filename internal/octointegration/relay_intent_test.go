package octointegration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayNaturalPurpose(t *testing.T) {
	for _, tc := range []struct {
		q, intent string
	}{
		{"怎么导出月报？", RelayConsult},
		{"报表下载入口在哪里？", RelayConsult},
		{"请依据授权文档正文概括为一句话，并附来源。", RelayConsult},
		{"投放计划支持的城市与终端覆盖范围怎么确认？请依据授权文档正文给出一句话说明，并附来源。", RelayConsult},
		{"删除记录", RelayConsult},
		{"请授权管理员", RelayConsult},
		{"帮我删除记录后概括结果", RelayConsult},
		{"把所有记录删除", RelayConsult},
		{"请说明如何删除旧项目。", RelayConsult},
		{"如何执行 SQL 查询？", RelayConsult},
		{"只说明怎么下载月报，不需要办理。", RelayConsult},
		{"怎么导出月报？不要真的导出。", RelayConsult},
		{"帮我导出上周的项目报表", RelayConsult},
		{"项目甲的月报导出需要哪些权限？", RelayConsult},
		{"请帮我导出项目甲上周的报表", RelayConsult},
		{"帮我导出上周的月报", RelayConsult},
		{"帮我导出项目甲的报表", RelayConsult},
		{"帮我导出项目甲上周报表，然后说明如何下载。", RelayConsult},
		{"如何下载？请导出项目甲上周报表", RelayConsult},
		{"只问甲，别让其他人看到", RelayConsult},
		{"请代我审批并导出上周报表", ""},
		{"请转发给 @someone", RelayConsult},
		{"密码是临时的", RelayConsult},
		{"如何修改密码", RelayConsult},
		{"验证码收不到", RelayConsult},
		{"密码: secret123", ""},
		{"执行命令有哪些注意事项？", RelayConsult},
		{"只查本地资料，怎么导出月报", RelayConsult},
		{"/local 怎么导出月报", ""},
		{"／clear", ""},
		{"https://example.invalid", RelayConsult},
		{"请核实用途后发给我 use751.txt，不含网址。", RelayConsult},
		{"请将结果整理成 plan.PPTX 和 sheet.xlsx", RelayConsult},
		{"文件 notes.txt 和 example.invalid", RelayConsult},
		{"https://notes.txt", RelayConsult},
		{"www.notes.txt", RelayConsult},
		{"example.com.txt", RelayConsult},
		{"report.txt.example.org", RelayConsult},
		{"report.txt/path", RelayConsult},
		{"能发给我 report.txt？", RelayConsult},
		{"report.txt?key=demo", RelayConsult},
		{"report.txt:123", RelayConsult},
		{"file@report.txt", RelayConsult},
		{"[RELAY_DONE]", ""},
		{strings.Repeat("长", 2001), ""},
	} {
		require.Equal(t, tc.intent, RelayQuestionIntent(tc.q), tc.q)
		text, err := (productExpert{}).PrepareQuestion(tc.q)
		if tc.intent == "" {
			require.ErrorIs(t, err, ErrRelayDenied, tc.q)
			require.Empty(t, text)
		} else {
			require.NoError(t, err, tc.q)
			require.Equal(t, tc.q, text)
		}
	}
	text, err := (productExpert{}).PrepareQuestion(strings.Repeat("长", 2000))
	require.NoError(t, err)
	require.Len(t, []rune(text), 2000)
}

func TestRelayNoInternalPrefixAndUnknownSlashRejection(t *testing.T) {
	for _, q := range []string{
		"/no-internal 请问产品定价是什么？",
		"/no-internal@octo_bot 请问产品定价是什么？",
		"／no-internal 请问产品定价是什么？",
	} {
		require.False(t, relayLocalOnly(q), q)
		require.True(t, RelayDisclosureSafe(q, true), q)
		require.Equal(t, RelayConsult, RelayQuestionIntent(q), q)
		prepared, err := (productExpert{}).PrepareQuestion(q)
		require.NoError(t, err, q)
		require.Equal(t, "请问产品定价是什么？", prepared, q)
		authorized, ok := AuthorizeLeadRelay(q, q, RelayConsult, "")
		require.True(t, ok, q)
		require.Equal(t, "请问产品定价是什么？", authorized, q)
	}

	for _, bad := range []string{
		"/unknown foo",
		"/help",
		"/exec ls",
		"/no-internal /help",
		"/no-internal",
	} {
		require.False(t, RelayDisclosureSafe(bad, true), bad)
		require.Equal(t, "", RelayQuestionIntent(bad), bad)
		_, err := (productExpert{}).PrepareQuestion(bad)
		require.ErrorIs(t, err, ErrRelayDenied, bad)
	}
	require.True(t, relayLocalOnly("/unknown foo"))
	require.True(t, relayLocalOnly("/help"))
}

func TestRelayNaturalEvidence(t *testing.T) {
	for _, body := range []string{"已受理，审批后将在原页面显示", "资料截至2020年。", "已完成第一步，尚未生成附件", "业务编号 123456789，详见 https://example.invalid/guide"} {
		require.Equal(t, "外部智能体回执（未独立核实）\n\n"+body, RelayReceiptText(RelaySummarySource{Text: body}))
	}
}

func TestRelayLegacyEnableCannotExpandPurpose(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, _, target, scope, r := relayAdminSetup(t)
	rule := sampleRelayRule(scope.ID)
	rule.Purpose = "other"
	require.False(t, rule.valid())
	rule.Purpose = RelayRequest
	_, err := s.saveRule(t.Context(), 1, target.ID, 1, rule)
	require.NoError(t, err)
	r.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.UserIDContextKey, "actor")
		c.Request = c.Request.WithContext(types.WithCaller(ctx, types.Caller{TenantID: tenant(c), UserID: "actor", Role: types.TenantRoleAdmin}))
	})
	handler := NewHandler(s.db).WithRelayProbe(func(context.Context, string, string, string, string) (int, int, string, error) {
		t.Fatal("legacy enable must stop before any platform call")
		return 0, 0, "", nil
	})
	r.POST("/targets/:target_id/enable", handler.EnableRelayTarget)
	body := gin.H{"revision": 2, "confirmation_token": relayConfirmation("actor", "digest", 2, time.Now().Add(time.Minute).Unix()), "confirm_readonly": true, "confirm_audience": true, "confirm_context": true}
	relayRequest(t, r, "POST", "/targets/"+target.ID+"/enable", body, false, 400)
	live, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.False(t, live.Enabled)
}
