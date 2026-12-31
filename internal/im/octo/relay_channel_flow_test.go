package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/models/chat"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

const flowOrigin = "aaaabbbbccccdddd1111222233334444"

// Only the platform endpoints, local retrieval and the authenticated caller
// are fixtures. The grants, source policy, native messages, durable claims and
// original inbox delivery all use their production implementations.
type relayFlow struct {
	a                      *Adapter
	channel                im.IMChannel
	admin                  *gin.Engine
	creates, asks, replies atomic.Int32
	changed                atomic.Bool
	direct                 bool
	loseReceipt            atomic.Bool
	plainReplies           atomic.Bool
	plainReads             atomic.Int32
	wantReply              string
	firstAnswer            string
	secondAnswer           string
	recipients             sync.Map
	sentQuestions          sync.Map
	editedQuestion         atomic.Bool
	additionalFlow         bool
	preflightMu            sync.Mutex
	preflightHook          func()
}

func newRelayFlow(t *testing.T) *relayFlow {
	t.Helper()
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "flow.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&Inbox{}, &oi.Scope{}, &oi.Connection{}, &oi.Binding{}, &oi.KnowledgeManagementGrant{}, &types.CustomAgent{}, &types.AuditLog{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	for _, name := range []string{"000051_octo_file_deliveries", "000084_octo_relay", "000085_octo_relay_rule", "000087_octo_relay_runtime", "000088_octo_expert_policies", "000095_octo_relay_target_revisions", "000105_octo_relay_request_timing"} {
		script, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(script)).Error)
	}
	require.NoError(t, db.Create(&types.CustomAgent{TenantID: 1, ID: "agent", Name: "Example"}).Error)
	for _, stmt := range []string{
		`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, credentials TEXT, updated_at DATETIME, deleted_at DATETIME)`,
		`INSERT INTO im_channels VALUES ('channel',1,'agent','octo',1,'{"account_id":"origin","bot_uid":"source_bot"}',CURRENT_TIMESTAMP,NULL)`,
		`CREATE TABLE knowledge_bases (id TEXT,tenant_id INTEGER,deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE)`,
		`INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb',1,NULL)`,
	} {
		require.NoError(t, db.Exec(stmt).Error)
	}
	ctx := t.Context()
	store := oi.NewStore(db)
	var sourceKey string
	for account, uid := range map[string]string{"origin": "source_bot", "outgoing": "sender_bot"} {
		require.NoError(t, store.PutConnection(ctx, 1, account, "bf_fixture_"+account))
		var c oi.Connection
		require.NoError(t, db.Where("tenant_id = ? AND account_id = ?", 1, account).Take(&c).Error)
		require.NoError(t, store.RecordVerifiedIdentity(ctx, 1, account, c.Token, oi.ConnectionIdentity{BotUID: uid, OwnerUID: "owner"}))
		if account == "origin" {
			sourceKey = c.Token
		}
	}
	now := time.Now()
	require.NoError(t, db.Create(&oi.Scope{ID: "scope", TenantID: 1, AccountID: "origin", GroupID: flowOrigin, DisplayName: "Source", NameSource: "octo", SyncStatus: "verified", VerifiedAt: &now, MemberQuestionsEnabled: true}).Error)
	require.NoError(t, db.Create(&oi.Binding{TenantID: 1, ScopeID: "scope", KnowledgeBaseID: "kb"}).Error)
	f := &relayFlow{admin: gin.New()}
	require.NoError(t, db.First(&f.channel).Error)
	a := newRelayTransportTest(t, f.platform(t))
	a.api.token = "bf_fixture_origin"
	a.tenantID, a.channelID, a.db = 1, "channel", db
	a.policy = runtimePolicy(db, a, a.channelID, 1, "origin", sourceKey)
	f.a = a
	h := oi.NewHandler(db).WithRelayProbe(func(ctx context.Context, token, uid, group, bot string) (int, int, string, error) {
		sender, err := NewAdapter(token, uid)
		if err != nil {
			return 0, 0, "", err
		}
		sender.api.base, sender.api.http = a.api.base, a.api.http
		p, err := sender.PreflightRelay(ctx, uid, group, bot)
		return p.MemberCount, p.BotCount, p.AudienceDigest, err
	})
	f.admin.Use(func(c *gin.Context) { c.Set(types.TenantIDContextKey.String(), uint64(1)) })
	f.admin.POST("/targets", h.CreateRelayTarget)
	f.admin.PUT("/targets/:target_id/rule", h.SaveRelayRule)
	f.admin.POST("/targets/:target_id/preflight", h.PreflightRelayTarget)
	f.admin.POST("/targets/:target_id/enable", h.EnableRelayTarget)
	f.admin.POST("/targets/:target_id/pause", h.PauseRelayTarget)
	return f
}

