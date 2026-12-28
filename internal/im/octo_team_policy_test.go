package im

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm/clause"
)

func TestOctoTeamPolicyValidation(t *testing.T) {
	defaults := OctoTeamPolicy{
		Mode: "auto", MaxConcurrency: 4, TimeoutSeconds: 0,
		PolicyVersion: types.CollaborationPolicyVersion,
		ProgressCard:  true, ShowNames: true, ShowTools: true, AllowAdminStop: true,
	}
	if got, err := ReadOctoTeamPolicy(nil); err != nil || !reflect.DeepEqual(got, defaults) {
		t.Fatalf("missing field must use the channel defaults: %+v, %v", got, err)
	}
	for _, input := range []string{
		`null`, `[]`, `false`, `{"mode":""}`, `{"mode":"force"}`, `{"Mode":"auto"}`,
		`{"max_concurrency":null}`, `{"max_concurrency":0}`, `{"max_concurrency":5}`,
		`{"max_concurrency":1.2}`, `{"timeout_seconds":"600"}`, `{"timeout_seconds":9}`,
		`{"timeout_seconds":3601}`, `{"progress_card":"false"}`, `{"show_tools":1}`,
		`{"show_names":null}`, `{"allow_admin_stop":0}`, `{"show_costs":true}`,
		`{"allow_cross_group":true}`, `{"members":[{"name":"other"}]}`,
	} {
		cfg, err := ParseCredentials([]byte(`{"collaboration":` + input + `}`))
		if err != nil {
			t.Fatal(err)
		}
		got, err := ReadOctoTeamPolicy(cfg)
		if err == nil || got.Mode != "off" || got.ProgressCard || got.ShowNames || got.ShowTools || got.AllowAdminStop {
			t.Errorf("unsafe policy accepted: %s, %+v", input, got)
		}
	}
	for _, ch := range []*IMChannel{nil, {Platform: "other"}, {Platform: "octo", Credentials: Credentials("invalid")}} {
		if OctoTeamPolicyFor(ch).Mode != "off" {
			t.Error("invalid or unrelated channels must not opt in")
		}
	}
}

func TestOctoTeamPolicyPreservesExplicitChoices(t *testing.T) {
	base := IMChannel{
		Platform: "octo", Credentials: Credentials(`{"account_id":"a","bot_uid":"b","allowed_dm_uids":["peer"],
			"collaboration":{"mode":"off","progress_card":false,"allow_admin_stop":false,"show_names":false,"show_tools":false}}`),
	}
	legacy := base
	legacy.Credentials = Credentials(`{"account_id":"a","bot_uid":"b","allowed_dm_uids":["peer"]}`)
	if err := PrepareOctoTeamSave(&base, &legacy); err != nil {
		t.Fatal(err)
	}
	if p := OctoTeamPolicyFor(&legacy); p.Mode != "off" || p.ProgressCard || p.AllowAdminStop || p.ShowTools || p.ShowNames {
		t.Fatalf("older editor reset disabled settings: %+v", p)
	}
	next := legacy
	next.Credentials = Credentials(`{"collaboration":{"mode":"required","max_concurrency":1,"timeout_seconds":10}}`)
	if err := PrepareOctoTeamSave(&legacy, &next); err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseCredentials(next.Credentials)
	if err != nil || cfg["bot_uid"] != "b" || !reflect.DeepEqual(cfg["allowed_dm_uids"], []any{"peer"}) {
		t.Fatalf("collaboration-only edit lost other settings: %v", err)
	}
	want := OctoTeamPolicy{Mode: "required", MaxConcurrency: 1, TimeoutSeconds: 10}
	if got := OctoTeamPolicyFor(&next); !reflect.DeepEqual(got, want) {
		t.Fatalf("partial update: %+v, want %+v", got, want)
	}
	bad := next
	bad.Credentials = Credentials(`{"collaboration":{"show_tools":null}}`)
	if err := PrepareOctoTeamSave(&next, &bad); err == nil {
		t.Fatal("null must not reset an administrator setting")
	}
}

