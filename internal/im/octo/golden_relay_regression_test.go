package octo

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

func setupMultiBotRelayFlow(t *testing.T, botCount int) (*relayFlow, *[]string) {
	t.Helper()
	f := newRelayFlow(t)
	const dest = "/v1/bot/groups/" + testRelayGroup
	const source = "/v1/bot/groups/" + flowOrigin + "/members"
	const threadTmpl = `{"group_no":"%s","short_id":"%s","channel_id":"%s","channel_type":5,"creator_uid":"sender_bot","status":1}`
	var threadSeq atomic.Int32
	var recipients sync.Map
	var sentQuestions sync.Map
	var sentPayloads []string
	var payloadsMu sync.Mutex

	var membersJSON []string
	membersJSON = append(membersJSON, relaySender)
	for i := 1; i <= botCount; i++ {
		membersJSON = append(membersJSON, fmt.Sprintf(`{"uid":"prod%d_bot","role":0,"owner_uid":"o%d","robot":1}`, i, i))
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		var request struct {
			Channel string `json:"channel_id"`
			Start   uint32 `json:"start_message_seq"`
			Payload struct {
				Content string `json:"content"`
				Mention struct {
					UIDs []string `json:"uids"`
				} `json:"mention"`
			} `json:"payload"`
		}
		if path == "/v1/bot/sendMessage" || path == "/v1/bot/messages/sync" {
			_ = json.NewDecoder(r.Body).Decode(&request)
		}
		switch {
		case path == "/v1/bot/groups/"+flowOrigin:
			writeRelayFixture(t, w, `{"group_no":"%s","status":1}`, flowOrigin)
		case path == source:
			writeRelayFixture(t, w, "%s", `[{"uid":"alice","robot":0,"role":0}]`)
		case path == dest:
			writeRelayFixture(t, w, `{"group_no":"%s","status":1}`, testRelayGroup)
		case path == dest+"/members":
			writeRelayFixture(t, w, `[%s]`, strings.Join(membersJSON, ","))
		case path == dest+"/threads":
			idx := threadSeq.Add(1)
			child := fmt.Sprintf("123456789012345%d", idx)
			f.creates.Add(1)
			writeRelayFixture(t, w, threadTmpl, testRelayGroup, child, testRelayGroup+"____"+child)
		case strings.HasPrefix(path, dest+"/threads/"):
			child := strings.TrimPrefix(path, dest+"/threads/")
			writeRelayFixture(t, w, threadTmpl, testRelayGroup, child, testRelayGroup+"____"+child)
		case path == "/v1/bot/sendMessage":
			if request.Channel == flowOrigin {
				f.replies.Add(1)
				writeRelayFixture(t, w, "%s", `{"message_id":900}`)
				return
			}
			f.asks.Add(1)
			uid := request.Payload.Mention.UIDs[0]
			recipients.Store(request.Channel, uid)
			sentQuestions.Store(request.Channel, request.Payload.Content)
			payloadsMu.Lock()
			sentPayloads = append(sentPayloads, request.Payload.Content)
			payloadsMu.Unlock()
			writeRelayFixture(t, w, "%s", `{"message_id":500,"message_seq":1}`)
		case path == "/v1/bot/messages/sync":
			if request.Start == 1 {
				rawQ, _ := sentQuestions.Load(request.Channel)
				qStr, _ := rawQ.(string)
				data, _ := json.Marshal(qStr)
				uid, _ := recipients.Load(request.Channel)
				writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":500,"message_seq":1,"from_uid":"sender_bot","payload":{"type":1,"content":%s,"mention":{"uids":["%s"]}}}]}`, request.Channel, data, uid)
				return
			}
			uid, _ := recipients.Load(request.Channel)
			uidStr, _ := uid.(string)
			writeRelayFixture(t, w, `{"messages":[{"channel_id":"%s","channel_type":5,"message_id":501,"message_seq":2,"from_uid":"%s","payload":{"type":17,"reply":{"message_id":500},"profile":"octo/v1","card_version":"1.5","card":{"type":"AdaptiveCard","version":"1.5","body":[{"type":"TextBlock","text":"来自%s的答复\n[RELAY_DONE]"}]}}}]}`, request.Channel, uidStr, uidStr)
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	f.a.api.base = srv.URL
	for i := 1; i <= botCount; i++ {
		f.activate(t, fmt.Sprintf("Prod%d", i), fmt.Sprintf("prod%d_bot", i))
	}
	return f, &sentPayloads
}

func TestGoldenMultiBatchConcurrencyAndCeilings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		maxBatch int
	}{
		{"six_targets_in_two_batches_3_plus_3", 3},
		{"six_targets_in_one_batch_of_6", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, _ := setupMultiBotRelayFlow(t, 6)
			in := f.question(t, "42", "alice", "请分别核实 Prod1 到 Prod6 的指标口径")
			in.MaxIterations = 12
			in.AgentPolicy = &types.CollaborationConfig{
				Mode:                 types.CollaborationModeAuto,
				ExternalMaxBatch:     tc.maxBatch,
				ExternalMaxTurnCalls: 16,
			}
			var cards []im.ProductCapability
			in.Discover = func(c []im.ProductCapability) { cards = c }
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.False(t, handled)
			require.Len(t, cards, 6)

			byBot := make(map[string]im.ProductCapability, 6)
			for _, c := range cards {
				byBot[c.Target.BotUID] = c
			}
			assignments := make([]im.ProductAssignment, 0, 6)
			for i := 1; i <= 6; i++ {
				assignments = append(assignments, im.ProductAssignment{
					Target:   byBot[fmt.Sprintf("prod%d_bot", i)].Target,
					Question: fmt.Sprintf("请说明 Prod%d 的指标口径", i),
				})
			}

			in.Discover = nil
			in.Assignments = assignments[:tc.maxBatch]
			in.Review = func(_ context.Context, first string) (string, error) {
				for i := 1; i <= tc.maxBatch; i++ {
					require.Contains(t, first, fmt.Sprintf("来自prod%d_bot的答复", i))
				}
				if tc.maxBatch == 3 {
					extra := in
					extra.Reply, extra.Review = nil, nil
					extra.PriorTargets = assignments[:3]
					extra.Assignments = assignments[3:]
					var collected string
					extra.Collect = func(raw string) error {
						collected = raw
						return nil
					}
					owned, e := f.run(t, extra)
					require.True(t, owned)
					require.NoError(t, e)
					for i := 4; i <= 6; i++ {
						require.Contains(t, collected, fmt.Sprintf("来自prod%d_bot的答复", i))
					}
				}
				return "已汇总6路外部答复", nil
			}
			f.wantReply = "已汇总6路外部答复"
			handled, err = f.run(t, in)
			require.NoError(t, err)
			require.True(t, handled)
			require.EqualValues(t, 6, f.creates.Load())
			require.EqualValues(t, 6, f.asks.Load())
			require.EqualValues(t, 1, f.replies.Load())
		})
	}

	t.Run("eight_pass_nine_rejected_and_turn_calls_budget", func(t *testing.T) {
		t.Parallel()
		f, _ := setupMultiBotRelayFlow(t, 9)
		in := f.question(t, "42", "alice", "请核实 Prod1 到 Prod9 的指标口径")
		in.MaxIterations = 12
		in.AgentPolicy = &types.CollaborationConfig{
			Mode:                 types.CollaborationModeAuto,
			ExternalMaxBatch:     8,
			ExternalMaxTurnCalls: 16,
		}
		var cards []im.ProductCapability
		in.Discover = func(c []im.ProductCapability) { cards = c }
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
		require.Len(t, cards, 9)

		byBot := make(map[string]im.ProductCapability, 9)
		for _, c := range cards {
			byBot[c.Target.BotUID] = c
		}
		assignments := make([]im.ProductAssignment, 0, 9)
		for i := 1; i <= 9; i++ {
			assignments = append(assignments, im.ProductAssignment{
				Target:   byBot[fmt.Sprintf("prod%d_bot", i)].Target,
				Question: fmt.Sprintf("请说明 Prod%d 的指标口径", i),
			})
		}

		// 9 targets must be rejected.
		nine := in
		nine.Discover = nil
		nine.Assignments = assignments
		nine.Review = func(context.Context, string) (string, error) { return "不应执行", nil }
		handled, err = f.run(t, nine)
		require.True(t, handled)
		require.ErrorIs(t, err, oi.ErrRelayDenied)
		require.Zero(t, f.asks.Load())

		// Exceeding ExternalMaxTurnCalls rejects dispatch cleanly.
		lowBudget := in
		lowBudget.Discover = nil
		lowBudget.AgentPolicy = &types.CollaborationConfig{
			Mode:                 types.CollaborationModeAuto,
			ExternalMaxBatch:     8,
			ExternalMaxTurnCalls: 2,
		}
		lowBudget.Assignments = assignments[:3]
		lowBudget.Review = func(context.Context, string) (string, error) { return "不应执行", nil }
		handled, err = f.run(t, lowBudget)
		require.True(t, handled)
		require.ErrorIs(t, err, oi.ErrRelayDenied)
		require.Zero(t, f.asks.Load())

		// Collaboration reservation budget helper also rejects exceeding ExternalMaxTurnCalls under an active binding.
		totalBudget, _ := im.ExternalTurnBudget(12, 2)
		require.Equal(t, 2, totalBudget)
		rt := collaboration.New(collaboration.NewStore(f.a.db), nil)
		colScope := collaboration.Scope{TenantID: 1, UserID: "alice", SessionID: "session-budget", ID: "golden-budget"}
		binding, acquireErr := rt.AcquireLocalParent(t.Context(), colScope)
		require.NoError(t, acquireErr)
		require.NoError(t, rt.ConfigureLocal(t.Context(), colScope, binding.ParentOwner, &types.CollaborationConfig{
			Mode:                 types.CollaborationModeAuto,
			ExternalMaxBatch:     8,
			ExternalMaxTurnCalls: 2,
		}))
		boundCtx, stopBudget := binding.Start(t.Context())
		defer stopBudget()
		_, _, reserveErr := collaboration.ReserveExternalWithLimit(boundCtx, "golden-budget-key", 3, totalBudget)
		require.ErrorIs(t, reserveErr, collaboration.ErrBudgetExceeded)

		// 8 targets succeed.
		in.Discover = nil
		in.Assignments = assignments[:8]
		in.Review = func(_ context.Context, first string) (string, error) {
			for i := 1; i <= 8; i++ {
				require.Contains(t, first, fmt.Sprintf("来自prod%d_bot的答复", i))
			}
			return "已汇总8路外部答复", nil
		}
		f.wantReply = "已汇总8路外部答复"
		handled, err = f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 8, f.asks.Load())
		require.EqualValues(t, 1, f.replies.Load())
	})

	t.Run("followup_continue_topic_and_request_stay_single_target", func(t *testing.T) {
		f, _ := setupMultiBotRelayFlow(t, 3)
		in := f.question(t, "42", "alice", "请分别了解 Prod1、Prod2 和 Prod3 的口径")
		in.AgentPolicy = &types.CollaborationConfig{Mode: types.CollaborationModeAuto, ExternalMaxBatch: 3, ExternalMaxTurnCalls: 16}
		var cards []im.ProductCapability
		in.Discover = func(c []im.ProductCapability) { cards = c }
		_, err := f.run(t, in)
		require.NoError(t, err)
		require.Len(t, cards, 3)

		in.Discover = nil
		in.Assignments = []im.ProductAssignment{{Target: cards[0].Target, Question: "请说明 Prod1 口径"}}
		in.Review = func(_ context.Context, _ string) (string, error) {
			extra := in
			extra.Reply, extra.Review = nil, nil
			extra.PriorTargets = in.Assignments
			extra.Collect = func(string) error { return nil }

			// Multi-target batch with ContinueTopic (followup) is rejected.
			extra.Assignments = []im.ProductAssignment{
				{Target: cards[1].Target, Question: "请说明 Prod2 口径"},
				{Target: cards[0].Target, Question: "请进一步说明 Prod1", ContinueTopic: true},
			}
			_, e := f.run(t, extra)
			require.ErrorIs(t, e, oi.ErrRelayDenied)

			// Multi-target batch with intent=request is rejected.
			extra.Assignments = []im.ProductAssignment{
				{Target: cards[1].Target, Question: "请说明 Prod2 口径", Intent: oi.RelayRequest, Authorization: in.Message.Content},
				{Target: cards[2].Target, Question: "请说明 Prod3 口径"},
			}
			_, e = f.run(t, extra)
			require.ErrorIs(t, e, oi.ErrRelayDenied)
			return "单目标追问约束正常", nil
		}
		f.wantReply = "单目标追问约束正常"
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 1, f.asks.Load())
	})
}