func (f *relayFlow) adminRequest(t *testing.T, method, path string, payload any) gin.H {
	t.Helper()
	body, err := json.Marshal(payload)
	require.NoError(t, err)
	ctx := context.WithValue(t.Context(), types.UserIDContextKey, "maintainer")
	ctx = types.WithCaller(ctx, types.Caller{UserID: "maintainer", TenantID: 1, Role: types.TenantRoleAdmin})
	r := httptest.NewRequestWithContext(ctx, method, path, bytes.NewReader(body))
	w := httptest.NewRecorder()
	f.admin.ServeHTTP(w, r)
	require.Contains(t, []int{200, 201}, w.Code, w.Body.String())
	var response struct {
		Data gin.H `json:"data"`
	}
	require.NoError(t, json.Unmarshal(w.Body.Bytes(), &response))
	return response.Data
}

func (f *relayFlow) activate(t *testing.T, product, bot string) string {
	t.Helper()
	return f.activateStrategy(t, product, bot, "auto")
}

func (f *relayFlow) activateStrategy(t *testing.T, product, bot, strategy string) string {
	t.Helper()
	target := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": testRelayGroup, "bot_uid": bot})
	path := "/targets/" + target["id"].(string)
	rule := oi.RelayRule{Name: product, Responsibility: "使用方法", ScopeIDs: []string{"scope"}, Roles: []string{"member"}, Strategy: strategy}
	draft := f.adminRequest(t, "PUT", path+"/rule", gin.H{"revision": 1, "rule": rule})
	require.Equal(t, false, draft["enabled"])
	preflight := f.adminRequest(t, "POST", path+"/preflight", gin.H{"revision": 2})
	require.NotEmpty(t, preflight["confirmation_token"], preflight["blocked_reason"])
	active := f.adminRequest(t, "POST", path+"/enable", gin.H{"revision": 2, "confirmation_token": preflight["confirmation_token"], "confirm_readonly": true, "confirm_audience": true})
	require.Equal(t, true, active["enabled"])
	return path
}

