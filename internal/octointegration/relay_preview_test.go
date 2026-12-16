package octointegration

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

type previewChatBase interface{ chat.Chat }

type previewChat struct {
	previewChatBase
	calls int
}

func (m *previewChat) Chat(_ context.Context, messages []chat.Message, _ *chat.ChatOptions) (*types.ChatResponse, error) {
	m.calls++
	var data struct {
		Candidates []RelayCandidateCard
	}
	if len(messages) != 2 || json.Unmarshal([]byte(messages[1].Content), &data) != nil || len(data.Candidates) != 1 {
		return nil, ErrInvalid
	}
	selection, err := json.Marshal(RelayChoice{Action: "delegate", Refs: []string{data.Candidates[0].Ref}})
	return &types.ChatResponse{Content: string(selection)}, err
}

type previewModels struct {
	interfaces.ModelService
	model *previewChat
}

func (m previewModels) GetModelByID(_ context.Context, id string) (*types.Model, error) {
	if id != "entry-model" {
		return nil, ErrInvalid
	}
	return &types.Model{ID: id, TenantID: 1, Type: types.ModelTypeKnowledgeQA}, nil
}

func (m previewModels) GetChatModel(_ context.Context, id string) (chat.Chat, error) {
	if id != "entry-model" {
		return nil, ErrInvalid
	}
	return m.model, nil
}

func TestRelayPlannerMemoIsReceiptLocal(t *testing.T) {
	bot := &previewChat{}
	resolver := func(context.Context) (chat.Chat, error) { return bot, nil }
	planner := NewRelayPlanner(resolver)
	cards := []RelayCandidateCard{{Ref: "v1", Name: "Example", Responsibility: "同步"}}
	for range 2 {
		d, e := planner(t.Context(), "如何同步", cards)
		require.NoError(t, e)
		require.Equal(t, []string{"v1"}, d.Refs)
		require.Equal(t, 1, bot.calls)
	}
	cards[0].Continuation = true
	_, e := planner(t.Context(), "如何同步", cards)
	require.NoError(t, e)
	require.Equal(t, 1, bot.calls)
	cards[0].Ref = "v2"
	_, e = planner(t.Context(), "如何同步", cards)
	require.NoError(t, e)
	_, e = NewRelayPlanner(resolver)(t.Context(), "如何同步", cards)
	require.NoError(t, e)
	require.Equal(t, 3, bot.calls)
}