func TestOctoTeamPolicyVersionUpgradeAndReadback(t *testing.T) {
	channel := &IMChannel{
		Platform: "octo", TenantID: 1,
		Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"mode":"auto","max_concurrency":4}}`),
	}
	legacy := OctoTeamPolicyFor(channel)
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, legacy.TimeoutSeconds)
	require.Zero(t, legacy.PolicyVersion)

	// A v1.4 save explicitly chooses unlimited and persists enough metadata
	// for later readers to distinguish it from a legacy omission.
	next := *channel
	next.Credentials = Credentials(`{"collaboration":{"policy_version":1,"mode":"required","max_concurrency":2,"timeout_seconds":0}}`)
	require.NoError(t, PrepareOctoTeamSave(channel, &next))
	saved := OctoTeamPolicyFor(&next)
	require.Equal(t, 1, saved.PolicyVersion)
	require.Equal(t, types.CollaborationPolicyVersion, saved.PolicyVersion)
	require.Zero(t, saved.TimeoutSeconds)
	require.Contains(t, saved.PolicyExplicit, types.CollaborationFieldTimeoutSeconds)

	// An older editor's partial update cannot turn the saved unlimited value
	// back into the legacy default or discard other quota fields.
	oldEdit := next
	oldEdit.Credentials = Credentials(`{"collaboration":{"mode":"auto"}}`)
	require.NoError(t, PrepareOctoTeamSave(&next, &oldEdit))
	readback := OctoTeamPolicyFor(&oldEdit)
	require.Equal(t, types.CollaborationModeAuto, readback.Mode)
	require.Equal(t, types.CollaborationPolicyVersion, readback.PolicyVersion)
	require.Zero(t, readback.TimeoutSeconds)

	// A pre-v1.4 row that stored zero could not express explicit unlimited.
	// Reading it keeps the legacy 600-second value with review pending instead
	// of disabling the channel or silently widening it.
	legacyZero := &IMChannel{
		Platform: "octo", TenantID: 1,
		Credentials: Credentials(`{"collaboration":{"mode":"auto","max_concurrency":4,"timeout_seconds":0}}`),
	}
	readLegacyZero := OctoTeamPolicyFor(legacyZero)
	require.Equal(t, types.CollaborationModeAuto, readLegacyZero.Mode)
	require.Zero(t, readLegacyZero.PolicyVersion)
	require.Equal(t, int(types.CollaborationLegacyTimeoutSeconds), readLegacyZero.TimeoutSeconds)
}

func TestPreviewOctoTeamPolicyMatchesAuthoritativeSave(t *testing.T) {
	current := &IMChannel{
		Platform: "octo", TenantID: 1,
		Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"policy_version":1,"mode":"required",` +
			`"max_concurrency":2,"timeout_seconds":1800,"policy_explicit":["mode","max_concurrency","timeout_seconds"]}}`),
	}
	// A partial draft must retain stored concurrency/timeout instead of
	// falling back to defaults, and must equal what PrepareOctoTeamSave stores.
	for _, patch := range []string{
		`{"mode":"auto"}`,
		`{"mode":"auto","timeout_seconds":0,"policy_version":1,"policy_explicit":["mode","timeout_seconds"]}`,
		`{"progress_card":false,"show_names":false}`,
	} {
		preview, err := PreviewOctoTeamPolicy(current, json.RawMessage(patch))
		require.NoError(t, err, patch)
		next := *current
		next.Credentials = Credentials(`{"collaboration":` + patch + `}`)
		require.NoError(t, PrepareOctoTeamSave(current, &next), patch)
		require.True(t, equalOctoTeamPolicy(preview, OctoTeamPolicyFor(&next)), patch)
	}
	// Stored state is not mutated and an empty patch cannot preview a write.
	preview, err := PreviewOctoTeamPolicy(current, json.RawMessage(`{"mode":"auto"}`))
	require.NoError(t, err)
	require.Equal(t, types.CollaborationModeRequired, OctoTeamPolicyFor(current).Mode)
	require.Equal(t, types.CollaborationModeAuto, preview.Mode)
	require.Equal(t, 2, preview.MaxConcurrency)
	require.Equal(t, 1800, preview.TimeoutSeconds)
	for _, bad := range []string{
		``, `null`, `[]`, `{"mode":"force"}`, `{"model_call_limit":5}`,
		`{"token_limit":1000}`, `{"cost_limit_micros":10}`, `{"members":[]}`, `{"unknown":true}`,
		`{"policy_explicit":["model_call_limit"]}`,
	} {
		_, err := PreviewOctoTeamPolicy(current, json.RawMessage(bad))
		require.Error(t, err, bad)
	}

	// Legacy channels upgrading explicitly keep 600 seconds unless the
	// administrator writes a new timeout, matching the real save path.
	legacy := &IMChannel{
		Platform: "octo", TenantID: 1,
		Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"mode":"auto"}}`),
	}
	legacyPreview, err := PreviewOctoTeamPolicy(legacy, json.RawMessage(`{"policy_version":1,"mode":"required"}`))
	require.NoError(t, err)
	require.Equal(t, types.CollaborationPolicyVersion, legacyPreview.PolicyVersion)
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, legacyPreview.TimeoutSeconds)
	require.Equal(t, 4, legacyPreview.MaxConcurrency)

	// New channels follow PrepareOctoTeamSave(nil, ...) for both v1.4 and
	// legacy clients.
	for _, patch := range []string{
		`{"policy_version":1,"mode":"auto","max_concurrency":3,"timeout_seconds":0}`,
		`{"mode":"auto","max_concurrency":3}`,
	} {
		preview, err := PreviewOctoTeamPolicy(nil, json.RawMessage(patch))
		require.NoError(t, err, patch)
		next := &IMChannel{Platform: "octo", Credentials: Credentials(`{"collaboration":` + patch + `}`)}
		require.NoError(t, PrepareOctoTeamSave(nil, next), patch)
		require.True(t, equalOctoTeamPolicy(preview, OctoTeamPolicyFor(next)), patch)
	}
}

func TestOctoPolicyAppliesAgentQuotasAndLegacyReview(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, PolicyVersion: types.CollaborationPolicyVersion,
		MaxConcurrency: 4, TimeoutSeconds: 0, ModelCallLimit: 12,
		TokenLimit: 1_000_000, CostLimitMicros: 500_000, CostCurrency: "CNY",
		Members: []types.CollaborationMember{{Name: "first", SkillNames: []string{}}},
	}
	msg.Content = "请用三个智能体分别调查"
	plan := octoPlanForTest(ch, msg, agent, []string{"kb"})
	require.NotNil(t, plan)
	require.Equal(t, 12, plan.ModelCallLimit)
	require.Equal(t, int64(1_000_000), plan.TokenLimit)
	require.Equal(t, int64(500_000), plan.CostLimitMicros)
	require.Equal(t, "CNY", plan.CostCurrency)
	require.Zero(t, plan.TimeoutSeconds)
	require.Equal(t, types.CollaborationPolicyVersion, plan.PolicyVersion)

	legacy := *ch
	legacy.Credentials = Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"mode":"auto","max_concurrency":4}}`)
	policy, resolution := resolveOctoAgentPolicy(&legacy, agent.Config.Collaboration)
	require.Equal(t, int(types.CollaborationLegacyTimeoutSeconds), policy.TimeoutSeconds)
	require.True(t, resolution.View.RequiresReview)
	require.Equal(t, int64(types.CollaborationLegacyTimeoutSeconds), resolution.View.TimeoutSeconds.Value)
}

