package octointegration

import (
	"context"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type routeGrant struct {
	*relayCheck
	role  string
	ids   []string
	calls int
	agent string
}

func (g *routeGrant) AllowedRelayTargets(_ context.Context, tenant uint64, o RelayOrigin, agentID string) (string, []string, error) {
	g.calls++
	if agentID != g.agent || tenant != 1 || o.ChannelID != "im" {
		return "", nil, ErrRelayDenied
	}
	return g.role, g.ids, nil
}

type routeEmbeddings func([]string) ([][]float32, error)

func (f routeEmbeddings) BatchEmbed(_ context.Context, v []string) ([][]float32, error) { return f(v) }

func routeFixture(t *testing.T, policy string) (*RelayStore, *routeGrant, RelayTarget, RelayRouteInput) {
	t.Helper()
	s, c, target, scope, _ := relayAdminSetup(t)
	g := &routeGrant{relayCheck: c, role: "member", ids: []string{target.ID}, agent: "assistant"}
	s = NewStore(s.db).Relay(g)
	rule := sampleRelayRule(scope.ID)
	rule.Strategy = policy
	view, err := s.saveRule(t.Context(), 1, target.ID, target.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, view.Revision, true))
	target, err = s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	return s, g, target, RelayRouteInput{Origin: RelayOrigin{ChannelID: "im", ScopeID: scope.ID, UserID: "u", SessionID: "chat", Generation: 1}, AgentID: g.agent, Question: "Demo 如何同步"}
}

func TestRelayRoutePolicies(t *testing.T) {
	for strategy, action := range map[string]string{"auto": "product", "local_first": "local_first", "product_first": "product_first", "joint": "joint", "local_only": "local"} {
		t.Run(strategy, func(t *testing.T) {
			s, _, target, in := routeFixture(t, strategy)
			got, err := s.Route(t.Context(), 1, in)
			require.NoError(t, err)
			require.Equal(t, action, got.Action)
			if strategy == "local_only" {
				require.Empty(t, got.TargetID)
				return
			}
			if strategy == "local_first" {
				require.Empty(t, got.TargetID)
				in.LocalInsufficient = true
				got, err = s.Route(t.Context(), 1, in)
				require.NoError(t, err)
				require.Equal(t, "product", got.Action)
			}
			require.Equal(t, target.ID, got.TargetID)
			require.Equal(t, target.Revision, got.Revision)
			var count int64
			require.NoError(t, s.db.Model(&RelayTurn{}).Count(&count).Error)
			require.Zero(t, count)
		})
	}
}

func TestRelayRouteNoExternalIntent(t *testing.T) {
	s, g, target, in := routeFixture(t, "product_first")
	in.Embedder = routeEmbeddings(func([]string) ([][]float32, error) { t.Fatal("blocked question reached embedder"); return nil, nil })
	in.Product = "demo"
	for _, text := range []string{
		"/local demo", "/solo demo", "/no-external demo", "/stop Demo", "/clear",
	} {
		in.Question = text
		got, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Equal(t, localRelay("local_only"), got)
	}
	in.LocalOnly = true
	in.Question = "demo"
	_, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Zero(t, g.calls)
	in.LocalOnly = false
	for _, text := range []string{"Demo 合同", "Example 如何采购"} {
		in.Question = text
		got, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Empty(t, got.TargetID)
	}
	in.Question = "同步怎么设置"
	for _, id := range []string{target.ID, target.BotUID, target.GroupID, "another product"} {
		in.Product = id
		got, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err)
		require.Empty(t, got.TargetID)
	}
	in.Product = ""
	g.role = "admin"
	got, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Empty(t, got.TargetID)
	g.role = "member"
	in.AgentID = "unknown"
	_, err = s.Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
	_, err = NewStore(s.db).Relay(g.relayCheck).Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
}