func (f *relayFlow) platform(t *testing.T) http.HandlerFunc {
	t.Helper()
	const dest = "/v1/bot/groups/" + testRelayGroup
	const alternate = "1234567890123457"
	const supplement = "1234567890123458"
	const source = "/v1/bot/groups/" + flowOrigin + "/members"
	const thread = `{"group_no":"%s","short_id":"%s","channel_id":"%s","channel_type":5,"creator_uid":"sender_bot","status":1}`
	return func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		var request struct {
			Channel string `json:"channel_id"`
			Start   uint32 `json:"start_message_seq"`
			Payload struct {
				Content string `json:"content"`
				Reply   struct {
					ID string `json:"message_id"`
				} `json:"reply"`
				Mention struct {
					UIDs []string `json:"uids"`
				} `json:"mention"`
			} `json:"payload"`
		}
		if path == "/v1/bot/sendMessage" || path == "/v1/bot/messages/sync" {
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
				w.WriteHeader(400)
				return
			}
		}
		expected := "outgoing"
		if path == source || request.Channel == flowOrigin || (f.direct && request.Channel == "alice") {
			expected = "origin"
		}
		if r.Header.Get("Authorization") != "Bearer bf_fixture_"+expected {
			t.Error("connection switched across channels")
			w.WriteHeader(403)
			return
		}
		switch path {
		case source:
			writeRelayFixture(t, w, "%s", `[{"uid":"alice","robot":0,"role":0},{"uid":"bob","robot":0,"role":2}]`)
		case dest:
			writeRelayFixture(t, w, `{"group_no":"%s","status":1}`, testRelayGroup)
		case dest + "/members":
			f.preflightMu.Lock()
			hook := f.preflightHook
			f.preflightMu.Unlock()
			if hook != nil {
				hook()
			}
			extra := ""
			if f.additionalFlow {
				extra = `,{"uid":"third_bot","role":0,"owner_uid":"four","robot":1}`
			}
			if f.changed.Load() {
				extra = `,{"uid":"new","role":0,"robot":0}`
			}
			writeRelayFixture(t, w, `[%s,%s,{"uid":"second_bot","role":0,"owner_uid":"three","robot":1}%s]`, relaySender, relayExpert, extra)
		case dest + "/threads", dest + "/threads/" + testRelayChild, dest + "/threads/" + alternate, dest + "/threads/" + supplement:
			child := strings.TrimPrefix(path, dest+"/threads/")
			if r.Method == "POST" {
				child = testRelayChild
				switch f.creates.Add(1) {
				case 2:
					child = alternate
				case 3:
					child = supplement
				}
			}
			writeRelayFixture(t, w, thread, testRelayGroup, child, testRelayGroup+"____"+child)
		case "/v1/bot/sendMessage":
			p := request.Payload
			switch request.Channel {
			case flowOrigin, "alice":
				f.replies.Add(1)
				if p.Reply.ID == "46" && strings.Contains(p.Content, "补充说明") {
					writeRelayFixture(t, w, "%s", `{"message_id":902}`)
					return
				}
				if p.Reply.ID == "44" && strings.Contains(p.Content, "补充说明") {
					writeRelayFixture(t, w, "%s", `{"message_id":901}`)
					return
				}
				want := f.wantReply
				if want == "" {
					want = "参考设置说明"
				}
				if p.Reply.ID != "42" || !strings.Contains(p.Content, want) || strings.Contains(p.Content, relayDone) || strings.Contains(p.Content, "旧答案") {
					t.Error("invalid original reply")
				}
				writeRelayFixture(t, w, "%s", `{"message_id":900}`)
			case testRelayChannel, testRelayGroup + "____" + alternate, testRelayGroup + "____" + supplement:
				f.asks.Add(1)
				if strings.Contains(p.Content, relayDone) {
					t.Error("outbound question requires a protocol marker")
				}
				if len(p.Mention.UIDs) != 1 || !strings.HasPrefix(p.Content, "@"+p.Mention.UIDs[0]+" ") {
					t.Error("missing directed native mention")
					w.WriteHeader(400)
					return
				}
				recipient := p.Mention.UIDs[0]
				if f.additionalFlow && strings.Contains(p.Content, "进一步") {
					bound, seen := f.recipients.Load(request.Channel)
					if !seen || bound != recipient {
						t.Error("followup did not reuse the authorized child")
					}
					f.sentQuestions.Store(request.Channel+"-4", p.Content)
					writeRelayFixture(t, w, "%s", `{"message_id":600,"message_seq":4}`)
					return
				}
				if strings.Contains(p.Content, "原问题：") && (strings.Contains(p.Content, "Sample") || strings.Contains(p.Content, "依据不足")) {
					t.Error("supplement copied the wrong product or a prior reply")
				}
				if p.Content == "@expert_bot Example 如何配置" && f.asks.Load() > 1 && f.plainReplies.Load() ||
					p.Content == "@expert_bot 还有哪些选项" || p.Content == "@expert_bot 那下一步呢" ||
					p.Content == "@expert_bot Example 如何配置\n还有哪些选项" {
					if f.plainReplies.Load() {
						if request.Channel == testRelayChannel {
							if strings.Contains(p.Content, "Example 如何配置\n") {
								t.Error("prior question recopied in live child")
							}
							writeRelayFixture(t, w, "%s", `{"message_id":600,"message_seq":5}`)
							return
						}
						if p.Content != "@expert_bot Example 如何配置\n还有哪些选项" {
							t.Error("replacement child missing the prior question")
						}
						f.recipients.Store(request.Channel, recipient)
						writeRelayFixture(t, w, "%s", `{"message_id":600,"message_seq":1}`)
						return
					}
					if request.Channel != testRelayChannel {
						t.Error("followup escaped its original thread")
					}
					writeRelayFixture(t, w, "%s", `{"message_id":600,"message_seq":4}`)
					return
				}
				if (recipient == "expert_bot") != strings.Contains(p.Content, "Example") || (recipient == "second_bot") != strings.Contains(p.Content, "Sample") {
					t.Error("cross-product information in directed question")
				}
				if _, exists := f.recipients.LoadOrStore(request.Channel, recipient); exists {
					t.Error("repeated send to same thread")
				}
				f.sentQuestions.Store(request.Channel, p.Content)
				if f.loseReceipt.Load() {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				writeRelayFixture(t, w, "%s", `{"message_id":500,"message_seq":1}`)
			default:
				t.Error("unexpected delivery destination")
				w.WriteHeader(400)
			}
		case "/v1/bot/messages/sync":
			if request.Start == 1 || request.Start == 4 {
				key, id := request.Channel, 500
				if request.Start == 4 {
					key += "-4"
					id = 600
				}
				if v, ok := f.sentQuestions.Load(key); ok {
					body := v.(string)
					if f.editedQuestion.Load() {
						body += " changed"
					}
					data, _ := json.Marshal(body)
					recipient, _ := f.recipients.Load(request.Channel)
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":%d,"message_seq":%d,"from_uid":"sender_bot","payload":{"type":1,"content":%s,"mention":{"uids":["%s"]}}}]}`, request.Channel, id, request.Start, data, recipient)
					return
				}
			}

			if request.Start == 4 || (request.Start == 5 && f.plainReplies.Load()) {
				writeRelayFixture(t, w, "%s", `{"messages":[]}`)
				return
			}
			if f.plainReplies.Load() {
				if request.Start >= 7 {
					writeRelayFixture(t, w, "%s", `{"messages":[]}`)
					return
				}
				if request.Start == 6 {
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":601,"message_seq":6,"from_uid":"expert_bot","payload":{"type":1,"content":"补充说明"}}]}`, request.Channel)
					return
				}
				if request.Channel != testRelayChannel {
					if request.Start > 2 {
						writeRelayFixture(t, w, "%s", `{"messages":[]}`)
						return
					}
					writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":601,"message_seq":2,"from_uid":"expert_bot","payload":{"type":1,"content":"补充说明"}}]}`, request.Channel)
					return
				}
				extra := ""
				if f.plainReads.Add(1) > 1 {
					extra = `,{"channel_id":"` + request.Channel + `","channel_type":5,"message_id":503,"message_seq":4,"from_uid":"expert_bot","payload":{"type":1,"content":"第二段"}}`
				}
				writeRelayFixture(t, w, `{"messages":[
				{"channel_id":"%[1]s","channel_type":5,"message_id":501,"message_seq":2,"from_uid":"expert_bot","payload":{"type":1,"content":"正在查询，请稍候。"}},
				{"channel_id":"%[1]s","channel_type":5,"message_id":502,"message_seq":3,"from_uid":"expert_bot","payload":{"type":1,"content":"参考设置说明"}}%[2]s]}`, request.Channel, extra)
				return
			}
			recipient, ok := f.recipients.Load(request.Channel)
			if !ok {
				t.Error("poll before question")
				w.WriteHeader(400)
				return
			}
			if request.Start == 5 && f.additionalFlow {
				writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":601,"message_seq":5,"from_uid":"%s","payload":{"type":1,"content":"补充答复\n[RELAY_DONE]","reply":{"message_id":600}}}]}`, request.Channel, recipient)
				return
			}
			if request.Start == 5 {
				writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":601,"message_seq":5,"from_uid":"expert_bot","payload":{"type":1,"content":"补充说明\n[RELAY_DONE]","reply":{"message_id":600}}}]}`, request.Channel)
				return
			}
			answer := "参考设置说明"
			if recipient == "second_bot" {
				answer = "第二份资料"
				if f.secondAnswer != "" {
					answer = f.secondAnswer
				}
			} else if f.firstAnswer != "" && (recipient == "expert_bot" || request.Channel == testRelayChannel) {
				answer = f.firstAnswer
			} else if f.secondAnswer != "" && request.Channel == testRelayGroup+"____"+alternate {
				answer = f.secondAnswer
			}
			writeRelayFixture(t, w, `{"messages":[
    {"channel_id":"%[1]s","channel_type":5,"message_id":501,"message_seq":2,"from_uid":"expert_bot","payload":{"type":1,"content":"旧答案\n[RELAY_DONE]","reply":{"message_id":499}}},
    {"channel_id":"%[1]s","channel_type":5,"message_id":502,"message_seq":3,"from_uid":"%[2]s","payload":{"type":1,"content":"%[3]s\n[RELAY_DONE]","reply":{"message_id":500}}}]}`, request.Channel, recipient, answer)
		default:
			t.Errorf("unexpected relay operation %s", path)
			w.WriteHeader(404)
		}
	}
}

