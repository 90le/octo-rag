package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestOctoVoiceAndSendModeChannelConfigValidationAndPublicSummary(t *testing.T) {
	// 1. allow_voice_transcription must be strict boolean, default false, independent of other switches.
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`true`, true},
		{`false`, true},
		{`"true"`, false},
		{`1`, false},
		{`null`, false},
	} {
		ch := &IMChannel{
			Platform:    "octo",
			Mode:        "websocket",
			SessionMode: "user",
			Credentials: Credentials(`{"account_id":"a","bot_uid":"b","allow_voice_transcription":` + tc.raw + `}`),
		}
		require.Equal(t, tc.valid, ch.validateSessionMode() == nil, "allow_voice_transcription=%s", tc.raw)
	}

	// 2. send_mode defaults to "queue", accepts "queue"/"steer", rejects invalid values.
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`"queue"`, true},
		{`"steer"`, true},
		{`"auto"`, false},
		{`""`, false},
		{`true`, false},
		{`1`, false},
		{`null`, false},
	} {
		ch := &IMChannel{
			Platform:    "octo",
			Mode:        "websocket",
			SessionMode: "user",
			Credentials: Credentials(`{"account_id":"a","bot_uid":"b","send_mode":` + tc.raw + `}`),
		}
		require.Equal(t, tc.valid, ch.validateSessionMode() == nil, "send_mode=%s", tc.raw)
	}

	// 3. Defaults in SummarizeIMChannelsForRole: allow_voice_transcription=false, send_mode="queue".
	defaultCh := IMChannel{
		Platform: "octo",
		Credentials: Credentials(
			`{"account_id":"a","bot_uid":"b","allow_file_delivery":true,"allow_sandbox_shell":true,"allow_sandbox_skills":true}`,
		),
	}
	pub := SummarizeIMChannelsForRole([]IMChannel{defaultCh}, types.TenantRoleAdmin)[0].PublicConfig
	require.Equal(t, false, pub["allow_voice_transcription"])
	require.Equal(t, OctoSendModeQueue, pub["send_mode"])
	require.Nil(t, SummarizeIMChannelsForRole([]IMChannel{defaultCh}, types.TenantRoleViewer)[0].PublicConfig)

	// 4. Explicit opt-in exposed to admin without enabling sandbox/file switches.
	optInCh := IMChannel{
		Platform: "octo",
		Credentials: Credentials(
			`{"account_id":"a","bot_uid":"b","allow_voice_transcription":true,"send_mode":"steer"}`,
		),
	}
	pubOpt := SummarizeIMChannelsForRole([]IMChannel{optInCh}, types.TenantRoleAdmin)[0].PublicConfig
	require.Equal(t, true, pubOpt["allow_voice_transcription"])
	require.Equal(t, OctoSendModeSteer, pubOpt["send_mode"])
	require.Equal(t, false, pubOpt["allow_file_delivery"])
	require.Equal(t, false, pubOpt["allow_sandbox_shell"])
	require.Equal(t, false, pubOpt["allow_sandbox_skills"])

	// 5. Toggling allow_voice_transcription or send_mode does not force a WS reconnect.
	require.True(t, equalChannelRuntimeCredentials(
		"octo",
		[]byte(`{"account_id":"a","bot_uid":"b","allow_voice_transcription":false,"send_mode":"queue"}`),
		[]byte(`{"account_id":"a","bot_uid":"b","allow_voice_transcription":true,"send_mode":"steer"}`),
	))
}

func TestPOSIXPathSafeCommandParser(t *testing.T) {
	reg := NewCommandRegistry()
	reg.Register(newHelpCommand(reg))
	reg.Register(newStopCommand())
	reg.Register(statusCommand{})
	reg.Register(newClearCommand())
	reg.Register(&NewSessionCommand{})

	// Multi-segment POSIX paths and file-like paths pass through as ordinary text.
	passthroughs := []string{
		"/usr/local/bin/foo",
		"/etc/hosts",
		"/var/log/syslog",
		"/workspace/notes.md",
		"/api/v2/users",
		"/etc/nginx/nginx.conf 请检查配置",
		"/help/subpath",
		"//comment",
		"/.env",
		"/README.md",
		"/config.yaml",
		"/123",
		"/ help",
		"/ etc/hosts",
		"/local 请查一下当前知识库",
		"/solo 对比方案",
		"/no-external 内部对比",
		"/no-internal 咨询外部",
	}
	for _, text := range passthroughs {
		_, _, parsed := reg.Parse(text)
		require.False(t, parsed, "Parse must not treat POSIX/path text as command: %q", text)
		require.False(t, reg.IsRegistered(text), "IsRegistered must be false for: %q", text)
		require.False(t, LooksLikeCommand(text), "LooksLikeCommand must be false for: %q", text)
	}

	// Reserved command prefixes remain strictly validated.
	for _, cmd := range []string{"/help", "/status", "/clear", "/new", "/stop"} {
		parsedCmd, _, ok := reg.Parse(cmd)
		require.True(t, ok, "expected registered command: %q", cmd)
		require.NotNil(t, parsedCmd)
		require.True(t, reg.IsRegistered(cmd))
		require.True(t, LooksLikeCommand(cmd))
	}
	for _, unknown := range []string{"/unknown", "/local", "/local@bot", "/tasks", "/files"} {
		require.True(t, LooksLikeCommand(unknown), "expected command-like token: %q", unknown)
	}
}

