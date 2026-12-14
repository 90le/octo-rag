package octointegration

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestRelayDiscoveryUsesAuthorizedCapabilities(t *testing.T) {
	ctx := t.Context()
	s, g, first, in := routeFixture(t, "auto")
	configure := func(target RelayTarget, name string) RelayTarget {
		rule := sampleRelayRule(in.Origin.ScopeID)
		rule.Name, rule.Aliases = name, nil
		rule.Responsibility = "负责广告监测原理、投放效果计算；配置与使用"
		rule.NegativeExamples = []string{"如何设置投放计划", "投放效果计算"}
		view, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, 1, target.ID, view.Revision, true))
		current, err := s.Target(ctx, 1, target.ID)
		require.NoError(t, err)
		return current
	}
	first = configure(first, "First")
	second, err := s.RegisterTarget(ctx, 1, "relay", "another-dedicated", "expert")
	require.NoError(t, err)
	second = configure(second, "Second")
	for _, question := range []string{"请问，广告监测原理是什么？", "同步如何设置？", "请问什么是广告监测原理"} {
		in.Question = question
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, RelayDecision{Action: "product", Reason: "capability", TargetID: first.ID, Revision: first.Revision}, d)
	}
	for _, question := range []string{
		"配置与使用", "如何设置", "投放效果计算？", "广告监测", "自己负责广告监测原理", "广告监测原理；其他事情",
		"First 请勿询问别的助手", "仅查本地，广告监测原理", "First don't ask another bot", "First 合同",
	} {
		in.Question = question
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Empty(t, d.TargetID, question)
	}
	in.Question = "广告监测原理是什么？"
	g.ids = append(g.ids, second.ID)
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "clarify", Reason: "ambiguous"}, d)
	require.NoError(t, s.SetEnabled(ctx, 1, first.ID, first.Revision, false))
	d, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, second.ID, d.TargetID)
	g.role = "admin"
	d, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Empty(t, d.TargetID)
}

func TestRelayDiscoveryBatchesAndRevokedScope(t *testing.T) {
	s, g, target, in := routeFixture(t, "auto")
	ctx := t.Context()
	g.ids = nil
	for i := range 128 {
		g.ids = append(g.ids, "unknown-"+strconv.Itoa(i))
	}
	g.ids = append(g.ids, target.ID)
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	require.NoError(t, s.db.Model(&Scope{}).Where("id = ?", in.Origin.ScopeID).Update("member_questions_enabled", false).Error)
	d, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Empty(t, d.TargetID)
}

func TestRelayDiscoveryPreviewAndContinuation(t *testing.T) {
	rule := sampleRelayRule("area")
	rule.Responsibility = "数据字典查询、事件类型"
	candidate, reason := rule.preview("请介绍一下数据字典查询。", "area", "member", false)
	require.True(t, candidate)
	require.Equal(t, "capability", reason)
	for _, question := range []string{"Example 如何采购？", "请问，Example 怎么采购", "如何采购"} {
		candidate, _ := rule.preview(question, "area", "member", false)
		require.False(t, candidate, question)
	}
	for _, question := range []string{"那下一步呢？", "请再举个例子", "它如何配置", "接下来怎么操作？", "那，这个怎么设置？"} {
		require.True(t, IsRelayContinuation(question), question)
	}
	for _, question := range []string{"今天天气如何", "这个怎么设置，另一个产品呢", "请再举个例子；新话题", "只查本地", "请问下一个产品", "这个", "继续"} {
		require.False(t, IsRelayContinuation(question), question)
	}
}

type relayHistoryGrant struct {
	*routeGrant
	previous RelayOrigin
}

func (g *relayHistoryGrant) CheckRelayPrevious(_ context.Context, _ RelayTarget, o RelayOrigin, child string) error {
	if o != g.previous || child != "prior-child" {
		return ErrRelayDenied
	}
	return nil
}

func TestRelayDiscoveryReauthorizesPreviousGeneration(t *testing.T) {
	ctx := t.Context()
	s, grant, target, in := routeFixture(t, "auto")
	turn, err := s.BeginTurn(ctx, 1, target.ID, target.Revision, in.Origin, "prior-child", "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	for _, step := range [][2]string{{"asking", ""}, {"waiting", "q"}, {"ready", "answer"}, {"delivering", ""}, {"delivered", "receipt"}} {
		require.NoError(t, s.Advance(ctx, 1, in.Origin, turn.ID, step[0], step[1], 1))
	}
	history := &relayHistoryGrant{routeGrant: grant, previous: in.Origin}
	s = NewStore(s.db).Relay(history)
	in.FollowupGeneration, in.FollowupTurnID = in.Origin.Generation, turn.ID
	in.Origin.Generation++
	in.Question = "那下一步呢"
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	history.previous.UserID = "another"
	d, err = s.Route(ctx, 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, d.TargetID)
}
