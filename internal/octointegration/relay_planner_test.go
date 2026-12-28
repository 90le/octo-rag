package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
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

func TestRelayCapabilitySummaryBoundToLiveRevision(t *testing.T) {
	s, _, target, _ := plannerFixture(t)
	store := NewStore(s.db)
	text, err := store.RelayCapabilitySummary(t.Context(), target, "auto", "如何同步")
	require.NoError(t, err)
	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &data))
	require.NotContains(t, data, "ref")
	require.NotContains(t, data, "business_context")
	require.Equal(t, "Example", data["name"])
	require.Contains(t, data["responsibility"], "广告监测")
	require.Contains(t, data["aliases"], "AXM")
	require.Contains(t, text, "不同媒体如何对曝光记录去重")
	require.NotContains(t, text, "仅内部配置可见的背景")
	// The card describes limits so the Lead can distinguish a known
	// exclusion from a question discussing that exclusion.
	limits, e := store.RelayCapabilitySummary(t.Context(), target, "auto", "Example 如何采购")
	require.NoError(t, e)
	require.Contains(t, limits, "采购")
	// Retired "explicit" normalizes to "auto" so authorized capability summaries succeed; "local_only" stays denied.
	for _, tc := range []struct {
		strategy, question string
		allow              bool
	}{
		{"explicit", "如何同步", true},
		{"auto", "排除 AXM，如何同步", true},
		{"auto", "只查本地资料", true},
		{"auto", "/local", false},
		{"local_only", "如何同步", false},
	} {
		_, err = store.RelayCapabilitySummary(t.Context(), target, tc.strategy, tc.question)
		if tc.allow {
			require.NoError(t, err, tc)
		} else {
			require.ErrorIs(t, err, ErrRelayDenied, tc)
		}
	}
	require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, target.Revision, false))
	_, err = store.RelayCapabilitySummary(t.Context(), target, "auto", "如何同步")
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayPlannerExplicitMultiTargetAndPrefixed(t *testing.T) {
	s, _, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "peer-mofang", "expert")
	require.NoError(t, err)
	third, err := s.RegisterTarget(t.Context(), 1, "relay", "peer-mixreach", "expert")
	require.NoError(t, err)

	r1 := sampleRelayRule(in.Origin.ScopeID)
	r1.Name = "ADM"
	r1.Aliases = []string{"我的助手"}
	r1.Responsibility = "广告监测口径与归因规则"
	first = publishPlannerRule(t, s, first, r1)

	r2 := sampleRelayRule(in.Origin.ScopeID)
	r2.Name = "魔方 Pro"
	r2.Aliases = nil
	r2.Responsibility = "魔方 Pro 多维指标分析"
	second = publishPlannerRule(t, s, second, r2)

	r3 := sampleRelayRule(in.Origin.ScopeID)
	r3.Name = "Mixreach"
	r3.Aliases = nil
	r3.Responsibility = "跨媒体投放触达指标"
	third = publishPlannerRule(t, s, third, r3)

	store := NewStore(s.db)
	targets := []RelayTarget{first, second, third}
	// Legacy strategy="explicit" normalizes to semantic mode ("auto") without requiring literal prefix matching.
	for _, q := range []string{
		"请分别咨询 ADM、魔方 Pro 和 Mixreach 的口径",
		"使用delegate_agent工具，分别咨询 ADM、魔方 Pro 和 Mixreach 的差异",
		"请问 ADM、魔方 Pro 和 Mixreach 有什么区别？",
		"使用delegate_agent工具，如何配置 ADM",
	} {
		for _, target := range targets {
			summary, e := store.RelayCapabilitySummary(t.Context(), target, "explicit", q)
			require.NoError(t, e, "target=%s q=%s", target.ID, q)
			require.NotEmpty(t, summary)
		}
	}

	// Negative examples continue to block regardless of prefix wording.
	capExample := discoveryCapability(&r1)
	capExample.NegativeExamples = []string{"ADM 如何采购"}
	require.True(t, capExample.blocksRelayQuestion("ADM 如何采购"))
	require.False(t, capExample.blocksRelayQuestion("使用delegate_agent工具，分别咨询 ADM 的口径"))
}