// ── Steer & Voice E2E Test Harness ──────────────────────────────────────────

type steerProgressCard struct {
	mu       sync.Mutex
	stages   []string
	finished bool
	result   ProcessingResult
}

func (c *steerProgressCard) Report(stage string) {
	c.mu.Lock()
	c.stages = append(c.stages, stage)
	c.mu.Unlock()
}

func (c *steerProgressCard) Finish(res ProcessingResult) {
	c.mu.Lock()
	c.finished = true
	c.result = res
	c.mu.Unlock()
}

func (c *steerProgressCard) snapshotStages() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.stages...)
}

type steerTestAdapter struct {
	mu               sync.Mutex
	allowVoice       bool
	authErr          error
	verifySteerErr   error
	completeSteerErr error
	reopenSteerErr   error
	onCompleteSteer  func(followupID, targetID string)
	reopenedSteers   map[string]string
	transcribeFn     func(ctx context.Context, msg *IncomingMessage, audioURL string, audioSize int64) (string, error)
	transcribeCalls  atomic.Int32
	verifyCalls      atomic.Int32
	completedSteers  map[string]string // followupMsgID -> targetMsgID
	replies          map[string][]string
	replyCh          chan string
	progressCards    []*steerProgressCard
	inboxPersisted   map[string]bool
	targetAmbiguous  bool
	onVerifySteer    func(followupID, targetID string)
}

func newSteerTestAdapter() *steerTestAdapter {
	return &steerTestAdapter{
		completedSteers: make(map[string]string),
		reopenedSteers:  make(map[string]string),
		replies:         make(map[string][]string),
		replyCh:         make(chan string, 32),
		inboxPersisted:  make(map[string]bool),
	}
}

func (a *steerTestAdapter) Platform() Platform                                   { return platformOcto }
func (a *steerTestAdapter) VerifyCallback(*gin.Context) error                    { return nil }
func (a *steerTestAdapter) ParseCallback(*gin.Context) (*IncomingMessage, error) { return nil, nil }
func (a *steerTestAdapter) HandleURLVerification(*gin.Context) bool              { return false }
func (a *steerTestAdapter) DurableIntake() bool                                  { return true }

func (a *steerTestAdapter) SendReply(_ context.Context, in *IncomingMessage, reply *ReplyMessage) error {
	a.mu.Lock()
	a.replies[in.MessageID] = append(a.replies[in.MessageID], reply.Content)
	a.mu.Unlock()
	select {
	case a.replyCh <- in.MessageID + ":" + reply.Content:
	default:
	}
	return nil
}

func (a *steerTestAdapter) AuthorizeExecution(_ context.Context, _ *IMChannel, msg *IncomingMessage) (*ExecutionScope, error) {
	a.mu.Lock()
	err := a.authErr
	allowVoice := a.allowVoice
	a.mu.Unlock()
	if err != nil {
		return nil, err
	}
	scopeID := "group:g1"
	if msg.ChatType == ChatTypeDirect {
		scopeID = "dm:" + msg.UserID
	}
	return &ExecutionScope{
		AccountID:               "acc1",
		ScopeID:                 scopeID,
		Revision:                "rev1",
		KnowledgeBaseIDs:        []string{"kb1"},
		AllowVoiceTranscription: allowVoice,
		TeamPolicy:              &OctoTeamPolicy{ProgressCard: true, ShowTools: true},
	}, nil
}

func (a *steerTestAdapter) TranscribeVoice(ctx context.Context, msg *IncomingMessage, audioURL string, audioSize int64) (string, error) {
	a.transcribeCalls.Add(1)
	a.mu.Lock()
	fn := a.transcribeFn
	a.mu.Unlock()
	if fn != nil {
		return fn(ctx, msg, audioURL, audioSize)
	}
	return "", errors.New("transcribe not configured")
}

func (a *steerTestAdapter) StartProcessingProgress(_ context.Context, _ *IncomingMessage) ProcessingProgress {
	card := &steerProgressCard{}
	a.mu.Lock()
	a.progressCards = append(a.progressCards, card)
	a.mu.Unlock()
	return card
}

func (a *steerTestAdapter) VerifyAndReserveSteer(ctx context.Context, followup *IncomingMessage, targetMessageID string) (*ExecutionScope, error) {
	a.verifyCalls.Add(1)
	a.mu.Lock()
	if a.onVerifySteer != nil {
		a.onVerifySteer(followup.MessageID, targetMessageID)
	}
	persisted := a.inboxPersisted[followup.MessageID]
	ambiguous := a.targetAmbiguous
	forcedErr := a.verifySteerErr
	a.mu.Unlock()
	if forcedErr != nil {
		return nil, forcedErr
	}
	if !persisted {
		return nil, errors.New("steer follow-up not persisted in inbox")
	}
	if ambiguous {
		return nil, errors.New("steer target has delivery receipt")
	}
	return a.AuthorizeExecution(ctx, nil, followup)
}

func (a *steerTestAdapter) CompleteSteeredFollowup(_ context.Context, followupMessageID, targetMessageID string) error {
	a.mu.Lock()
	err := a.completeSteerErr
	onComplete := a.onCompleteSteer
	if err == nil {
		a.completedSteers[followupMessageID] = targetMessageID
	}
	a.mu.Unlock()
	if onComplete != nil {
		onComplete(followupMessageID, targetMessageID)
	}
	return err
}