func TestGoldenAttachmentTextOnlyConsultAndRequestGuard(t *testing.T) {
	t.Parallel()
	normalizeFileQuestion := func(t *testing.T, f *relayFlow, id, rawContent string, msgType int, fileName, fileURL string, size int64) (*im.IncomingMessage, *im.ExecutionScope) {
		t.Helper()
		payload := map[string]any{
			"type":    msgType,
			"content": rawContent,
			"url":     fileURL,
			"name":    fileName,
			"size":    size,
			"mention": map[string]any{
				"uids":     []string{"source_bot"},
				"entities": []map[string]any{{"uid": "source_bot", "offset": 0, "length": 5}},
			},
		}
		raw, err := json.Marshal(payload)
		require.NoError(t, err)
		msg, err := f.a.Normalize(&wire.Message{ID: id, Sender: "alice", Channel: flowOrigin, ChannelType: 2, Payload: raw})
		require.NoError(t, err)
		require.NotNil(t, msg)
		scope, err := f.a.AuthorizeExecution(t.Context(), &f.channel, msg)
		require.NoError(t, err)
		data, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, f.a.db.Create(&Inbox{
			TenantID: 1, ChannelID: "channel", MessageID: msg.MessageID,
			State: "processing", Input: string(data), Authority: encodeAuthority(scope),
		}).Error)
		return msg, scope
	}

	t.Run("attachment_with_explicit_text_text_only_consult_zero_field_leak_and_request_blocked_no_poison", func(t *testing.T) {
		f := newRelayFlow(t)
		f.activate(t, "Example", "expert_bot")

		var outboundBodies []string
		var outboundMu sync.Mutex
		origHandler := f.platform(t)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/bot/sendMessage" {
				var msgReq struct {
					Channel string `json:"channel_id"`
				}
				var rawBody json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&rawBody); err == nil {
					_ = json.Unmarshal(rawBody, &msgReq)
					if msgReq.Channel != flowOrigin {
						outboundMu.Lock()
						outboundBodies = append(outboundBodies, string(rawBody))
						outboundMu.Unlock()
					}
					req2, _ := http.NewRequestWithContext(r.Context(), r.Method, r.URL.String(), strings.NewReader(string(rawBody)))
					req2.Header = r.Header
					origHandler(w, req2)
					return
				}
			}
			origHandler(w, r)
		}))
		defer srv.Close()
		f.a.api.base = srv.URL

		const secretFileURL = "https://cdn.invalid/vault/secret_key_999/budget_2026.pdf"
		const secretFileName = "confidential_budget_2026.pdf"
		msg, scope := normalizeFileQuestion(t, f, "42", "@Help Example 如何配置", 8, secretFileName, secretFileURL, 4096)
		require.Equal(t, im.MessageTypeFile, msg.MessageType)
		require.True(t, im.OctoMessageHasAttachment(msg))
		require.True(t, im.OctoMessageHasExplicitText(msg))

		baseIn := relayInput{
			ProductRelayTurnBase: im.ProductRelayTurnBase{
				TenantID: 1, ChannelID: "channel", AgentID: "agent", SessionID: "session-alice", AccountID: "origin", ScopeID: "scope",
				Channel: &f.channel, Scope: scope, Message: msg,
				TextOnlyMode: true, AttachmentsStripped: true,
				Recheck:  func(ctx context.Context) error { _, err := f.a.AuthorizeExecution(ctx, &f.channel, msg); return err },
				Progress: func() {},
			},
			Model: func(context.Context) (chat.Chat, error) { return fixtureEvidenceModel{}, nil },
			Local: func(context.Context) (string, error) { return "本地参考", nil },
			Reply: func(ctx context.Context, text string) error {
				return f.a.SendReply(ctx, msg, &im.ReplyMessage{Content: text, IsFinal: true})
			},
		}

		// 1. Discovery succeeds and marks cards as text_only_mode + attachments_stripped.
		var cards []im.ProductCapability
		discIn := baseIn
		discIn.Discover = func(c []im.ProductCapability) { cards = c }
		handled, err := f.run(t, discIn)
		require.NoError(t, err)
		require.False(t, handled)
		require.Len(t, cards, 1)
		var cardMap map[string]any
		require.NoError(t, json.Unmarshal([]byte(cards[0].Summary), &cardMap))
		require.Equal(t, true, cardMap["text_only_mode"])
		require.Equal(t, true, cardMap["attachments_stripped"])

		// 2. Attachment + intent=request is blocked without poisoning subsequent consult.
		reqIn := baseIn
		reqIn.Assignments = []im.ProductAssignment{{
			Target: cards[0].Target, Question: "Example 如何配置",
			Intent: oi.RelayRequest, Authorization: "Example 如何配置",
		}}
		reqIn.Review = func(context.Context, string) (string, error) { return "不应执行", nil }
		handled, err = f.run(t, reqIn)
		require.True(t, handled)
		require.ErrorIs(t, err, oi.ErrRelayDenied)
		require.Zero(t, f.asks.Load())
		require.Zero(t, f.creates.Load())

		// 3. Subsequent read-only consult on the same attachment-bearing message succeeds!
		consultIn := baseIn
		consultIn.Assignments = []im.ProductAssignment{{
			Target: cards[0].Target, Question: "Example 如何配置", Intent: oi.RelayConsult,
		}}
		f.wantReply = "文本咨询核实答复"
		consultIn.Review = func(_ context.Context, evidence string) (string, error) {
			require.Contains(t, evidence, "参考设置说明")
			return "文本咨询核实答复", nil
		}
		handled, err = f.run(t, consultIn)
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 1, f.asks.Load())
		require.EqualValues(t, 1, f.replies.Load())

		// Outbound sendMessage payloads must NEVER leak FileKey, FileName, FileSize, or Quote.FileKey.
		outboundMu.Lock()
		allOutbound := strings.Join(outboundBodies, "\n")
		outboundMu.Unlock()
		require.NotEmpty(t, allOutbound)
		require.Contains(t, allOutbound, "@expert_bot Example 如何配置")
		for _, forbidden := range []string{secretFileURL, secretFileName, "4096", "file_key", "file_name", "file_size", "quote"} {
			require.NotContains(t, strings.ToLower(allOutbound), strings.ToLower(forbidden))
		}
	})

	t.Run("attachment_with_empty_or_synthetic_caption_blocked", func(t *testing.T) {
		f := newRelayFlow(t)
		f.activate(t, "Example", "expert_bot")

		for _, tc := range []struct {
			name    string
			id      string
			caption string
			pType   int
			fName   string
		}{
			{"image_synthetic_caption", "520", "@Help [图片]", 2, "shot.png"},
			{"file_empty_caption", "521", "@Help ", 8, "spec.pdf"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				msg, scope := normalizeFileQuestion(t, f, tc.id, tc.caption, tc.pType, tc.fName, "https://cdn.invalid/"+tc.fName, 1024)
				require.True(t, im.OctoMessageHasAttachment(msg))
				require.False(t, im.OctoMessageHasExplicitText(msg))

				var cards []im.ProductCapability
				in := relayInput{
					ProductRelayTurnBase: im.ProductRelayTurnBase{
						TenantID: 1, ChannelID: "channel", AgentID: "agent", SessionID: "session-alice", AccountID: "origin", ScopeID: "scope",
						Channel: &f.channel, Scope: scope, Message: msg,
						Recheck: func(ctx context.Context) error { _, err := f.a.AuthorizeExecution(ctx, &f.channel, msg); return err },
					},
					Discover: func(c []im.ProductCapability) { cards = c },
					Reply:    func(context.Context, string) error { return nil },
				}
				handled, err := f.run(t, in)
				require.NoError(t, err)
				require.False(t, handled)
				require.Empty(t, cards)

				decision, err := oi.NewStore(f.a.db).ResolveExternalAccess(t.Context(), oi.ExternalAccessRequest{
					TenantID: 1, AgentID: "agent", ScopeID: "scope", Role: "member",
					HasAttachment: true, HasExplicitText: false,
					ChannelPolicyCheck: func(map[string]any) bool { return true },
				})
				require.NoError(t, err)
				require.False(t, decision.Enabled)
				require.Equal(t, oi.AccessBlockerAttachmentTurn, decision.PrimaryBlocker)
			})
		}
	})
}