func TestRelayPlannerWholeGoalSurvivesReauthorization(t *testing.T) {
	s, grant, target, in := plannerFixture(t)
	for _, question := range []string{
		"广告监测里，数据标准库主要用来统一哪些维度？能举个简单例子吗？",
		"广告监测里,数据标准库统一哪些维度?能举个例子吗?",
		"广告监测如何去重；顺便举个例子",
		"曝光如何去重; 举两个例子",
		"AXM 如何配置？\n能举一个例子吗？",
		"Example 里 X² 和 X2 有何区别？",
	} {
		bot := &previewChat{}
		in.Question = question
		in.Planner = NewRelayPlanner(func(context.Context) (chat.Chat, error) { return bot, nil })
		expected, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, question)
		require.Equal(t, target.ID, expected.TargetID, question)
		require.Equal(t, "model_choice", expected.Reason)
		transport := &singleTransport{inputs: map[string]RelayRouteInput{"original": in}}
		calls := grant.calls
		actual, _, err := s.singleInput(t.Context(), transport, 1, in.Origin, "original")
		require.NoError(t, err)
		require.Equal(t, expected, actual)
		require.Greater(t, grant.calls, calls)
		require.Equal(t, 1, bot.calls, question)
	}
}

func TestRelayPlannerMultipleClausesDoNotExpandDisclosure(t *testing.T) {
	s, a, _, in := plannerFixture(t)
	in.Planner = func(context.Context, string, []RelayCandidateCard) (RelayChoice, error) {
		t.Fatal("blocked question reached planner")
		return RelayChoice{}, nil
	}
	for _, question := range []string{
		"Demo 如何同步；Example 如何采购", "AXM 如何设置？\n合同有哪些？",
		"/local AXM 如何配置", "Demo 如何配置？密码: secret123",
	} {
		in.Question = question
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, question)
		require.Empty(t, d.TargetID, question)
	}
	in.Question = "Demo 如何配置？哪些员工在职？"
	in.Planner = func(_ context.Context, question string, _ []RelayCandidateCard) (RelayChoice, error) {
		require.Equal(t, in.Question, question)
		return RelayChoice{Action: "clarify"}, nil
	}
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "clarify", d.Action)
	require.Empty(t, d.TargetID)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "another", "expert")
	require.NoError(t, err)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases = "Beta", nil
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)
	in.Question = "Demo 如何同步；Beta 如何配置"
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		return RelayChoice{Action: "delegate", Refs: []string{cards[0].Ref}}, nil
	}
	d, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, "clarify", d.Action)
	require.Empty(t, d.TargetID)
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
	for _, q := range []string{"AMX 如何配置", "/stop", "/local Demo", "Demo 合同", "Example 如何采购", "Demo 密码: secret123"} {
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, q)
		require.Empty(t, d.TargetID, q)
	}
	require.Equal(t, 10, calls)
	// Retired strategy="explicit" normalizes to semantic "auto" without requiring explicit prefix verbs.
	a.strategy = "explicit"
	in.Question = "请问 Demo 有什么功能？"
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	require.Equal(t, 11, calls)
}

