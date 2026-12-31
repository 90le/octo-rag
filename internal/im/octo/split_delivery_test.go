package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestSplitOctoSegmentsDualLimitsAndMarkdownStructures(t *testing.T) {
	t.Run("short text returned verbatim", func(t *testing.T) {
		raw := "  保留首尾空格\n\n短消息  "
		segs := splitOctoSegments(raw, octoSplitOptions{})
		require.Equal(t, []string{raw}, segs)
	})

	t.Run("dense CJK stays under 1800 runes and 9 KiB JSON", func(t *testing.T) {
		text := strings.Repeat("这是一段密集的中文知识库回答内容，用于验证按字符与字节双阈值切分。", 120)
		in := &im.IncomingMessage{
			UserID: "u1", UserName: "测试人",
			Extra: map[string]string{
				"octo_message_id":       "10001",
				"octo_original_payload": `{"type":1,"content":"原始问题"}`,
			},
		}
		opts := octoSplitOptions{
			BuildPayload: precomputedReplyBuilder(in, 2, true),
		}
		segs := splitOctoSegments(text, opts)
		require.GreaterOrEqual(t, len(segs), 2)
		for i, seg := range segs {
			require.LessOrEqual(t, utf8.RuneCountInString(seg), octoSegmentTargetRunes)
			p := opts.BuildPayload(i, seg)
			b, err := json.Marshal(p)
			require.NoError(t, err)
			require.LessOrEqual(t, len(b), octoHardMaxPayloadBytes)
			require.Less(t, len(b), 10*1024)
		}
	})

	t.Run("heavily JSON-escaped text and 4-byte emoji stay under 9 KiB JSON", func(t *testing.T) {
		text := strings.Repeat(`"😀\n"`, 1600)
		segs := splitOctoSegments(text, octoSplitOptions{})
		require.GreaterOrEqual(t, len(segs), 2)
		for _, seg := range segs {
			require.True(t, utf8.ValidString(seg))
			b, err := json.Marshal(map[string]any{"type": 1, "content": seg})
			require.NoError(t, err)
			require.LessOrEqual(t, len(b), octoHardMaxPayloadBytes)
		}
	})

	t.Run("oversized code blocks preserve both backtick and tilde fences", func(t *testing.T) {
		for _, tc := range []struct {
			name, open, close string
		}{
			{"backtick", "```go", "```"},
			{"tilde", "~~~python", "~~~"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				code := tc.open + "\n" + strings.Repeat("fmt.Println(\"hello world line\")\n", 120) + tc.close
				segs := SplitOctoMessage(code, 400)
				require.GreaterOrEqual(t, len(segs), 3)
				for _, seg := range segs {
					require.True(t, strings.HasPrefix(seg, tc.open+"\n"), "missing opener: %s", seg[:min(30, len(seg))])
					require.True(t, strings.HasSuffix(seg, "\n"+tc.close), "missing closer: %s", seg[max(0, len(seg)-30):])
				}
			})
		}
	})

	t.Run("pathological oversized code fence opener degrades without exceeding limits", func(t *testing.T) {
		// B01 regression: a 4000-rune fence info string must never emit a >4000-rune or >9KiB chunk.
		code := "~~~" + strings.Repeat("a", 4000) + "\nbody-line\n~~~"
		segs := SplitOctoMessage(code, 1800)
		require.GreaterOrEqual(t, len(segs), 3)
		for _, seg := range segs {
			require.LessOrEqual(t, utf8.RuneCountInString(seg), octoSegmentTargetRunes)
			b, err := json.Marshal(map[string]any{"type": 1, "content": seg})
			require.NoError(t, err)
			require.LessOrEqual(t, len(b), octoHardMaxPayloadBytes)
		}
		joined := strings.Join(segs, "\n")
		require.Contains(t, joined, "body-line")
		require.Equal(t, 4000, strings.Count(joined, "a"))
	})

	t.Run("oversized markdown table repeats header on continuation segments", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("| 编号 | 指标名称 | 口径说明 |\n| --- | --- | --- |\n")
		for i := 1; i <= 40; i++ {
			fmt.Fprintf(&sb, "| %02d | 指标%d | 这里是一段比较详细的指标计算口径说明文本第%d行 |\n", i, i, i)
		}
		segs := SplitOctoMessage(sb.String(), 400)
		require.GreaterOrEqual(t, len(segs), 3)
		for _, seg := range segs {
			require.True(t, strings.HasPrefix(seg, "| 编号 | 指标名称 | 口径说明 |\n| --- | --- | --- |\n"),
				"table continuation must preserve header: %s", seg[:min(80, len(seg))])
		}
	})

	t.Run("oversized markdown table header degrades without dropping header or rows", func(t *testing.T) {
		// B02 regression: a >1800-rune table header must NOT be dropped silently.
		wideHeader := "| " + strings.Repeat("表头列", 650) + " |\n| --- |\n| 数据行一 |\n| 数据行二 |"
		segs := SplitOctoMessage(wideHeader, 1800)
		require.GreaterOrEqual(t, len(segs), 2)
		for _, seg := range segs {
			require.LessOrEqual(t, utf8.RuneCountInString(seg), octoSegmentTargetRunes)
			b, err := json.Marshal(map[string]any{"type": 1, "content": seg})
			require.NoError(t, err)
			require.LessOrEqual(t, len(b), octoHardMaxPayloadBytes)
		}
		reconstructed := strings.Join(segs, "")
		require.Equal(t, 650, strings.Count(reconstructed, "表头列"))
		require.Contains(t, reconstructed, "| --- |")
		require.Contains(t, reconstructed, "| 数据行一 |")
		require.Contains(t, reconstructed, "| 数据行二 |")
	})

	t.Run("protected contact tokens are not cut mid-token", func(t *testing.T) {
		contact := "@张伟工程师"
		line := strings.Repeat("甲", 195) + contact + strings.Repeat("乙", 120)
		segs := splitOctoSegments(line, octoSplitOptions{
			TargetRunes:     200,
			ProtectedTokens: []string{contact},
		})
		require.GreaterOrEqual(t, len(segs), 2)
		found := false
		for _, seg := range segs {
			if strings.Contains(seg, contact) {
				found = true
			}
		}
		require.True(t, found, "protected token %q was split across segments: %#v", contact, segs)
	})

	t.Run("huge original question payload is compacted in reply quote", func(t *testing.T) {
		hugeQuestion := strings.Repeat("这是一个超长的原始用户提问内容。", 350) // ~5250 runes, ~15 KiB
		origJSON, err := json.Marshal(map[string]any{"type": 1, "content": hugeQuestion})
		require.NoError(t, err)
		require.Greater(t, len(origJSON), 10*1024)

		in := &im.IncomingMessage{
			UserID: "alice", UserName: "Alice",
			Extra: map[string]string{
				"octo_message_id":       "9001",
				"octo_original_payload": string(origJSON),
			},
		}
		payload, _ := nativeReplyPayloadWithOptions(in, 2, "简短回答", true)
		encoded, err := json.Marshal(payload)
		require.NoError(t, err)
		require.Less(t, len(encoded), 2*1024)

		replyObj, ok := payload["reply"].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "9001", replyObj["message_id"])
		qp, ok := replyObj["payload"].(map[string]json.RawMessage)
		require.True(t, ok)
		var preview string
		require.NoError(t, json.Unmarshal(qp["content"], &preview))
		require.True(t, strings.HasSuffix(preview, "…"))
		require.LessOrEqual(t, utf8.RuneCountInString(preview), octoQuotePreviewMaxRunes+1)
	})
}

