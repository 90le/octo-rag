package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestChannelRuntimeDiagnosticsMapsAllThirteenFields(t *testing.T) {
	t.Parallel()
	a := &Adapter{uid: "bot-diag", channelID: "ch-diag"}
	now := time.Now().UTC().Truncate(time.Millisecond)
	a.wsStats.LastFrameUnixNano.Store(now.UnixNano())
	a.wsStats.LastPongUnixNano.Store(now.UnixNano())
	a.wsStats.LastAckUnixNano.Store(now.UnixNano())
	a.lastAcceptedNano.Store(now.UnixNano())
	a.recordInboundDrop(context.Background(), "scope_denied", im.ChatTypeGroup)
	a.wsStats.HeartbeatFailures.Store(2)
	a.restHeartbeatFailures.Store(3)
	a.wsStats.IntakeTimeouts.Store(4)
	a.wsStats.IntakeQueueDepth.Store(5)
	a.wsStats.ReconnectCount.Store(7)

	got := a.ChannelRuntimeDiagnostics()
	require.NotNil(t, got)
	require.NotNil(t, got.LastFrameAt)
	require.NotNil(t, got.LastPongAt)
	require.NotNil(t, got.LastAckAt)
	require.NotNil(t, got.LastAcceptedAt)
	require.NotNil(t, got.LastDropAt)
	require.Equal(t, "scope_denied", got.LastDropReason)
	require.Equal(t, int64(2), got.HeartbeatFailures)
	require.Equal(t, int64(3), got.RESTHeartbeatFailures)
	require.Equal(t, int64(4), got.IntakeTimeouts)
	require.Equal(t, int64(5), got.IntakeQueueDepth)
	require.Equal(t, int64(7), got.ReconnectCount)
}