func (f *relayFlow) setPreflightHook(hook func()) {
	f.preflightMu.Lock()
	f.preflightHook = hook
	f.preflightMu.Unlock()
}

func (in relayInput) toDiscoverRequest() im.ProductDiscoverRequest {
	return im.ProductDiscoverRequest{
		ProductRelayTurnBase: in.ProductRelayTurnBase,
		UseFixedTeam:         in.UseFixedTeam,
	}
}

func (in relayInput) toDispatchRequest() im.ProductDispatchRequest {
	return im.ProductDispatchRequest{
		ProductRelayTurnBase: in.ProductRelayTurnBase,
		ExternalSlots:        in.ExternalSlots,
		QuestionConfirmed:    in.QuestionConfirmed,
		RegisterFile:         in.RegisterFile,
		Track:                in.Track,
		Collect:              in.Collect,
		PriorTargets:         in.PriorTargets,
		Cite:                 in.Cite,
		Assignments:          in.Assignments,
		Review:               in.Review,
		Model:                in.Model,
		Local:                in.Local,
		LocalGap:             in.LocalGap,
		Reply:                in.Reply,
	}
}

func (in relayInput) toFixedSeatRequest() im.ProductFixedSeatRequest {
	return im.ProductFixedSeatRequest{
		ProductRelayTurnBase: in.ProductRelayTurnBase,
		Fixed:                in.Fixed,
		Assignments:          in.Assignments,
		RegisterFile:         in.RegisterFile,
		Track:                in.Track,
		Cite:                 in.Cite,
		Local:                in.Local,
		LocalGap:             in.LocalGap,
	}
}