type overflowHarness struct {
	mu              sync.Mutex
	sends           []capturedSend
	uploads         map[string][]byte
	presignStatus   int
	presignErrCode  string
	failSendAt      int
	failSendStatus  int
	emptyIDAt       int
	onSend          func(call int)
	sendCount       atomic.Int32
	uploadHost      string
	server          *httptest.Server
	adapter         *Adapter
	allowFileToggle atomic.Bool
}

type capturedSend struct {
	ChannelID   string          `json:"channel_id"`
	ChannelType int             `json:"channel_type"`
	ClientMsgNo string          `json:"client_msg_no"`
	Payload     json.RawMessage `json:"payload"`
	RawPayload  struct {
		Type    int    `json:"type"`
		Content string `json:"content"`
		Name    string `json:"name"`
		URL     string `json:"url"`
		Size    int    `json:"size"`
		Mention struct {
			UIDs     []string      `json:"uids"`
			Entities []wire.Entity `json:"entities"`
		} `json:"mention"`
		Reply struct {
			ID     string `json:"message_id"`
			Sender string `json:"from_uid"`
		} `json:"reply"`
	}
}

func newOverflowHarness(t *testing.T, allowFileDelivery bool) *overflowHarness {
	t.Helper()

	h := &overflowHarness{
		uploads:       map[string][]byte{},
		presignStatus: http.StatusOK,
		uploadHost:    "bucket-1250000000.cos.ap-beijing.myqcloud.com",
	}
	h.allowFileToggle.Store(allowFileDelivery)

	h.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/upload/presigned":
			h.mu.Lock()
			status := h.presignStatus
			errCode := h.presignErrCode
			h.mu.Unlock()
			name := r.URL.Query().Get("filename")
			if errCode != "" && strings.HasSuffix(name, ".md") {
				w.WriteHeader(http.StatusBadRequest)
				_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": errCode}})
				return
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
				return
			}
			size, _ := strconv.ParseInt(r.URL.Query().Get("fileSize"), 10, 64)
			ct := r.URL.Query().Get("contentType")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"method":             http.MethodPut,
				"uploadUrl":          "https://" + h.uploadHost + "/upload/" + name,
				"downloadUrl":        "https://cdn.deepminer.com.cn/files/" + name,
				"contentType":        ct,
				"contentDisposition": `attachment; filename="` + name + `"`,
				"maxFileSize":        size,
			})
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/upload/"):
			data, _ := io.ReadAll(r.Body)
			h.mu.Lock()
			h.uploads[strings.TrimPrefix(r.URL.Path, "/upload/")] = data
			h.mu.Unlock()
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/bot/sendMessage":
			n := int(h.sendCount.Add(1))
			h.mu.Lock()
			failAt := h.failSendAt
			failStatus := h.failSendStatus
			emptyIDAt := h.emptyIDAt
			hook := h.onSend
			h.mu.Unlock()
			if hook != nil {
				hook(n)
			}
			if failAt > 0 && n == failAt {
				if failStatus == 0 {
					failStatus = http.StatusBadGateway
				}
				w.WriteHeader(failStatus)
				return
			}
			var req capturedSend
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode sendMessage body: %v", err)
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			if err := json.Unmarshal(req.Payload, &req.RawPayload); err != nil {
				t.Errorf("decode sendMessage payload: %v", err)
				http.Error(w, "bad payload", http.StatusBadRequest)
				return
			}
			h.mu.Lock()
			h.sends = append(h.sends, req)
			idx := len(h.sends)
			h.mu.Unlock()
			if emptyIDAt > 0 && n == emptyIDAt {
				_ = json.NewEncoder(w).Encode(map[string]any{"message_id": ""})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"message_id": fmt.Sprintf("9000%d", idx)})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/bot/user/info":
			uid := r.URL.Query().Get("uid")
			_ = json.NewEncoder(w).Encode(map[string]any{"uid": uid, "name": "联系人"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(h.server.Close)

	a, err := NewAdapter("bf_test_token", "bot")
	require.NoError(t, err)
	a.setSegmentDelayForTest(0)
	a.api.base = h.server.URL
	a.api.http = &http.Client{
		Timeout:   5 * time.Second,
		Transport: &rewriteHostTransport{target: h.server.URL, base: http.DefaultTransport},
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "overflow.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, _ := db.DB()
	t.Cleanup(func() { _ = sqlDB.Close() })
	a.db = db
	require.NoError(t, a.db.AutoMigrate(&Inbox{}, &fileDeliveryEntry{}, &octobusiness.Contact{}))
	require.NoError(t, a.db.Exec(`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, platform TEXT, name TEXT, enabled BOOLEAN, credentials TEXT, updated_at DATETIME, deleted_at DATETIME)`).Error)
	a.channelID = "channel"
	a.tenantID = 1

	creds, err := json.Marshal(map[string]any{
		"bot_uid":             "bot",
		"account_id":          "acct",
		"allow_file_delivery": allowFileDelivery,
	})
	require.NoError(t, err)
	require.NoError(t, a.db.Exec(
		`INSERT INTO im_channels(id, tenant_id, platform, name, enabled, credentials, updated_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP, NULL)`,
		"channel", 1, "octo", "测试机器人", true, string(creds),
	).Error)

	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return &im.ExecutionScope{
			AccountID:         "acct",
			ScopeID:           "scope",
			Revision:          "rev-1",
			SenderName:        "Alice",
			KnowledgeBaseIDs:  []string{"kb-1"},
			AllowFileDelivery: h.allowFileToggle.Load(),
		}, nil
	}
	h.adapter = a
	return h
}

type rewriteHostTransport struct {
	target string
	base   http.RoundTripper
}

func (rt *rewriteHostTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	if clone.URL.Scheme == "https" && strings.Contains(clone.URL.Host, ".cos.") {
		u, err := clone.URL.Parse(rt.target + clone.URL.RequestURI())
		if err != nil {
			return nil, err
		}
		clone.URL = u
		clone.Host = u.Host
	}
	return rt.base.RoundTrip(clone)
}

func (h *overflowHarness) seedInbox(t *testing.T, msgID, userID, room string, kind byte, question string) *im.IncomingMessage {
	t.Helper()
	origPayload, _ := json.Marshal(map[string]any{"type": 1, "content": question})
	msg := &im.IncomingMessage{
		Platform:    Platform,
		UserID:      userID,
		UserName:    "Alice",
		MessageID:   "octo:bot:" + msgID,
		Content:     question,
		ChatType:    im.ChatTypeGroup,
		ChatID:      room,
		MessageType: im.MessageTypeText,
		Extra: map[string]string{
			"octo_message_id":       msgID,
			"octo_channel_id":       room,
			"octo_channel_type":     strconv.Itoa(int(kind)),
			"octo_group_id":         strings.Split(room, "____")[0],
			"octo_original_payload": string(origPayload),
			"octo_addressed":        "true",
		},
	}
	if kind == 1 {
		msg.ChatType = im.ChatTypeDirect
		msg.ChatID = ""
	}
	raw, err := json.Marshal(msg)
	require.NoError(t, err)
	scope, err := h.adapter.AuthorizeExecution(t.Context(), nil, msg)
	require.NoError(t, err)
	require.NoError(t, h.adapter.db.Create(&Inbox{
		ChannelID: h.adapter.channelID,
		MessageID: msg.MessageID,
		TenantID:  h.adapter.tenantID,
		Input:     string(raw),
		Authority: encodeAuthority(scope),
		State:     "processing",
	}).Error)
	return msg
}

func (h *overflowHarness) snapshotSends() []capturedSend {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedSend, len(h.sends))
	copy(out, h.sends)
	return out
}