func TestGroupAndDMSyncCursorsPersistInRedisAcrossFailover(t *testing.T) {
	t.Parallel()
	mr := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: mr.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	a1, _ := durableAdapter(t)
	a1.SetRedisClient(rdb)
	ctx := context.Background()

	// Persist group cursor, DM cursor, and recent DM peer on primary adapter.
	a1.persistSyncCursorToRedis(ctx, redisKeyOctoGroupCursors, "scope-1", 10)
	a1.persistSyncCursorToRedis(ctx, redisKeyOctoDMCursors, "peer-1", 20)
	a1.persistRecentDMPeer("peer-1", time.Now().Add(-5*time.Second))

	// Cold-start failover adapter with the same channelID and Redis.
	a2, _ := durableAdapter(t)
	a2.channelID = a1.channelID
	a2.SetRedisClient(rdb)

	loadedGroup := a2.loadSyncCursorsFromRedis(ctx, redisKeyOctoGroupCursors)
	require.Equal(t, map[string]uint32{"scope-1": 10}, loadedGroup)

	loadedDM := a2.loadSyncCursorsFromRedis(ctx, redisKeyOctoDMCursors)
	require.Equal(t, map[string]uint32{"peer-1": 20}, loadedDM)

	require.Equal(t, 1, a2.loadRecentDMPeersFromRedis(ctx))
	require.Equal(t, []string{"peer-1"}, a2.snapshotRecentDMPeers())

	// Simulate a failover-window DM sent BEFORE a2 started (timestamp < started),
	// with sequence 21 > persisted cursor 20.
	failoverStarted := time.Now()
	failoverWindowTS := failoverStarted.Add(-8 * time.Second).Unix()

	require.NoError(t, a2.db.Exec(
		`CREATE TABLE im_channels (id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT, knowledge_base_id TEXT, enabled BOOLEAN, credentials TEXT, deleted_at DATETIME)`,
	).Error)
	require.NoError(t, a2.db.Exec(
		`INSERT INTO im_channels (id, tenant_id, platform, knowledge_base_id, enabled, credentials, deleted_at) VALUES (?, ?, ?, '', 1, ?, NULL)`,
		a2.channelID, a2.tenantID, string(Platform), `{"dm_access_mode":"creator_and_friends"}`,
	).Error)

	rawPayload := base64.StdEncoding.EncodeToString([]byte(`{"type":1,"content":"切主窗口漏收私聊"}`))
	var requestedStart atomic.Uint32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Start uint32 `json:"start_message_seq"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		requestedStart.Store(body.Start)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"messages": []map[string]any{
				{
					"message_id":   json.Number("900021"),
					"message_seq":  21,
					"timestamp":    failoverWindowTS,
					"channel_id":   "peer-1",
					"channel_type": 1,
					"from_uid":     "peer-1",
					"payload":      rawPayload,
				},
			},
		})
	}))
	t.Cleanup(srv.Close)
	a2.api.base = srv.URL

	var recovered []string
	var mu sync.Mutex
	nextDM := a2.pollReconnectDMPeers(ctx, loadedDM, failoverStarted, func(_ context.Context, m *im.IncomingMessage) error {
		mu.Lock()
		recovered = append(recovered, m.MessageID)
		mu.Unlock()
		return nil
	})
	a2.waitAsyncDispatch(2 * time.Second)

	require.Equal(t, uint32(21), requestedStart.Load(), "must resume from persisted cursor + 1")
	require.Equal(t, uint32(21), nextDM["peer-1"])
	mu.Lock()
	require.Equal(t, []string{"octo:bot:900021"}, recovered)
	mu.Unlock()

	// Updated cursor must be persisted back to Redis.
	reloaded := a2.loadSyncCursorsFromRedis(ctx, redisKeyOctoDMCursors)
	require.Equal(t, uint32(21), reloaded["peer-1"])

	// Nil Redis degrades cleanly without error.
	aNoRedis := &Adapter{uid: "bot", channelID: "ch-mem"}
	require.Nil(t, aNoRedis.loadSyncCursorsFromRedis(ctx, redisKeyOctoGroupCursors))
	aNoRedis.persistSyncCursorToRedis(ctx, redisKeyOctoGroupCursors, "scope-1", 99)
	aNoRedis.rememberRecentDMPeer("peer-mem")
	require.Equal(t, []string{"peer-mem"}, aNoRedis.snapshotRecentDMPeers())
}

func TestSendRichMediaReplyType14SuccessAndSeamlessFallbacks(t *testing.T) {
	t.Parallel()
	validPNG := makeMinimalPNG(640, 480)

	t.Run("sends single type:14 message within 9 KiB budget and updates journal", func(t *testing.T) {
		a, msg := generatedFileFixture(t)
		msg.Extra["octo_addressed"] = "true"
		msg.Extra["octo_message_id"] = "2098355867442221056"
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return &im.ExecutionScope{
				AccountID:         "acct-1",
				ScopeID:           "scope-1",
				Revision:          "rev-1",
				KnowledgeBaseIDs:  []string{"kb-1"},
				AllowFileDelivery: true,
			}, nil
		}
		var sentTypes []int
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(validPNG))}), nil
			case r.Method == http.MethodPut:
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				var body struct {
					Payload map[string]any `json:"payload"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				typ := int(body.Payload["type"].(float64))
				sentTypes = append(sentTypes, typ)
				rawPayload, _ := json.Marshal(body.Payload)
				require.LessOrEqual(t, len(rawPayload), octoHardMaxPayloadBytes)
				return fileResponse(200, map[string]any{"message_id": "2098355867442221101"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		err := a.SendRichMediaReply(context.Background(), msg, "图表已生成如下：", []im.RichMediaAttachment{
			{Name: "chart.png", Data: validPNG, ContentType: "image/png"},
		})
		require.NoError(t, err)
		require.Equal(t, []int{14}, sentTypes)
	})

	t.Run("platform 400 rejection on type:14 falls back seamlessly to type:2 + type:1 without re-upload", func(t *testing.T) {
		a, msg := generatedFileFixture(t)
		msg.Extra["octo_addressed"] = "true"
		msg.Extra["octo_message_id"] = "2098355867442221056"
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return &im.ExecutionScope{
				AccountID:         "acct-1",
				ScopeID:           "scope-1",
				Revision:          "rev-1",
				KnowledgeBaseIDs:  []string{"kb-1"},
				AllowFileDelivery: true,
			}, nil
		}
		var putCalls atomic.Int32
		var sentTypes []int
		var sentText string
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(validPNG))}), nil
			case r.Method == http.MethodPut:
				putCalls.Add(1)
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				var body struct {
					Payload map[string]any `json:"payload"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				typ := int(body.Payload["type"].(float64))
				sentTypes = append(sentTypes, typ)
				if typ == 14 {
					return fileResponse(400, map[string]any{"error": "type 14 unsupported"}), nil
				}
				if typ == 1 {
					sentText, _ = body.Payload["content"].(string)
				}
				return fileResponse(200, map[string]any{"message_id": "2098355867442221102"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		err := a.SendRichMediaReply(context.Background(), msg, "回退说明正文", []im.RichMediaAttachment{
			{Name: "chart.png", Data: validPNG, ContentType: "image/png"},
		})
		require.NoError(t, err)
		require.Equal(t, int32(1), putCalls.Load(), "fallback must reuse already-uploaded CDN URL without re-uploading")
		require.Equal(t, []int{14, 2, 1}, sentTypes)
		require.Contains(t, sentText, "回退说明正文")
	})

	t.Run("unsupported image format falls back to type:8 + type:1 without attempting type:14", func(t *testing.T) {
		a, msg := generatedFileFixture(t)
		msg.Extra["octo_addressed"] = "true"
		msg.Extra["octo_message_id"] = "2098355867442221056"
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return &im.ExecutionScope{
				AccountID:         "acct-1",
				ScopeID:           "scope-1",
				Revision:          "rev-1",
				KnowledgeBaseIDs:  []string{"kb-1"},
				AllowFileDelivery: true,
			}, nil
		}
		var sentTypes []int
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len("not-a-png"))}), nil
			case r.Method == http.MethodPut:
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				var body struct {
					Payload map[string]any `json:"payload"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				sentTypes = append(sentTypes, int(body.Payload["type"].(float64)))
				return fileResponse(200, map[string]any{"message_id": "2098355867442221103"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		err := a.SendRichMediaReply(context.Background(), msg, "附损坏图片文件", []im.RichMediaAttachment{
			{Name: "broken.png", Data: []byte("not-a-png"), ContentType: "image/png"},
		})
		require.NoError(t, err)
		require.Equal(t, []int{8, 1}, sentTypes)
	})

	t.Run("revoked authorization fails closed without uploading or sending", func(t *testing.T) {
		a, msg := generatedFileFixture(t)
		msg.Extra["octo_addressed"] = "true"
		msg.Extra["octo_message_id"] = "2098355867442221056"
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return nil, im.ErrScopeDenied
		}
		var calls atomic.Int32
		a.api.http.Transport = fileRoundTripper(func(_ *http.Request) (*http.Response, error) {
			calls.Add(1)
			return fileResponse(200, nil), nil
		})
		err := a.SendRichMediaReply(context.Background(), msg, "正文", []im.RichMediaAttachment{
			{Name: "chart.png", Data: validPNG, ContentType: "image/png"},
		})
		require.ErrorIs(t, err, im.ErrScopeDenied)
		require.Zero(t, calls.Load())
	})
}