func TestRelayPlannerPreviewUsesBoundAgentWithoutSending(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, _, target, scope, r := relayAdminSetup(t)
	store := NewStore(s.db)
	relaySourceFixture(t, store, scope)
	for _, migration := range []string{"000087_octo_relay_runtime", "000088_octo_expert_policies"} {
		script, err := os.ReadFile("../../migrations/sqlite/" + migration + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, s.db.Exec(string(script)).Error)
	}
	require.NoError(t, s.db.AutoMigrate(&types.CustomAgent{}))
	agent := types.CustomAgent{TenantID: 1, ID: "agent", Name: "configured", Config: types.CustomAgentConfig{ModelID: "entry-model"}}
	require.NoError(t, s.db.Create(&agent).Error)
	policy := &types.CollaborationConfig{Mode: types.CollaborationModeOff}
	require.False(t, store.ExternalChoiceAllowed(t.Context(), 1, agent.ID, policy))
	require.NoError(t, s.db.Create(&ExpertPolicy{TenantID: 1, Kind: "agent", OwnerID: agent.ID, Mode: "inherit", TargetIDs: "[]", Strategy: "auto", Revision: 1}).Error)
	require.False(t, store.ExternalChoiceAllowed(t.Context(), 1, agent.ID, policy), "an older product policy cannot override a legacy total stop")
	target = publishPlannerRule(t, s, target, sampleRelayRule(scope.ID))
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: target.ID, Revision: target.Revision, GrantDigest: "synthetic"}).Error)
	model := &previewChat{}
	channelOn := true
	h := NewHandler(s.db).WithEmployeeExperts(nil, previewModels{model: model}).WithRelayChannelPolicy(func(map[string]any) bool { return channelOn })
	r.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.TenantIDContextKey, uint64(1))
		c.Request = c.Request.WithContext(ctx)
	})
	r.POST("/simulate/:target_id", h.PreviewRelayRule)
	body := gin.H{"scope_id": scope.ID, "role": "member", "question": "Demo 如何同步", "agent_id": "agent"}
	simulate := func() string {
		data := relayRequest(t, r, "POST", "/simulate/"+target.ID, body, false, 200)
		require.Contains(t, data, "\"dry_run\":true")
		require.Contains(t, data, "\"sent\":false")
		return data
	}
	match := simulate()
	require.Contains(t, match, "\"candidate\":true")
	require.Contains(t, match, "\"action\":\"delegate\"")
	require.Contains(t, match, "\"proposed_question\":\"Demo 如何同步\"")
	require.Equal(t, 1, model.calls)
	body["no_delegation"] = true
	require.Contains(t, simulate(), "local_only")
	body["no_delegation"] = false
	body["role"] = "admin"
	require.NotContains(t, simulate(), "proposed_question")
	body["role"] = "member"
	channelOn = false
	require.Contains(t, simulate(), "\"candidate\":false")
	channelOn = true
	require.NoError(t, s.db.Exec("UPDATE im_channels SET agent_id='different'").Error)
	require.NotContains(t, simulate(), "proposed_question")
	require.Equal(t, 1, model.calls)
	var n int64
	require.NoError(t, s.db.Model(&RelayTurn{}).Count(&n).Error)
	require.Zero(t, n)
	require.NoError(t, s.db.Model(&relayThread{}).Count(&n).Error)
	require.Zero(t, n)
}

func TestRelayPlannerExpiredEvidenceRequiresNewGrant(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", strings.Repeat("x", 32))
	s, _, target, scope, r := relayAdminSetup(t)
	store := NewStore(s.db)
	script, err := os.ReadFile("../../migrations/sqlite/000087_octo_relay_runtime.up.sql")
	require.NoError(t, err)
	require.NoError(t, s.db.Exec(string(script)).Error)
	rule := sampleRelayRule(scope.ID)
	rule.ConsultExpired = true
	v, err := s.saveRule(t.Context(), 1, target.ID, target.Revision, rule)
	require.NoError(t, err)
	r.Use(func(c *gin.Context) {
		ctx := context.WithValue(c.Request.Context(), types.UserIDContextKey, "reviewer")
		ctx = types.WithCaller(ctx, types.Caller{UserID: "reviewer", TenantID: 1, Role: types.TenantRoleAdmin})
		c.Request = c.Request.WithContext(ctx)
	})
	r.POST("/enable/:target_id", NewHandler(s.db).EnableRelayTarget)
	token := relayConfirmation("reviewer", "digest", v.Revision, time.Now().Add(time.Minute).Unix())
	require.NotEmpty(t, token)
	relayRequest(t, r, "POST", "/enable/"+target.ID, gin.H{"revision": v.Revision, "confirmation_token": token, "confirm_readonly": true, "confirm_audience": true, "confirm_context": true}, false, 400)
	require.NoError(t, s.SetEnabled(t.Context(), 1, target.ID, v.Revision, true))
	live, err := s.Target(t.Context(), 1, target.ID)
	require.NoError(t, err)
	require.False(t, store.ConsultExpired(t.Context(), live))
	require.NoError(t, s.db.Create(&relayGrant{TenantID: 1, TargetID: live.ID, Revision: live.Revision, GrantDigest: "synthetic"}).Error)
	require.True(t, store.ConsultExpired(t.Context(), live))
	require.NoError(t, s.SetEnabled(t.Context(), 1, live.ID, live.Revision, false))
	require.False(t, store.ConsultExpired(t.Context(), live))
}