func makeMultiParagraphReply(paragraphs int, runesEach int) string {
	var parts []string
	for i := 1; i <= paragraphs; i++ {
		prefix := fmt.Sprintf("第%d部分：", i)
		body := strings.Repeat("业问知识库分段测试正文。", (runesEach/11)+1)
		parts = append(parts, prefix+truncateOctoRunes(body, runesEach))
	}
	return strings.Join(parts, "\n\n")
}

func TestSendReplyMultiSegmentQuotesAllAndMentionsOnlyFirst(t *testing.T) {
	h := newOverflowHarness(t, false)
	require.NoError(t, h.adapter.db.Create(&octobusiness.Contact{
		ID: "c1", TenantID: 1, KnowledgeBaseID: "kb-1", UID: "contact-uid-1", Name: "李工",
	}).Error)

	msg := h.seedInbox(t, "501", "alice", "group1", 2, "请详细说明方案")
	// ~5,000 runes -> 3 segments (<= 5 inline limit), with @李工 in segment 3.
	reply := makeMultiParagraphReply(3, 1650) + "\n\n如需协助请联系 @李工 跟进。"

	require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))

	sends := h.snapshotSends()
	require.GreaterOrEqual(t, len(sends), 3)
	require.LessOrEqual(t, len(sends), octoMaxInlineSegments)
	foundContactEntity := false
	for i, s := range sends {
		require.Equal(t, 1, s.RawPayload.Type)
		require.Equal(t, "501", s.RawPayload.Reply.ID, "segment %d must quote original message", i)
		require.Equal(t, "alice", s.RawPayload.Reply.Sender)
		require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
		require.LessOrEqual(t, utf8.RuneCountInString(s.RawPayload.Content), octoHardMaxContentRunes)
		if i == 0 {
			require.True(t, strings.HasPrefix(s.RawPayload.Content, "@Alice "))
			require.Equal(t, []string{"alice"}, s.RawPayload.Mention.UIDs)
		} else {
			require.False(t, strings.HasPrefix(s.RawPayload.Content, "@Alice "))
			require.Empty(t, s.RawPayload.Mention.UIDs)
		}
		units := utf16.Encode([]rune(s.RawPayload.Content))
		for _, ent := range s.RawPayload.Mention.Entities {
			if ent.UID == "contact-uid-1" {
				foundContactEntity = true
				require.GreaterOrEqual(t, ent.Offset, 0)
				require.LessOrEqual(t, ent.Offset+ent.Length, len(units))
				slice := string(utf16.Decode(units[ent.Offset : ent.Offset+ent.Length]))
				require.Equal(t, "@李工", slice, "contact UTF-16 offset/length must match exact label")
			}
		}
	}
	require.True(t, foundContactEntity, "contact entity should be resolved with local UTF-16 offset on later segment")
	require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
}

