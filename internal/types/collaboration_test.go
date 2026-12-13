package types

import (
	"encoding/json"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestCollaborationPolicyRoundTrip(t *testing.T) {
	for _, mode := range []string{"", CollaborationModeAuto, CollaborationModeOff, CollaborationModeRequired} {
		cfg := &CollaborationConfig{Mode: mode, MaxConcurrency: 4, TimeoutSeconds: 600, Members: []CollaborationMember{
			{
				Name: "analyst", Role: strings.Repeat("研", 500), SkillNames: []string{}, KnowledgeBaseIDs: []string{"kb"},
				Pricing: &CollaborationPricing{Currency: "CNY", InputPerMillion: 1.5, OutputPerMillion: 2},
			},
			{Name: "writer", KnowledgeBaseIDs: []string{}},
		}}
		require.NoError(t, cfg.Validate())
		raw, err := json.Marshal(cfg)
		require.NoError(t, err)
		var read CollaborationConfig
		require.NoError(t, json.Unmarshal(raw, &read))
		require.Equal(t, *cfg, read)

		ctx := WithCollaborationQuery(WithCollaborationConfig(t.Context(), cfg), "对比两份报告")
		require.Equal(t, "对比两份报告", CollaborationQueryFromContext(ctx))
		cfg.Members[0].KnowledgeBaseIDs[0] = "changed"
		got := CollaborationConfigFromContext(ctx)
		require.Equal(t, read, *got)
		got.Members[0].Pricing.Currency = "USD"
		got.Members[0].Role = "changed"
		require.Equal(t, read, *CollaborationConfigFromContext(ctx))
	}
	for _, members := range [][]CollaborationMember{nil, {}} {
		set := CollaborationConfig{Members: members}
		raw, err := json.Marshal(set)
		require.NoError(t, err)
		var got CollaborationConfig
		require.NoError(t, json.Unmarshal(raw, &got))
		require.Equal(t, set, got)
	}
	require.NoError(t, (*CollaborationConfig)(nil).Validate())
	require.Nil(t, CollaborationConfigFromContext(WithCollaborationConfig(t.Context(), nil)))
	require.Empty(t, CollaborationQueryFromContext(t.Context()))
}

func TestCollaborationPolicyValidation(t *testing.T) {
	for _, cfg := range []CollaborationConfig{
		{Mode: "force_all"},
		{MaxConcurrency: -1},
		{MaxConcurrency: 5},
		{TimeoutSeconds: -1},
		{TimeoutSeconds: 9},
		{TimeoutSeconds: 3601},
		{Members: make([]CollaborationMember, 17)},
		{Members: []CollaborationMember{{Name: "/root"}}},
		{Members: []CollaborationMember{{Name: "a"}, {Name: "a"}}},
		{Members: []CollaborationMember{{Name: "task", Role: strings.Repeat("研", 501)}}},
		{Members: []CollaborationMember{{Name: "task", ModelID: " "}}},
		{Members: []CollaborationMember{{Name: "task", AgentID: strings.Repeat("a", 65)}}},
		{Members: []CollaborationMember{{Name: "task", SkillNames: []string{"reader", "reader"}}}},
		{Members: []CollaborationMember{{Name: "task", KnowledgeBaseIDs: []string{"kb\nname"}}}},
		{Members: []CollaborationMember{{Name: "task", Pricing: &CollaborationPricing{Currency: "bogus"}}}},
		{Members: []CollaborationMember{{Name: "task", Pricing: &CollaborationPricing{Currency: "CNY", InputPerMillion: math.Inf(1)}}}},
		{Members: []CollaborationMember{{Name: "task", Pricing: &CollaborationPricing{Currency: "USD", OutputPerMillion: math.NaN()}}}},
		{Members: []CollaborationMember{{Name: "task", Pricing: &CollaborationPricing{Currency: "USD", InputPerMillion: -1}}}},
	} {
		require.Error(t, cfg.Validate())
	}
	for _, seconds := range []int{0, 10, 3600} {
		require.NoError(t, (&CollaborationConfig{MaxConcurrency: 1, TimeoutSeconds: seconds}).Validate())
	}
}

func TestCollaborationBuiltinPolicyYAML(t *testing.T) {
	var cfg CollaborationConfig
	require.NoError(t, yaml.Unmarshal([]byte(`
mode: required
max_concurrency: 2
timeout_seconds: 250
members:
  - name: researcher
    agent_id: builtin
    model_id: chat
    role: 资料核对
    skill_names: []
    knowledge_base_ids: [docs]
    pricing:
      currency: CNY
      input_per_million: 1.2
      output_per_million: 3
  - name: editor
`), &cfg))
	require.NoError(t, cfg.Validate())
	require.Equal(t, CollaborationConfig{Mode: CollaborationModeRequired, MaxConcurrency: 2, TimeoutSeconds: 250, Members: []CollaborationMember{
		{Name: "researcher", AgentID: "builtin", ModelID: "chat", Role: "资料核对", SkillNames: []string{}, KnowledgeBaseIDs: []string{"docs"}, Pricing: &CollaborationPricing{Currency: "CNY", InputPerMillion: 1.2, OutputPerMillion: 3}},
		{Name: "editor"},
	}}, cfg)
}
