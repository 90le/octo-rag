package octo

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type relayChatBase interface{ chat.Chat }

// Exercise the model boundary in the existing transport replays with
// synthetic products and verified continuation cards.
type relayDecisionChat struct {
	relayChatBase
	choose func(string) string
}

func (m relayDecisionChat) Chat(_ context.Context, messages []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	if len(messages) != 2 || messages[1].Role != "user" {
		return nil, errors.New("unexpected model input")
	}
	return &types.ChatResponse{Content: m.choose(messages[1].Content)}, nil
}

func scriptedRelayModel(context.Context) (chat.Chat, error) {
	return relayDecisionChat{choose: chooseFixtureProducts}, nil
}

func chooseFixtureProducts(raw string) string {
	var payload struct {
		Question   string
		Candidates []oi.RelayCandidateCard
	}
	if json.Unmarshal([]byte(raw), &payload) != nil {
		return ""
	}
	choice := oi.RelayChoice{Action: "local", Refs: []string{}}
	if len(payload.Candidates) == 1 && payload.Candidates[0].Continuation &&
		(payload.Question == "还有哪些选项" || payload.Question == "那下一步呢") {
		choice.Refs = append(choice.Refs, payload.Candidates[0].Ref)
	}
	for _, product := range []string{"Example", "Sample"} {
		if !strings.Contains(payload.Question, product) {
			continue
		}
		for _, c := range payload.Candidates {
			if c.Name == product {
				choice.Refs = append(choice.Refs, c.Ref)
			}
		}
	}
	switch len(choice.Refs) {
	case 2:
		choice.Action = "compare"
	case 1:
		if strings.Contains(payload.Question, " 和 ") {
			choice.Refs = []string{}
		} else {
			choice.Action = "delegate"
		}
	}
	data, _ := json.Marshal(choice)
	return string(data)
}

func TestRelayPlannerAdmissionAndDispatch(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"authorized", "internal_off_authorized", "internal_off_with_selected", "channel_off", "external_off", "scope_off", "refused", "no_model", "local", "invalid", "clarify", "required", "revoked", "roster_changed"} {
		t.Run(scenario, func(t *testing.T) {
			f := newRelayFlow(t)
			id := strings.TrimPrefix(f.activate(t, "Example", "expert_bot"), "/targets/")
			f.activate(t, "Sample", "second_bot")
			question := "Example 如何配置"
			if scenario == "refused" {
				question = "/no-external Example 如何配置"
			}
			in := f.question(t, "42", "alice", question)
			if scenario != "internal_off_authorized" {
				policy := oi.ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: "agent", Mode: "selected", Strategy: "auto", Revision: 1}
				ids, err := json.Marshal([]string{id})
				require.NoError(t, err)
				policy.TargetIDs = string(ids)
				if scenario == "external_off" {
					policy.Mode, policy.TargetIDs = "disabled", "[]"
				}
				require.NoError(t, f.a.db.Create(&policy).Error)
			}
			if scenario == "scope_off" {
				require.NoError(t, f.a.db.Create(&oi.ExpertPolicy{TenantID: 1, Kind: "scope", OwnerID: "scope", Mode: "disabled", TargetIDs: "[]", Strategy: "inherit", Revision: 1}).Error)
			}
			switch scenario {
			case "internal_off_authorized", "internal_off_with_selected":
				in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeOff}
			case "required", "clarify":
				in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeRequired}
			case "channel_off":
				in.Channel.Credentials = []byte(`{"account_id":"origin","bot_uid":"source_bot","collaboration":{"mode":"off"}}`)
			case "roster_changed":
				f.changed.Store(true)
			}
			var calls, reviews int
			in.Model = func(context.Context) (chat.Chat, error) {
				return relayDecisionChat{choose: func(raw string) string {
					if strings.Contains(raw, `"sources"`) {
						reviews++
						require.Contains(t, []string{"authorized", "internal_off_authorized", "internal_off_with_selected"}, scenario)
						require.Contains(t, raw, "参考设置说明")
						require.NotContains(t, raw, "expert_bot")
						return `{"answer":"可参考设置说明核对配置。","support":[{"source":1,"quote":"参考设置说明"}],"gap":""}`
					}
					calls++
					require.Contains(t, raw, "Example")
					privateFields := []string{"expert_bot", "source_bot", testRelayGroup, "alice", id}
					if scenario != "internal_off_authorized" {
						privateFields = append(privateFields, "Sample")
					}
					for _, private := range privateFields {
						require.NotContains(t, raw, private)
					}
					switch scenario {
					case "local":
						return `{"action":"local","refs":[]}`
					case "invalid":
						return `{"action":"delegate","refs":["forged"]}`
					case "clarify":
						return `{"action":"clarify","refs":[]}`
					case "revoked":
						require.NoError(t, f.a.db.Exec("UPDATE octo_expert_policies SET mode='disabled',target_ids='[]',revision=2 WHERE kind='agent'").Error)
					}
					return chooseFixtureProducts(raw)
				}}, nil
			}
			if scenario == "no_model" {
				in.Model = nil
			}
			var clarification string
			if scenario == "clarify" {
				in.Reply = func(_ context.Context, text string) error { clarification = text; return nil }
			}
			handled, err := f.run(t, in)
			require.NoError(t, err)
			switch scenario {
			case "authorized", "internal_off_authorized", "internal_off_with_selected":
				require.True(t, handled)
				require.Equal(t, 1, reviews)
				require.Equal(t, 1, calls, "permission rechecks must not repeat the decision")
				require.EqualValues(t, 1, f.asks.Load())
				require.EqualValues(t, 1, f.replies.Load())
				return
			case "clarify":
				require.True(t, handled)
				require.Contains(t, clarification, "业务场景")
				require.Equal(t, 1, calls)
			case "local", "invalid", "revoked", "required":
				require.False(t, handled)
				require.Equal(t, 1, calls)
			default:
				require.False(t, handled)
				require.Zero(t, calls)
			}
			require.Zero(t, f.creates.Load())
			require.Zero(t, f.asks.Load())
			require.Zero(t, f.replies.Load())
		})
	}
}