func TestContactEntitiesNeverExceedSafePayloadCap(t *testing.T) {
	// I01 regression: 5 contacts with 128-byte UIDs appended to a dense payload
	// must still stay <= octoHardMaxPayloadBytes (9 KiB).
	h := newOverflowHarness(t, false)
	for i := 1; i <= 5; i++ {
		uid := fmt.Sprintf("u%d_%s", i, strings.Repeat("x", 124))
		require.NoError(t, h.adapter.db.Create(&octobusiness.Contact{
			ID: fmt.Sprintf("long-c%d", i), TenantID: 1, KnowledgeBaseID: "kb-1",
			UID: uid, Name: fmt.Sprintf("联系人%d", i),
		}).Error)
	}
	msg := h.seedInbox(t, "509", "alice", "group1", 2, "查询")
	reply := "@联系人1 @联系人2 @联系人3 @联系人4 @联系人5 " + strings.Repeat("<", 1430)
	require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
	sends := h.snapshotSends()
	require.NotEmpty(t, sends)
	for _, s := range sends {
		require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
	}
}

func TestSendReplyMultiSegmentCheckpointResumeUnknownAndRevocation(t *testing.T) {
	t.Run("resumes from unacknowledged segment on definite rejection without duplicating segment 1", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "502", "alice", "group1", 2, "长问答恢复测试")
		reply := makeMultiParagraphReply(3, 1650)

		h.mu.Lock()
		h.failSendAt = 2
		h.failSendStatus = http.StatusTooManyRequests
		h.mu.Unlock()

		require.Error(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
		sendsBefore := h.snapshotSends()
		require.Len(t, sendsBefore, 1)

		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "reply_pending", row.State)
		require.Equal(t, replySendRejected, row.ErrorCode)

		h.mu.Lock()
		h.failSendAt = 0
		h.mu.Unlock()

		var stored im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
		h.adapter.retryStoredReply(t.Context(), &stored, row.Reply)

		sendsAfter := h.snapshotSends()
		require.Len(t, sendsAfter, 3)
		require.NotEqual(t, sendsAfter[0].ClientMsgNo, sendsAfter[1].ClientMsgNo)
		require.NotEqual(t, sendsAfter[1].ClientMsgNo, sendsAfter[2].ClientMsgNo)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("unknown receipt on segment 2 stops fail-closed and never auto-resends", func(t *testing.T) {
		// B03 regression: HTTP 502 / ambiguous transport failure must NOT enter auto-retry.
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "505", "alice", "group1", 2, "未知回执防重测试")
		reply := makeMultiParagraphReply(3, 1650)

		h.mu.Lock()
		h.failSendAt = 2
		h.failSendStatus = http.StatusBadGateway
		h.mu.Unlock()

		require.Error(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
		require.Len(t, h.snapshotSends(), 1)

		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "delivery_uncertain", row.ErrorCode)

		h.mu.Lock()
		h.failSendAt = 0
		h.mu.Unlock()

		// Even if recovery tries to call retryStoredReply, it must refuse without sending.
		var stored im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
		h.adapter.retryStoredReply(t.Context(), &stored, row.Reply)
		require.Len(t, h.snapshotSends(), 1)
	})

	t.Run("active 3rd attempt multi-segment delivery is not killed by markExhaustedReplies", func(t *testing.T) {
		// B07 regression: concurrent exhaustion sweep must spare active in-flight deliveries.
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "506", "alice", "group1", 2, "第三次投递防误杀")
		reply := makeMultiParagraphReply(3, 1650)

		// Pre-advance inbox attempts to 2 so the next SendReply runs as attempt 3.
		require.NoError(t, h.adapter.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("attempts", 2).Error)

		swept := atomic.Bool{}
		h.mu.Lock()
		h.onSend = func(call int) {
			if call == 1 && swept.CompareAndSwap(false, true) {
				h.adapter.markExhaustedReplies(context.Background())
			}
		}
		h.mu.Unlock()

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
		require.Len(t, h.snapshotSends(), 3)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("revocation between segments stops delivery and marks failed", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "503", "alice", "group1", 2, "中途撤权测试")
		reply := makeMultiParagraphReply(3, 1650)

		origPolicy := h.adapter.policy
		h.adapter.policy = func(ctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
			if len(h.snapshotSends()) >= 1 {
				return nil, im.ErrScopeDenied
			}
			return origPolicy(ctx, ch, in)
		}

		err := h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.Len(t, h.snapshotSends(), 1)
		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "authorization_changed", row.ErrorCode)
	})

	t.Run("cancellation between segments marks reply_parts_cancelled", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "504", "alice", "group1", 2, "中途取消测试")
		reply := makeMultiParagraphReply(3, 1650)

		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		origPolicy := h.adapter.policy
		h.adapter.policy = func(pctx context.Context, ch *im.IMChannel, in *im.IncomingMessage) (*im.ExecutionScope, error) {
			if len(h.snapshotSends()) >= 1 {
				cancel()
			}
			return origPolicy(pctx, ch, in)
		}

		require.Error(t, h.adapter.SendReply(ctx, msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
		require.Len(t, h.snapshotSends(), 1)
		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "reply_parts_cancelled", row.ErrorCode)
	})
}

