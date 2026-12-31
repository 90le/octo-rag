package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/executionguard"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestConfirmationCardUsesCompletePreviewAndIsNotRepeated(t *testing.T) {
	t.Parallel()
	checkConfirmationCard(t, "rename", types.JSON(`{"action":"rename","name":"New name","notice":"complete preview"}`))
}

func TestConfirmationCardSkipsWorkspaceDraftButSendsInlineDraft(t *testing.T) {
	t.Parallel()
	checkConfirmationCard(t, "save_draft", types.JSON(`{"action":"save_draft","name":"Report","content":"complete preview"}`))
}

func checkConfirmationCard(t *testing.T, action string, result types.JSON) {
	t.Helper()
	a, _ := cardStoreFixture(t)
	a.business = &octobusiness.Service{}
	msg := typingMessage("2", "group")
	msg.MessageID = "octo:bot:123"
	msg.ChatType = im.ChatTypeGroup
	msg.Extra["octo_addressed"] = "true"
	scope := &im.ExecutionScope{AccountID: "account", ScopeID: "scope", Revision: "r"}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	if err := a.db.AutoMigrate(&octobusiness.Proposal{}); err != nil {
		t.Fatal(err)
	}
	if err := a.db.Create(&Inbox{
		TenantID: a.tenantID, ChannelID: a.channelID, MessageID: msg.MessageID,
		Input: "{}", Authority: encodeAuthority(scope), State: "delivered",
	}).Error; err != nil {
		t.Fatal(err)
	}
	p := octobusiness.Proposal{
		ID: "OP-123", TenantID: a.tenantID, AccountID: "account",
		ChannelID: a.channelID, ScopeID: "scope", UserID: "user", SourceMessageID: msg.MessageID,
		Action: action, Status: "pending", ExpiresAt: time.Now().Add(time.Minute),
		Result: result,
	}
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(`{"enabled":true,"profiles":["octo/v2"],"elements":["TextBlock"],
				"limits":{"max_payload_bytes":524288},"config":{"card_enabled":true,"interaction_enabled":true}}`))
		case "/v1/bot/sendMessage":
			sends.Add(1)
			var body struct {
				ChannelID string          `json:"channel_id"`
				Payload   json.RawMessage `json:"payload"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.ChannelID != "group" || !strings.Contains(string(body.Payload), "complete preview") ||
				!strings.Contains(string(body.Payload), "knowledge_confirm") {
				t.Error("card lost its original target or complete preview")
			}
			_, _ = w.Write([]byte(`{"message_id":"987654"}`))
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	if action == "save_draft" {
		workspace := types.JSON(`{"action":"save_draft","workspace_path":"report.md","content":"complete preview"}`)
		for _, source := range []string{"preview", "payload"} {
			draft := p
			draft.ID, draft.IdempotencyKey = "OP-"+source, source
			if source == "preview" {
				draft.Result = workspace
			} else {
				draft.Payload = workspace
			}
			preview, ok := confirmationPreview(&draft)
			require.False(t, ok)
			require.Empty(t, preview)
			require.NoError(t, a.db.Create(&draft).Error)
		}
		a.sendConfirmationCards(context.Background(), msg)
		require.Zero(t, sends.Load())
		var bindings int64
		require.NoError(t, a.db.Model(&confirmationCard{}).Count(&bindings).Error)
		require.Zero(t, bindings)
	}
	require.NoError(t, a.db.Create(&p).Error)
	a.sendConfirmationCards(context.Background(), msg)
	a.sendConfirmationCards(context.Background(), msg)
	if sends.Load() != 1 {
		t.Fatalf("card sent %d times", sends.Load())
	}
	var binding confirmationCard
	if err := a.db.Where("channel_id = ? AND proposal_id = ?", a.channelID, p.ID).First(&binding).Error; err != nil ||
		binding.State != "sent" ||
		binding.MessageID != "987654" {
		t.Fatal("sent card identity was not recorded")
	}
}

func TestConfirmationCardSendHonorsTaskSideEffectGuard(t *testing.T) {
	t.Parallel()
	a, _ := cardStoreFixture(t)
	a.business = &octobusiness.Service{}
	msg := typingMessage("2", "group")
	msg.MessageID = "octo:bot:guarded-confirm"
	msg.ChatType = im.ChatTypeGroup
	msg.Extra["octo_addressed"] = "true"
	scope := &im.ExecutionScope{AccountID: "account", ScopeID: "scope", Revision: "r"}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	require.NoError(t, a.db.AutoMigrate(&octobusiness.Proposal{}))
	require.NoError(t, a.db.Create(&Inbox{
		TenantID: a.tenantID, ChannelID: a.channelID, MessageID: msg.MessageID,
		Input: "{}", Authority: encodeAuthority(scope), State: "delivered",
	}).Error)
	proposal := octobusiness.Proposal{
		ID: "OP-guarded", TenantID: a.tenantID, AccountID: "account",
		ChannelID: a.channelID, ScopeID: "scope", UserID: "user", SourceMessageID: msg.MessageID,
		Action: "rename", Status: "pending", ExpiresAt: time.Now().Add(time.Minute),
		Result: types.JSON(`{"action":"rename","name":"New name"}`),
	}
	require.NoError(t, a.db.Create(&proposal).Error)
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(`{"enabled":true,"profiles":["octo/v2"],"elements":["TextBlock"],
				"limits":{"max_payload_bytes":524288},"config":{"card_enabled":true,"interaction_enabled":true}}`))
		case "/v1/bot/sendMessage":
			sends.Add(1)
			_, _ = w.Write([]byte(`{"message_id":"987654"}`))
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	denied := errors.New("task authority lost")
	ctx := executionguard.WithSideEffectGuard(t.Context(), func(context.Context) error { return denied })
	a.sendConfirmationCards(ctx, msg)
	require.Zero(t, sends.Load(), "a denied confirmation-card send must not reach sendMessage")
}

func TestConfirmationPreviewRejectsTruncationAndUnsafeControlCharacters(t *testing.T) {
	t.Parallel()
	p := &octobusiness.Proposal{
		ID: "OP-1", Action: "rename",
		Result: types.JSON(`{"action":"rename","name":"complete"}`),
	}
	if _, ok := confirmationPreview(p); !ok {
		t.Fatal("complete preview rejected")
	}
	p.Result = types.JSON(`{"action":"rename","content":"` + strings.Repeat("a", 7000) + `"}`)
	if _, ok := confirmationPreview(p); ok {
		t.Fatal("truncated preview could authorize a change")
	}
	p.Result = types.JSON(`{"action":"rename","name":"\u202Ehidden"}`)
	if _, ok := confirmationPreview(p); ok {
		t.Fatal("visually ambiguous preview was accepted")
	}
}

func TestConfirmationPreviewShowsDecisionFactsAndLocalDeadline(t *testing.T) {
	t.Parallel()
	p := &octobusiness.Proposal{
		ID: "OP-1", Action: "create_kb", ExpiresAt: time.Date(2026, 11, 3, 2, 17, 0, 0, time.UTC),
		Result: types.JSON(`{"action":"create_kb","name":"测试库","scope":"测试区域",` +
			`"template_knowledge_base":"模板库","notice":"仅创建空库","revision":"internal-revision",` +
			`"extra_effect":"必须保留的额外影响"}`),
	}
	preview, ok := confirmationPreview(p)
	if !ok {
		t.Fatal("complete safe preview rejected")
	}
	for _, want := range []string{"知识库名称：测试库", "当前区域：测试区域", "模板知识库：模板库", "影响说明：仅创建空库", "必须保留的额外影响"} {
		if !strings.Contains(preview, want) {
			t.Fatalf("missing decision fact %q: %s", want, preview)
		}
	}
	if strings.Contains(preview, "internal-revision") || strings.Contains(preview, `"action"`) {
		t.Fatal("internal JSON metadata leaked into the visible preview")
	}
	raw, _ := json.Marshal(confirmationCardPayload(preview, p))
	if !strings.Contains(string(raw), "2026-11-03 10:17:00（北京时间）") ||
		!strings.Contains(string(raw), "knowledge_cancel") {
		t.Fatal("card lost local deadline or native cancellation action")
	}
	body := confirmationCardPayload(preview, p)["card"].(map[string]any)["body"].([]any)
	var name, scope bool
	for _, element := range body {
		text := element.(map[string]any)["text"].(string)
		if strings.Contains(text, "\n") {
			t.Fatal("decision facts were merged into one Markdown block")
		}
		name = name || text == "知识库名称：测试库"
		scope = scope || text == "当前区域：测试区域"
	}
	if !name || !scope {
		t.Fatal("decision facts are missing from separate card blocks")
	}
}

func TestConfirmationCardRequiresDeclaredInteractionAndPayloadLimit(t *testing.T) {
	t.Parallel()
	p := interactiveCardProfile{Enabled: true, Profiles: []string{"octo/v2"}, Elements: []string{"TextBlock"}}
	p.Config.CardEnabled, p.Config.InteractionEnabled = true, true
	if p.supportsConfirmation() {
		t.Fatal("missing server payload limit accepted")
	}
	p.Limits.MaxPayloadBytes = 4096
	if !p.supportsConfirmation() {
		t.Fatal("supported profile rejected")
	}
	p.Config.InteractionEnabled = false
	if p.supportsConfirmation() {
		t.Fatal("disabled interactions accepted")
	}
}

func TestConfirmationCardDoesNotResendUncertainDelivery(t *testing.T) {
	t.Parallel()
	a, _ := cardStoreFixture(t)
	a.business = &octobusiness.Service{}
	msg := typingMessage("2", "group")
	msg.MessageID, msg.ChatType = "octo:bot:123", im.ChatTypeGroup
	msg.Extra["octo_addressed"] = "true"
	scope := &im.ExecutionScope{AccountID: "account", ScopeID: "scope", Revision: "r"}
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return scope, nil
	}
	if err := a.db.AutoMigrate(&octobusiness.Proposal{}); err != nil {
		t.Fatal(err)
	}
	source := Inbox{
		TenantID: a.tenantID, ChannelID: a.channelID, MessageID: msg.MessageID,
		Input: "{}", Authority: encodeAuthority(scope), State: "delivered",
	}
	if err := a.db.Create(&source).Error; err != nil {
		t.Fatal(err)
	}
	p := octobusiness.Proposal{
		ID:              "OP-uncertain",
		TenantID:        a.tenantID,
		AccountID:       "account",
		ChannelID:       a.channelID,
		ScopeID:         "scope",
		UserID:          msg.UserID,
		SourceMessageID: msg.MessageID,
		Action:          "rename",
		Status:          "pending",
		ExpiresAt:       time.Now().Add(time.Minute),
		Result:          types.JSON(`{"action":"rename","name":"synthetic"}`),
	}
	if err := a.db.Create(&p).Error; err != nil {
		t.Fatal(err)
	}
	var sends atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/bot/card/profile":
			_, _ = w.Write([]byte(`{"enabled":true,"profiles":["octo/v2"],"elements":["TextBlock"],` +
				`"limits":{"max_payload_bytes":524288},"config":{"card_enabled":true,"interaction_enabled":true}}`))
		case "/v1/bot/sendMessage":
			sends.Add(1)
			http.Error(w, "ambiguous delivery", http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
	}))
	defer server.Close()
	a.api.base = server.URL
	a.sendConfirmationCards(context.Background(), msg)
	a.sendConfirmationCards(context.Background(), msg)
	if sends.Load() != 1 {
		t.Fatalf("uncertain send attempted %d times", sends.Load())
	}
	var binding confirmationCard
	if err := a.db.Where("channel_id = ? AND proposal_id = ?", a.channelID, p.ID).First(&binding).Error; err != nil ||
		binding.State != "uncertain" {
		t.Fatalf("state %s %v", binding.State, err)
	}
}