func TestRelayRouteTrustedCandidatesAndAmbiguity(t *testing.T) {
	s, g, target, in := routeFixture(t, "auto")
	ctx := t.Context()
	second, err := s.RegisterTarget(ctx, 1, "relay", "dedicated-two", "expert")
	require.NoError(t, err)
	rule := sampleRelayRule(in.Origin.ScopeID)
	rule.Name = "Beta"
	view, err := s.saveRule(ctx, 1, second.ID, second.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, second.ID, view.Revision, true))
	got, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, got.TargetID)
	g.ids = append(g.ids, second.ID)
	got, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, "clarify", got.Action)
	require.Empty(t, got.TargetID)
	in.Product = "BETA"
	got, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, second.ID, got.TargetID)
	g.ids = []string{target.ID}
	got, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Empty(t, got.TargetID)
}

func TestRelayRouteSemanticRechecks(t *testing.T) {
	s, g, target, in := routeFixture(t, "auto")
	in.Question = "我要把数据接进来"
	embed := func(v []string) ([][]float32, error) {
		require.Equal(t, []string{in.Question, "配置与使用", "同步怎么设置", "Example 如何采购", "合同"}, v)
		return [][]float32{{1, 0}, {0, 1}, {1, 0}, {0, 1}, {0, 1}}, nil
	}
	in.Embedder = routeEmbeddings(embed)
	got, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "product", TargetID: target.ID, Revision: target.Revision, Reason: "semantic"}, got)
	in.Embedder = routeEmbeddings(func(v []string) ([][]float32, error) {
		vectors, err := embed(v)
		vectors[3] = vectors[0]
		return vectors, err
	})
	got, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Empty(t, got.TargetID)
	in.Embedder = routeEmbeddings(func(v []string) ([][]float32, error) {
		vectors, err := embed(v)
		vectors[1] = []float32{float32(math.NaN()), 0}
		return vectors, err
	})
	_, err = s.Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrInvalid)
	in.Embedder = routeEmbeddings(func(v []string) ([][]float32, error) { g.ids = nil; return embed(v) })
	got, err = s.Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, got.TargetID)
	g.ids = []string{target.ID}
	in.Embedder = routeEmbeddings(func(v []string) ([][]float32, error) {
		require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, target.Revision, false))
		return embed(v)
	})
	got, err = s.Route(t.Context(), 1, in)
	require.ErrorIs(t, err, ErrRelayDenied)
	require.Empty(t, got.TargetID)
}

func TestRelayRouteDeliveredFollowupOnly(t *testing.T) {
	s, grant, target, in := routeFixture(t, "auto")
	ctx := t.Context()
	turn, err := s.BeginTurn(ctx, 1, target.ID, target.Revision, in.Origin, "thread", "original", time.Now().Add(time.Minute))
	require.NoError(t, err)
	in.Question = "那下一个步骤呢"
	in.FollowupTurnID = turn.ID
	got, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Empty(t, got.TargetID)
	for _, item := range [][2]string{{"asking", ""}, {"waiting", "q"}, {"ready", "answer"}, {"delivering", ""}, {"delivered", "receipt"}} {
		require.NoError(t, s.Advance(ctx, 1, in.Origin, turn.ID, item[0], item[1], 1))
	}
	got, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, got.TargetID)
	require.Equal(t, "followup", got.Reason)
	other, err := s.RegisterTarget(ctx, 1, "relay", "dedicated-two", "expert")
	require.NoError(t, err)
	second := sampleRelayRule(in.Origin.ScopeID)
	second.Name, second.Aliases = "Beta", nil
	view, err := s.saveRule(ctx, 1, other.ID, other.Revision, second)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, other.ID, view.Revision, true))
	grant.ids = append(grant.ids, other.ID)
	cross := in
	cross.Question = "和 Beta 比有什么优势"
	got, err = s.Route(ctx, 1, cross)
	require.NoError(t, err)
	require.Equal(t, "clarify", got.Action)
	require.Empty(t, got.TargetID)
	for _, change := range []func(*RelayOrigin){
		func(o *RelayOrigin) { o.UserID = "other" },
		func(o *RelayOrigin) { o.Generation++ },
		func(o *RelayOrigin) { o.SessionID = "other" },
		func(o *RelayOrigin) { o.ScopeID = "other" },
	} {
		next := in
		change(&next.Origin)
		got, err = s.Route(ctx, 1, next)
		require.True(t, err == nil || errors.Is(err, ErrRelayDenied))
		require.Empty(t, got.TargetID)
	}
}