func TestSendReplyExtremeOverflowToMarkdownFileAndFallbacks(t *testing.T) {
	// ~12,000 runes -> 7 segments (> 5 threshold).
	hugeReply := makeMultiParagraphReply(7, 1700)

	t.Run("allow_file_delivery=true sends .md attachment with quote then lead-in", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "601", "alice", "group1", 2, "请输出超长报告")

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.True(t, strings.HasSuffix(sends[0].RawPayload.Name, ".md"))
		require.Equal(t, "601", sends[0].RawPayload.Reply.ID)
		require.Equal(t, []byte(hugeReply), h.uploads[sends[0].RawPayload.Name])
		require.Equal(t, 1, sends[1].RawPayload.Type)
		require.Equal(t, "601", sends[1].RawPayload.Reply.ID)
		require.True(t, strings.HasPrefix(sends[1].RawPayload.Content, "@Alice "))
		require.Contains(t, sends[1].RawPayload.Content, sends[0].RawPayload.Name)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("crash after file journal sent recovers lead-in without re-uploading file", func(t *testing.T) {
		// B04 regression: file reached "sent" under a prior owner before FileSent was written to inbox.
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "607", "alice", "group1", 2, "崩溃恢复导读测试")

		name := overflowMarkdownFilename("reply", hugeReply)
		sum := sha256.Sum256([]byte(hugeReply))
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: fileDeliveryTurnKey, OwnerID: "crashed-owner", State: "turn",
		}).Error)
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: "fk-1", OwnerID: "crashed-owner", State: "sent",
			FileName: name, ContentHash: hex.EncodeToString(sum[:]),
			ClientMsgNo: "cmn-1", PlatformMessageID: "77771",
		}).Error)

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))
		// Zero new uploads; only the 1 lead-in message is sent.
		require.Empty(t, h.uploads)
		sends := h.snapshotSends()
		require.Len(t, sends, 1)
		require.Equal(t, 1, sends[0].RawPayload.Type)
		require.Contains(t, sends[0].RawPayload.Content, name)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("unsupported .md auto-zips to .md.zip", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		h.presignErrCode = "err.server.bot_api.file_type_unsupported"
		msg := h.seedInbox(t, "602", "alice", "group1", 2, "请输出超长报告")

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.True(t, strings.HasSuffix(sends[0].RawPayload.Name, ".md.zip"))
		require.Contains(t, sends[1].RawPayload.Content, sends[0].RawPayload.Name)
	})

	t.Run("allow_file_delivery=false falls back to full multi-segment text", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "603", "alice", "group1", 2, "请输出超长报告")

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))

		sends := h.snapshotSends()
		require.Greater(t, len(sends), octoMaxInlineSegments)
		require.Empty(t, h.uploads)
		for i, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "603", s.RawPayload.Reply.ID)
			require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
			if i == 0 {
				require.Equal(t, []string{"alice"}, s.RawPayload.Mention.UIDs)
			} else {
				require.Empty(t, s.RawPayload.Mention.UIDs)
			}
		}
	})

	t.Run("user prohibits files falls back to full multi-segment text even when switch is on", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "604", "alice", "group1", 2, "请输出超长报告，不要发文件")

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))

		sends := h.snapshotSends()
		require.Greater(t, len(sends), octoMaxInlineSegments)
		require.Empty(t, h.uploads)
		for _, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
		}
	})

	t.Run("presign failure seamlessly falls back to full multi-segment text", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		h.presignStatus = http.StatusServiceUnavailable
		msg := h.seedInbox(t, "605", "alice", "group1", 2, "请输出超长报告")

		require.NoError(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))

		sends := h.snapshotSends()
		require.Greater(t, len(sends), octoMaxInlineSegments)
		for _, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "605", s.RawPayload.Reply.ID)
		}
	})

	t.Run("uncertain file send stops fail-closed without duplicating as text", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		h.failSendAt = 1
		h.failSendStatus = http.StatusBadGateway
		msg := h.seedInbox(t, "606", "alice", "group1", 2, "请输出超长报告")

		err := h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true})
		require.Error(t, err)
		require.Empty(t, h.snapshotSends())
		require.NotEmpty(t, h.uploads)
		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "delivery_uncertain", row.ErrorCode)
	})
}

func TestSendReplyPartsLegacyRecoveryAndOversizedSubSplits(t *testing.T) {
	t.Run("legacy 2-part replyCutKey retry resumes only part 2 even when combined > 1800 runes", func(t *testing.T) {
		// B06 regression: two 1200-rune parts fit individually on the legacy 2-part
		// path, so combined (>2400 runes) must NOT hijack replyCutKey on retry.
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "702", "alice", "group1", 2, "请对比两个产品")
		first := strings.Repeat("甲", 1200)
		second := strings.Repeat("乙", 1200)

		h.mu.Lock()
		h.failSendAt = 2
		h.failSendStatus = http.StatusTooManyRequests
		h.mu.Unlock()

		require.Error(t, h.adapter.SendReplyParts(t.Context(), msg, first, second))
		require.Len(t, h.snapshotSends(), 1)
		require.Contains(t, h.snapshotSends()[0].RawPayload.Content, "[1/2] ")

		h.mu.Lock()
		h.failSendAt = 0
		h.mu.Unlock()

		row := inboxRow(t, h.adapter, msg.MessageID)
		var stored im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
		require.NotEmpty(t, stored.Extra[replyCutKey])
		require.Equal(t, "1", stored.Extra[replyFirstKey])

		h.adapter.retryStoredReply(t.Context(), &stored, row.Reply)
		sends := h.snapshotSends()
		require.Len(t, sends, 2, "part 1 must NOT be resent on legacy replyCutKey recovery")
		require.Contains(t, sends[1].RawPayload.Content, "[2/2] ")
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("oversized parts sub-split cleanly and card event parts still split", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "701", "alice", "group1", 2, "请对比两个产品")
		part1 := makeMultiParagraphReply(2, 1600)
		part2 := makeMultiParagraphReply(2, 1600)

		require.NoError(t, h.adapter.SendReplyParts(t.Context(), msg, part1, part2))

		sends := h.snapshotSends()
		require.GreaterOrEqual(t, len(sends), 4)
		require.Contains(t, sends[0].RawPayload.Content, "[1/2] ")
		require.Equal(t, []string{"alice"}, sends[0].RawPayload.Mention.UIDs)
		foundPart2 := false
		for i, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "701", s.RawPayload.Reply.ID)
			require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
			if i > 0 {
				require.Empty(t, s.RawPayload.Mention.UIDs)
			}
			if strings.Contains(s.RawPayload.Content, "[2/2] ") {
				foundPart2 = true
			}
		}
		require.True(t, foundPart2)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})
}