func TestOctoTeamCredentialsUpdate(t *testing.T) {
	base := Credentials(`{"account_id":"a","bot_uid":"b","allowed_dm_uids":["owner"]}`)
	changed := Credentials(`{"allowed_dm_uids":["owner"],"bot_uid":"b","account_id":"a","collaboration":{"mode":"off"}}`)
	for _, dialect := range []string{"postgres", "sqlite"} {
		result, err := octoTeamCredentialsUpdate(dialect, base, changed)
		expr, ok := result.(clause.Expr)
		if err != nil || !ok || len(expr.Vars) != 1 || !strings.Contains(expr.SQL, "collaboration") {
			t.Fatalf("%s did not use a single parameterized team patch: %v", dialect, err)
		}
		patch, ok := expr.Vars[0].(Credentials)
		if !ok || string(patch) != `{"mode":"off"}` {
			t.Fatal("the patch must bind only the policy through the existing encrypted credential type")
		}
		newIdentity := Credentials(`{"account_id":"a","bot_uid":"changed","collaboration":{"mode":"off"}}`)
		full, err := octoTeamCredentialsUpdate(dialect, base, newIdentity)
		if err != nil || !reflect.DeepEqual(full, newIdentity) {
			t.Fatal("a real identity change needs the ordinary full update")
		}
	}
}

