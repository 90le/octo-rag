package im

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type idleExpirySessionService struct {
	interfaces.SessionService
	db              *gorm.DB
	mu              sync.Mutex
	createdWithOcto []bool
}

func (s *idleExpirySessionService) CreateSession(ctx context.Context, session *types.Session) (*types.Session, error) {
	out := *session
	out.ID = uuid.NewString()
	s.mu.Lock()
	s.createdWithOcto = append(s.createdWithOcto, types.IsOctoSessionCreation(ctx))
	s.mu.Unlock()
	if s.db != nil {
		if err := s.db.Exec(`INSERT INTO sessions(id, tenant_id, deleted_at) VALUES (?, ?, NULL)`, out.ID, out.TenantID).Error; err != nil {
			return nil, err
		}
	}
	return &out, nil
}

type idleExpiryTestHarness struct {
	db         *gorm.DB
	svc        *Service
	sessionSvc *idleExpirySessionService
	generation string
	now        time.Time
	nowMu      sync.Mutex
}

func newIdleExpiryHarness(t *testing.T, ttlMinutes int) *idleExpiryTestHarness {
	t.Helper()
	h := &idleExpiryTestHarness{
		now: time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC),
	}
	getNow := func() time.Time {
		h.nowMu.Lock()
		defer h.nowMu.Unlock()
		return h.now
	}
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "idle-expiry.db")), &gorm.Config{
		NowFunc: getNow,
	})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	// Serialize SQLite writes cleanly under concurrent -race tests.
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })

	for _, ddl := range []string{
		`CREATE TABLE im_channel_sessions (
			id TEXT PRIMARY KEY, platform TEXT, user_id TEXT, chat_id TEXT,
			thread_id TEXT, session_id TEXT, tenant_id INTEGER, agent_id TEXT,
			im_channel_id TEXT, status TEXT, metadata TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME
		)`,
		`CREATE TABLE im_channels (
			id TEXT PRIMARY KEY, tenant_id INTEGER, platform TEXT,
			credentials TEXT, deleted_at DATETIME
		)`,
		`CREATE TABLE audit_logs (
			id INTEGER PRIMARY KEY, tenant_id INTEGER, action TEXT, target_type TEXT,
			target_id TEXT, target_user_id TEXT, outcome TEXT
		)`,
		`CREATE TABLE sessions (
			id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME
		)`,
		`CREATE TABLE messages (
			id TEXT PRIMARY KEY, session_id TEXT, role TEXT, content TEXT,
			created_at DATETIME, updated_at DATETIME, deleted_at DATETIME
		)`,
	} {
		require.NoError(t, db.Exec(ddl).Error)
	}
	require.NoError(t, db.AutoMigrate(&OctoTaskRef{}))

	migration, err := os.ReadFile("../../migrations/sqlite/000052_im_channel_web_owners.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(migration)).Error)

	credsMap := map[string]any{"account_id": "acct-1", "bot_uid": "bot-1"}
	if ttlMinutes != 0 {
		credsMap[OctoSessionIdleTTLKey] = ttlMinutes
	}
	rawCreds, err := json.Marshal(credsMap)
	require.NoError(t, err)
	require.NoError(t, db.Exec(
		`INSERT INTO im_channels(id, tenant_id, platform, credentials, deleted_at) VALUES (?, ?, ?, ?, NULL)`,
		"ch-1", 1, "octo", string(rawCreds),
	).Error)

	var generation string
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").Where("id = ?", "ch-1").Scan(&generation).Error)

	h.db = db
	h.sessionSvc = &idleExpirySessionService{db: db}
	h.generation = generation
	h.svc = &Service{
		db:             db,
		sessionService: h.sessionSvc,
		octoTaskClock:  getNow,
	}
	return h
}

func (h *idleExpiryTestHarness) setNow(ts time.Time) {
	h.nowMu.Lock()
	h.now = ts.UTC()
	h.nowMu.Unlock()
}