func TestRelayReceiptMultiSegmentAndOverflow(t *testing.T) {
	t.Run("multi-segment relay receipt quotes all segments and mentions first only", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "751", "alice", "group1", 2, "请转询专家")
		longReply := makeMultiParagraphReply(3, 1650)

		ctx, receipt := relayReceiptContext(t.Context())
		require.NoError(t, h.adapter.SendReply(ctx, msg, &im.ReplyMessage{Content: longReply, IsFinal: true}))
		require.NotEmpty(t, *receipt)

		sends := h.snapshotSends()
		require.GreaterOrEqual(t, len(sends), 3)
		for i, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "751", s.RawPayload.Reply.ID)
			if i == 0 {
				require.Equal(t, []string{"alice"}, s.RawPayload.Mention.UIDs)
			} else {
				require.Empty(t, s.RawPayload.Mention.UIDs)
			}
		}
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("extreme relay receipt converts to .md when allowed", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "752", "alice", "group1", 2, "请转询专家完整方案")
		hugeReply := makeMultiParagraphReply(7, 1700)

		ctx, receipt := relayReceiptContext(t.Context())
		require.NoError(t, h.adapter.SendReply(ctx, msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true}))
		require.NotEmpty(t, *receipt)

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.Equal(t, "752", sends[0].RawPayload.Reply.ID)
		require.Equal(t, 1, sends[1].RawPayload.Type)
		require.Equal(t, "752", sends[1].RawPayload.Reply.ID)
	})
}

func TestManualReplyMultiSegmentAndOverflow(t *testing.T) {
	t.Run("splits long manual reply with quote on all and mention on first", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "801", "alice", "group1", 2, "人工回复测试")
		row := inboxRow(t, h.adapter, msg.MessageID)
		target := im.OctoManualReplyTarget{
			TenantID:     1,
			ChannelID:    "channel",
			AccountID:    "acct",
			ScopeID:      "scope",
			LibraryID:    "kb-1",
			InboxID:      msg.MessageID,
			SourceDigest: im.OctoManualSourceDigest(row.Input, row.Authority),
		}
		longBody := makeMultiParagraphReply(3, 1650)

		rcpt, err := h.adapter.DeliverManualReply(t.Context(), target, "manual-key-1", longBody)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.GreaterOrEqual(t, len(sends), 3)
		require.Equal(t, "manual-key-1", sends[0].ClientMsgNo)
		for i, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "801", s.RawPayload.Reply.ID)
			if i == 0 {
				require.Equal(t, []string{"alice"}, s.RawPayload.Mention.UIDs)
			} else {
				require.Empty(t, s.RawPayload.Mention.UIDs)
				require.NotEqual(t, sends[0].ClientMsgNo, s.ClientMsgNo)
			}
		}
	})

	t.Run("extreme manual reply converts to .md without colliding with original turn journal", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "802", "alice", "group1", 2, "人工超长回复测试")
		// Seed a prior automated file delivery on the same msg.MessageID to prove isolation.
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: fileDeliveryTurnKey, OwnerID: "auto-turn-owner", State: "turn",
		}).Error)
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: "auto-file", OwnerID: "auto-turn-owner", State: "sent",
			FileName: "auto.pdf", ContentHash: "abc", ClientMsgNo: "auto-1", PlatformMessageID: "55555",
		}).Error)

		row := inboxRow(t, h.adapter, msg.MessageID)
		target := im.OctoManualReplyTarget{
			TenantID:     1,
			ChannelID:    "channel",
			AccountID:    "acct",
			ScopeID:      "scope",
			LibraryID:    "kb-1",
			InboxID:      msg.MessageID,
			SourceDigest: im.OctoManualSourceDigest(row.Input, row.Authority),
		}
		hugeBody := makeMultiParagraphReply(7, 1700)

		rcpt, err := h.adapter.DeliverManualReply(t.Context(), target, "manual-key-2", hugeBody)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.Equal(t, "802", sends[0].RawPayload.Reply.ID)
		require.Equal(t, 1, sends[1].RawPayload.Type)
		require.Equal(t, "802", sends[1].RawPayload.Reply.ID)
	})
}

func TestScheduledReportMarkdownSplitAndOverflow(t *testing.T) {
	t.Run("multi-segment scheduled report splits cleanly", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		longMD := makeMultiParagraphReply(3, 1650)

		rcpt, err := h.adapter.deliverMarkdownReportText(
			t.Context(), "group1", 2, "", "run-1", "report:", longMD, func() error { return nil },
		)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.GreaterOrEqual(t, len(sends), 3)
		for _, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
		}
	})

	t.Run("extreme scheduled report converts to report-*.md when channel allows file delivery", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		hugeMD := makeMultiParagraphReply(7, 1700)

		rcpt, err := h.adapter.deliverMarkdownReportText(
			t.Context(), "group1", 2, "", "run-2", "report:", hugeMD, func() error { return nil },
		)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.True(t, strings.HasPrefix(sends[0].RawPayload.Name, "report-"))
		require.True(t, strings.HasSuffix(sends[0].RawPayload.Name, ".md"))
		require.Equal(t, 1, sends[1].RawPayload.Type)
		require.Contains(t, sends[1].RawPayload.Content, sends[0].RawPayload.Name)
	})
}