func (in relayInput) toRecoverRequest() im.ProductRecoverRequest {
	return im.ProductRecoverRequest{
		ProductRelayTurnBase: in.ProductRelayTurnBase,
		Model:                in.Model,
		Local:                in.Local,
		LocalGap:             in.LocalGap,
		Reply:                in.Reply,
	}
}

func (f *relayFlow) question(t *testing.T, id, user, question string, quote ...string) relayInput {
	t.Helper()
	payload := gin.H{"type": 1, "content": "@Help " + question, "mention": gin.H{"uids": []string{"source_bot"}, "entities": []gin.H{{"uid": "source_bot", "offset": 0, "length": 5}}}}
	channel, kind := flowOrigin, byte(2)
	if f.direct {
		payload = gin.H{"type": 1, "content": question}
		channel, kind = user, 1
	}
	if len(quote) > 0 {
		payload["reply"] = gin.H{"message_id": quote[0], "from_uid": "source_bot", "payload": gin.H{"type": 1, "content": "private quoted content"}}
	}
	raw, err := json.Marshal(payload)
	require.NoError(t, err)
	msg, err := f.a.Normalize(&wire.Message{ID: id, Sender: user, Channel: channel, ChannelType: kind, Payload: raw})
	require.NoError(t, err)
	require.NotNil(t, msg)
	scope, err := f.a.AuthorizeExecution(t.Context(), &f.channel, msg)
	require.NoError(t, err)
	data, err := json.Marshal(msg)
	require.NoError(t, err)
	require.NoError(t, f.a.db.Create(&Inbox{TenantID: 1, ChannelID: "channel", MessageID: msg.MessageID, State: "processing", Input: string(data), Authority: encodeAuthority(scope)}).Error)
	return relayInput{
		ProductRelayTurnBase: im.ProductRelayTurnBase{
			TenantID: 1, ChannelID: "channel", AgentID: "agent", SessionID: "session-" + user, AccountID: "origin", ScopeID: scope.ScopeID, AllowDM: f.direct,
			Channel: &f.channel, Scope: scope, Message: msg,
			Recheck:  func(ctx context.Context) error { _, err := f.a.AuthorizeExecution(ctx, &f.channel, msg); return err },
			Progress: func() {},
		},
		Model: func(context.Context) (chat.Chat, error) { return fixtureEvidenceModel{}, nil },
		Local: func(context.Context) (string, error) { return "本地参考", nil },
		Reply: func(ctx context.Context, text string) error {
			return f.a.SendReply(ctx, msg, &im.ReplyMessage{Content: text, IsFinal: true})
		},
	}
}