func TestGoldenZeroLeakAndSixDropBuckets(t *testing.T) {
	t.Parallel()
	f := newRelayFlow(t)
	f.additionalFlow = true

	// 1. same_group
	sgTarget := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": flowOrigin, "bot_uid": "sg_bot"})
	sgID := sgTarget["id"].(string)
	require.NoError(t, f.a.db.Exec("UPDATE octo_relay_targets SET enabled = 1, revision = 2, rule_json = ? WHERE id = ?",
		`{"name":"SameGroupSecret","responsibility":"same","scope_ids":["scope"],"roles":["member"],"strategy":"auto"}`, sgID).Error)
	require.NoError(t, f.a.db.Exec("INSERT INTO octo_relay_grants VALUES (1, ?, 2, 'ok')", sgID).Error)

	// 2. grant_expired
	gePath := f.activate(t, "GrantExpiredBot", "expert_bot")
	geID := strings.TrimPrefix(gePath, "/targets/")
	require.NoError(t, f.a.db.Exec("DELETE FROM octo_relay_grants WHERE tenant_id = 1 AND target_id = ?", geID).Error)

	// 3. cooldown
	cdPath := f.activate(t, "CooldownBot", "second_bot")
	cdID := strings.TrimPrefix(cdPath, "/targets/")
	var cdTarget oi.RelayTarget
	require.NoError(t, f.a.db.Where("tenant_id = 1 AND id = ?", cdID).Take(&cdTarget).Error)
	h := relayHealth{claims: relayClaims{db: f.a.db}, target: cdTarget}
	cdRow := h.row()
	cdRow.Seq = 3
	cdRow.Child = strconv.FormatInt(time.Now().Add(5*time.Minute).UnixNano(), 10)
	require.NoError(t, f.a.db.Create(&cdRow).Error)

	// 4. card_invalid
	ciPath := f.activate(t, "CardInvalidBot", "third_bot")
	ciID := strings.TrimPrefix(ciPath, "/targets/")
	f.adminRequest(t, "PUT", ciPath+"/rule", map[string]any{"revision": 3, "rule": map[string]any{
		"name": "CardInvalidBot", "responsibility": "请使用 Bearer invalid_token_123",
		"scope_ids": []string{"scope"}, "roles": []string{"member"}, "strategy": "auto",
	}})
	preflight := f.adminRequest(t, "POST", ciPath+"/preflight", map[string]any{"revision": 4})
	f.adminRequest(t, "POST", ciPath+"/enable", map[string]any{
		"revision": 4, "confirmation_token": preflight["confirmation_token"], "confirm_readonly": true, "confirm_audience": true,
	})

	// 5. origin_failed
	ofTarget := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": testRelayGroup, "bot_uid": "missing_bot"})
	ofID := ofTarget["id"].(string)
	require.NoError(t, f.a.db.Exec("UPDATE octo_relay_targets SET enabled = 1, revision = 2, connection_revision = ?, rule_json = ? WHERE id = ?",
		cdTarget.ConnectionRevision,
		`{"name":"OriginFailBot","responsibility":"fail","scope_ids":["scope"],"roles":["member"],"strategy":"auto"}`, ofID).Error)
	require.NoError(t, f.a.db.Exec("INSERT INTO octo_relay_grants VALUES (1, ?, 2, 'ok')", ofID).Error)

	// 6. policy_disabled + cross-tenant + wrong-role restricted targets (must NEVER leak!)
	pdTarget := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": testRelayGroup, "bot_uid": "restricted_secret_bot"})
	pdID := pdTarget["id"].(string)
	require.NoError(t, f.a.db.Exec("UPDATE octo_relay_targets SET enabled = 1, revision = 2, connection_revision = ?, rule_json = ? WHERE id = ?",
		cdTarget.ConnectionRevision,
		`{"name":"RESTRICTED_VAULT_TARGET","responsibility":"restricted","scope_ids":["scope"],"roles":["member"],"strategy":"auto"}`, pdID).Error)
	require.NoError(t, f.a.db.Exec("INSERT INTO octo_relay_grants VALUES (1, ?, 2, 'ok')", pdID).Error)

	// Cross-tenant target (tenant 2)
	require.NoError(t, f.a.db.Exec(
		"INSERT INTO octo_relay_targets(tenant_id,id,account_id,group_id,bot_uid,connection_revision,enabled,revision,rule_json) VALUES (2,'cross-tenant-id','outgoing',?,'cross_bot',?,1,2,?)",
		testRelayGroup, cdTarget.ConnectionRevision,
		`{"name":"CROSS_TENANT_SECRET","responsibility":"cross","scope_ids":["scope"],"roles":["member"],"strategy":"auto"}`,
	).Error)

	// Wrong-role target (owner only)
	roleTarget := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": testRelayGroup, "bot_uid": "owner_only_bot"})
	roleID := roleTarget["id"].(string)
	require.NoError(t, f.a.db.Exec("UPDATE octo_relay_targets SET enabled = 1, revision = 2, connection_revision = ?, rule_json = ? WHERE id = ?",
		cdTarget.ConnectionRevision,
		`{"name":"OWNER_ONLY_SECRET","responsibility":"owner","scope_ids":["scope"],"roles":["owner"],"strategy":"auto"}`, roleID).Error)

	allowedIDs, err := json.Marshal([]string{sgID, geID, cdID, ciID, ofID})
	require.NoError(t, err)
	require.NoError(t, f.a.db.Exec(
		"INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,?,1)",
		string(allowedIDs), "auto",
	).Error)

	var buf syncLogBuffer
	log := logrus.New()
	log.SetOutput(&buf)
	log.SetLevel(logrus.WarnLevel)
	entry := logrus.NewEntry(log)

	const secretUserPayload = "TOP_SECRET_USER_QUESTION_9988"
	in := f.question(t, "42", "alice", secretUserPayload)
	in.Model = nil

	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	ctx = context.WithValue(ctx, types.LoggerContextKey, entry)
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{
		TenantID: in.TenantID, Platform: "octo", ChannelID: in.ChannelID,
		SenderID: in.Message.UserID, ChatID: in.Message.ChatID, ThreadID: in.Message.ThreadID,
		SessionID: in.SessionID, ScopeID: in.ScopeID, AccountID: in.AccountID, Reauthorize: in.Recheck,
		Progress: func(types.ChannelCollaborationStatus) {},
	})

	res, err := f.a.DiscoverCapabilities(ctx, in.toDiscoverRequest())
	require.NoError(t, err)
	require.Empty(t, res.Capabilities)

	// Also reject forged target assignment 100%.
	forgedIn := in
	forgedIn.Discover = nil
	forgedIn.Assignments = []im.ProductAssignment{{
		Target:   im.OctoRelayTarget{ID: pdID, TenantID: 1, AccountID: "outgoing", GroupID: testRelayGroup, BotUID: "restricted_secret_bot", Enabled: true, Revision: 2},
		Question: "查询内容",
	}}
	forgedIn.Review = func(context.Context, string) (string, error) { return "不应执行", nil }
	handled, err := f.a.DispatchAssignments(ctx, forgedIn.toDispatchRequest())
	require.True(t, handled)
	require.ErrorIs(t, err, oi.ErrRelayDenied)
	require.Zero(t, f.asks.Load())

	// Also trigger DM policy_disabled drop telemetry.
	dmIn := f.question(t, "43", "alice", secretUserPayload)
	dmIn.Message.ChatType = im.ChatTypeDirect
	dmIn.AllowDM = false
	dmRes, err := f.a.DiscoverCapabilities(ctx, dmIn.toDiscoverRequest())
	require.NoError(t, err)
	require.Empty(t, dmRes.Capabilities)

	// Verify all 6 Warnf buckets & zero-leak across logs and non-admin access decision.
	logs := buf.String()
	for _, want := range []string{
		"same_group=1",
		"grant_expired=1",
		"cooldown=1",
		"card_invalid=1",
		"origin_failed=1",
		"policy_disabled=1",
		"dm_gate skipped/dropped targets",
	} {
		require.Contains(t, logs, want, "missing bucket %s in logs:\n%s", want, logs)
	}
	decision, err := oi.NewStore(f.a.db).ResolveExternalAccess(t.Context(), oi.ExternalAccessRequest{
		TenantID: 1, AgentID: "agent", ScopeID: "scope", Role: "member",
		Question: "请问 RESTRICTED_VAULT_TARGET 或 OWNER_ONLY_SECRET",
	})
	require.NoError(t, err)
	require.False(t, decision.Enabled)
	require.Nil(t, decision.AllowedTargets)
	require.Nil(t, decision.BlockedTargets)

	combinedSurface := logs + "\n" + decision.FixPath + "\n" + decision.PrimaryBlocker
	for _, forbidden := range []string{
		secretUserPayload,
		"RESTRICTED_VAULT_TARGET",
		"restricted_secret_bot",
		pdID,
		"CROSS_TENANT_SECRET",
		"cross-tenant-id",
		"OWNER_ONLY_SECRET",
		roleID,
		"bf_fixture_",
	} {
		require.NotContains(t, combinedSurface, forbidden, "forbidden target/secret leaked: %q", forbidden)
	}
}