func TestSendRichMediaReplyDurableInboxAndMultiImagePutFailure(t *testing.T) {
	t.Parallel()
	png1 := makeMinimalPNG(640, 480)
	png2 := makeMinimalPNG(320, 240)

	newDurableRichFixture := func(t *testing.T) (*Adapter, *im.IncomingMessage) {
		t.Helper()
		a, msg := durableAdapter(t)
		a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
			return &im.ExecutionScope{
				AccountID:         "acct-1",
				ScopeID:           "scope-1",
				Revision:          "rev-1",
				KnowledgeBaseIDs:  []string{"kb-1"},
				AllowFileDelivery: true,
			}, nil
		}
		return a, msg
	}

	t.Run("multi-image PUT failure on 2nd image still delivers main text and finalizes 1st journal row", func(t *testing.T) {
		a, msg := newDurableRichFixture(t)
		var putCalls atomic.Int32
		var sentTypes []int
		var sentText string
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				name := r.URL.Query().Get("filename")
				size := len(png1)
				if name == "second.png" {
					size = len(png2)
				}
				presign := filePresignFixture(size)
				presign["downloadUrl"] = "https://cdn.deepminer.com.cn/f/" + name
				return fileResponse(200, map[string]any{"data": presign}), nil
			case r.Method == http.MethodPut:
				if putCalls.Add(1) == 2 {
					return fileResponse(500, map[string]any{"error": "cos error"}), nil
				}
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				var body struct {
					Payload map[string]any `json:"payload"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				typ := int(body.Payload["type"].(float64))
				sentTypes = append(sentTypes, typ)
				if typ == 1 {
					sentText, _ = body.Payload["content"].(string)
				}
				return fileResponse(200, map[string]any{"message_id": "2098355867442221201"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		var sendErr error
		err := a.accept(context.Background(), msg, func(turnCtx context.Context, in *im.IncomingMessage) error {
			sendErr = a.SendRichMediaReply(turnCtx, in, "双图分析结论如下", []im.RichMediaAttachment{
				{Name: "first.png", Data: png1, ContentType: "image/png"},
				{Name: "second.png", Data: png2, ContentType: "image/png"},
			})
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, sendErr)
		require.Equal(t, int32(2), putCalls.Load(), "1st image must not be re-uploaded during fallback")
		require.Equal(t, []int{2, 1}, sentTypes)
		require.Contains(t, sentText, "双图分析结论如下")
		require.Contains(t, sentText, "已发送文件：first.png。")
		require.Contains(t, sentText, "文件发送状态未知，请先检查会话再重试：second.png。")

		var row Inbox
		require.NoError(t, a.inboxQuery(context.Background(), msg.MessageID).First(&row).Error)
		require.Equal(t, "delivered", row.State)
		require.NotEmpty(t, row.AckDigest)

		var entries []fileDeliveryEntry
		require.NoError(t, a.db.Where("source_message_id = ? AND file_key <> ?", msg.MessageID, fileDeliveryTurnKey).Find(&entries).Error)
		require.Len(t, entries, 2)
		states := map[string]string{}
		for _, e := range entries {
			states[e.FileName] = e.State
		}
		require.Equal(t, "sent", states["first.png"], "1st uploaded image must be finalized as sent, never stranded in uploading")
		require.Equal(t, "unknown", states["second.png"], "2nd failed PUT must be finalized as unknown")
	})

	t.Run("durable inbox type:14 success marks delivered with ack_digest and blocks duplicate resend", func(t *testing.T) {
		a, msg := newDurableRichFixture(t)
		var sendCalls atomic.Int32
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(png1))}), nil
			case r.Method == http.MethodPut:
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				sendCalls.Add(1)
				return fileResponse(200, map[string]any{"message_id": "2098355867442221202"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		var sendErr error
		err := a.accept(context.Background(), msg, func(turnCtx context.Context, in *im.IncomingMessage) error {
			sendErr = a.SendRichMediaReply(turnCtx, in, "持久化图文成功", []im.RichMediaAttachment{
				{Name: "chart.png", Data: png1, ContentType: "image/png"},
			})
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, sendErr)
		require.Equal(t, int32(1), sendCalls.Load())

		var row Inbox
		require.NoError(t, a.inboxQuery(context.Background(), msg.MessageID).First(&row).Error)
		require.Equal(t, "delivered", row.State)
		require.Equal(t, 1, row.Attempts)
		require.Empty(t, row.ErrorCode)
		require.NotEmpty(t, row.AckDigest)

		var entry fileDeliveryEntry
		require.NoError(t, a.db.Where("source_message_id = ? AND file_key <> ?", msg.MessageID, fileDeliveryTurnKey).First(&entry).Error)
		require.Equal(t, "sent", entry.State)
		require.Equal(t, "2098355867442221202", entry.PlatformMessageID)

		// Subsequent retry must be a no-op because inbox is already delivered.
		a.retryStoredReply(context.Background(), msg, "持久化图文成功")
		require.Equal(t, int32(1), sendCalls.Load())
	})

	t.Run("durable inbox type:14 HTTP 400 reverts reply_pending and completes fallback type:2 + type:1", func(t *testing.T) {
		a, msg := newDurableRichFixture(t)
		var putCalls atomic.Int32
		var sentTypes []int
		var sentText string
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(png1))}), nil
			case r.Method == http.MethodPut:
				putCalls.Add(1)
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				var body struct {
					Payload map[string]any `json:"payload"`
				}
				require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				typ := int(body.Payload["type"].(float64))
				sentTypes = append(sentTypes, typ)
				if typ == 14 {
					return fileResponse(400, map[string]any{"error": "rich text rejected"}), nil
				}
				if typ == 1 {
					sentText, _ = body.Payload["content"].(string)
				}
				return fileResponse(200, map[string]any{"message_id": "2098355867442221203"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		var sendErr error
		err := a.accept(context.Background(), msg, func(turnCtx context.Context, in *im.IncomingMessage) error {
			sendErr = a.SendRichMediaReply(turnCtx, in, "持久化400回退正文", []im.RichMediaAttachment{
				{Name: "chart.png", Data: png1, ContentType: "image/png"},
			})
			return nil
		})
		require.NoError(t, err)
		require.NoError(t, sendErr)
		require.Equal(t, int32(1), putCalls.Load())
		require.Equal(t, []int{14, 2, 1}, sentTypes)
		require.Contains(t, sentText, "持久化400回退正文")
		require.Contains(t, sentText, "已发送文件：chart.png。")

		var row Inbox
		require.NoError(t, a.inboxQuery(context.Background(), msg.MessageID).First(&row).Error)
		require.Equal(t, "delivered", row.State)
		require.Equal(t, 1, row.Attempts)
		require.Empty(t, row.ErrorCode)
		require.NotEmpty(t, row.AckDigest)

		var entry fileDeliveryEntry
		require.NoError(t, a.db.Where("source_message_id = ? AND file_key <> ?", msg.MessageID, fileDeliveryTurnKey).First(&entry).Error)
		require.Equal(t, "sent", entry.State)
	})

	t.Run("durable inbox type:14 HTTP 500 marks uncertain failure and prevents duplicate resend", func(t *testing.T) {
		a, msg := newDurableRichFixture(t)
		var sendCalls atomic.Int32
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(png1))}), nil
			case r.Method == http.MethodPut:
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				sendCalls.Add(1)
				return fileResponse(500, map[string]any{"error": "upstream gateway timeout"}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		var sendErr error
		err := a.accept(context.Background(), msg, func(turnCtx context.Context, in *im.IncomingMessage) error {
			sendErr = a.SendRichMediaReply(turnCtx, in, "持久化500未知回执", []im.RichMediaAttachment{
				{Name: "chart.png", Data: png1, ContentType: "image/png"},
			})
			return nil
		})
		require.NoError(t, err)
		require.Error(t, sendErr)
		require.Equal(t, int32(1), sendCalls.Load())

		var row Inbox
		require.NoError(t, a.inboxQuery(context.Background(), msg.MessageID).First(&row).Error)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "send_failed", row.ErrorCode)
		require.Equal(t, replyPlanStateUncertain, row.ReplyPlanState)
		require.Equal(t, 1, row.Attempts)

		var entry fileDeliveryEntry
		require.NoError(t, a.db.Where("source_message_id = ? AND file_key <> ?", msg.MessageID, fileDeliveryTurnKey).First(&entry).Error)
		require.Equal(t, "unknown", entry.State)

		// Recovery or late SendReply must NEVER resend an uncertain type:14 turn.
		a.retryStoredReply(context.Background(), msg, "持久化500未知回执")
		retryErr := a.SendReply(context.Background(), msg, &im.ReplyMessage{Content: "持久化500未知回执", IsFinal: true})
		require.ErrorIs(t, retryErr, errReplyDeliveryUncertain)
		require.Equal(t, int32(1), sendCalls.Load())
	})

	t.Run("durable inbox type:14 empty message_id marks uncertain failure and prevents duplicate resend", func(t *testing.T) {
		a, msg := newDurableRichFixture(t)
		var sendCalls atomic.Int32
		a.api.http.Transport = fileRoundTripper(func(r *http.Request) (*http.Response, error) {
			switch {
			case r.URL.Path == "/api/v1/bot/upload/presigned":
				return fileResponse(200, map[string]any{"data": filePresignFixture(len(png1))}), nil
			case r.Method == http.MethodPut:
				return fileResponse(200, nil), nil
			case r.URL.Path == "/api/v1/bot/sendMessage":
				sendCalls.Add(1)
				return fileResponse(200, map[string]any{"message_id": ""}), nil
			default:
				return fileResponse(500, nil), nil
			}
		})

		var sendErr error
		err := a.accept(context.Background(), msg, func(turnCtx context.Context, in *im.IncomingMessage) error {
			sendErr = a.SendRichMediaReply(turnCtx, in, "持久化空ID未知回执", []im.RichMediaAttachment{
				{Name: "chart.png", Data: png1, ContentType: "image/png"},
			})
			return nil
		})
		require.NoError(t, err)
		require.Error(t, sendErr)
		require.Equal(t, int32(1), sendCalls.Load())

		var row Inbox
		require.NoError(t, a.inboxQuery(context.Background(), msg.MessageID).First(&row).Error)
		require.Equal(t, "failed", row.State)
		require.Equal(t, "delivery_not_acknowledged", row.ErrorCode)
		require.Equal(t, replyPlanStateUncertain, row.ReplyPlanState)
		require.Equal(t, 1, row.Attempts)

		var entry fileDeliveryEntry
		require.NoError(t, a.db.Where("source_message_id = ? AND file_key <> ?", msg.MessageID, fileDeliveryTurnKey).First(&entry).Error)
		require.Equal(t, "unknown", entry.State)

		a.retryStoredReply(context.Background(), msg, "持久化空ID未知回执")
		retryErr := a.SendReply(context.Background(), msg, &im.ReplyMessage{Content: "持久化空ID未知回执", IsFinal: true})
		require.ErrorIs(t, retryErr, errReplyDeliveryUncertain)
		require.Equal(t, int32(1), sendCalls.Load())
	})
}

func TestRelayDiscoveryPreflightCache60sTTLAndImmediateInvalidation(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	a, err := NewAdapter("bf_test", "bf_source")
	require.NoError(t, err)
	a.relayDiscovery.now = func() time.Time { return now }

	key := "bot\x00target-1\x00group-1\x00bf_target\x001\x001"
	expected := RelayPreflight{MemberCount: 5, BotCount: 2, AudienceDigest: "digest-1"}

	// Store entry, hit at +30s and +59s, expire at +60s.
	a.relayDiscovery.set(key, expected)
	now = now.Add(30 * time.Second)
	got, ok := a.relayDiscovery.get(key)
	require.True(t, ok)
	require.Equal(t, expected, got)

	now = now.Add(29 * time.Second)
	got, ok = a.relayDiscovery.get(key)
	require.True(t, ok)
	require.Equal(t, expected, got)

	now = now.Add(2 * time.Second)
	_, ok = a.relayDiscovery.get(key)
	require.False(t, ok, "relay discovery cache must expire after 60s")

	// Config invalidation immediately evicts cached entries.
	a.relayDiscovery.set(key, expected)
	a.InvalidateRelayDiscoveryCache()
	_, ok = a.relayDiscovery.get(key)
	require.False(t, ok, "InvalidateRelayDiscoveryCache must evict immediately")

	// Relay target mutation epoch advances on InvalidateEnabledRelayTargetsCache.
	before := oi.RelayTargetsMutationEpoch()
	oi.InvalidateEnabledRelayTargetsCache(nil, 42)
	require.Greater(t, oi.RelayTargetsMutationEpoch(), before)
}

func TestScopeDocCacheUses60sTTLAndInvalidatesOnWrite(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.scopeDocs.now = func() time.Time { return now }

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"content": "# Group Rules", "version": hits.Load()})
	}))
	t.Cleanup(srv.Close)
	a.api.base = srv.URL

	path := "/v1/bot/groups/g1/md"
	doc, err := a.readDocumentCached(context.Background(), path, ScopeDocument{})
	require.NoError(t, err)
	require.Equal(t, int64(1), doc.Version)

	// At +35s (beyond legacy 10s TTL), must still hit cache!
	now = now.Add(35 * time.Second)
	doc, err = a.readDocumentCached(context.Background(), path, ScopeDocument{})
	require.NoError(t, err)
	require.Equal(t, int64(1), doc.Version)
	require.Equal(t, int32(1), hits.Load())

	// Explicit write invalidation clears immediately.
	a.InvalidateScopeDocumentCache("g1", "")
	doc, err = a.readDocumentCached(context.Background(), path, ScopeDocument{})
	require.NoError(t, err)
	require.Equal(t, int64(2), doc.Version)
	require.Equal(t, int32(2), hits.Load())

	// After 61s, expires cleanly.
	now = now.Add(61 * time.Second)
	doc, err = a.readDocumentCached(context.Background(), path, ScopeDocument{})
	require.NoError(t, err)
	require.Equal(t, int64(3), doc.Version)
	require.Equal(t, int32(3), hits.Load())
}

func TestScopedMessageSearchToolDoesNotDisguiseTransientAuthErrorAsScopeDenied(t *testing.T) {
	t.Parallel()
	a, err := NewAdapter("bf_test", "bot")
	require.NoError(t, err)
	a.policy = func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
		return nil, im.ErrOctoMembershipUnavailable
	}
	caller := &im.IncomingMessage{
		Platform: Platform,
		UserID:   "u1",
		ChatType: im.ChatTypeDirect,
		Extra:    map[string]string{"octo_channel_id": "u1", "octo_channel_type": "1"},
	}
	tool := a.ScopedMessageSearchTool(caller)
	require.NotNil(t, tool)

	res, execErr := tool.Execute(context.Background(), json.RawMessage(`{"action":"messages","query":"test"}`))
	require.NoError(t, execErr, "transient membership unavailability must not be disguised as ErrScopeDenied")
	require.False(t, res.Success)
	require.Equal(t, "search_unavailable", res.Error)
}