// A deterministic entry model for transport tests. Keep the evidence visible
// to verify which excerpts survive scheduling, replay and scope checks.
type fixtureEvidenceModel struct{ relayEntryChat }

func (fixtureEvidenceModel) Chat(_ context.Context, msgs []chat.Message, opts *chat.ChatOptions) (*types.ChatResponse, error) {
	if len(msgs) == 2 && strings.Contains(msgs[1].Content, `"candidates"`) {
		return &types.ChatResponse{Content: chooseFixtureProducts(msgs[1].Content)}, nil
	}
	var input struct {
		Sources []oi.RelaySummarySource `json:"sources"`
	}
	if !opts.Isolated || len(msgs) != 2 || json.Unmarshal([]byte(msgs[1].Content), &input) != nil {
		return nil, oi.ErrRelayDenied
	}
	var support []map[string]any
	var excerpts []string
	for i, source := range input.Sources {
		if source.Text == "" {
			continue
		}
		excerpt := []rune(source.Text)
		text := string(excerpt[:min(len(excerpt), 100)])
		excerpts = append(excerpts, text)
		support = append(support, map[string]any{"source": i + 1, "quote": text})
	}
	content, err := json.Marshal(map[string]any{"answer": "已核对以下依据，请留意适用范围及可能的冲突。\n" + strings.Join(excerpts, "\n"), "support": support})
	return &types.ChatResponse{Content: string(content)}, err
}

func (f *relayFlow) run(t *testing.T, in relayInput) (bool, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID,
		SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
		Progress: func(types.ChannelCollaborationStatus) {},
	})
	if in.Fixed != nil {
		return f.a.DispatchFixedSeat(ctx, in.toFixedSeatRequest())
	}
	if in.Collect == nil && len(in.Assignments) == 0 && f.a != nil && f.a.db != nil && in.Message != nil {
		var count int64
		if f.a.db.WithContext(ctx).Model(&relayClaim{}).
			Where("tenant_id = ? AND kind = 'plan' AND request_key = ?", f.a.tenantID, relayKey(in.ChannelID, in.Message.MessageID)).
			Count(&count).Error == nil && count > 0 {
			handled, _, err := f.a.RecoverPendingTurn(ctx, in.toRecoverRequest())
			return handled, err
		}
	}
	if in.Discover != nil {
		res, err := f.a.DiscoverCapabilities(ctx, in.toDiscoverRequest())
		if err == nil && len(res.Capabilities) > 0 {
			in.Discover(res.Capabilities)
		}
		return false, err
	}
	return f.a.DispatchAssignments(ctx, in.toDispatchRequest())
}

func TestRelayChannelFlow(t *testing.T) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	for _, in := range []relayInput{
		f.question(t, "40", "alice", "/local Example 如何配置"),
		f.question(t, "41", "bob", "Example 如何配置"),
		f.question(t, "44", "alice", "/solo Example 如何配置"),
		f.question(t, "45", "alice", "/no-external Example 如何配置"),
	} {
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
	}
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
	in := f.question(t, "42", "alice", "Example 如何配置")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	row := inboxRow(t, f.a, in.Message.MessageID)
	require.Equal(t, "delivered", row.State)
	require.Contains(t, row.Reply, "参考设置说明")
	var turn oi.RelayTurn
	require.NoError(t, f.a.db.Where("original_id = ?", in.Message.MessageID).Take(&turn).Error)
	require.Equal(t, "delivered", turn.State)
	require.Equal(t, "900", turn.ReceiptID)
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	f.adminRequest(t, "POST", path+"/pause", gin.H{"revision": 3})
	handled, err = f.run(t, f.question(t, "43", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.False(t, handled)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
	f.assertNoRelayLoop(t)
}

func (f *relayFlow) assertNoRelayLoop(t *testing.T) {
	t.Helper()
	receiver := &Adapter{db: f.a.db, tenantID: 1, channelID: "other", uid: "sender_bot", policy: func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		t.Error("product reply reached the ordinary bot whitelist")
		return &im.ExecutionScope{AccountID: "outgoing", ScopeID: "other"}, nil
	}}
	response, err := receiver.Normalize(&wire.Message{ID: "502", Channel: testRelayChannel, ChannelType: 5, Sender: "expert_bot", Payload: []byte(`{"type":1,"content":"@Sender answer","mention":{"uids":["sender_bot"]}}`)})
	require.NoError(t, err)
	require.NotNil(t, response)
	require.False(t, receiver.ignoresGroupMessage(response))
	require.NoError(t, receiver.accept(t.Context(), response, func(context.Context, *im.IncomingMessage) error { t.Error("recursive admission"); return nil }))
	var count int64
	require.NoError(t, receiver.inboxQuery(t.Context(), response.MessageID).Count(&count).Error)
	require.Zero(t, count)
}