func octoPlanForTest(ch *IMChannel, msg *IncomingMessage, agent *types.CustomAgent, ids []string) *types.CollaborationConfig {
	plan, _ := octoCollaborationPlan(ch, msg, agent, ids)
	return plan
}

func octoTeamFixture() (*IMChannel, *IncomingMessage, *types.CustomAgent) {
	return &IMChannel{
			Platform: "octo", TenantID: 1, AgentID: "agent", Enabled: true,
			Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"policy_version":1,"mode":"auto","max_concurrency":4,"timeout_seconds":0}}`),
		}, &IncomingMessage{
			Platform: "octo", ChatType: ChatTypeGroup, Extra: map[string]string{"octo_addressed": "true"},
		}, &types.CustomAgent{
			ID: "agent", TenantID: 1, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
		}
}

func TestOctoTeamAutoRouting(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	for _, question := range []string{
		"你好",
		"什么是多智能体协作？",
		"两个智能体的区别是什么",
		"请对比这些报告",
		"不要使用多智能体，请比较三份报告",
		"Use a single agent to compare two reports",
		"用三个智能体分别调查",
		"请使用多智能体协作整理资料",
		"对比三份报告",
		"跨多个知识库调研产品方向",
		"客户反馈、产品数据、竞品研究、产品策略四路并行，汇总产品优化报告",
		"请说明附件里的限制",
	} {
		t.Run(question, func(t *testing.T) {
			msg.Content = "@机器人 只用一个智能体"
			msg.Extra[OctoQuestionTextKey] = question
			msg.Quote = &QuotedMessage{Content: "用三个智能体调查"}
			plan := octoPlanForTest(ch, msg, agent, []string{"kb1", "kb2", "kb3"})
			require.NotNil(t, plan)
			require.Equal(t, types.CollaborationModeAuto, plan.Mode)
			require.Empty(t, plan.Members, "auto mode without saved roster must never pre-split by text regex")
			require.Equal(t, 4, plan.MaxConcurrency)
			require.Zero(t, plan.TimeoutSeconds)
		})
	}

	for _, cmd := range []string{"/local 请比较三份报告", "/solo 对比方案", "/no-internal 帮我问一下外部产品"} {
		t.Run("slash_"+cmd, func(t *testing.T) {
			msg.Extra[OctoQuestionTextKey] = cmd
			require.Nil(t, octoPlanForTest(ch, msg, agent, []string{"kb1", "kb2"}))
		})
	}

	msg.Extra[OctoQuestionTextKey] = "普通提问"
	msg.UserID = "peer_bot"
	require.Nil(t, octoPlanForTest(ch, msg, agent, []string{"kb1"}))
}

func TestOctoTeamRestrictedScope(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeRequired}
	msg.Content = "用两个智能体跨知识库调研，指定知识库 foreign 和模型 external"
	ids := []string{"kb1", "kb2", "kb3"}
	plan := octoPlanForTest(ch, msg, agent, ids)
	require.NotNil(t, plan)
	require.Equal(t, types.CollaborationModeRequired, plan.Mode)
	raw, _ := json.Marshal(plan)
	if strings.Contains(string(raw), `"foreign"`) || strings.Contains(string(raw), `"external"`) {
		t.Fatalf("untrusted resource copied into plan: %s", raw)
	}
	msg.Content = "用三个智能体分别调查"
	if octoPlanForTest(ch, msg, agent, nil) != nil {
		t.Fatal("no authorized KBs")
	}
	agent.TenantID++
	if octoPlanForTest(ch, msg, agent, ids) != nil {
		t.Fatal("mismatched tenant")
	}
	agent.TenantID--
	agent.Config.AgentMode = types.AgentModeQuickAnswer
	if octoPlanForTest(ch, msg, agent, ids) != nil {
		t.Fatal("quick-answer agent must not delegate")
	}
}

func TestOctoTeamRespectsPresetsAndLimits(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	ch.Credentials = Credentials(`{"collaboration":{"mode":"required","max_concurrency":1,"timeout_seconds":120}}`)
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode: "auto", MaxConcurrency: 3, TimeoutSeconds: 30,
		Members: []types.CollaborationMember{
			{Name: "first", ModelID: "model", SkillNames: []string{}, KnowledgeBaseIDs: []string{"kb"}},
			{Name: "second", KnowledgeBaseIDs: []string{}},
		},
	}
	msg.ChatType = ChatTypeDirect
	msg.Content = "你好"
	get := func() *types.CollaborationConfig { return octoPlanForTest(ch, msg, agent, []string{"kb"}) }
	plan := get()
	if plan == nil || plan.MaxConcurrency != 1 || plan.TimeoutSeconds != 30 || len(plan.Members) != 2 ||
		plan.Members[0].SkillNames == nil || plan.Members[1].KnowledgeBaseIDs == nil {
		t.Fatalf("must queue a detached copy of the restricted team: %+v", plan)
	}
	plan.Members[0].KnowledgeBaseIDs[0] = "outside"
	msg.Content = "请用三个智能体分别调查"
	if plan := get(); plan == nil || len(plan.Members) != 2 || plan.Members[0].KnowledgeBaseIDs[0] != "kb" {
		t.Fatalf("must not mutate or expand the template: %+v", plan)
	}
	agent.Config.Collaboration.Members[0].KnowledgeBaseIDs[0] = "foreign"
	if get() != nil {
		t.Fatal("member KB outside the authorized scope")
	}
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: "off"}
	if get() != nil {
		t.Fatal("agent explicitly disabled collaboration")
	}
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: "required"}
	msg.Content = "不要使用多智能体"
	if get() == nil {
		t.Fatal("natural language string must not opt out via regex")
	}
	msg.Content = "/local 请单独回答"
	if get() != nil {
		t.Fatal("explicit slash command opt-out must work")
	}
	msg.Content = "请用三个智能体分别调查"
	ch.Credentials = Credentials(`{"collaboration":{"mode":"off"}}`)
	if get() != nil {
		t.Fatal("channel explicitly disabled collaboration")
	}
	ch.Credentials = Credentials(`{"collaboration":{"mode":"auto"}}`)
	msg.FileName = "用三个智能体分别调查.pdf"
	msg.Content = fileOnlyQAContent(msg.FileName)
	if get() != nil {
		t.Fatal("an attachment name cannot ask for collaboration")
	}
}

func TestOctoTeamFallbackNotice(t *testing.T) {
	for _, tt := range []struct {
		name       string
		mode       string
		question   string
		member     types.CollaborationMember
		wantNotice bool
	}{
		{"off simple", "off", "你好", types.CollaborationMember{}, false},
		{"opt out slash", "required", "/no-internal 帮我问下", types.CollaborationMember{}, false},
		{"unsupported agent required", "required", "请分析销量", types.CollaborationMember{AgentID: "other"}, true},
		{"unsupported skill required", "required", "请分析销量", types.CollaborationMember{SkillNames: []string{"private"}}, true},
		{"unavailable scope required", "required", "请分析销量", types.CollaborationMember{KnowledgeBaseIDs: []string{"foreign"}}, true},
		{"silent auto", "auto", "对比两份报告", types.CollaborationMember{SkillNames: []string{"private"}}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ch, msg, agent := octoTeamFixture()
			ch.Credentials = Credentials(`{"collaboration":{"policy_version":1,"mode":"` + tt.mode + `","timeout_seconds":0}}`)
			msg.Content = tt.question
			member := tt.member
			member.Name, member.Role = "sensitive", "private"
			agent.Config.Collaboration = &types.CollaborationConfig{
				Mode: "auto", Members: []types.CollaborationMember{member, {Name: "peer"}},
			}
			plan, notice := octoCollaborationPlan(ch, msg, agent, []string{"kb"})
			if plan != nil || (notice != "") != tt.wantNotice {
				t.Fatalf("unexpected fallback: plan=%+v, notice=%q", plan, notice)
			}
			for _, value := range []string{"sensitive", "private", "foreign", "other"} {
				if strings.Contains(notice, value) {
					t.Fatal("member details must not be disclosed")
				}
			}
		})
	}
}

func TestOctoTeamPresetOffersRolesWithoutForcingDispatch(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{
		{Name: "audit", Role: "核对定义", KnowledgeBaseIDs: []string{"kb"}},
		{Name: "editor", Role: "整理摘要", KnowledgeBaseIDs: []string{"kb"}},
	}}
	for _, q := range []string{"你好", "维度的例子呢？能核一下吗？", "客户反馈和竞品研究，分别比较产品策略", "对比三份报告", "不要使用多智能体"} {
		msg.Content = q
		plan := octoPlanForTest(ch, msg, agent, []string{"kb"})
		if plan == nil || plan.Mode != types.CollaborationModeAuto || !reflect.DeepEqual(plan.Members, agent.Config.Collaboration.Members) {
			t.Fatalf("expected optional authorized roster for %q: %+v", q, plan)
		}
	}
	msg.Content = "/no-internal 核对定义"
	if octoPlanForTest(ch, msg, agent, []string{"kb"}) != nil {
		t.Fatal("slash opt out ignored")
	}
	msg.Content = "核对定义"
	if octoPlanForTest(ch, msg, agent, []string{"other"}) != nil {
		t.Fatal("unavailable knowledge")
	}
}

func TestOctoTeamAutomaticTemporaryWorkersRemainOptional(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, MaxConcurrency: 2}
	for _, q := range []string{"核下结果", "对比三份报告", "客户反馈和竞品研究，分别比较产品策略", "请只用一个智能体"} {
		msg.Content = q
		plan := octoPlanForTest(ch, msg, agent, []string{"kb"})
		if plan == nil || plan.Mode != types.CollaborationModeAuto || len(plan.Members) != 0 || plan.MaxConcurrency != 2 {
			t.Fatalf("unexpected automatic plan for %q: %+v", q, plan)
		}
	}
	msg.Content = "/solo 单独处理"
	if octoPlanForTest(ch, msg, agent, []string{"kb"}) != nil {
		t.Fatal("slash opt out ignored")
	}
}

func TestAutomaticTeamDefaultsMatchExplicitAuto(t *testing.T) {
	ch, msg, a := octoTeamFixture()
	for _, q := range []string{"对比三份报告", "请分别研究欧洲、亚洲和北美市场", "帮我准备明天的会谈", "你好", "同一个指标？能举例吗？"} {
		msg.Content = q
		a.Config.Collaboration = nil
		implicit := octoPlanForTest(ch, msg, a, []string{"kb"})
		a.Config.Collaboration = &types.CollaborationConfig{
			Mode: "auto", PolicyVersion: types.CollaborationPolicyVersion,
		}
		explicit := octoPlanForTest(ch, msg, a, []string{"kb"})
		if implicit == nil || implicit.Mode != "auto" || len(implicit.Members) != 0 || !reflect.DeepEqual(implicit, explicit) {
			t.Fatalf("%q: default=%+v auto=%+v", q, implicit, explicit)
		}
	}
}

func TestOctoRosterPreservesReviewerWithoutPunctuationRouting(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, Members: []types.CollaborationMember{{Name: "first"}, {Name: "second"}, {Name: "review"}}}
	for _, q := range []string{"请用两个智能体，分别分析产品、客户、风险", "请分别分析产品与客户", "分别分析产品、客户、风险、成本、收益"} {
		msg.Content = q
		plan, notice := octoCollaborationPlan(ch, msg, agent, []string{"kb"})
		if notice != "" || plan == nil || plan.Mode != types.CollaborationModeAuto || !reflect.DeepEqual(plan.Members, agent.Config.Collaboration.Members) {
			t.Fatalf("truncated role catalog: %q %+v", q, plan)
		}
	}
}

func TestT0435SimpleRequestStaysDirectWhileRequiredAndOffArePreserved(t *testing.T) {
	ch, msg, agent := octoTeamFixture()
	agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
	msg.Content = "帮我解释这个指标，简单说明即可"
	plan := octoPlanForTest(ch, msg, agent, []string{"kb"})
	require.NotNil(t, plan)
	require.Equal(t, types.CollaborationModeAuto, plan.Mode)
	require.Empty(t, plan.Members, "auto mode offers the lead an on-demand choice without pre-assigning workers")

	agent.Config.Collaboration.Mode = types.CollaborationModeRequired
	msg.Content = "请分析销量并给出建议"
	plan = octoPlanForTest(ch, msg, agent, []string{"kb"})
	require.NotNil(t, plan)
	require.Equal(t, types.CollaborationModeRequired, plan.Mode)
	require.NotEmpty(t, plan.Members, "required mode still pre-admits its authorized work")

	agent.Config.Collaboration.Mode = types.CollaborationModeOff
	require.Nil(t, octoPlanForTest(ch, msg, agent, []string{"kb"}))
}

func TestOctoTeamPolicyExternalLimitsAllowlistAndResolution(t *testing.T) {
	ch := &IMChannel{
		Platform: "octo", TenantID: 1, AgentID: "agent", Enabled: true,
		Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"policy_version":1,"mode":"auto","max_concurrency":4,"timeout_seconds":0,"external_max_batch":6,"external_max_turn_calls":24}}`),
	}
	policy := OctoTeamPolicyFor(ch)
	require.Equal(t, 6, policy.ExternalMaxBatch)
	require.Equal(t, 24, policy.ExternalMaxTurnCalls)
	require.Equal(t, 6, policy.CollaborationConfig().ExternalMaxBatch)
	require.Equal(t, 24, policy.CollaborationConfig().ExternalMaxTurnCalls)

	// Patch allowlist accepts external_max_batch (1..8) & external_max_turn_calls (1..32)
	// and rejects out-of-range or null values.
	preview, err := PreviewOctoTeamPolicy(ch, json.RawMessage(`{"external_max_batch":8,"external_max_turn_calls":32}`))
	require.NoError(t, err)
	require.Equal(t, 8, preview.ExternalMaxBatch)
	require.Equal(t, 32, preview.ExternalMaxTurnCalls)
	require.Contains(t, preview.PolicyExplicit, types.CollaborationFieldExternalMaxBatch)
	require.Contains(t, preview.PolicyExplicit, types.CollaborationFieldExternalMaxTurnCalls)

	for _, bad := range []string{
		`{"external_max_batch":null}`,
		`{"external_max_batch":9}`,
		`{"external_max_turn_calls":null}`,
		`{"external_max_turn_calls":33}`,
	} {
		_, err := PreviewOctoTeamPolicy(ch, json.RawMessage(bad))
		require.Error(t, err, bad)
	}

	// Narrower agent override wins, and CollaborationModeOff preserves external limits.
	agentCfg := &types.CollaborationConfig{
		Mode: types.CollaborationModeOff, ExternalMaxBatch: 5, ExternalMaxTurnCalls: 20,
	}
	resolved, res := resolveOctoAgentPolicy(ch, agentCfg)
	require.Equal(t, types.CollaborationModeOff, resolved.Mode)
	require.Equal(t, 5, resolved.ExternalMaxBatch)
	require.Equal(t, 20, resolved.ExternalMaxTurnCalls)
	require.Equal(t, 5, res.Config.ExternalMaxBatch)
	require.Equal(t, 20, res.Config.ExternalMaxTurnCalls)

	batch, calls := ExternalPolicyLimits(ch, agentCfg, 12)
	require.Equal(t, 5, batch)
	require.Equal(t, 11, calls)
}

