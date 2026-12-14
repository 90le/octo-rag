package octointegration

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayTopicIntentAndExclusions(t *testing.T) {
	rule := sampleRelayRule("scope")
	rule.Responsibility = "数据标准库的主要用途、广告监测原理、投放效果计算、数据字典查询"
	rule.PositiveExamples = []string{"如何配置同步任务？", "查询员工花名册"}
	rule.NegativeExamples = []string{"设置员工花名册", "查看员工花名册"}
	rule.Exclusions = []string{"离职权限配置"}
	for _, q := range []string{
		"请问一下，数据标准库是做什么的？", "数据标准库有什么作用？", "广告监测是怎么工作的？",
		"投放效果怎么算？", "请问怎么查找数据字典？", "数据字典如何查？", "同步任务怎么设置？", "同步任务的配置步骤有哪些？",
	} {
		ok, why := rule.preview(q, "scope", "member", false)
		require.True(t, ok, q)
		require.Equal(t, "capability", why, q)
	}
	for q, expected := range map[string]string{
		"员工花名册在哪里查？":              "negative_example",
		"Example 如何配置员工花名册？":      "negative_example",
		"Ｄｅｍｏ，如何查看员工花名册？":         "negative_example",
		"demo 怎么设置离职权限？":          "excluded",
		"Example 是做什么的？另外查一下其他资料": "mixed_question",
		"Example 是做什么的？哪些员工在职？":   "mixed_question",
		"请问数据标准库有什么用，顺便看看其他资料":    "mixed_question",
		"只查本地，投放效果怎么算":            "local_only",
		"数据标准库":                   "no_match",
		"监测原理":                    "no_match",
		"同步任务怎么删除":                "no_match",
		"其他产品的投放效果怎么算":            "no_match",
		"如何配置同步任务和查看员工花名册":        "no_match",
	} {
		ok, why := rule.preview(q, "scope", "member", false)
		require.False(t, ok, q)
		require.Equal(t, expected, why, q)
	}
}

func TestRelayTopicRoutePreviewParity(t *testing.T) {
	ctx := t.Context()
	s, check, target, scope, router := relayAdminSetup(t)
	grant := &routeGrant{relayCheck: check, role: "member", ids: []string{target.ID}, agent: "assistant"}
	s = NewStore(s.db).Relay(grant)
	rule := sampleRelayRule(scope.ID)
	rule.Responsibility = "指标计算、数据字典查询"
	rule.NegativeExamples = []string{"查询数据字典"}
	rule.Exclusions = []string{"采购权限设置"}
	reset := func(target RelayTarget, rule RelayRule) {
		view, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, 1, target.ID, view.Revision, true))
	}
	reset(target, rule)
	in := RelayRouteInput{
		Origin:  RelayOrigin{ChannelID: "im", ScopeID: scope.ID, UserID: "employee", SessionID: "session", Generation: 1},
		AgentID: grant.agent, Embedder: routeEmbeddings(func([]string) ([][]float32, error) {
			t.Fatal("local match or exclusion unexpectedly invoked semantic adapter")
			return nil, nil
		}),
	}
	for q, want := range map[string]bool{
		"如何计算指标？":                true,
		"数据字典在哪里查？":              false,
		"Demo 如何配置采购权限？":         false,
		"Example 如何设置？顺便问一下其他产品": false,
		"仅查本地，指标的计算方式":           false,
	} {
		in.Question = q
		res := relayRequest(t, router, "POST", "/targets/"+target.ID+"/preview", gin.H{"scope_id": scope.ID, "role": "member", "question": q}, false, 200)
		require.Contains(t, res, `"sent":false`)
		require.NotContains(t, res, q)
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, want, d.TargetID == target.ID, q)
		if want {
			require.Contains(t, res, `"candidate":true`)
			require.Equal(t, "capability", d.Reason)
		} else {
			require.Contains(t, res, `"candidate":false`)
			require.Empty(t, d.TargetID)
		}
	}
	second, err := s.RegisterTarget(ctx, 1, "relay", "second-dedicated", "expert")
	require.NoError(t, err)
	rule.Name, rule.Aliases, rule.Responsibility = "Another", nil, "指标的计算方法"
	reset(second, rule)
	grant.ids = append(grant.ids, second.ID)
	in.Question = "指标计算方式"
	got, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "clarify", Reason: "ambiguous"}, got)
	var count int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&count).Error)
	require.Zero(t, count)
}
