package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

type plannerGrant struct {
	*routeGrant
	strategy string
	blocked  string
}

func (a *plannerGrant) RelayStrategy() string { return a.strategy }
func (a *plannerGrant) CheckRelayOrigin(_ context.Context, t RelayTarget, o RelayOrigin) error {
	if t.ID == a.blocked || !t.Enabled || o.ChannelID != "im" {
		return ErrRelayDenied
	}
	return nil
}

func plannerFixture(t *testing.T) (*RelayStore, *plannerGrant, RelayTarget, RelayRouteInput) {
	t.Helper()
	s, g, target, in := routeFixture(t, "auto")
	a := &plannerGrant{routeGrant: g}
	s = NewStore(s.db).Relay(a)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Responsibility = "云图、广告监测（AXM/TQV）、地域编码映射（QXZ）"
	r.PositiveExamples = []string{"不同媒体如何对曝光记录去重"}
	r.BusinessContext = "仅内部配置可见的背景"
	target = publishPlannerRule(t, s, target, r)
	return s, a, target, in
}

func publishPlannerRule(t *testing.T, s *RelayStore, target RelayTarget, r RelayRule) RelayTarget {
	t.Helper()
	v, e := s.saveRule(t.Context(), 1, target.ID, target.Revision, r)
	require.NoError(t, e)
	require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, v.Revision, true))
	live, e := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, e)
	return live
}

func TestRelayPlannerDiscoveryAndDisclosure(t *testing.T) {
	s, a, target, in := plannerFixture(t)
	second, e := s.RegisterTarget(t.Context(), 1, "relay", "other", "expert")
	require.NoError(t, e)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases = "Paused registration", nil
	r.Responsibility = "hidden description"
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)
	a.blocked = second.ID
	var calls int
	in.Planner = func(_ context.Context, question string, cards []RelayCandidateCard) (RelayChoice, error) {
		calls++
		require.Equal(t, in.Question, question)
		require.Len(t, cards, 1)
		card := cards[0]
		require.Contains(t, card.Aliases, "AXM")
		require.Contains(t, card.Aliases, "TQV")
		require.Contains(t, card.Aliases, "QXZ")
		require.Contains(t, card.Aliases, "云图")
		require.Regexp(t, "^c[0-9a-f]{16}$", card.Ref)
		data, err := json.Marshal(cards)
		require.NoError(t, err)
		for _, secret := range []string{"Paused registration", "hidden description", target.ID, in.Origin.ScopeID, target.GroupID, "仅内部配置可见的背景", "account_id", "bot_uid", "scope_ids"} {
			require.NotContains(t, string(data), secret)
		}
		switch question {
		case "一加一是多少？", "AXM 编译器插件如何配置？":
			return RelayChoice{Action: "local"}, nil
		case "如何去重？":
			return RelayChoice{Action: "clarify"}, nil
		}
		return RelayChoice{Action: "delegate", Refs: []string{card.Ref}}, nil
	}
	for _, q := range []string{"QXZ 是什么？", "云图是什么", "AXM 是什么", "TQV 做什么", "不同媒体的广告曝光如何去重", "请问 Demo 今天的更新有哪些？", "广告监测原理是什么？"} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, q)
		require.Equal(t, target.ID, d.TargetID, q)
		require.Equal(t, target.Revision, d.Revision)
	}
	for q, reason := range map[string]string{"一加一是多少？": "no_match", "AXM 编译器插件如何配置？": "no_match", "如何去重？": "ambiguous"} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, reason, d.Reason)
		require.Empty(t, d.TargetID)
	}
	require.Equal(t, 10, calls)
	for _, q := range []string{"AMX 如何配置", "/stop", "Demo 合同", "Example 如何采购", "不许外询，请替我问 AXM", "只查本地 Demo 如何同步", "不要使用多智能体", "只由你回答", "不要问其他人", "创建三个空白文件，先不要发送", "请联系未登记助手查一下", "Demo 密码是什么"} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, q)
		require.Empty(t, d.TargetID, q)
	}
	require.Equal(t, 10, calls)
	a.strategy = "explicit"
	for _, q := range []string{"Demo 使用说明", "请问 Demo 有什么功能？"} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, "explicit_required", d.Reason)
	}
	in.Question = "帮我问 AXM 广告监测口径"
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	require.Equal(t, 11, calls)
}

func TestRelayPlannerExcludedProducts(t *testing.T) {
	s, a, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "another", "expert")
	require.NoError(t, err)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases, r.Responsibility = "Alpha", nil, "广告监测（AXM）"
	first = publishPlannerRule(t, s, first, r)
	r.Name, r.Responsibility = "Beta", "曝光统计（TQV）"
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)

	var seen []string
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		for _, card := range cards {
			seen = append(seen, card.Name)
		}
		return RelayChoice{Action: "delegate", Refs: []string{cards[0].Ref}}, nil
	}
	for _, q := range []string{
		"排除 AXM 和 TQV，如何去重？",
		"AXM、TQV 都提过了，排除 AXM、TQV，如何去重？",
		"AXMplus，排除 TQV 与 AXM，如何去重？",
	} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, q)
		require.Empty(t, seen, q)
		require.Equal(t, "local", d.Action, q)
		require.Empty(t, d.TargetID, q)
	}
	var turns int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&turns).Error)
	require.Zero(t, turns)
	for _, tc := range []struct{ question, name, id string }{
		{"排除 AXM，改用 TQV 如何去重？", "Beta", second.ID},
		{"不是 TQV 而是 AXM 如何去重？", "Alpha", first.ID},
	} {
		seen = nil
		in.Question = tc.question
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, []string{tc.name}, seen)
		require.Equal(t, tc.id, d.TargetID)
	}
}