func TestRelayChannelPausedRecovery(t *testing.T) {
	f := newRelayFlow(t)
	path := f.activate(t, "Example", "expert_bot")
	in := f.question(t, "42", "alice", "Example 如何配置")
	f.loseReceipt.Store(true)
	handled, err := f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, ErrRelayWriteUnknown)
	require.Equal(t, "processing", inboxRow(t, f.a, in.Message.MessageID).State)
	f.adminRequest(t, "POST", path+"/pause", gin.H{"revision": 3})
	handled, err = f.run(t, in)
	require.True(t, handled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 1, f.asks.Load())
	require.Zero(t, f.replies.Load())
}

func TestRelayChannelQuotedFollowup(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	handled, err := f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.NoError(t, err)
	require.True(t, handled)
	in := f.question(t, "44", "alice", "还有哪些选项", "900")
	handled, err = f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	require.Contains(t, inboxRow(t, f.a, in.Message.MessageID).Reply, "补充说明")
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}

func TestRelayChannelPlainAnswerAndFollowup(t *testing.T) {
	f := newRelayFlow(t)
	f.plainReplies.Store(true)
	f.activate(t, "Example", "expert_bot")
	first := f.question(t, "42", "alice", "Example 如何配置")
	handled, err := f.run(t, first)
	require.NoError(t, err)
	require.True(t, handled)
	reply := inboxRow(t, f.a, first.Message.MessageID).Reply
	require.Contains(t, reply, "参考设置说明")
	require.Contains(t, reply, "第二段")
	require.NotContains(t, reply, "请稍候")
	next := f.question(t, "44", "alice", "还有哪些选项", "900")
	handled, err = f.run(t, next)
	require.NoError(t, err)
	require.True(t, handled)
	require.Contains(t, inboxRow(t, f.a, next.Message.MessageID).Reply, "补充说明")
	require.EqualValues(t, 1, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 2, f.replies.Load())
}

func TestRelayChannelAudienceChanged(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.changed.Store(true)
	_, _ = f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
	require.Zero(t, f.replies.Load())
}