func TestRelayPlannerDeregexedCardsAndSecrets(t *testing.T) {
	s, a, first, in := plannerFixture(t)
	second, err := s.RegisterTarget(t.Context(), 1, "relay", "another", "expert")
	require.NoError(t, err)
	r := sampleRelayRule(in.Origin.ScopeID)
	r.Name, r.Aliases, r.Responsibility = "Alpha", nil, "广告监测（AXM）"
	first = publishPlannerRule(t, s, first, r)
	r.Name, r.Responsibility = "Beta", "曝光统计（TQV）"
	second = publishPlannerRule(t, s, second, r)
	a.ids = append(a.ids, second.ID)

	// Without NL exclusion regexes, the planner receives authorized cards and handles selection/local decisions.
	var seen []string
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		for _, card := range cards {
			seen = append(seen, card.Name)
		}
		return RelayChoice{Action: "local"}, nil
	}
	in.Question = "排除 AXM；TQV 如何去重？"
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"Alpha", "Beta"}, seen)
	require.Equal(t, "local", d.Action)
	require.Empty(t, d.TargetID)
	var turns int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&turns).Error)
	require.Zero(t, turns)

	// Ordinary business question mentioning "如何修改密码" reaches planner cleanly.
	seen = nil
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		for _, card := range cards {
			seen = append(seen, card.Name)
		}
		for _, card := range cards {
			if card.Name == "Alpha" {
				return RelayChoice{Action: "delegate", Refs: []string{card.Ref}}, nil
			}
		}
		return RelayChoice{Action: "local"}, nil
	}
	in.Question = "如何修改密码？"
	d, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, first.ID, d.TargetID)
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
	in.Question = "Demo 如何同步；Beta 如何配置"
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

func TestRelayPlannerDynamicBatchComparisonAndRecall(t *testing.T) {
	ctx := t.Context()
	s, a, first, in := plannerFixture(t)

	// Publish 8 distinct targets with clear short names.
	r1 := sampleRelayRule(in.Origin.ScopeID)
	r1.Name = "Prod1"
	r1.Aliases = nil
	r1.Responsibility = "产品 1 能力"
	first = publishPlannerRule(t, s, first, r1)
	targets := []RelayTarget{first}
	for i := 2; i <= types.MaxExternalMaxBatch; i++ {
		reg, err := s.RegisterTarget(ctx, 1, "relay", fmt.Sprintf("peer-plan-%d", i), "expert")
		require.NoError(t, err)
		r := sampleRelayRule(in.Origin.ScopeID)
		r.Name = fmt.Sprintf("Prod%d", i)
		r.Aliases = nil
		r.Responsibility = fmt.Sprintf("产品 %d 能力", i)
		reg = publishPlannerRule(t, s, reg, r)
		targets = append(targets, reg)
		a.ids = append(a.ids, reg.ID)
	}

	makeMultiQuestion := func(n int) string {
		clauses := make([]string, n)
		for i := range n {
			clauses[i] = fmt.Sprintf("Prod%d 如何同步", i+1)
		}
		return strings.Join(clauses, "；")
	}

	// Default (ExternalMaxBatch == 0) rejects 4 named targets in recallRelay / planRelay.
	in.Question = makeMultiQuestion(4)
	in.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
		refs := make([]string, 0, len(cards))
		for _, c := range cards {
			refs = append(refs, c.Ref)
		}
		return RelayChoice{Action: "compare", Refs: refs}, nil
	}
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, "clarify", d.Action)
	require.Equal(t, "ambiguous", d.Reason)

	// Dynamic batch sizes 6 and 8 succeed via context CollaborationConfig.
	for _, size := range []int{6, 8} {
		t.Run(fmt.Sprintf("compare_%d", size), func(t *testing.T) {
			cfgCtx := types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
				Mode:             types.CollaborationModeAuto,
				ExternalMaxBatch: size,
			})
			qIn := in
			qIn.Question = makeMultiQuestion(size)
			qIn.Planner = func(_ context.Context, _ string, cards []RelayCandidateCard) (RelayChoice, error) {
				require.Len(t, cards, size)
				byName := make(map[string]string, len(cards))
				for _, c := range cards {
					byName[c.Name] = c.Ref
				}
				refs := make([]string, size)
				for i := range size {
					refs[i] = byName[fmt.Sprintf("Prod%d", i+1)]
				}
				return RelayChoice{Action: "compare", Refs: refs}, nil
			}
			got, err := s.Route(cfgCtx, 1, qIn)
			require.NoError(t, err)
			require.Equal(t, "compare", got.Reason)
			parts, err := s.ProductParts(cfgCtx, 1, qIn, got)
			require.NoError(t, err)
			require.Len(t, parts, size)
			for i, p := range parts {
				require.Equal(t, fmt.Sprintf("Prod%d", i+1), p.Product)
				require.Equal(t, targets[i].ID, p.pin.id)
			}

			// Mismatched comparison pin count vs clauses fails closed (e.g. 3 clauses vs 4 pins).
			badIn := qIn
			badIn.Question = makeMultiQuestion(3)
			_, err = s.plannedParts(cfgCtx, 1, badIn, got)
			require.ErrorIs(t, err, ErrRelayDenied)
		})
	}
}