func TestRelayPlannerInvalidChoiceAndRevocation(t *testing.T) {
	for _, scenario := range []string{"revoked", "revision", "audience", "forged", "duplicate", "unavailable", "wrong-count", "refuse", "unrelated"} {
		t.Run(scenario, func(t *testing.T) {
			s, a, target, in := plannerFixture(t)
			in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
				ref := cards[0].Ref
				switch scenario {
				case "revoked":
					a.ids = nil
				case "revision":
					require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, target.Revision, false))
				case "audience":
					a.blocked = target.ID
				case "forged":
					ref = target.ID
				case "duplicate":
					return RelayChoice{Action: "compare", Refs: []string{ref, ref}}, nil
				case "unavailable":
					return RelayChoice{}, errors.New("unavailable")
				case "wrong-count":
					return RelayChoice{Action: "delegate"}, nil
				case "refuse":
					return RelayChoice{Action: "refuse"}, nil
				case "unrelated":
					return RelayChoice{Action: "send", Refs: []string{ref}}, nil
				}
				return RelayChoice{Action: "delegate", Refs: []string{ref}}, nil
			}
			d, err := s.Route(t.Context(), 1, in)
			if err != nil {
				require.ErrorIs(t, err, ErrRelayDenied)
			}
			require.Empty(t, d.TargetID)
			require.Equal(t, "local", d.Action)
			var n int64
			require.NoError(t, s.db.Model(&RelayTurn{}).Count(&n).Error)
			require.Zero(t, n)
		})
	}
}

func TestRelayPlannerClarificationAndComparison(t *testing.T) {
	s, a, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "another", "expert")
	require.NoError(t, err)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases, r.Responsibility = "Beta", []string{"AXM"}, "设备产品"
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)
	in.Planner = NewRelayPlanner(nil)
	in.Question = "AXM 是什么"
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "ambiguous", d.Reason)
	in.Question = "Demo 如何同步"
	d, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "model_unavailable", d.Reason)
	in.Question = "Demo 和 Beta 的曝光量有什么区别？"
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		require.Len(t, cards, 2)
		ref := map[string]string{}
		for _, c := range cards {
			ref[c.Name] = c.Ref
		}
		return RelayChoice{Action: "compare", Refs: []string{ref["Example"], ref["Beta"]}}, nil
	}
	d, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "compare", d.Reason)
	parts, err := s.ProductParts(t.Context(), 1, in, d)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	require.Equal(t, "Example", parts[0].Product)
	require.NotContains(t, parts[0].Question, "Beta")
	require.NotContains(t, parts[1].Question, "Demo")
	for i, part := range parts {
		chosen, e := s.RoutePart(t.Context(), 1, RelayRouteInput{Origin: in.Origin, AgentID: in.AgentID}, part)
		require.NoError(t, e)
		require.Equal(t, []string{first.ID, second.ID}[i], chosen.TargetID)
		part.pin.revision++
		_, e = s.RoutePart(t.Context(), 1, in, part)
		require.ErrorIs(t, e, ErrRelayDenied)
	}
	require.NoError(t, s.SetEnabled(t.Context(), 1, first.ID, first.Revision, false))
	_, err = s.ProductParts(t.Context(), 1, in, d)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayPlannerLargeDirectoryNeverTruncatesAnAmbiguity(t *testing.T) {
	var catalog []relayRuleRow
	for i := 0; i < maxRelayCards+2; i++ {
		r := sampleRelayRule("scope")
		r.Name = "业务" + strconv.Itoa(i)
		data, err := json.Marshal(r)
		require.NoError(t, err)
		raw := string(data)
		catalog = append(catalog, relayRuleRow{RelayTarget: RelayTarget{Enabled: true, ID: r.Name, GroupID: "dedicated"}, RuleJSON: &raw})
	}
	for _, q := range []string{"Demo 同步", "如何同步"} {
		_, stop, err := recallRelay(RelayRouteInput{Question: q, Origin: RelayOrigin{ScopeID: "scope"}}, "member", "auto", "source", catalog)
		require.NoError(t, err)
		require.Equal(t, "ambiguous", stop.Reason)
	}
}

// Exercise the discovery/authorization boundary independently of the model.
// Keep the responsibility and destination fixed, then change only the name.
// No company product names or keyword tables are required for this question.
func TestRelayPlannerRenamedMemberInAnotherDomain(t *testing.T) {
	s, a, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "other", "expert")
	require.NoError(t, err)
	a.ids = append(a.ids, second.ID)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Aliases = nil
	r.Responsibility = "员工休假、调休余额计算与过期规则"
	r.PositiveExamples = []string{"跨年未用的假期是否保留"}
	r.NegativeExamples = []string{"如何设置报表"}
	in.Question = "这个月剩下的调休可以留到明年吗？"
	for _, display := range []string{"小树", "值班咨询组"} {
		r.Name = display
		second = publishPlannerRule(t, s, second, r)
		calls := 0
		in.Planner = func(_ context.Context, question string, cards []RelayCandidateCard) (RelayChoice, error) {
			calls++
			require.Equal(t, in.Question, question)
			for _, c := range cards {
				if c.Responsibility == r.Responsibility {
					require.Equal(t, display, c.Name)
					return RelayChoice{Action: "delegate", Refs: []string{c.Ref}}, nil
				}
			}
			return RelayChoice{Action: "local"}, nil
		}
		got, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, 1, calls)
		require.Equal(t, second.ID, got.TargetID)
		require.Equal(t, second.Revision, got.Revision)
		require.NotEqual(t, first.ID, got.TargetID)
	}
	a.blocked = second.ID
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		for _, c := range cards {
			require.NotEqual(t, r.Responsibility, c.Responsibility)
		}
		return RelayChoice{Action: "local"}, nil
	}
	got, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Empty(t, got.TargetID)
}