func TestRelayRouteShortProductName(t *testing.T) {
	rule := &RelayRule{Name: "Example", Aliases: []string{"AI"}}
	rule.ScopeIDs = []string{"a"}
	rule.Roles = []string{"member"}
	for question, want := range map[string]string{"mail demo_example": "no_match", "mail 中如何用 AI？": "alias", "我想知道AI如何使用": "alias", "Example": "name"} {
		_, why := rule.preview(question, "a", "member", false)
		require.Equal(t, want, why)
	}
	_, why := rule.preview("AI", "a", "member", true)
	require.Equal(t, "local_only", why)
}

// Freeze legacy decisions without invoking an embedder or transport. Compare
// new discovery against these inputs before retiring the old route.
func TestRelayRouteLegacyBaseline(t *testing.T) {
	ctx := t.Context()
	s, grant, target, in := routeFixture(t, "auto")
	rule := sampleRelayRule(in.Origin.ScopeID)
	rule.Responsibility = "负责广告监测原理、地域编码映射（QXZ）"
	saved, err := s.saveRule(ctx, 1, target.ID, target.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, target.ID, saved.Revision, true))
	current, err := s.Target(ctx, 1, target.ID)
	require.NoError(t, err)
	rule.Aliases = []string{"QXZ"}
	_, err = s.saveRule(ctx, 1, target.ID, target.Revision, rule)
	require.ErrorIs(t, err, errStalePreview)
	rule.Aliases = []string{"QXZ", "QXZ"}
	_, err = s.saveRule(ctx, 1, target.ID, current.Revision, rule)
	require.ErrorIs(t, err, ErrInvalid)
	for _, tc := range []struct{ id, question, action, reason string }{
		{"short-in-description", "QXZ 是什么？", "local", "no_match"},
		{"direct", "一加一是多少？", "local", "no_match"},
		{"named", "请问 Demo 今天的更新有哪些？", "product", "mention"},
		{"positive-example", "同步怎么设置", "product", "example"},
		{"switch", "/stop", "local", "local_only"},
		{"restrict", "/local Demo 如何同步", "local", "local_only"},
		{"excluded", "Demo 合同", "local", "unavailable"},
	} {
		t.Run(tc.id, func(t *testing.T) {
			q := in
			q.Question = tc.question
			got, err := s.Route(ctx, 1, q)
			require.NoError(t, err)
			want := RelayDecision{Action: tc.action, Reason: tc.reason}
			if tc.action == "product" {
				want.TargetID = target.ID
				want.Revision = current.Revision
			}
			require.Equal(t, want, got)
		})
	}
	other := in
	other.Origin.ScopeID = "other"
	got, err := s.Route(ctx, 1, other)
	require.Empty(t, got.TargetID)
	require.Equal(t, "local", got.Action)
	if err != nil {
		require.ErrorIs(t, err, ErrRelayDenied)
	}
	grant.ids = nil
	got, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, localRelay("unavailable"), got)
}

func TestRelayRouteTurnRestrictionsDoNotGrantAccess(t *testing.T) {
	s, g, target, in := routeFixture(t, "auto")
	in.Question = "不用内部协作，但可以咨询产品 Demo 如何配置"
	d, err := s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Equal(t, target.ID, d.TargetID)
	g.ids = nil
	d, err = s.Route(t.Context(), 1, in)
	require.NoError(t, err)
	require.Empty(t, d.TargetID)
}

