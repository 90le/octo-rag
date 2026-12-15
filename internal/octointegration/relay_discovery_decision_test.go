package octointegration

import (
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type automaticRouteGrant struct{ *routeGrant }

func (automaticRouteGrant) RelayStrategy() string { return "auto" }

func TestRelayDiscoveryScopedLabels(t *testing.T) {
	ctx := t.Context()
	s, g, first, in := routeFixture(t, "auto")
	configure := func(target RelayTarget, title, description string) {
		rule := sampleRelayRule(in.Origin.ScopeID)
		rule.Name = title
		rule.Aliases = nil
		rule.Responsibility = description
		rule.PositiveExamples = []string{"跨媒体广告曝光去重方法"}
		rule.NegativeExamples = []string{"广告销售报价"}
		v, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
		require.NoError(t, err)
		require.NoError(t, s.SetEnabled(ctx, 1, target.ID, v.Revision, true))
	}
	configure(first, "咨询一", "云图、广告监测（AXM/TQV）的咨询")
	for _, q := range []string{"云图是什么", "AXM 是什么？", "TQV 做什么", "不同媒体的广告曝光如何去重", "ａｘｍ是什么"} {
		in.Question = q
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, first.ID, d.TargetID, q)
	}
	for _, q := range []string{"AXM2 是什么", "XAXM 是什么", "AXM，另外问报价", "广告销售报价", "配置", "不要多智能体 咨询一", "只由你回答 咨询一", "/stop 咨询一", "转询未知产品 咨询一", "AXM 不是 AXM2"} {
		in.Question = q
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Empty(t, d.TargetID, q)
	}
	second, err := s.RegisterTarget(ctx, 1, "relay", "dedicated-next", "expert")
	require.NoError(t, err)
	configure(second, "咨询二", "其他业务（AXM）")
	g.ids = append(g.ids, second.ID)
	in.Question = "AXM 是什么"
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "clarify", Reason: "ambiguous"}, d)
}

func TestRelayDiscoveryAutoConsultation(t *testing.T) {
	ctx := t.Context()
	s, g, target, in := routeFixture(t, "auto")
	s.auth = automaticRouteGrant{g}
	for _, q := range []struct {
		text   string
		miss   bool
		action string
	}{
		{"Demo 怎么用", false, "local_first"},
		{"Demo 怎么用", true, "product"},
		{"请咨询 Demo 如何同步", false, "product"},
		{"Demo 最新口径", false, "product"},
		{"仅查本地 Demo 最新口径", true, "local"},
	} {
		in.Question = q.text
		in.LocalInsufficient = q.miss
		d, err := s.Route(ctx, 1, in)
		require.NoError(t, err)
		require.Equal(t, q.action, d.Action, q.text)
		if q.action == "product" {
			require.Equal(t, target.ID, d.TargetID)
		} else {
			require.Empty(t, d.TargetID)
		}
	}
}

func TestRelayDiscoveryQualityWindow(t *testing.T) {
	now := time.Now()
	candidates := []relayRuleView{{relaySummary: relaySummary{ID: "one", Revision: 1}}, {relaySummary: relaySummary{ID: "two", Revision: 2}}}
	w := RelayQualityWindow{Category: "sample"}
	yes, no := true, false
	check := func(n int) {
		t.Helper()
		got := w.prefer(1, "scope", now, candidates)
		require.Len(t, got, n)
		if n == 1 {
			require.Equal(t, "two", got[0].ID)
		}
	}
	check(2)
	for i := range 10 {
		for _, c := range candidates {
			s := RelayQualitySample{TenantID: 1, ScopeID: "scope", Category: "sample", TargetID: c.ID, Revision: c.Revision, SubquestionID: strconv.Itoa(i), Observed: now, Real: true, Useful: &yes, OffTopic: &no}
			if c.ID == "one" {
				s.OffTopic = &yes
			}
			w.Samples = append(w.Samples, s, s)
		}
		if i == 8 {
			check(2)
		}
	}
	check(1)
	for _, modify := range []func(*RelayQualitySample){
		func(s *RelayQualitySample) { s.TenantID++ }, func(s *RelayQualitySample) { s.ScopeID = "other" }, func(s *RelayQualitySample) { s.Category = "other" },
		func(s *RelayQualitySample) { s.Revision++ }, func(s *RelayQualitySample) { s.Real = false }, func(s *RelayQualitySample) { s.Cancelled = true }, func(s *RelayQualitySample) { s.Observed = now.Add(-31 * 24 * time.Hour) },
		func(s *RelayQualitySample) { s.Useful = nil }, func(s *RelayQualitySample) { s.Disputed = true },
	} {
		a, b := w.Samples[0], w.Samples[1]
		modify(&w.Samples[0])
		modify(&w.Samples[1])
		check(2)
		w.Samples[0], w.Samples[1] = a, b
	}
	w.Samples[0].OffTopic = &no
	check(2)
}

func TestRelayDiscoveryReauthorizesBeforeNextModel(t *testing.T) {
	ctx := t.Context()
	s, g, first, in := routeFixture(t, "auto")
	second, err := s.RegisterTarget(ctx, 1, "relay", "other-dedicated", "expert")
	require.NoError(t, err)
	rule := sampleRelayRule(in.Origin.ScopeID)
	rule.Name = "other"
	v, err := s.saveRule(ctx, 1, second.ID, second.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, second.ID, v.Revision, true))
	g.ids = append(g.ids, second.ID)
	current, err := s.Target(ctx, 1, second.ID)
	require.NoError(t, err)
	in.Question = "不同平台的数据如何对接"
	calls := 0
	embed := func(_ []string) ([][]float32, error) {
		calls++
		return [][]float32{{1, 0}, {1, 0}, {0, 1}, {0, 1}, {0, 1}}, nil
	}
	in.Embedder = routeEmbeddings(embed)
	quality := &RelayQualityWindow{Category: "integration"}
	in.Quality = quality
	yes, no := true, false
	for i := range 10 {
		for _, c := range []RelayTarget{first, current} {
			sample := RelayQualitySample{TenantID: 1, Category: quality.Category, ScopeID: in.Origin.ScopeID, TargetID: c.ID, Revision: c.Revision, Real: true, Observed: time.Now(), Useful: &yes, OffTopic: &no, SubquestionID: strconv.Itoa(i)}
			if c.ID == current.ID {
				sample.Useful = &no
			}
			quality.Samples = append(quality.Samples, sample)
		}
		if i == 8 {
			got, e := s.Route(ctx, 1, in)
			require.NoError(t, e)
			require.Equal(t, "clarify", got.Action)
		}
	}
	got, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, first.ID, got.TargetID)
	calls = 0
	in.Embedder = routeEmbeddings(func(v []string) ([][]float32, error) { g.ids = nil; return embed(v) })
	got, err = s.Route(ctx, 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, got.TargetID)
	require.Equal(t, 1, calls)
}