func TestSessionBridgeReplyQuotesAllAndOverflowsToMarkdown(t *testing.T) {
	t.Run("multi-segment bridge reply quotes all segments and mentions first only", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "901", "alice", "group1", 2, "桥接长回复测试")
		quoteInput, err := json.Marshal(msg)
		require.NoError(t, err)
		longBody := makeMultiParagraphReply(3, 1650)

		rcpt, err := h.adapter.SendSessionBridgeReply(
			t.Context(), 1, "group1", 2, longBody, string(quoteInput), "alice", "Alice",
		)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.GreaterOrEqual(t, len(sends), 3)
		for i, s := range sends {
			require.Equal(t, 1, s.RawPayload.Type)
			require.Equal(t, "901", s.RawPayload.Reply.ID)
			require.LessOrEqual(t, len(s.Payload), octoHardMaxPayloadBytes)
			if i == 0 {
				require.Equal(t, []string{"alice"}, s.RawPayload.Mention.UIDs)
			} else {
				require.Empty(t, s.RawPayload.Mention.UIDs)
			}
		}
	})

	t.Run("extreme bridge reply uploads .md file and sends lead-in when channel allows file delivery", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "902", "alice", "group1", 2, "桥接超长回复测试")
		quoteInput, err := json.Marshal(msg)
		require.NoError(t, err)
		hugeBody := makeMultiParagraphReply(7, 1700)

		rcpt, err := h.adapter.SendSessionBridgeReply(
			t.Context(), 1, "group1", 2, hugeBody, string(quoteInput), "alice", "Alice",
		)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)

		sends := h.snapshotSends()
		require.Len(t, sends, 2)
		require.Equal(t, 8, sends[0].RawPayload.Type)
		require.Equal(t, "902", sends[0].RawPayload.Reply.ID)
		require.Equal(t, 1, sends[1].RawPayload.Type)
		require.Equal(t, "902", sends[1].RawPayload.Reply.ID)
		require.Contains(t, sends[1].RawPayload.Content, sends[0].RawPayload.Name)
	})

	t.Run("bridge uncertain file send stops fail-closed without duplicating as text", func(t *testing.T) {
		// B05 regression: HTTP 502 or empty message_id on file sendMessage must NOT fall back to full text.
		for _, tc := range []struct {
			name    string
			failAt  int
			emptyAt int
		}{
			{"http_502", 1, 0},
			{"empty_message_id", 0, 1},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newOverflowHarness(t, true)
				h.failSendAt = tc.failAt
				h.failSendStatus = http.StatusBadGateway
				h.emptyIDAt = tc.emptyAt
				msg := h.seedInbox(t, "903", "alice", "group1", 2, "桥接未知回执防重")
				quoteInput, err := json.Marshal(msg)
				require.NoError(t, err)
				hugeBody := makeMultiParagraphReply(7, 1700)

				_, err = h.adapter.SendSessionBridgeReply(
					t.Context(), 1, "group1", 2, hugeBody, string(quoteInput), "alice", "Alice",
				)
				require.Error(t, err)
				require.NotEmpty(t, h.uploads)
				// Must NOT have sent any type=1 text segments after uncertain file send.
				for _, s := range h.snapshotSends() {
					require.NotEqual(t, 1, s.RawPayload.Type, "must not duplicate uncertain file send as text")
				}
			})
		}
	})

	t.Run("bridge private-original group quote never uploads .md or leaks body", func(t *testing.T) {
		// NEW-B01 regression: private-original protection must block .md upload and full text.
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "904", "alice", "group1", 2, "发原件给我")
		msg.Extra["octo_private_original"] = "1"
		quoteInput, err := json.Marshal(msg)
		require.NoError(t, err)
		hugeBody := makeMultiParagraphReply(7, 1700)

		rcpt, err := h.adapter.SendSessionBridgeReply(
			t.Context(), 1, "group1", 2, hugeBody, string(quoteInput), "alice", "Alice",
		)
		require.NoError(t, err)
		require.NotEmpty(t, rcpt)
		require.Empty(t, h.uploads)
		sends := h.snapshotSends()
		require.Len(t, sends, 1)
		require.Equal(t, 1, sends[0].RawPayload.Type)
		require.Equal(t, im.PrivateOriginalNotice, sends[0].RawPayload.Content)
	})
}