func TestRelayRouteNoInternalAllowsExternalAndRejectsUnknownSlash(t *testing.T) {
	s, _, target, in := routeFixture(t, "auto")
	for _, q := range []string{
		"/no-internal Demo 如何同步",
		"/no-internal@octo_bot Demo 如何同步",
	} {
		require.False(t, relayLocalOnly(q), q)
		require.True(t, RelayDisclosureSafe(q, true), q)
		in.Question = q
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, q)
		require.Equal(t, "product", d.Action, q)
		require.Equal(t, target.ID, d.TargetID, q)
	}
	for _, blocked := range []string{
		"/unknown Demo 如何同步",
		"/local Demo 如何同步",
		"/solo Demo 如何同步",
		"/no-external Demo 如何同步",
	} {
		require.True(t, relayLocalOnly(blocked), blocked)
		in.Question = blocked
		d, err := s.Route(t.Context(), 1, in)
		require.NoError(t, err, blocked)
		require.Equal(t, localRelay("local_only"), d, blocked)
	}
}

func TestRelayRouteDynamicExternalPolicyBounds(t *testing.T) {
	ctx := t.Context()

	// Defaults when unconfigured: 3 batch / 16 turn calls.
	batch, ok := effectiveRelayMaxBatch(ctx, 0)
	require.True(t, ok)
	require.Equal(t, types.DefaultExternalMaxBatch, batch)
	calls, ok := effectiveRelayMaxTurnCalls(ctx, 0)
	require.True(t, ok)
	require.Equal(t, types.DefaultExternalMaxTurnCalls, calls)

	// Explicit limits up to 8 / 32, clamped at MaxExternalMaxBatch / MaxExternalMaxTurnCalls.
	batch, ok = effectiveRelayMaxBatch(ctx, 6)
	require.True(t, ok)
	require.Equal(t, 6, batch)
	batch, ok = effectiveRelayMaxBatch(ctx, 10)
	require.True(t, ok)
	require.Equal(t, types.MaxExternalMaxBatch, batch)
	calls, ok = effectiveRelayMaxTurnCalls(ctx, 32)
	require.True(t, ok)
	require.Equal(t, 32, calls)
	calls, ok = effectiveRelayMaxTurnCalls(ctx, 48)
	require.True(t, ok)
	require.Equal(t, types.MaxExternalMaxTurnCalls, calls)

	// Context CollaborationConfig can supply or narrow limits, never widen above explicit.
	ctxCfg := types.WithCollaborationConfig(ctx, &types.CollaborationConfig{
		Mode:                 types.CollaborationModeAuto,
		ExternalMaxBatch:     6,
		ExternalMaxTurnCalls: 24,
	})
	batch, ok = effectiveRelayMaxBatch(ctxCfg, 0)
	require.True(t, ok)
	require.Equal(t, 6, batch)
	batch, ok = effectiveRelayMaxBatch(ctxCfg, 8)
	require.True(t, ok)
	require.Equal(t, 6, batch)
	batch, ok = effectiveRelayMaxBatch(ctxCfg, 4)
	require.True(t, ok)
	require.Equal(t, 4, batch)

	calls, ok = effectiveRelayMaxTurnCalls(ctxCfg, 0)
	require.True(t, ok)
	require.Equal(t, 24, calls)
	calls, ok = effectiveRelayMaxTurnCalls(ctxCfg, 32)
	require.True(t, ok)
	require.Equal(t, 24, calls)

	// Negative limits fail closed.
	_, ok = effectiveRelayMaxBatch(ctx, -1)
	require.False(t, ok)
	_, ok = effectiveRelayMaxTurnCalls(ctx, -1)
	require.False(t, ok)

	s, _, _, in := routeFixture(t, "auto")
	in.ExternalMaxBatch = -1
	_, err := s.Route(ctx, 1, in)
	require.ErrorIs(t, err, ErrInvalid)
	in.ExternalMaxBatch = 0
	in.ExternalMaxTurnCalls = -1
	_, err = s.Route(ctx, 1, in)
	require.ErrorIs(t, err, ErrInvalid)
}