func TestOctoAgentPolicyMultiLayerSSOTDelegation(t *testing.T) {
	ch := &IMChannel{
		Platform: "octo", TenantID: 1, AgentID: "agent", Enabled: true,
		Credentials: Credentials(`{"account_id":"a","bot_uid":"b","collaboration":{"policy_version":1,"mode":"auto","max_concurrency":4,"timeout_seconds":0,"external_max_batch":6,"external_max_turn_calls":24}}`),
	}
	agentCfg := &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, PolicyVersion: types.CollaborationPolicyVersion,
		MaxConcurrency: 2, TimeoutSeconds: 900, ExternalMaxBatch: 5, ExternalMaxTurnCalls: 20,
		CostLimitMicros: 500, CostCurrency: "CNY",
	}
	teamCfg := &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, // legacy v0 omitted timeout -> 600s + review
	}
	policy, resolution := resolveOctoAgentPolicy(ch, agentCfg, teamCfg)
	require.Equal(t, types.CollaborationModeRequired, policy.Mode)
	require.Equal(t, 2, policy.MaxConcurrency)
	require.Equal(t, types.CollaborationLegacyTimeoutSeconds, policy.TimeoutSeconds)
	require.Equal(t, 5, policy.ExternalMaxBatch)
	require.Equal(t, 20, policy.ExternalMaxTurnCalls)
	require.True(t, resolution.View.RequiresReview)

	// Currency conflict across layers fails closed to off while preserving external limits.
	conflictTeam := &types.CollaborationConfig{
		Mode: types.CollaborationModeAuto, PolicyVersion: types.CollaborationPolicyVersion,
		CostLimitMicros: 100, CostCurrency: "USD", ExternalMaxBatch: 4,
	}
	conflictPolicy, _ := resolveOctoAgentPolicy(ch, agentCfg, conflictTeam)
	require.Equal(t, types.CollaborationModeOff, conflictPolicy.Mode)
	require.Equal(t, 4, conflictPolicy.ExternalMaxBatch)
	require.Equal(t, 20, conflictPolicy.ExternalMaxTurnCalls)
}

func TestOctoTeamPolicyDMExternalRelayPatch(t *testing.T) {
	ch := &IMChannel{Platform: "octo", Credentials: Credentials(`{"account_id":"account"}`)}
	require.False(t, OctoTeamPolicyFor(ch).AllowDMExternalRelay)
	for _, tc := range []struct {
		patch   string
		enabled bool
	}{
		{`{"allow_dm_external_relay":true}`, true},
		{`{"show_tools":false}`, true},
		{`{"allow_dm_external_relay":false}`, false},
	} {
		next := &IMChannel{Platform: "octo", Credentials: Credentials(`{"collaboration":` + tc.patch + `}`)}
		require.NoError(t, PrepareOctoTeamSave(ch, next))
		p := OctoTeamPolicyFor(next)
		require.Equal(t, tc.enabled, p.AllowDMExternalRelay)
		other := p
		other.AllowDMExternalRelay = !tc.enabled
		require.False(t, equalOctoTeamPolicy(p, other))
		ch = next
	}
	for _, value := range []string{"null", `"true"`, "1"} {
		_, err := PreviewOctoTeamPolicy(ch, []byte(`{"allow_dm_external_relay":`+value+`}`))
		require.Error(t, err)
	}
}