func (a *steerTestAdapter) ReopenSteeredFollowup(_ context.Context, followupMessageID, targetMessageID string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.reopenSteerErr != nil {
		return a.reopenSteerErr
	}
	delete(a.completedSteers, followupMessageID)
	a.reopenedSteers[followupMessageID] = targetMessageID
	return nil
}

type steerQACall struct {
	ctx     context.Context
	req     *types.QARequest
	bus     *event.EventBus
	release chan struct{}
	answer  string
}

type steerSessionService struct {
	interfaces.SessionService
	mu      sync.Mutex
	calls   chan *steerQACall
	queries []string
	onStart func(call *steerQACall)
}

func (s *steerSessionService) GetSession(_ context.Context, id string) (*types.Session, error) {
	return &types.Session{ID: id, TenantID: 7, Title: "会话"}, nil
}

func (*steerSessionService) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (s *steerSessionService) KnowledgeQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	return s.handleQA(ctx, req, bus, false)
}

func (s *steerSessionService) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	return s.handleQA(ctx, req, bus, true)
}

func (s *steerSessionService) handleQA(ctx context.Context, req *types.QARequest, bus *event.EventBus, isAgent bool) error {
	s.mu.Lock()
	s.queries = append(s.queries, req.Query)
	onStart := s.onStart
	s.mu.Unlock()

	call := &steerQACall{
		ctx:     ctx,
		req:     req,
		bus:     bus,
		release: make(chan struct{}),
		answer:  "ANS:" + req.Query,
	}
	if onStart != nil {
		onStart(call)
	}
	s.calls <- call
	select {
	case <-call.release:
		_ = bus.Emit(ctx, event.Event{
			Type: event.EventAgentFinalAnswer,
			Data: event.AgentFinalAnswerData{Content: call.answer, Done: true},
		})
		if isAgent {
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete,
				Data: event.AgentCompleteData{FinalAnswer: call.answer, MessageID: req.AssistantMessageID},
			})
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type steerHarness struct {
	service  *Service
	adapter  *steerTestAdapter
	sessions *steerSessionService
	channel  *IMChannel
	db       *gorm.DB
	serial   atomic.Int64
}

func newSteerHarness(t *testing.T, sendMode string, allowVoice bool, agentMode string) *steerHarness {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "steer.db")), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })

	for _, sql := range []string{
		"CREATE TABLE im_channels (id TEXT PRIMARY KEY, tenant_id INTEGER, agent_id TEXT, platform TEXT, name TEXT, enabled BOOLEAN, mode TEXT, output_mode TEXT, locale TEXT, knowledge_base_id TEXT, bot_identity TEXT, session_mode TEXT, credentials BLOB, owner_identity_generation TEXT, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME)",
		"CREATE TABLE im_channel_sessions (id TEXT PRIMARY KEY, im_channel_id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, user_id TEXT, chat_id TEXT, thread_id TEXT NOT NULL DEFAULT '', session_id TEXT, status TEXT, metadata BLOB, created_at DATETIME, updated_at DATETIME, deleted_at DATETIME)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	require.NoError(t, db.AutoMigrate(&OctoTaskRef{}, &OctoTaskControl{}))

	credsObj := map[string]any{
		"account_id":                "acc1",
		"bot_uid":                   "bot1",
		"allow_voice_transcription": allowVoice,
		"send_mode":                 sendMode,
	}
	credsBytes, err := json.Marshal(credsObj)
	require.NoError(t, err)

	channel := &IMChannel{
		ID:                      "ch1",
		TenantID:                7,
		AgentID:                 "agent1",
		Platform:                "octo",
		Name:                    "Octo Bot",
		Enabled:                 true,
		Mode:                    "websocket",
		OutputMode:              "full",
		SessionMode:             "user",
		OwnerIdentityGeneration: "v1",
		Credentials:             Credentials(credsBytes),
	}
	require.NoError(t, db.Exec(
		`INSERT INTO im_channels (id,tenant_id,agent_id,platform,name,enabled,mode,output_mode,locale,knowledge_base_id,bot_identity,session_mode,credentials,owner_identity_generation) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		channel.ID, channel.TenantID, channel.AgentID, channel.Platform, channel.Name, channel.Enabled,
		channel.Mode, channel.OutputMode, "", "", "octo:bot1", channel.SessionMode, []byte(channel.Credentials), "v1",
	).Error)

	agent := &types.CustomAgent{
		ID:       "agent1",
		TenantID: 7,
		Config:   types.CustomAgentConfig{AgentMode: agentMode},
	}
	adapter := newSteerTestAdapter()
	adapter.allowVoice = allowVoice
	sessions := &steerSessionService{calls: make(chan *steerQACall, 16)}

	reg := NewCommandRegistry()
	reg.Register(newHelpCommand(reg))
	reg.Register(newStopCommand())
	reg.Register(statusCommand{})
	reg.Register(newClearCommand())
	reg.Register(&NewSessionCommand{})

	stopCh := make(chan struct{})
	svc := &Service{
		db:             db,
		sessionService: sessions,
		agentService:   &stubIMAgentService{agent: agent},
		streamManager:  &fullOutputStreamManager{},
		messageService: &fullOutputMessageService{},
		tenantService:  &fileIngestionTenantService{},
		cmdRegistry:    reg,
		channels:       map[string]*channelState{"ch1": {Channel: channel, Adapter: adapter}},
		rateLimiter:    ratelimit.New(nil, "steer-test", time.Minute, "test"),
		rateLimitMax:   100,
		stopCh:         stopCh,
	}
	svc.qaQueue = newQAQueue(4, 32, 32, 0, svc.executeQARequest, nil)
	svc.qaQueue.Start(stopCh)
	t.Cleanup(func() {
		svc.qaQueue.Stop()
		close(stopCh)
	})
	wireTestOctoService(svc)
	return &steerHarness{
		service:  svc,
		adapter:  adapter,
		sessions: sessions,
		channel:  channel,
		db:       db,
	}
}

func (h *steerHarness) ensureSession(t *testing.T, user, chat string) string {
	t.Helper()
	msg := &IncomingMessage{Platform: platformOcto, UserID: user, ChatType: ChatTypeDirect}
	if chat != "" {
		msg.ChatType = ChatTypeGroup
		msg.ChatID = chat
	}
	scope, err := h.adapter.AuthorizeExecution(t.Context(), h.channel, msg)
	require.NoError(t, err)
	sessID := "sess-" + user + "-" + chat
	require.NoError(t, h.db.Exec("INSERT OR IGNORE INTO sessions (id, tenant_id, deleted_at) VALUES (?,7,null)", sessID).Error)
	require.NoError(t, h.db.Exec(
		`INSERT OR IGNORE INTO im_channel_sessions (id,im_channel_id,tenant_id,agent_id,platform,user_id,chat_id,session_id,status,metadata,deleted_at) VALUES (?,'ch1',7,'agent1','octo',?,?,?,'active',?,null)`,
		"map-"+sessID, user, chat, sessID, []byte(sessionScopeMetadata(scope)),
	).Error)
	return sessID
}

func (h *steerHarness) dmMessage(t *testing.T, user, text string) *IncomingMessage {
	t.Helper()
	h.ensureSession(t, user, "")
	id := fmt.Sprintf("octo:bot1:%d", h.serial.Add(1))
	h.adapter.mu.Lock()
	h.adapter.inboxPersisted[id] = true
	h.adapter.mu.Unlock()
	return &IncomingMessage{
		Platform:    platformOcto,
		MessageType: MessageTypeText,
		UserID:      user,
		ChatType:    ChatTypeDirect,
		Content:     text,
		MessageID:   id,
		Extra:       map[string]string{"octo_channel_type": "1", "octo_channel_id": "bot1"},
	}
}

func TestHandleMessageVoiceOptInOffVsOnAndNeverExecutesAdminCommands(t *testing.T) {
	// 1. Default OFF: preserves exact existing unsupported-audio hint and never calls TranscribeVoice.
	hOff := newSteerHarness(t, OctoSendModeQueue, false, types.AgentModeQuickAnswer)
	hOff.ensureSession(t, "u1", "")
	voiceMsgOff := &IncomingMessage{
		Platform:    platformOcto,
		MessageType: MessageTypeText,
		UserID:      "u1",
		ChatType:    ChatTypeDirect,
		MessageID:   "octo:bot1:v1",
		Extra: map[string]string{
			"raw_msgtype":    "audio",
			"octo_voice_url": "https://cdn.deepminer.com.cn/voice/1.ogg",
		},
	}
	require.NoError(t, hOff.service.HandleMessage(t.Context(), voiceMsgOff, "ch1"))
	require.Zero(t, hOff.adapter.transcribeCalls.Load())
	hOff.adapter.mu.Lock()
	require.Equal(t, []string{"收到的是语音文件，小丘暂不能直接处理。请先用 Octo 转成文字再发送。"}, hOff.adapter.replies[voiceMsgOff.MessageID])
	hOff.adapter.mu.Unlock()

	// 2. Opt-in ON: transcribes voice and feeds to QA; NEVER executes slash/admin commands even if transcript is "/clear"!
	hOn := newSteerHarness(t, OctoSendModeQueue, true, types.AgentModeQuickAnswer)
	hOn.ensureSession(t, "u1", "")
	hOn.adapter.transcribeFn = func(_ context.Context, _ *IncomingMessage, _ string, _ int64) (string, error) {
		return "/clear", nil
	}
	voiceCmd := &IncomingMessage{
		Platform:    platformOcto,
		MessageType: MessageTypeText,
		UserID:      "u1",
		ChatType:    ChatTypeDirect,
		MessageID:   "octo:bot1:v2",
		Extra: map[string]string{
			"raw_msgtype":       "audio",
			"octo_voice_url":    "https://cdn.deepminer.com.cn/voice/2.ogg",
			"octo_command_text": "/clear", // even if populated maliciously, must be stripped!
		},
	}
	require.NoError(t, hOn.service.HandleMessage(t.Context(), voiceCmd, "ch1"))
	require.Equal(t, int32(1), hOn.adapter.transcribeCalls.Load())

	// Session must NOT be cleared; instead QA receives the transcribed text as ordinary query!
	select {
	case call := <-hOn.sessions.calls:
		require.Equal(t, "/clear", call.req.Query)
		close(call.release)
	case <-time.After(3 * time.Second):
		t.Fatal("expected transcribed voice to enter QA instead of executing /clear command")
	}
	var sessionCount int64
	require.NoError(t, hOn.db.Model(&ChannelSession{}).Where("user_id = ? AND deleted_at IS NULL", "u1").Count(&sessionCount).Error)
	require.Equal(t, int64(1), sessionCount, "transcribed voice '/clear' must NEVER clear the session")

	// 3. Transcription error reports honestly per Invariant #5.
	hOn.adapter.transcribeFn = func(_ context.Context, _ *IncomingMessage, _ string, _ int64) (string, error) {
		return "", errors.New("voice audio exceeds 20 MiB limit")
	}
	voiceBig := &IncomingMessage{
		Platform:    platformOcto,
		MessageType: MessageTypeText,
		UserID:      "u1",
		ChatType:    ChatTypeDirect,
		MessageID:   "octo:bot1:v3",
		Extra: map[string]string{
			"raw_msgtype":     "audio",
			"octo_voice_url":  "https://cdn.deepminer.com.cn/voice/big.ogg",
			"octo_voice_size": "25000000",
		},
	}
	require.NoError(t, hOn.service.HandleMessage(t.Context(), voiceBig, "ch1"))
	hOn.adapter.mu.Lock()
	require.Len(t, hOn.adapter.replies[voiceBig.MessageID], 1)
	require.Contains(t, hOn.adapter.replies[voiceBig.MessageID][0], "20 MiB")
	hOn.adapter.mu.Unlock()

	// 4. Quoted voice transcription feeds into QuotedContext when enabled.
	hOn.adapter.transcribeFn = func(_ context.Context, _ *IncomingMessage, _ string, _ int64) (string, error) {
		return "上季度销售额增长了20%", nil
	}
	quotedVoice := hOn.dmMessage(t, "u1", "请核对这段语音里的数据")
	quotedVoice.Quote = &QuotedMessage{MessageID: "99", NonTextType: "voice"}
	quotedVoice.Extra["octo_quoted_voice_url"] = "https://cdn.deepminer.com.cn/voice/q.ogg"
	require.NoError(t, hOn.service.HandleMessage(t.Context(), quotedVoice, "ch1"))
	select {
	case call := <-hOn.sessions.calls:
		require.Contains(t, call.req.QuotedContext, "上季度销售额增长了20%")
		close(call.release)
	case <-time.After(3 * time.Second):
		t.Fatal("expected quoted voice message to reach QA")
	}
	// Wait for reply to settle before DB teardown.
	require.Eventually(t, func() bool {
		hOn.adapter.mu.Lock()
		defer hOn.adapter.mu.Unlock()
		return len(hOn.adapter.replies[quotedVoice.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)
}

func TestSafeMidTurnSteerDuringPureGenerationAndMaxFourCap(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeQuickAnswer)

	// Start turn 1 in pure generation phase.
	msg1 := h.dmMessage(t, "u1", "帮我起草一份季度总结")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))

	var firstCall *steerQACall
	select {
	case firstCall = <-h.sessions.calls:
		require.Equal(t, "帮我起草一份季度总结", firstCall.req.Query)
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}

	// Send 4 eligible plain-text follow-ups from the exact same verified sender & route.
	// Each cancels the obsolete pure generation and restarts with merged prompt.
	prevCall := firstCall
	for i := 1; i <= 4; i++ {
		follow := h.dmMessage(t, "u1", fmt.Sprintf("补充要求%d", i))
		require.NoError(t, h.service.HandleMessage(t.Context(), follow, "ch1"))

		// Obsolete generation context must be cancelled.
		select {
		case <-prevCall.ctx.Done():
		case <-time.After(3 * time.Second):
			t.Fatalf("steer %d did not cancel obsolete generation", i)
		}

		// Fresh generation starts in the same session with merged prompt.
		select {
		case nextCall := <-h.sessions.calls:
			require.Equal(t, firstCall.req.Session.ID, nextCall.req.Session.ID)
			require.Contains(t, nextCall.req.Query, "帮我起草一份季度总结")
			require.Contains(t, nextCall.req.Query, fmt.Sprintf("补充要求%d", i))
			prevCall = nextCall
		case <-time.After(3 * time.Second):
			t.Fatalf("steer %d did not restart generation", i)
		}

		h.adapter.mu.Lock()
		require.Equal(t, msg1.MessageID, h.adapter.completedSteers[follow.MessageID])
		h.adapter.mu.Unlock()
	}

	// 5th follow-up exceeds the 4-steer cap -> must NOT cancel prevCall, falls back cleanly to FIFO lane queue!
	fifth := h.dmMessage(t, "u1", "第五条应该排队")
	require.NoError(t, h.service.HandleMessage(t.Context(), fifth, "ch1"))
	require.NoError(t, prevCall.ctx.Err(), "5th follow-up must not cancel the active generation")

	// Complete the steered turn 1 -> then the 5th message runs sequentially from FIFO lane!
	close(prevCall.release)

	select {
	case fifthCall := <-h.sessions.calls:
		require.Equal(t, "第五条应该排队", fifthCall.req.Query)
		close(fifthCall.release)
	case <-time.After(3 * time.Second):
		t.Fatal("5th follow-up did not execute from FIFO queue after turn 1 completed")
	}

	// Wait for both final replies.
	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1 && len(h.adapter.replies[fifth.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)

	// Verify same progress card received "steer" stage cleanly (never user text).
	h.adapter.mu.Lock()
	require.GreaterOrEqual(t, len(h.adapter.progressCards), 1)
	stages := h.adapter.progressCards[0].snapshotStages()
	h.adapter.mu.Unlock()
	require.Contains(t, stages, "steer")
	for _, st := range stages {
		require.NotContains(t, st, "补充要求")
	}
}

func TestSteerSealsAfterToolExecutionAndRejectsIneligibleFollowups(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeSmartReasoning)

	msg1 := h.dmMessage(t, "u1", "查一下库存并导出")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))

	var call1 *steerQACall
	select {
	case call1 = <-h.sessions.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("turn 1 did not start")
	}

	// 1. Ineligible follow-up from a DIFFERENT sender must never steer u1's turn.
	otherUser := h.dmMessage(t, "u2", "我是别人")
	require.NoError(t, h.service.HandleMessage(t.Context(), otherUser, "ch1"))
	require.NoError(t, call1.ctx.Err(), "different sender must not cancel u1's turn")
	select {
	case otherCall := <-h.sessions.calls:
		require.Equal(t, "我是别人", otherCall.req.Query)
		close(otherCall.release)
	case <-time.After(3 * time.Second):
		t.Fatal("other user's turn did not run independently")
	}

	// 2. Quoted follow-up from same sender is ineligible for steer -> falls back to FIFO queue.
	quotedFollow := h.dmMessage(t, "u1", "基于这段引用补充")
	quotedFollow.Quote = &QuotedMessage{MessageID: "55", Content: "历史引用"}
	require.NoError(t, h.service.HandleMessage(t.Context(), quotedFollow, "ch1"))
	require.NoError(t, call1.ctx.Err(), "quoted follow-up must not steer")

	// 3. Attachment follow-up from same sender is ineligible for steer -> falls back to FIFO queue.
	fileFollow := h.dmMessage(t, "u1", "")
	fileFollow.MessageType = MessageTypeFile
	fileFollow.FileKey = "https://cdn.deepminer.com.cn/doc.txt"
	fileFollow.FileName = "doc.txt"
	require.NoError(t, h.service.HandleMessage(t.Context(), fileFollow, "ch1"))
	require.NoError(t, call1.ctx.Err(), "attachment follow-up must not steer")

	// 4. Fire an EventAgentToolCall -> immediately seals the turn against steering!
	require.NoError(t, call1.bus.Emit(call1.ctx, event.Event{
		Type: event.EventAgentToolCall,
		Data: event.AgentToolCallData{ToolCallID: "tc1", ToolName: "shell_exec"},
	}))
	afterTool := h.dmMessage(t, "u1", "工具开始后的纯文本补充")
	require.NoError(t, h.service.HandleMessage(t.Context(), afterTool, "ch1"))
	require.NoError(t, call1.ctx.Err(), "follow-up after tool execution must NEVER steer")

	// Release turn 1 -> queued follow-ups run sequentially without losing anything.
	close(call1.release)

	// Drain the queued quotedFollow and afterTool calls (fileFollow fails attachment download on stub adapter).
	gotQueries := make(map[string]bool)
	deadline := time.After(5 * time.Second)
	for len(gotQueries) < 2 {
		select {
		case c := <-h.sessions.calls:
			gotQueries[c.req.Query] = true
			close(c.release)
		case <-deadline:
			t.Fatalf("expected queued follow-ups to drain in FIFO order, got=%v", gotQueries)
		}
	}
	require.True(t, gotQueries["基于这段引用补充"])
	require.True(t, gotQueries["工具开始后的纯文本补充"])
}

func TestSteerFailsClosedOnAmbiguousReceiptAndRevokedAuth(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeQuickAnswer)

	msg1 := h.dmMessage(t, "u1", "问题一")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))

	var call1 *steerQACall
	select {
	case call1 = <-h.sessions.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("turn 1 did not start")
	}

	// 1. Ambiguous receipt on target: steer fails closed without cancelling turn 1, falls back to FIFO queue.
	h.adapter.mu.Lock()
	h.adapter.targetAmbiguous = true
	h.adapter.mu.Unlock()

	follow1 := h.dmMessage(t, "u1", "回执不明时的补充")
	require.NoError(t, h.service.HandleMessage(t.Context(), follow1, "ch1"))
	require.NoError(t, call1.ctx.Err(), "ambiguous target receipt must never cancel active turn")

	// 2. Revoked live authorization during VerifyAndReserveSteer fails closed with ErrScopeDenied.
	h.adapter.mu.Lock()
	h.adapter.targetAmbiguous = false
	h.adapter.verifySteerErr = ErrScopeDenied
	h.adapter.mu.Unlock()

	follow2 := h.dmMessage(t, "u1", "撤权后的补充")
	err := h.service.HandleMessage(t.Context(), follow2, "ch1")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.NoError(t, call1.ctx.Err(), "revoked steer must not cancel active turn")

	// Clean up turn 1 and queued follow1, and wait for replies to settle cleanly.
	close(call1.release)
	select {
	case c := <-h.sessions.calls:
		require.Equal(t, "回执不明时的补充", c.req.Query)
		close(c.release)
	case <-time.After(3 * time.Second):
		t.Fatal("queued follow1 did not run")
	}
	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1 && len(h.adapter.replies[follow1.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)
}

func TestDefaultSendModeQueuePreservesFIFOLaneVerbatim(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeQueue, false, types.AgentModeQuickAnswer)
	// Enable file delivery so session turn lock is active in default queue mode.
	h.channel.Credentials = Credentials(`{"account_id":"acc1","bot_uid":"bot1","allow_file_delivery":true,"send_mode":"queue"}`)

	msg1 := h.dmMessage(t, "u1", "第一条消息")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))
	var call1 *steerQACall
	select {
	case call1 = <-h.sessions.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("first message did not start")
	}

	msg2 := h.dmMessage(t, "u1", "第二条消息")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg2, "ch1"))

	// In default queue mode, msg2 must NEVER steer/cancel msg1.
	require.NoError(t, call1.ctx.Err())
	require.Zero(t, h.adapter.verifyCalls.Load())
	close(call1.release)

	select {
	case call2 := <-h.sessions.calls:
		require.Equal(t, "第二条消息", call2.req.Query)
		close(call2.release)
	case <-time.After(3 * time.Second):
		t.Fatal("second message did not run in FIFO order")
	}
	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1 && len(h.adapter.replies[msg2.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)
}

func TestSteerCompleteFollowupErrorRollsBackWithoutCancellingActiveTurn(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeQuickAnswer)
	h.adapter.mu.Lock()
	h.adapter.completeSteerErr = errors.New("inbox db write failed")
	h.adapter.mu.Unlock()

	msg1 := h.dmMessage(t, "u1", "第一问")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))
	var call1 *steerQACall
	select {
	case call1 = <-h.sessions.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("first turn did not start")
	}

	// CompleteSteeredFollowup fails: must roll back steer reservation, must NOT
	// cancel call1, and must fall back cleanly to FIFO lane queueing.
	follow := h.dmMessage(t, "u1", "数据库异常时的补充")
	require.NoError(t, h.service.HandleMessage(t.Context(), follow, "ch1"))
	require.NoError(t, call1.ctx.Err(), "CompleteSteeredFollowup error must not cancel active generation")

	h.adapter.mu.Lock()
	_, marked := h.adapter.completedSteers[follow.MessageID]
	h.adapter.mu.Unlock()
	require.False(t, marked)

	// Releasing turn 1 allows the rolled-back follow-up to run next in FIFO order.
	close(call1.release)
	select {
	case call2 := <-h.sessions.calls:
		require.Equal(t, "数据库异常时的补充", call2.req.Query)
		close(call2.release)
	case <-time.After(3 * time.Second):
		t.Fatal("rolled-back follow-up did not execute via FIFO lane fallback")
	}

	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1 && len(h.adapter.replies[follow.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)
}

func TestSteerCancelledIterationDoesNotPoisonCompletionEvidenceForSteeredRerun(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeSmartReasoning)

	iter := atomic.Int32{}
	var verifierCalls atomic.Int32
	iter1Started := make(chan struct{})
	iter2Started := make(chan struct{})
	iter2Release := make(chan struct{})

	// Override AgentQA behavior via a dedicated session service that emits
	// EventAgentComplete{RequiresEvidence: true, Cancelled: true} when
	// Iteration 1 is cancelled by a steer, and binds a live verifier on Iteration 2.
	customSessions := &evidenceSteerSessions{
		onAgentQA: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
			n := iter.Add(1)
			if n == 1 {
				close(iter1Started)
				<-ctx.Done()
				// Simulate an AgentQA engine emitting cancelled completion with
				// RequiresEvidence before returning on steer cancellation.
				_ = bus.Emit(ctx, event.Event{
					Type: event.EventAgentComplete,
					Data: event.AgentCompleteData{
						MessageID:        req.AssistantMessageID,
						Cancelled:        true,
						RequiresEvidence: true,
						RecheckEvidence: func(context.Context) error {
							return errors.New("obsolete iteration 1 verifier should never be bound")
						},
					},
				})
				return ctx.Err()
			}
			close(iter2Started)
			<-iter2Release
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: "VERIFIED:" + req.Query, Done: true},
			})
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete,
				Data: event.AgentCompleteData{
					MessageID:        req.AssistantMessageID,
					FinalAnswer:      "VERIFIED:" + req.Query,
					RequiresEvidence: true,
					RecheckEvidence: func(context.Context) error {
						verifierCalls.Add(1)
						return nil
					},
				},
			})
			return nil
		},
	}
	h.service.sessionService = customSessions

	msg1 := h.dmMessage(t, "u1", "原始问题")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))
	select {
	case <-iter1Started:
	case <-time.After(3 * time.Second):
		t.Fatal("iteration 1 did not start")
	}

	// Send eligible steer follow-up during pure generation.
	follow := h.dmMessage(t, "u1", "补充口径")
	require.NoError(t, h.service.HandleMessage(t.Context(), follow, "ch1"))

	select {
	case <-iter2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("steered iteration 2 did not start")
	}
	close(iter2Release)

	// Iteration 2 must bind its live verifier cleanly and deliver the final reply!
	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)

	h.adapter.mu.Lock()
	reply := h.adapter.replies[msg1.MessageID][0]
	h.adapter.mu.Unlock()
	require.Contains(t, reply, "VERIFIED:")
	require.Contains(t, reply, "原始问题")
	require.Contains(t, reply, "补充口径")
	require.GreaterOrEqual(t, verifierCalls.Load(), int32(1), "iteration 2 completion evidence verifier must run")
}

type evidenceSteerSessions struct {
	interfaces.SessionService
	onAgentQA func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error
}

func (*evidenceSteerSessions) GetSession(_ context.Context, id string) (*types.Session, error) {
	return &types.Session{ID: id, TenantID: 7, Title: "会话"}, nil
}

func (*evidenceSteerSessions) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (s *evidenceSteerSessions) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	return s.onAgentQA(ctx, req, bus)
}

func (s *evidenceSteerSessions) KnowledgeQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	return s.onAgentQA(ctx, req, bus)
}

func TestSteerConcurrentSealDuringCompleteReopensInboxAndFallsBackToQueue(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeQuickAnswer)

	msg1 := h.dmMessage(t, "u1", "任务一")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))
	var call1 *steerQACall
	select {
	case call1 = <-h.sessions.calls:
	case <-time.After(3 * time.Second):
		t.Fatal("turn 1 did not start")
	}

	// Simulate EventAgentToolCall sealing the active turn right while
	// CompleteSteeredFollowup is in flight.
	h.adapter.mu.Lock()
	h.adapter.onCompleteSteer = func(_, _ string) {
		_ = call1.bus.Emit(call1.ctx, event.Event{
			Type: event.EventAgentToolCall,
			Data: event.AgentToolCallData{ToolCallID: "race-tc", ToolName: "shell_exec"},
		})
	}
	h.adapter.mu.Unlock()

	follow := h.dmMessage(t, "u1", "竞态封口时的补充")
	require.NoError(t, h.service.HandleMessage(t.Context(), follow, "ch1"))

	// Active turn must NOT be cancelled, inbox row must be reopened, and follow
	// must fall back cleanly to FIFO lane queueing.
	require.NoError(t, call1.ctx.Err())
	h.adapter.mu.Lock()
	require.Equal(t, msg1.MessageID, h.adapter.reopenedSteers[follow.MessageID])
	_, stillCompleted := h.adapter.completedSteers[follow.MessageID]
	h.adapter.mu.Unlock()
	require.False(t, stillCompleted)

	close(call1.release)
	select {
	case call2 := <-h.sessions.calls:
		require.Equal(t, "竞态封口时的补充", call2.req.Query)
		close(call2.release)
	case <-time.After(3 * time.Second):
		t.Fatal("reopened follow-up did not execute from FIFO lane")
	}

	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1 && len(h.adapter.replies[follow.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)
}

func TestSteerKnowledgeQAReferencesInIteration1DoNotPoisonIteration2Evidence(t *testing.T) {
	h := newSteerHarness(t, OctoSendModeSteer, false, types.AgentModeQuickAnswer)

	iter := atomic.Int32{}
	var verifierCalls atomic.Int32
	iter1RefsEmitted := make(chan struct{})
	iter2Started := make(chan struct{})
	iter2Release := make(chan struct{})

	h.service.sessionService = &evidenceSteerSessions{
		onAgentQA: func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
			n := iter.Add(1)
			if n == 1 {
				// KnowledgeQA emits EventAgentReferences BEFORE LLM streaming completes.
				_ = bus.Emit(ctx, event.Event{
					Type: event.EventAgentReferences,
					Data: event.AgentReferencesData{
						References: []*types.SearchResult{
							{ID: "chunk-stale", KnowledgeID: "doc-stale", KnowledgeBaseID: "kb1"},
						},
					},
				})
				close(iter1RefsEmitted)
				<-ctx.Done()
				return ctx.Err()
			}
			close(iter2Started)
			<-iter2Release
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentReferences,
				Data: event.AgentReferencesData{
					References: []*types.SearchResult{
						{ID: "chunk-fresh", KnowledgeID: "doc-fresh", KnowledgeBaseID: "kb1"},
					},
				},
			})
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentFinalAnswer,
				Data: event.AgentFinalAnswerData{Content: "FRESH_QA:" + req.Query, Done: true},
			})
			_ = bus.Emit(ctx, event.Event{
				Type: event.EventAgentComplete,
				Data: event.AgentCompleteData{
					MessageID:        req.AssistantMessageID,
					FinalAnswer:      "FRESH_QA:" + req.Query,
					RequiresEvidence: true,
					RecheckEvidence: func(context.Context) error {
						verifierCalls.Add(1)
						return nil
					},
				},
			})
			return nil
		},
	}

	msg1 := h.dmMessage(t, "u1", "查年假政策")
	require.NoError(t, h.service.HandleMessage(t.Context(), msg1, "ch1"))
	select {
	case <-iter1RefsEmitted:
	case <-time.After(3 * time.Second):
		t.Fatal("iteration 1 did not emit references")
	}

	// Steer after iteration 1 already emitted KB references.
	follow := h.dmMessage(t, "u1", "只看研发部门")
	require.NoError(t, h.service.HandleMessage(t.Context(), follow, "ch1"))

	select {
	case <-iter2Started:
	case <-time.After(3 * time.Second):
		t.Fatal("iteration 2 did not start after steer")
	}
	close(iter2Release)

	require.Eventually(t, func() bool {
		h.adapter.mu.Lock()
		defer h.adapter.mu.Unlock()
		return len(h.adapter.replies[msg1.MessageID]) == 1
	}, 3*time.Second, 10*time.Millisecond)

	h.adapter.mu.Lock()
	reply := h.adapter.replies[msg1.MessageID][0]
	h.adapter.mu.Unlock()
	require.Contains(t, reply, "FRESH_QA:")
	require.Contains(t, reply, "查年假政策")
	require.Contains(t, reply, "只看研发部门")
	require.GreaterOrEqual(t, verifierCalls.Load(), int32(1), "iteration 2 verifier must bind and run without poisoning")
}