func TestRelayPlannerDynamicTurnCallBudget(t *testing.T) {
	bot := &previewChat{}
	resolver := func(context.Context) (chat.Chat, error) { return bot, nil }
	cards := []RelayCandidateCard{{Ref: "c1", Name: "Example", Responsibility: "同步"}}

	// Default (ExternalMaxTurnCalls == 0 -> 16): allows 1 original + 16 = 17 distinct queries, 18th denied.
	defaultPlanner := NewRelayPlanner(resolver)
	for i := range types.DefaultExternalMaxTurnCalls + 1 {
		choice, err := defaultPlanner(t.Context(), fmt.Sprintf("问题 %d", i), cards)
		require.NoError(t, err, "call %d", i)
		require.Equal(t, "delegate", choice.Action)
	}
	_, err := defaultPlanner(t.Context(), "超出默认预算", cards)
	require.ErrorIs(t, err, ErrRelayDenied)

	// Configured ExternalMaxTurnCalls = 32: allows 1 original + 32 = 33 distinct queries, 34th denied.
	maxCtx := types.WithCollaborationConfig(t.Context(), &types.CollaborationConfig{
		Mode:                 types.CollaborationModeAuto,
		ExternalMaxTurnCalls: types.MaxExternalMaxTurnCalls,
	})
	maxPlanner := NewRelayPlanner(resolver)
	for i := range types.MaxExternalMaxTurnCalls + 1 {
		choice, err := maxPlanner(maxCtx, fmt.Sprintf("上限问题 %d", i), cards)
		require.NoError(t, err, "call %d", i)
		require.Equal(t, "delegate", choice.Action)
	}
	_, err = maxPlanner(maxCtx, "超出32预算", cards)
	require.ErrorIs(t, err, ErrRelayDenied)

	// Narrowed ExternalMaxTurnCalls = 2: allows 1 + 2 = 3 distinct queries, 4th denied.
	tightCtx := types.WithCollaborationConfig(t.Context(), &types.CollaborationConfig{
		Mode:                 types.CollaborationModeAuto,
		ExternalMaxTurnCalls: 2,
	})
	tightPlanner := NewRelayPlanner(resolver)
	for i := range 3 {
		_, err := tightPlanner(tightCtx, fmt.Sprintf("紧缩问题 %d", i), cards)
		require.NoError(t, err, "call %d", i)
	}
	_, err = tightPlanner(tightCtx, "第4次超出", cards)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayDMRouteAndPlannerRequireMatchingPrincipal(t *testing.T) {
	s, grant, target, in := plannerFixture(t)
	groupScope := in.Origin.ScopeID
	in.Origin.ScopeID, in.Origin.UserID = "dm:alice", "alice"
	grant.role = relayRoleDM
	for _, planned := range []bool{false, true} {
		if planned {
			in.Planner = NewRelayPlanner(func(context.Context) (chat.Chat, error) { return &previewChat{}, nil })
		}
		result, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, target.ID, result.TargetID)
		for _, bad := range []struct{ scope, role string }{
			{"dm:alice", "member"}, {"dm:bob", relayRoleDM}, {groupScope, relayRoleDM}, {"dm:", relayRoleDM},
		} {
			other := in
			other.Origin.ScopeID, grant.role = bad.scope, bad.role
			result, err = s.Route(t.Context(), 1, other)
			require.NoError(t, err)
			require.Empty(t, result.TargetID)
		}
		grant.role = relayRoleDM
	}
}