func (h *idleExpiryTestHarness) newDirectMsg(content string) *IncomingMessage {
	return &IncomingMessage{
		Platform:               platformOcto,
		MessageType:            MessageTypeText,
		UserID:                 "user-1",
		ChatType:               ChatTypeDirect,
		Content:                content,
		octoIdentity:           []byte(`{"account_id":"acct-1","bot_uid":"bot-1"}`),
		octoIdentityGeneration: h.generation,
		executionScope: &ExecutionScope{
			AccountID:        "acct-1",
			ScopeID:          "dm:user-1",
			KnowledgeBaseIDs: []string{"kb-1"},
			Revision:         "rev-1",
		},
	}
}

func (h *idleExpiryTestHarness) insertMessage(t *testing.T, sessionID, role, content string, createdAt time.Time, deletedAt *time.Time) {
	t.Helper()
	require.NoError(t, h.db.Exec(
		`INSERT INTO messages(id, session_id, role, content, created_at, updated_at, deleted_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), sessionID, role, content, createdAt.UTC(), createdAt.UTC(), deletedAt,
	).Error)
}

func TestReadOctoSessionIdleTTLMinutesAndChannelValidation(t *testing.T) {
	mins, err := ReadOctoSessionIdleTTLMinutes(nil)
	require.NoError(t, err)
	require.Equal(t, 0, mins)

	mins, err = ReadOctoSessionIdleTTLMinutes(map[string]interface{}{})
	require.NoError(t, err)
	require.Equal(t, 0, mins)

	for _, valid := range []any{nil, 0, int64(0), float64(0), 5, int64(60), float64(240), 1440, 43200} {
		got, err := ReadOctoSessionIdleTTLMinutes(map[string]interface{}{OctoSessionIdleTTLKey: valid})
		require.NoError(t, err, "value=%v", valid)
		if valid == nil {
			require.Equal(t, 0, got)
		} else {
			require.GreaterOrEqual(t, got, 0)
		}
	}

	for _, invalid := range []any{-1, -60, 1, 2, 4, float64(4), 43201, 100000, 5.5, math.NaN(), math.Inf(1), "60", true} {
		_, err := ReadOctoSessionIdleTTLMinutes(map[string]interface{}{OctoSessionIdleTTLKey: invalid})
		require.Error(t, err, "expected error for %v", invalid)
	}

	makeChannel := func(extra map[string]any) IMChannel {
		creds := map[string]any{"account_id": "a", "bot_uid": "b"}
		for k, v := range extra {
			creds[k] = v
		}
		raw, err := json.Marshal(creds)
		require.NoError(t, err)
		return IMChannel{
			ID: "ch-1", TenantID: 1, AgentID: "agent-1", Platform: "octo",
			Mode: "websocket", SessionMode: string(SessionModeUser), OutputMode: "full",
			Credentials: Credentials(raw),
		}
	}

	defaultCh := makeChannel(nil)
	require.NoError(t, defaultCh.validateSessionMode())

	validCh := makeChannel(map[string]any{OctoSessionIdleTTLKey: 240})
	require.NoError(t, validCh.validateSessionMode())

	for _, badVal := range []any{-5, 1, 4, 43201, "120"} {
		badCh := makeChannel(map[string]any{OctoSessionIdleTTLKey: badVal})
		require.Error(t, badCh.validateSessionMode(), "bad=%v", badVal)
	}

	summariesDefault := SummarizeIMChannelsForRole([]IMChannel{defaultCh}, types.TenantRoleAdmin)
	require.Equal(t, 0, summariesDefault[0].PublicConfig[OctoSessionIdleTTLKey])

	summariesValid := SummarizeIMChannelsForRole([]IMChannel{validCh}, types.TenantRoleAdmin)
	require.Equal(t, 240, summariesValid[0].PublicConfig[OctoSessionIdleTTLKey])

	summariesViewer := SummarizeIMChannelsForRole([]IMChannel{validCh}, types.TenantRoleViewer)
	require.Nil(t, summariesViewer[0].PublicConfig)

	// Changing session_idle_ttl_minutes must not trigger a WebSocket reconnect or invalidate in-flight bindings.
	require.True(t, equalChannelRuntimeCredentials("octo", defaultCh.Credentials, validCh.Credentials))
}

func TestOctoSessionIdleExpiryDisabledZero(t *testing.T) {
	h := newIdleExpiryHarness(t, 0)
	msg := h.newDirectMsg("你好")
	first, err := h.svc.resolveUserSession(context.Background(), msg, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Zero(t, msg.octoSessionIdleRotatedTTL)

	h.insertMessage(t, first.SessionID, "user", "你好", h.now, nil)
	h.setNow(h.now.Add(60 * 24 * time.Hour))

	nextMsg := h.newDirectMsg("两个月后继续聊")
	again, err := h.svc.resolveUserSession(context.Background(), nextMsg, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Equal(t, first.SessionID, again.SessionID)
	require.Zero(t, nextMsg.octoSessionIdleRotatedTTL)
}

func TestOctoSessionIdleExpiryUsesLatestMessageNotCreatedAt(t *testing.T) {
	h := newIdleExpiryHarness(t, 60) // 60 minutes TTL
	createdTime := h.now
	msg1 := h.newDirectMsg("开始讨论")
	first, err := h.svc.resolveUserSession(context.Background(), msg1, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Zero(t, msg1.octoSessionIdleRotatedTTL)

	// Backdate ChannelSession CreatedAt/UpdatedAt to 2 hours ago, while latest message was 10 min ago.
	require.NoError(t, h.db.Exec(
		`UPDATE im_channel_sessions SET created_at = ?, updated_at = ? WHERE id = ?`,
		createdTime.Add(-2*time.Hour), createdTime.Add(-2*time.Hour), first.ID,
	).Error)
	h.insertMessage(t, first.SessionID, "user", "第一条", createdTime.Add(-2*time.Hour), nil)
	h.insertMessage(t, first.SessionID, "assistant", "最近一条回复", createdTime.Add(-10*time.Minute), nil)
	// Also insert a soft-deleted message at "now" to ensure deleted messages are ignored.
	deletedAt := createdTime.Add(-1 * time.Minute)
	h.insertMessage(t, first.SessionID, "user", "已删除消息", deletedAt, &deletedAt)

	// 10 minutes idle < 60m TTL -> must reuse session even though session was created 2h ago.
	msg2 := h.newDirectMsg("接着聊")
	reused, err := h.svc.resolveUserSession(context.Background(), msg2, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Equal(t, first.SessionID, reused.SessionID)
	require.Zero(t, msg2.octoSessionIdleRotatedTTL)

	// Advance clock by 49m59s (59m59s since latest non-deleted message) -> still active.
	h.setNow(createdTime.Add(49*time.Minute + 59*time.Second))
	msg3 := h.newDirectMsg("压线消息")
	reused2, err := h.svc.resolveUserSession(context.Background(), msg3, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Equal(t, first.SessionID, reused2.SessionID)
	require.Zero(t, msg3.octoSessionIdleRotatedTTL)

	// Advance clock to exactly 60m since latest non-deleted message -> must rotate!
	h.setNow(createdTime.Add(50 * time.Minute))
	msg4 := h.newDirectMsg("新话题")
	rotated, err := h.svc.resolveUserSession(context.Background(), msg4, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, rotated.SessionID)
	require.NotEqual(t, first.ID, rotated.ID)
	require.Equal(t, 60*time.Minute, msg4.octoSessionIdleRotatedTTL)

	// Verify old mapping was soft-deleted, while old session and messages remain intact.
	var oldMappingDeleted int64
	require.NoError(t, h.db.Unscoped().Model(&ChannelSession{}).
		Where("id = ? AND deleted_at IS NOT NULL", first.ID).Count(&oldMappingDeleted).Error)
	require.Equal(t, int64(1), oldMappingDeleted)

	var oldSessionAlive int64
	require.NoError(t, h.db.Table("sessions").
		Where("id = ? AND deleted_at IS NULL", first.SessionID).Count(&oldSessionAlive).Error)
	require.Equal(t, int64(1), oldSessionAlive)

	var oldMessagesAlive int64
	require.NoError(t, h.db.Table("messages").
		Where("session_id = ? AND deleted_at IS NULL", first.SessionID).Count(&oldMessagesAlive).Error)
	require.Equal(t, int64(2), oldMessagesAlive)

	// Verify new session was created via native Octo v2 creation context.
	h.sessionSvc.mu.Lock()
	require.Len(t, h.sessionSvc.createdWithOcto, 2)
	require.True(t, h.sessionSvc.createdWithOcto[1])
	h.sessionSvc.mu.Unlock()
}

func TestOctoSessionIdleExpiryFallsBackToMappingTimestampsWhenNoMessages(t *testing.T) {
	h := newIdleExpiryHarness(t, 30)
	msg1 := h.newDirectMsg("首次")
	first, err := h.svc.resolveUserSession(context.Background(), msg1, 1, "agent-1", "ch-1")
	require.NoError(t, err)

	// Advance clock by 20 min (< 30m TTL) -> still active using mapping UpdatedAt fallback.
	h.setNow(h.now.Add(20 * time.Minute))
	msg2 := h.newDirectMsg("再次")
	reused, err := h.svc.resolveUserSession(context.Background(), msg2, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.Equal(t, first.SessionID, reused.SessionID)

	// Advance clock by 35 min since last mapping activity -> rotates.
	h.setNow(h.now.Add(35 * time.Minute))
	msg3 := h.newDirectMsg("超时后")
	rotated, err := h.svc.resolveUserSession(context.Background(), msg3, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, rotated.SessionID)
	require.Equal(t, 30*time.Minute, msg3.octoSessionIdleRotatedTTL)
}

func TestOctoSessionIdleExpiryProtectedByActiveTaskAndTurnLock(t *testing.T) {
	// 1. Active OctoTaskRef states must prevent rotation even well past idle TTL.
	for _, state := range []string{
		octoTaskStateQueued,
		octoTaskStateRunning,
		octoTaskStateWaiting,
		octoTaskStatePaused,
		octoTaskStateStopping,
		octoTaskStateRecoverable,
	} {
		t.Run("active_task_"+state, func(t *testing.T) {
			h := newIdleExpiryHarness(t, 30)
			first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("启动长任务"), 1, "agent-1", "ch-1")
			require.NoError(t, err)
			h.insertMessage(t, first.SessionID, "user", "启动长任务", h.now, nil)

			require.NoError(t, h.db.Create(&OctoTaskRef{
				TenantID: 1, ChannelID: "ch-1", BotID: "bot-1", TaskID: "task-" + state,
				SessionID: first.SessionID, ChannelSessionID: first.ID,
				OwnerUserID: "user-1", SourceMessageID: "src-1", State: state,
				ReceivedAt: h.now, AcceptedAt: h.now,
			}).Error)

			h.setNow(h.now.Add(5 * time.Hour))
			nextMsg := h.newDirectMsg("任务怎么样了")
			got, err := h.svc.resolveUserSession(context.Background(), nextMsg, 1, "agent-1", "ch-1")
			require.NoError(t, err)
			require.Equal(t, first.SessionID, got.SessionID)
			require.Zero(t, nextMsg.octoSessionIdleRotatedTTL)
		})
	}

	// 2. Terminal OctoTaskRef states allow rotation once idle TTL elapses.
	for _, state := range []string{
		octoTaskStateCompleted,
		octoTaskStateFailed,
		octoTaskStateStopped,
		octoTaskStateCancelled,
		octoTaskStateInterrupted,
	} {
		t.Run("terminal_task_"+state, func(t *testing.T) {
			h := newIdleExpiryHarness(t, 30)
			first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("任务"), 1, "agent-1", "ch-1")
			require.NoError(t, err)
			h.insertMessage(t, first.SessionID, "user", "任务", h.now, nil)

			require.NoError(t, h.db.Create(&OctoTaskRef{
				TenantID: 1, ChannelID: "ch-1", BotID: "bot-1", TaskID: "task-" + state,
				SessionID: first.SessionID, ChannelSessionID: first.ID,
				OwnerUserID: "user-1", SourceMessageID: "src-1", State: state,
				ReceivedAt: h.now, AcceptedAt: h.now,
			}).Error)

			h.setNow(h.now.Add(2 * time.Hour))
			nextMsg := h.newDirectMsg("开始新问题")
			got, err := h.svc.resolveUserSession(context.Background(), nextMsg, 1, "agent-1", "ch-1")
			require.NoError(t, err)
			require.NotEqual(t, first.SessionID, got.SessionID)
			require.Equal(t, 30*time.Minute, nextMsg.octoSessionIdleRotatedTTL)
		})
	}

	// 3. Active local turn_lock protects session from rotation.
	t.Run("active_local_turn_lock", func(t *testing.T) {
		h := newIdleExpiryHarness(t, 30)
		first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("长会话"), 1, "agent-1", "ch-1")
		require.NoError(t, err)
		h.insertMessage(t, first.SessionID, "user", "长会话", h.now, nil)
		h.setNow(h.now.Add(4 * time.Hour))

		key := imTurnKey(&types.Session{ID: first.SessionID, TenantID: 1})
		release, err := h.svc.localTurnLocks.acquireLane(context.Background(), key, nil, nil)
		require.NoError(t, err)
		defer release()

		lockedMsg := h.newDirectMsg("补充一句")
		got, err := h.svc.resolveUserSession(context.Background(), lockedMsg, 1, "agent-1", "ch-1")
		require.NoError(t, err)
		require.Equal(t, first.SessionID, got.SessionID)
		require.Zero(t, lockedMsg.octoSessionIdleRotatedTTL)
	})

	// 4. Active inflight entry protects session even without turn_lock or OctoTaskRef.
	t.Run("active_inflight_entry", func(t *testing.T) {
		h := newIdleExpiryHarness(t, 30)
		first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("纯问答"), 1, "agent-1", "ch-1")
		require.NoError(t, err)
		h.insertMessage(t, first.SessionID, "user", "纯问答", h.now, nil)
		h.setNow(h.now.Add(4 * time.Hour))

		h.svc.inflight.Store("ch-1:user-1:", &inflightEntry{sessionID: first.SessionID})
		defer h.svc.inflight.Delete("ch-1:user-1:")

		msg := h.newDirectMsg("追问")
		got, err := h.svc.resolveUserSession(context.Background(), msg, 1, "agent-1", "ch-1")
		require.NoError(t, err)
		require.Equal(t, first.SessionID, got.SessionID)
		require.Zero(t, msg.octoSessionIdleRotatedTTL)
	})
}

func TestOctoSessionIdleExpirySkippedForControlAndFileCommands(t *testing.T) {
	h := newIdleExpiryHarness(t, 30)
	first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("初始提问"), 1, "agent-1", "ch-1")
	require.NoError(t, err)
	h.insertMessage(t, first.SessionID, "user", "初始提问", h.now, nil)
	h.setNow(h.now.Add(10 * time.Hour))

	skipCases := []struct {
		name string
		make func() *IncomingMessage
	}{
		{"slash_stop", func() *IncomingMessage { return h.newDirectMsg("/stop") }},
		{"slash_tasks", func() *IncomingMessage { return h.newDirectMsg("/tasks") }},
		{"slash_status", func() *IncomingMessage { return h.newDirectMsg("/status") }},
		{"slash_files", func() *IncomingMessage { return h.newDirectMsg("/files") }},
		{"slash_send_index", func() *IncomingMessage { return h.newDirectMsg("/send 1") }},
		{"slash_send_all", func() *IncomingMessage { return h.newDirectMsg("/send all") }},
		{"slash_new", func() *IncomingMessage { return h.newDirectMsg("/new") }},
		{"slash_clear", func() *IncomingMessage { return h.newDirectMsg("/clear") }},
		{"slash_help", func() *IncomingMessage { return h.newDirectMsg("/help") }},
		{"slash_unknown", func() *IncomingMessage { return h.newDirectMsg("/nonexistent") }},
		{"resend_chinese", func() *IncomingMessage { return h.newDirectMsg("重发文件") }},
		{"resend_send_me", func() *IncomingMessage { return h.newDirectMsg("把文件发给我") }},
		{"spoken_original", func() *IncomingMessage { return h.newDirectMsg("把上次的文件发给我") }},
		{"quoted_resend", func() *IncomingMessage {
			m := h.newDirectMsg("再发一下")
			m.Quote = &QuotedMessage{MessageID: "old-msg-1", Content: "旧报告"}
			return m
		}},
		{"native_output_command", func() *IncomingMessage {
			m := h.newDirectMsg("arbitrary")
			m.octoOutputCommand = "查看文件"
			return m
		}},
		{"wait_control", func() *IncomingMessage {
			m := h.newDirectMsg("继续等待")
			m.Extra = map[string]string{"octo_channel_type": "1"}
			m.Quote = &QuotedMessage{MessageID: "orig-1", SenderID: "user-1"}
			return m
		}},
		{"team_details_command", func() *IncomingMessage { return h.newDirectMsg("查看详情") }},
		{"team_stop_command", func() *IncomingMessage { return h.newDirectMsg("停止任务") }},
		{"card_stop_control", func() *IncomingMessage {
			m := h.newDirectMsg("停止任务 task123")
			m.Extra = map[string]string{"octo_progress_control": "true"}
			return m
		}},
	}

	for _, tc := range skipCases {
		t.Run(tc.name, func(t *testing.T) {
			msg := tc.make()
			got, err := h.svc.resolveUserSession(context.Background(), msg, 1, "agent-1", "ch-1")
			require.NoError(t, err)
			require.Equal(t, first.SessionID, got.SessionID, "command %s must not rotate idle session", tc.name)
			require.Zero(t, msg.octoSessionIdleRotatedTTL)
		})
	}

	// Normal question starting with a POSIX path is NOT a slash command and must rotate.
	posixMsg := h.newDirectMsg("/etc/hosts 怎么配置？")
	rotated, err := h.svc.resolveUserSession(context.Background(), posixMsg, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, rotated.SessionID)
	require.Equal(t, 30*time.Minute, posixMsg.octoSessionIdleRotatedTTL)
}

func TestOctoSessionIdleExpiryQuotedOldMessageStartsNewSessionKeepingQuote(t *testing.T) {
	h := newIdleExpiryHarness(t, 240) // 4 hours
	first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("旧问题"), 1, "agent-1", "ch-1")
	require.NoError(t, err)
	h.insertMessage(t, first.SessionID, "user", "旧问题", h.now, nil)
	h.insertMessage(t, first.SessionID, "assistant", "旧方案要点：分三阶段交付", h.now.Add(time.Minute), nil)

	h.setNow(h.now.Add(5 * time.Hour))
	quotedMsg := h.newDirectMsg("基于这条旧方案，再补充一下风险预案")
	quotedMsg.Quote = &QuotedMessage{
		MessageID:    "old-reply-42",
		SenderID:     "bot-1",
		IsBotMessage: true,
		Content:      "旧方案要点：分三阶段交付",
	}

	rotated, err := h.svc.resolveUserSession(context.Background(), quotedMsg, 1, "agent-1", "ch-1")
	require.NoError(t, err)
	require.NotEqual(t, first.SessionID, rotated.SessionID)
	require.Equal(t, 240*time.Minute, quotedMsg.octoSessionIdleRotatedTTL)

	// Quoted message stays intact and is carried into the new session's QARequest.
	require.NotNil(t, quotedMsg.Quote)
	require.Equal(t, "old-reply-42", quotedMsg.Quote.MessageID)
	qaReq := buildIMQARequest(context.Background(), &types.Session{ID: rotated.SessionID, TenantID: 1},
		imQuestionText(quotedMsg), "asst-1", "user-1", nil, []string{"kb-1"}, quotedMsg.Quote)
	require.Contains(t, qaReq.QuotedContext, "旧方案要点：分三阶段交付")

	// Old session history stays intact in DB; new session has 0 inherited messages.
	var oldMsgCount, newMsgCount int64
	require.NoError(t, h.db.Table("messages").Where("session_id = ? AND deleted_at IS NULL", first.SessionID).Count(&oldMsgCount).Error)
	require.NoError(t, h.db.Table("messages").Where("session_id = ? AND deleted_at IS NULL", rotated.SessionID).Count(&newMsgCount).Error)
	require.Equal(t, int64(2), oldMsgCount)
	require.Equal(t, int64(0), newMsgCount)
}

func TestOctoSessionIdleExpiryNoticeFormattingAndPrependGuards(t *testing.T) {
	require.Equal(t, "", formatOctoSessionIdleNotice("zh-CN", 0))
	require.Equal(t, "> 距上次对话已超过 30 分钟，已自动开启新会话。", formatOctoSessionIdleNotice("zh-CN", 30*time.Minute))
	require.Equal(t, "> 距上次对话已超过 4 小时，已自动开启新会话。", formatOctoSessionIdleNotice("", 4*time.Hour))
	require.Equal(t, "> 距上次对话已超过 1 天，已自动开启新会话。", formatOctoSessionIdleNotice("zh-CN", 24*time.Hour))
	require.Equal(t, "> 距上次對話已超過 2 小時，已自動開啟新對話。", formatOctoSessionIdleNotice("zh-TW", 2*time.Hour))
	require.Equal(t, "> More than 1 day since the last message; started a new conversation automatically.", formatOctoSessionIdleNotice("en-US", 24*time.Hour))
	require.Equal(t, "> More than 4 hours since the last message; started a new conversation automatically.", formatOctoSessionIdleNotice("en-US", 4*time.Hour))

	notice := formatOctoSessionIdleNotice("zh-CN", 4*time.Hour)
	require.Equal(t, notice+"\n\n正文回答", prependOctoSessionIdleNotice("正文回答", notice))
	// Idempotent if already prepended.
	require.Equal(t, notice+"\n\n正文回答", prependOctoSessionIdleNotice(notice+"\n\n正文回答", notice))
	// Never alter NO_REPLY or empty replies.
	require.Equal(t, "NO_REPLY", prependOctoSessionIdleNotice("NO_REPLY", notice))
	require.Equal(t, "", prependOctoSessionIdleNotice("", notice))
	require.Equal(t, "   ", prependOctoSessionIdleNotice("   ", notice))
}

func TestOctoSessionIdleExpiryConcurrentRotationConvergesSafely(t *testing.T) {
	h := newIdleExpiryHarness(t, 60)
	first, err := h.svc.resolveUserSession(context.Background(), h.newDirectMsg("第一句"), 1, "agent-1", "ch-1")
	require.NoError(t, err)
	h.insertMessage(t, first.SessionID, "user", "第一句", h.now, nil)

	h.setNow(h.now.Add(2 * time.Hour))

	const workers = 6
	var wg sync.WaitGroup
	sessionIDs := make([]string, workers)
	rotatedFlags := make([]time.Duration, workers)
	errs := make([]error, workers)
	start := make(chan struct{})

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			msg := h.newDirectMsg(fmt.Sprintf("并发提问 %d", idx))
			cs, resolveErr := h.svc.resolveUserSession(context.Background(), msg, 1, "agent-1", "ch-1")
			errs[idx] = resolveErr
			if cs != nil {
				sessionIDs[idx] = cs.SessionID
			}
			rotatedFlags[idx] = msg.octoSessionIdleRotatedTTL
		}(i)
	}
	close(start)
	wg.Wait()

	var winnerSession string
	rotatedCount := 0
	for i := 0; i < workers; i++ {
		require.NoError(t, errs[i])
		require.NotEmpty(t, sessionIDs[i])
		require.NotEqual(t, first.SessionID, sessionIDs[i])
		if winnerSession == "" {
			winnerSession = sessionIDs[i]
		} else {
			require.Equal(t, winnerSession, sessionIDs[i], "all concurrent callers must converge on one new session")
		}
		if rotatedFlags[i] > 0 {
			rotatedCount++
		}
	}
	require.Equal(t, 1, rotatedCount, "exactly one caller should observe the idle rotation")

	var activeMappings int64
	require.NoError(t, h.db.Model(&ChannelSession{}).
		Where("im_channel_id = ? AND user_id = ? AND deleted_at IS NULL", "ch-1", "user-1").
		Count(&activeMappings).Error)
	require.Equal(t, int64(1), activeMappings)
}