func TestRelayChannelMultipleProducts(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	f.activate(t, "Sample", "second_bot")
	in := f.question(t, "42", "alice", "Example 如何配置；Sample 如何使用")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	row := inboxRow(t, f.a, in.Message.MessageID)
	require.Equal(t, "delivered", row.State)
	for _, part := range []string{"本地参考", "参考设置说明", "第二份资料"} {
		require.Contains(t, row.Reply, part)
	}
	_, _ = f.run(t, in)
	require.EqualValues(t, 2, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	require.EqualValues(t, 1, f.replies.Load())
}

func persistRelayFlowControl(t *testing.T, f *relayFlow, msg *im.IncomingMessage, choice string) {
	t.Helper()
	var row Inbox
	var source im.IncomingMessage
	require.NoError(t, f.a.inboxQuery(t.Context(), msg.MessageID).First(&row).Error)
	require.NoError(t, json.Unmarshal([]byte(row.Input), &source))
	window, ok := readRelayWindow(source.Extra[relayWindowKey])
	require.True(t, ok)
	_, err := f.a.changeRelayWindow(t.Context(), msg, window.Owner, window.Plan, func(current *relayWindow) error {
		current.Choice = choice
		return nil
	})
	require.NoError(t, err)
}

func TestRelayLeadBatchPreflightControlBarrier(t *testing.T) {
	for _, choice := range []string{"answer", "stop"} {
		t.Run(choice, func(t *testing.T) {
			f := newRelayFlow(t)
			f.activate(t, "Example", "expert_bot")
			f.activate(t, "Sample", "second_bot")
			query := "Example 如何配置；Sample 如何使用"
			in := f.question(t, "42", "alice", query)
			in.Model = nil
			var cards []im.ProductCapability
			in.Discover = func(list []im.ProductCapability) { cards = append([]im.ProductCapability(nil), list...) }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Len(t, cards, 2)
			in.Discover = nil
			parts := strings.Split(query, "；")
			for i, part := range parts {
				in.Assignments = append(in.Assignments, im.ProductAssignment{Target: cards[i].Target, Question: part})
			}
			in.Review = func(context.Context, string) (string, error) { return "无法确认本题结论", nil }
			f.wantReply = "无法确认本题结论"

			reached, release := askingPreflightBarrier(t, f, len(parts))
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
				TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID,
				SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
				SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
				Progress: func(types.ChannelCollaborationStatus) {},
			})
			type result struct {
				handled bool
				err     error
			}
			done := make(chan result, 1)
			go func() {
				h, runErr := f.a.DispatchAssignments(ctx, in.toDispatchRequest())
				done <- result{h, runErr}
			}()
			waitForBarrier(t, reached, "all asking preflights")
			persistRelayFlowControl(t, f, in.Message, choice)
			release()
			var got result
			select {
			case got = <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("lead batch did not finish after releasing preflight barrier")
			}
			require.True(t, got.handled)
			require.NoError(t, got.err)

			row := inboxRow(t, f.a, in.Message.MessageID)
			if choice == "answer" {
				require.Equal(t, "delivered", row.State)
				require.Contains(t, row.Reply, "无法确认本题结论")
				require.EqualValues(t, 1, strings.Count(row.Reply, "无法确认本题结论"))
				require.EqualValues(t, 1, f.replies.Load())
			} else {
				require.Equal(t, "finished", row.State)
				require.Empty(t, row.Reply)
				require.Zero(t, f.replies.Load())
			}
			require.Zero(t, f.asks.Load(), "preflight control must block every native question")

			var turns []oi.RelayTurn
			require.NoError(t, f.a.db.Where("original_id = ?", in.Message.MessageID).Find(&turns).Error)
			require.Len(t, turns, 2)
			for _, turn := range turns {
				require.Equal(t, "cancelled", turn.State)
				require.Empty(t, turn.QuestionID)
				require.Zero(t, turn.ConfirmedAt)
			}
			var active, unknown, audits int64
			require.NoError(t, f.a.db.Model(&oi.RelayTurn{}).
				Where("original_id = ? AND (state IN ? OR (state = ? AND question_id = ?))", in.Message.MessageID, []string{"asking", "waiting"}, "unknown", "").
				Count(&active).Error)
			require.NoError(t, f.a.db.Model(&oi.RelayTurn{}).Where("original_id = ? AND state = ?", in.Message.MessageID, "unknown").Count(&unknown).Error)
			require.NoError(t, f.a.db.Model(&types.AuditLog{}).
				Where("scope_type = ? AND action = ?", "octo_relay", "octo.relay.cancelled").Count(&audits).Error)
			require.Zero(t, active)
			require.Zero(t, unknown)
			require.EqualValues(t, 2, audits)

			deadline := time.Now().Add(5 * time.Second)
			last := ""
			for {
				var record collaboration.Record
				require.NoError(t, f.a.db.Order("updated_at DESC").Take(&record).Error)
				var group collaboration.Group
				require.NoError(t, json.Unmarshal([]byte(record.Data), &group))
				paths := map[string]string{}
				products := 0
				for _, task := range group.StatusView().Tasks {
					if strings.HasPrefix(task.Name, "relay_product_") {
						products++
						paths[task.Name] = task.Status + "/" + task.Error
					}
				}
				last = fmt.Sprintf("%v", paths)
				if products > 0 {
					allCancelled := true
					for _, status := range paths {
						if !strings.HasPrefix(status, "cancelled/") {
							allCancelled = false
							break
						}
					}
					if allCancelled {
						break
					}
				}
				if time.Now().After(deadline) {
					t.Fatalf("product tasks did not stop: %s", last)
				}
				time.Sleep(20 * time.Millisecond)
			}
		})
	}
}