func TestRound2BlockerRegressions(t *testing.T) {
	t.Run("B01 real card event with huge whitespace never sends raw oversized payload", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "951", "alice", "group1", 2, "卡片操作")
		msg.Extra["octo_card_event_key"] = "synthetic"
		raw, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, h.adapter.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("input", string(raw)).Error)

		first := "A" + strings.Repeat("\n", 5400) + "B"
		second := "C"
		require.NoError(t, h.adapter.SendReplyParts(t.Context(), msg, first, second))

		sends := h.snapshotSends()
		require.Len(t, sends, 1)
		require.LessOrEqual(t, len(sends[0].Payload), octoHardMaxPayloadBytes)
		require.LessOrEqual(t, utf8.RuneCountInString(sends[0].RawPayload.Content), octoHardMaxContentRunes)
		require.Contains(t, sends[0].RawPayload.Content, "A")
		require.Contains(t, sends[0].RawPayload.Content, "B")
		require.Contains(t, sends[0].RawPayload.Content, "C")
	})

	t.Run("B03 3rd attempt unknown receipt preserves delivery_uncertain and UnknownAt", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "952", "alice", "group1", 2, "第三次未知回执")
		require.NoError(t, h.adapter.inboxQuery(t.Context(), msg.MessageID).UpdateColumn("attempts", 2).Error)
		reply := makeMultiParagraphReply(3, 1650)

		h.mu.Lock()
		h.failSendAt = 2
		h.failSendStatus = http.StatusBadGateway
		h.mu.Unlock()

		require.Error(t, h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: reply, IsFinal: true}))
		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "delivery_uncertain", row.ErrorCode)
		var stored im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(row.Input), &stored))
		var plan persistedReplyPlan
		require.NoError(t, json.Unmarshal([]byte(stored.Extra[replyPlanKey]), &plan))
		require.Equal(t, 1, plan.Ack)
		require.Equal(t, 1, plan.UnknownAt)
	})

	t.Run("B04 zip recovery verifies content hash and recovers lead-in without re-uploading", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "953", "alice", "group1", 2, "压缩包崩溃恢复")
		hugeReply := makeMultiParagraphReply(7, 1700)

		// Compute exact deterministic zip hash matching zipGeneratedFile.
		baseName := overflowMarkdownFilename("reply", hugeReply)
		zipName, zipBytes, err := zipGeneratedFile(baseName, []byte(hugeReply))
		require.NoError(t, err)
		zSum := sha256.Sum256(zipBytes)

		// Simulate crash after reply_pending(mode=file) was saved and .md.zip reached "sent".
		opts := h.adapter.replySplitOptions(msg, 2, nil)
		segs := splitOctoSegments(hugeReply, opts)
		planBytes, err := json.Marshal(persistedReplyPlan{Mode: "file", Segments: segs, Ack: 0, UnknownAt: -1})
		require.NoError(t, err)
		msg.Extra[replyPlanKey] = string(planBytes)
		inputBytes, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, h.adapter.inboxQuery(t.Context(), msg.MessageID).Updates(map[string]any{
			"state": "reply_pending", "reply": hugeReply, "attempts": 1,
			"error_code": replySendRejected, "input": string(inputBytes),
		}).Error)
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: fileDeliveryTurnKey, OwnerID: "old-owner", State: "turn",
		}).Error)
		require.NoError(t, h.adapter.db.Create(&fileDeliveryEntry{
			TenantID: 1, ChannelID: "channel", SourceMessageID: msg.MessageID,
			FileKey: "fk-zip", OwnerID: "old-owner", State: "sent",
			FileName: zipName, ContentHash: hex.EncodeToString(zSum[:]),
			ClientMsgNo: "cmn-zip", PlatformMessageID: "88881",
		}).Error)

		// Recovery must verify the .md.zip SHA-256 hash and send ONLY the lead-in.
		h.adapter.retryStoredReply(t.Context(), msg, hugeReply)

		require.Empty(t, h.uploads)
		sends := h.snapshotSends()
		require.Len(t, sends, 1)
		require.Equal(t, 1, sends[0].RawPayload.Type)
		require.Contains(t, sends[0].RawPayload.Content, zipName)
		require.Equal(t, "delivered", inboxRow(t, h.adapter, msg.MessageID).State)
	})

	t.Run("B04 revoking allow_file_delivery mid-turn fails closed under permitsReply", func(t *testing.T) {
		h := newOverflowHarness(t, true)
		msg := h.seedInbox(t, "955", "alice", "group1", 2, "文件投递撤销")
		hugeReply := makeMultiParagraphReply(7, 1700)

		opts := h.adapter.replySplitOptions(msg, 2, nil)
		segs := splitOctoSegments(hugeReply, opts)
		planBytes, err := json.Marshal(persistedReplyPlan{Mode: "file", Segments: segs, Ack: 0, UnknownAt: -1})
		require.NoError(t, err)
		msg.Extra[replyPlanKey] = string(planBytes)
		inputBytes, err := json.Marshal(msg)
		require.NoError(t, err)
		require.NoError(t, h.adapter.inboxQuery(t.Context(), msg.MessageID).Updates(map[string]any{
			"state": "reply_pending", "reply": hugeReply, "attempts": 1,
			"error_code": replySendRejected, "input": string(inputBytes),
		}).Error)

		// Revoking AllowFileDelivery after turn admission must fail closed.
		h.allowFileToggle.Store(false)
		err = h.adapter.SendReply(t.Context(), msg, &im.ReplyMessage{Content: hugeReply, IsFinal: true})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.Empty(t, h.uploads)
		require.Empty(t, h.snapshotSends())
		row := inboxRow(t, h.adapter, msg.MessageID)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "authorization_changed", row.ErrorCode)
	})

	t.Run("NEW-B03 oversized SendReplyParts rejects tampered sender or message ID with zero sends", func(t *testing.T) {
		h := newOverflowHarness(t, false)
		msg := h.seedInbox(t, "954", "alice", "group1", 2, "防篡改对比")
		part1 := makeMultiParagraphReply(2, 1600)
		part2 := makeMultiParagraphReply(2, 1600)

		alteredUser := *msg
		alteredUser.UserID = "mallory"
		require.ErrorIs(t, h.adapter.SendReplyParts(t.Context(), &alteredUser, part1, part2), im.ErrScopeDenied)

		alteredMsg := *msg
		alteredMsg.Extra = map[string]string{}
		for k, v := range msg.Extra {
			alteredMsg.Extra[k] = v
		}
		alteredMsg.Extra["octo_message_id"] = "999999"
		require.ErrorIs(t, h.adapter.SendReplyParts(t.Context(), &alteredMsg, part1, part2), im.ErrScopeDenied)
		require.Empty(t, h.snapshotSends())
	})
}
