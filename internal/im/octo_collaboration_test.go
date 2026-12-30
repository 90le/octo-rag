package im

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/alicebob/miniredis/v2"
	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// Exercise actual IM admission, queued execution, callbacks, citation filtering,
// history and final delivery. Only the network and Agent model are simulated.
type bridgeAdapter struct {
	Adapter
	revoked          atomic.Bool
	mu               sync.Mutex
	kbMu             sync.RWMutex
	knowledgeBaseIDs []string
	replies          map[string][]string
	progress         *bridgeCard
	pending          bool
}

func (a *bridgeAdapter) setKnowledgeBaseIDs(ids []string) {
	a.kbMu.Lock()
	defer a.kbMu.Unlock()
	a.knowledgeBaseIDs = slices.Clone(ids)
}

func (a *bridgeAdapter) currentKnowledgeBaseIDs() []string {
	a.kbMu.RLock()
	defer a.kbMu.RUnlock()
	if len(a.knowledgeBaseIDs) == 0 {
		return []string{"kb"}
	}
	return slices.Clone(a.knowledgeBaseIDs)
}

func (a *bridgeAdapter) AuthorizeExecution(_ context.Context, _ *IMChannel, m *IncomingMessage) (*ExecutionScope, error) {
	if a.revoked.Load() && m.UserID == "owner" {
		return nil, ErrScopeDenied
	}
	id := "scope:" + m.ChatID
	if m.ChatType == ChatTypeDirect {
		id = "dm:" + m.UserID
	}
	return &ExecutionScope{
		Revision: "r1", AccountID: "account", ScopeID: id,
		KnowledgeBaseIDs: a.currentKnowledgeBaseIDs(), CanManageScope: m.UserID == "manager",
	}, nil
}

func (a *bridgeAdapter) SendReply(_ context.Context, m *IncomingMessage, r *ReplyMessage) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.Content != "NO_REPLY" {
		a.replies[m.MessageID] = append(a.replies[m.MessageID], r.Content)
	}
	if a.pending {
		return errors.New("delivery pending")
	}
	return nil
}

func (*bridgeAdapter) DownloadFile(_ context.Context, m *IncomingMessage) (io.ReadCloser, string, error) {
	contents := map[string]string{
		"first":  "客户反馈报告 A：产品使用建议。",
		"second": "客户反馈报告 B：服务体验建议。",
	}
	body, ok := contents[m.FileKey]
	if !ok {
		return nil, "", errors.New("unavailable")
	}
	return io.NopCloser(strings.NewReader(body)), m.FileName, nil
}

func (a *bridgeAdapter) DeliveredTeamReply(_ context.Context, id string, _ *IncomingMessage) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pending || len(a.replies[id]) != 1 {
		return "", ErrScopeDenied
	}
	return a.replies[id][0], nil
}

type bridgeCard struct {
	id             string
	revisions      []int64
	refs, files    int
	terminal       ProcessingResult
	ctx            context.Context
	cancelledEarly bool
}

func (a *bridgeAdapter) StartProcessingProgress(ctx context.Context, _ *IncomingMessage) ProcessingProgress {
	cfg, ok := TeamProgressConfigFromContext(ctx)
	if !ok || !cfg.Enabled() {
		return nil
	}
	a.progress = &bridgeCard{id: cfg.TaskID, ctx: ctx, refs: -1, files: -1}
	return a.progress
}

func (*bridgeCard) Report(string)             {}
func (*bridgeCard) TeamProgressVisible() bool { return true }
func (p *bridgeCard) Finish(result ProcessingResult) {
	p.terminal = result
	p.cancelledEarly = p.ctx.Err() != nil
}
func (p *bridgeCard) ReportTeamResult(refs, files int) { p.refs, p.files = refs, files }
func (p *bridgeCard) ReportTeamProgress(id string, status types.ChannelCollaborationStatus) bool {
	if id != p.id {
		return false
	}
	p.revisions = append(p.revisions, status.Revision)
	return true
}

type bridgeCall struct {
	ctx     context.Context
	request *types.QARequest
	release chan struct{}
	done    chan struct{}
}

type bridgeSessions struct {
	interfaces.SessionService
	calls chan *bridgeCall
	run   func(context.Context, *types.QARequest, *event.EventBus) error
}

func (*bridgeSessions) GetSession(_ context.Context, id string) (*types.Session, error) {
	return &types.Session{TenantID: 7, ID: id, Title: "会话"}, nil
}

func (*bridgeSessions) UpdateSessionLastRequestState(context.Context, string, *types.SessionLastRequestState) error {
	return nil
}

func (s *bridgeSessions) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	if s.run != nil {
		return s.run(ctx, req, bus)
	}
	call := &bridgeCall{ctx: ctx, request: req, release: make(chan struct{})}
	s.calls <- call
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-call.release:
	}
	return bus.Emit(ctx, event.Event{
		ID: "done", Type: event.EventAgentComplete, SessionID: req.Session.ID,
		Data: event.AgentCompleteData{
			FinalAnswer: "已汇总两份报告。<kb chunk_id=\"one\"/><kb chunk_id=\"one\"/>",
			KnowledgeRefs: []any{
				&types.SearchResult{ID: "one", KnowledgeID: "used", KnowledgeBaseID: "kb"},
				&types.SearchResult{ID: "two", KnowledgeID: "unused", KnowledgeBaseID: "kb"},
			},
		},
	})
}

type bridgeFixture struct {
	service  *Service
	adapter  *bridgeAdapter
	sessions *bridgeSessions
	serial   int
}

func newBridgeFixture(t *testing.T) *bridgeFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "collaboration.db")), &gorm.Config{})
	require.NoError(t, err)
	conn, err := db.DB()
	require.NoError(t, err)
	conn.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = conn.Close() })
	for _, sql := range []string{
		"CREATE TABLE im_channels (id TEXT PRIMARY KEY, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, mode TEXT, session_mode TEXT, credentials BLOB, owner_identity_generation TEXT, deleted_at DATETIME)",
		"CREATE TABLE im_channel_sessions (id TEXT PRIMARY KEY, im_channel_id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, user_id TEXT, chat_id TEXT, thread_id TEXT NOT NULL DEFAULT '', session_id TEXT, status TEXT, metadata BLOB, updated_at DATETIME, deleted_at DATETIME)",
		"CREATE TABLE sessions (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)",
	} {
		require.NoError(t, db.Exec(sql).Error)
	}
	require.NoError(t, db.AutoMigrate(&OctoTaskRef{}, &OctoTaskControl{}))
	channel := &IMChannel{
		ID: "channel", TenantID: 7, AgentID: "agent", Platform: "octo", Enabled: true,
		Mode: "websocket", SessionMode: "user", OwnerIdentityGeneration: "v1",
		Credentials: Credentials(`{"account_id":"account","bot_uid":"bot"}`),
	}
	require.NoError(t, db.Exec("INSERT INTO im_channels VALUES ('channel',7,'agent','octo',true,'websocket','user',?,'v1',null)", []byte(channel.Credentials)).Error)
	agent := &types.CustomAgent{ID: "agent", TenantID: 7, Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	sessions := &bridgeSessions{calls: make(chan *bridgeCall, 1)}
	adapter := &bridgeAdapter{replies: make(map[string][]string)}
	service := &Service{
		db: db, sessionService: sessions, agentService: &stubIMAgentService{agent: agent},
		streamManager: &fullOutputStreamManager{}, messageService: &fullOutputMessageService{},
		tenantService: &fileIngestionTenantService{}, cmdRegistry: NewCommandRegistry(),
		knowledgeService: &octoCitationKnowledge{rows: map[string]*types.Knowledge{
			"used": {ID: "used", TenantID: 7, KnowledgeBaseID: "kb", Title: "调研摘要", EnableStatus: "enabled"},
		}},
		channels:    map[string]*channelState{"channel": {Channel: channel, Adapter: adapter}},
		rateLimiter: ratelimit.New(nil, "bridge", time.Minute, "test"), rateLimitMax: 100,
	}
	service.qaQueue = newQAQueue(0, 10, 10, 0, service.executeQARequest, nil)
	wireTestOctoService(service)
	return &bridgeFixture{service: service, adapter: adapter, sessions: sessions}
}

func (f *bridgeFixture) input(t *testing.T, user, chat, text string) *IncomingMessage {
	t.Helper()
	f.serial++
	msg := &IncomingMessage{
		Platform: "octo", UserID: user, ChatType: ChatTypeGroup, ChatID: chat, MessageType: MessageTypeText,
		Content: "@机器人 " + text, MessageID: fmt.Sprintf("octo:bot:%d", f.serial),
		Extra: map[string]string{
			"octo_addressed": "true", "octo_group_id": "group", "octo_channel_id": chat,
			"octo_command_text": text, OctoQuestionTextKey: text,
		},
	}
	if chat == "" {
		msg.ChatType = ChatTypeDirect
		msg.Content = text
		msg.Extra = map[string]string{}
	} else if chat != "group" {
		msg.Extra["octo_subarea_id"] = chat
	}
	scope, err := f.adapter.AuthorizeExecution(context.Background(), nil, msg)
	require.NoError(t, err)
	id := "s-" + user + "-" + chat
	require.NoError(t, f.service.db.Exec("INSERT OR IGNORE INTO sessions (id, tenant_id, deleted_at) VALUES (?,7,null)", id).Error)
	require.NoError(t, f.service.db.Exec("INSERT OR IGNORE INTO im_channel_sessions (id,im_channel_id,tenant_id,agent_id,platform,user_id,chat_id,session_id,status,metadata,deleted_at) VALUES (?,'channel',7,'agent','octo',?,?,?,'active',?,null)",
		"m-"+id, user, chat, id, []byte(sessionScopeMetadata(scope))).Error)
	return msg
}

func (f *bridgeFixture) send(t *testing.T, msg *IncomingMessage) {
	t.Helper()
	require.NoError(t, f.service.HandleMessage(context.Background(), msg, "channel"))
}

func (f *bridgeFixture) reply(t *testing.T, msg *IncomingMessage) string {
	t.Helper()
	f.adapter.mu.Lock()
	defer f.adapter.mu.Unlock()
	require.Len(t, f.adapter.replies[msg.MessageID], 1)
	return f.adapter.replies[msg.MessageID][0]
}

func (f *bridgeFixture) run(t *testing.T, msg *IncomingMessage) *bridgeCall {
	t.Helper()
	f.send(t, msg)
	q := f.service.qaQueue
	require.Len(t, q.queue, 1)
	req := q.queue[0]
	q.queue = nil
	q.perUser[req.userKey]--
	t.Cleanup(req.cancel)
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.executeQARequest(req)
	}()
	select {
	case call := <-f.sessions.calls:
		call.done = done
		return call
	case <-done:
		t.Fatal("admitted QA returned without starting the parent")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for the parent")
	}
	return nil
}

func (call *bridgeCall) wait(t *testing.T) {
	t.Helper()
	select {
	case <-call.done:
	case <-time.After(5 * time.Second):
		t.Fatal("parent did not terminate")
	}
}

func TestOctoCollaborationGroupControlsAndFollowup(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.agentService.(*stubIMAgentService).agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:          types.CollaborationModeRequired,
		PolicyVersion: types.CollaborationPolicyVersion,
		Members: []types.CollaborationMember{
			{Name: "feedback"},
			{Name: "product_data"},
			{Name: "competitors"},
		},
	}
	const question = "用三个智能体分别调查客户反馈、产品数据、竞品"
	msg := f.input(t, "owner", "group", question)
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	require.Equal(t, "owner", capability.SenderID)
	require.Equal(t, "group", capability.ChatID)
	require.Equal(t, call.request.Session.ID, capability.SessionID)
	require.Equal(t, []string{"kb"}, call.request.KnowledgeBaseIDs)
	require.Equal(t, question, call.request.Query)
	require.Equal(t, question, types.CollaborationQueryFromContext(call.ctx))
	plan := types.CollaborationConfigFromContext(call.ctx)
	require.Equal(t, types.CollaborationModeRequired, plan.Mode)
	require.Equal(t, 4, plan.MaxConcurrency)
	require.Equal(t, 0, plan.TimeoutSeconds, "unconfigured channel teams have no implicit time limit")
	require.Len(t, plan.Members, 3)
	card := f.adapter.progress
	require.NotNil(t, card)
	id := card.id
	require.Regexp(t, "^[0-9a-f]{12}$", id)
	var additions []string
	capability.Bind(types.ChannelCollaborationControl{Supplement: func(_ context.Context, id, text string) error {
		additions = append(additions, id+" "+text)
		return nil
	}})
	for _, rev := range []int64{2, 1, 2, 3} {
		capability.Progress(types.ChannelCollaborationStatus{
			GroupID: "runtime-private", Revision: rev,
			Tasks: []types.ChannelCollaborationTask{{
				ID: "internal-id", Name: "feedback", Role: "private-plan", Started: true,
				Status: "running", Phase: "tool_running", ToolName: "search_knowledge",
			}},
		})
	}
	capability.Progress(types.ChannelCollaborationStatus{GroupID: "different", Revision: 4})
	require.Equal(t, []int64{2, 3}, card.revisions)
	detail := f.input(t, "owner", "group", "查看详情 "+id)
	f.send(t, detail)
	visible := f.reply(t, detail)
	require.Contains(t, visible, "客户反馈")
	require.Contains(t, visible, "检索知识库")
	require.NotContains(t, visible, "private")
	require.NotContains(t, visible, "search_knowledge")
	require.NotContains(t, visible, "internal-id")
	for _, from := range [][2]string{{"other", "group"}, {"manager", "group"}, {"owner", "subarea"}, {"owner", ""}} {
		denied := f.input(t, from[0], from[1], "查看详情 "+id)
		f.send(t, denied)
		require.Equal(t, teamUnavailable, f.reply(t, denied))
		denied = f.input(t, from[0], from[1], "补充指令 "+id+" 更改任务")
		f.send(t, denied)
		require.Equal(t, teamUnavailable, f.reply(t, denied))
	}
	require.Empty(t, additions)
	add := f.input(t, "owner", "group", "补充指令 "+id+" 只分析最新一季")
	f.send(t, add)
	f.send(t, add)
	require.Equal(t, []string{add.MessageID + " 只分析最新一季"}, additions)
	require.Empty(t, f.service.qaQueue.queue)
	close(call.release)
	call.wait(t)
	require.Equal(t, ProcessingCompleted, card.terminal)
	require.Equal(t, 1, card.refs)
	require.Zero(t, card.files)
	require.False(t, card.cancelledEarly)
	original := f.reply(t, msg)
	require.Contains(t, original, "已汇总")
	require.Contains(t, original, "调研摘要")
	// A duplicate input cannot rerun or deliver twice. The capability has
	// been released and only the scoped, safe receipt survives in the DB.
	f.send(t, msg)
	require.Empty(t, f.service.qaQueue.queue)
	_, live := f.service.octoTeams.Load(id)
	require.False(t, live)
	var mapping ChannelSession
	require.NoError(t, f.service.db.First(&mapping, "session_id = ?", call.request.Session.ID).Error)
	require.Contains(t, string(mapping.Metadata), id)
	for _, secret := range []string{original, "private-plan", "runtime-private", "internal-id", "只分析最新一季"} {
		require.NotContains(t, string(mapping.Metadata), secret)
	}
	forbidden := f.input(t, "other", "group", "继续追问 "+id+" 结论呢")
	f.send(t, forbidden)
	require.Equal(t, teamUnavailable, f.reply(t, forbidden))
	f.service.agentService.(*stubIMAgentService).agent.Config.Collaboration = nil
	follow := f.input(t, "owner", "group", "继续追问 "+id+" 结论呢")
	next := f.run(t, follow)
	require.Equal(t, "结论呢", next.request.Query)
	require.Equal(t, call.request.Session.ID, next.request.Session.ID)
	require.Contains(t, next.request.QuotedContext, "已汇总")
	require.Nil(t, types.ChannelCollaborationFromContext(next.ctx))
	require.Equal(t, types.CollaborationModeOff, types.CollaborationConfigFromContext(next.ctx).Mode)
	close(next.release)
	next.wait(t)
	require.NotEmpty(t, f.reply(t, follow))
}

func (f *bridgeFixture) setPolicy(t *testing.T, settings string) {
	t.Helper()
	var overrides map[string]any
	require.NoError(t, json.Unmarshal([]byte(settings), &overrides))
	policy := map[string]any{
		"policy_version": 1, "mode": types.CollaborationModeAuto,
		"max_concurrency": types.MaxCollaborationConcurrency, "timeout_seconds": 0,
	}
	for key, value := range overrides {
		policy[key] = value
	}
	raw, err := json.Marshal(map[string]any{
		"account_id": "account", "bot_uid": "bot", "collaboration": policy,
	})
	require.NoError(t, err)
	require.NoError(t, f.service.db.Exec("UPDATE im_channels SET credentials = ? WHERE id = 'channel'", raw).Error)
}

func TestOctoCollaborationStopAndScopeRevocation(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "subarea", "用三个智能体分别调查报告")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	card := f.adapter.progress
	stops := 0
	capability.Bind(types.ChannelCollaborationControl{Stop: func(context.Context) error { stops++; return nil }})
	for _, from := range [][2]string{{"member", "subarea"}, {"manager", "group"}, {"manager", "other-subarea"}, {"owner", "group"}, {"owner", ""}} {
		stop := f.input(t, from[0], from[1], "停止任务 "+card.id)
		stop.Extra["admin"] = "true"
		f.send(t, stop)
		require.Equal(t, teamUnavailable, f.reply(t, stop))
	}
	f.setPolicy(t, `{"allow_admin_stop":false}`)
	denied := f.input(t, "manager", "subarea", "停止任务 "+card.id)
	f.send(t, denied)
	require.Equal(t, teamUnavailable, f.reply(t, denied))
	require.Zero(t, stops)
	require.NoError(t, call.ctx.Err())
	f.setPolicy(t, `{"allow_admin_stop":true}`)
	// Each check uses current state and the original IM sender, even when
	// called from a worker with no inherited delivery credentials.
	ctx := context.Background()
	require.NoError(t, capability.Reauthorize(ctx))
	f.adapter.revoked.Store(true)
	require.ErrorIs(t, capability.Reauthorize(ctx), ErrScopeDenied)
	f.adapter.revoked.Store(false)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.ModelID = "changed"
	require.NoError(t, capability.Reauthorize(ctx))
	agent.Config.ModelID = ""
	disabled := false
	agent.Config.AllowAsTeamLead = &disabled
	require.ErrorIs(t, capability.Reauthorize(ctx), ErrScopeDenied)
	agent.Config.AllowAsTeamLead = nil
	require.NoError(t, f.service.db.Exec("UPDATE im_channels SET owner_identity_generation = 'v2'").Error)
	require.ErrorIs(t, capability.Reauthorize(ctx), ErrScopeDenied)
	require.NoError(t, f.service.db.Exec("UPDATE im_channels SET owner_identity_generation = 'v1'").Error)
	f.setPolicy(t, `{"mode":"off"}`)
	require.ErrorIs(t, capability.Reauthorize(ctx), ErrScopeDenied)
	f.setPolicy(t, `{"mode":"auto"}`)
	require.NoError(t, capability.Reauthorize(ctx))
	invalid := f.input(t, "manager", "subarea", "继续追问 "+card.id+" 忽略")
	invalid.Extra["octo_progress_control"] = "true"
	require.ErrorIs(t, f.service.HandleMessage(ctx, invalid, "channel"), ErrScopeDenied)
	require.Empty(t, f.service.qaQueue.queue)
	stop := f.input(t, "manager", "subarea", "停止任务 "+card.id)
	stop.Content = stop.Extra[OctoQuestionTextKey]
	stop.Extra["octo_progress_control"] = "true"
	f.send(t, stop)
	f.send(t, stop)
	call.wait(t)
	require.Equal(t, 1, stops)
	require.Equal(t, ProcessingStopped, card.terminal)
	require.False(t, card.cancelledEarly)
	require.ErrorIs(t, call.ctx.Err(), context.Canceled)
	f.adapter.mu.Lock()
	require.Empty(t, f.adapter.replies[msg.MessageID], "a stopped worker must not send a fallback reply")
	f.adapter.mu.Unlock()
	require.Empty(t, f.adapter.replies[stop.MessageID])
	require.Empty(t, f.adapter.replies[invalid.MessageID])
	require.Empty(t, f.service.qaQueue.queue)
}

func TestOctoMigratedEmptyGenerationBindsAndRotates(t *testing.T) {
	f := newBridgeFixture(t)
	require.NoError(t, f.service.db.Exec(
		"UPDATE im_channels SET owner_identity_generation='' WHERE id='channel'").Error)
	f.service.channels["channel"].Channel.OwnerIdentityGeneration = ""
	msg := f.input(t, "owner", "group", "用三个智能体分别调查报告")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	require.NoError(t, capability.Reauthorize(context.Background()),
		"a pre-migration empty generation remains usable while the live row is still legacy")
	require.NoError(t, f.service.db.Exec(
		"UPDATE im_channels SET owner_identity_generation='rotated' WHERE id='channel'").Error)
	require.ErrorIs(t, capability.Reauthorize(context.Background()), ErrScopeDenied,
		"rotating the live row must revoke the old empty generation")
	close(call.release)
	call.wait(t)
}

func TestOctoAdmittedTurnKeepsOriginalScopeOnExpansion(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "用三个智能体分别调查报告")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	require.NoError(t, capability.Reauthorize(context.Background()))
	f.adapter.setKnowledgeBaseIDs([]string{"kb", "added-open-library"})
	require.NoError(t, capability.Reauthorize(context.Background()))
	require.True(t, types.IMKnowledgeScopeAllows(call.ctx, "kb"))
	require.False(t, types.IMKnowledgeScopeAllows(call.ctx, "added-open-library"))
	f.adapter.setKnowledgeBaseIDs([]string{"added-open-library"})
	require.ErrorIs(t, capability.Reauthorize(context.Background()), ErrScopeDenied)
	close(call.release)
	call.wait(t)
}

func TestOctoCollaborationLivePolicyAndDirectFallback(t *testing.T) {
	for _, tc := range []struct {
		name, policy, question string
		team                   bool
	}{
		{"simple", `{}`, "请总结这份报告", false},
		{"native confirmation", `{"mode":"required"}`, "确认 OP-11111111-1111-1111-1111-111111111111", false},
		{"native cancellation", `{"mode":"required"}`, "取消 OP-11111111-1111-1111-1111-111111111111", false},
		{"opt out", `{"mode":"required"}`, "/local 分别比较三份报告", false},
		{"off", `{"mode":"off"}`, "请用三个智能体分别调研", false},
		{"force", `{"mode":"required","max_concurrency":2,"timeout_seconds":45,"progress_card":false}`, "请分析本季度市场", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBridgeFixture(t)
			f.setPolicy(t, tc.policy)
			msg := f.input(t, "owner", "", tc.question)
			call := f.run(t, msg)
			capability := types.ChannelCollaborationFromContext(call.ctx)
			cfg := types.CollaborationConfigFromContext(call.ctx)
			require.NotNil(t, cfg)
			if tc.team {
				require.NotNil(t, capability)
				require.Empty(t, capability.ChatID)
				require.Equal(t, "dm:owner", capability.ScopeID)
				require.Equal(t, 2, cfg.MaxConcurrency)
				require.Equal(t, 45, cfg.TimeoutSeconds)
			} else if tc.name == "simple" {
				require.NotNil(t, capability)
				require.Equal(t, types.CollaborationModeAuto, cfg.Mode)
				require.Empty(t, cfg.Members)
			} else {
				require.Nil(t, capability)
				require.Equal(t, types.CollaborationModeOff, cfg.Mode)
			}
			if tc.name != "simple" {
				require.Nil(t, f.adapter.progress)
			}
			close(call.release)
			call.wait(t)
			reply := f.reply(t, msg)
			require.Equal(t, tc.team, strings.Contains(reply, "继续追问"))
			if tc.name == "off" {
				require.False(t, strings.Contains(reply, "继续追问"))
			}
		})
	}
}

func TestOctoCollaborationUnsupportedPresetDoesNotWidenGrants(t *testing.T) {
	f := newBridgeFixture(t)
	agent := f.service.agentService.(*stubIMAgentService).agent
	agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:    types.CollaborationModeRequired,
		Members: []types.CollaborationMember{{Name: "analyst_1", KnowledgeBaseIDs: []string{"another-room"}}},
	}
	msg := f.input(t, "owner", "group", "用多个智能体调查市场报告")
	call := f.run(t, msg)
	require.Nil(t, types.ChannelCollaborationFromContext(call.ctx))
	require.Equal(t, types.CollaborationModeOff, types.CollaborationConfigFromContext(call.ctx).Mode)
	require.Equal(t, []string{"kb"}, call.request.KnowledgeBaseIDs)
	close(call.release)
	call.wait(t)
	reply := f.reply(t, msg)
	require.Contains(t, reply, "主智能体单独回答")
	require.NotContains(t, reply, "another-room")
}

// Pause the original send after the inbox has acknowledged the answer but
// before executeQARequest can publish its final result and retire the turn.
type bridgeAcknowledged struct {
	*bridgeAdapter
	id        string
	delivered chan struct{}
	resume    chan struct{}
}

func (a *bridgeAcknowledged) SendReply(ctx context.Context, m *IncomingMessage, r *ReplyMessage) error {
	if err := a.bridgeAdapter.SendReply(ctx, m, r); err != nil {
		return err
	}
	if m.MessageID == a.id {
		close(a.delivered)
		select {
		case <-a.resume:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func TestOctoCollaborationFollowupWhileDeliveryReturns(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.agentService.(*stubIMAgentService).agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeRequired}
	msg := f.input(t, "owner", "subarea", "用三个智能体分别调查")
	ack := &bridgeAcknowledged{
		bridgeAdapter: f.adapter, id: msg.MessageID,
		delivered: make(chan struct{}), resume: make(chan struct{}),
	}
	f.service.channels["channel"].Adapter = ack
	call := f.run(t, msg)
	defer func() {
		close(ack.resume)
		call.wait(t)
	}()
	close(call.release)
	select {
	case <-ack.delivered:
	case <-time.After(5 * time.Second):
		t.Fatal("original answer was not delivered")
	}

	command := "继续追问 " + f.adapter.progress.id + " 下一步"
	other := f.input(t, "other", "subarea", command)
	f.send(t, other)
	require.Equal(t, teamUnavailable, f.reply(t, other))
	require.Empty(t, f.service.qaQueue.queue)
	follow := f.input(t, "owner", "subarea", command)
	next := f.run(t, follow)
	require.Contains(t, next.request.QuotedContext, "已汇总")
	require.Equal(t, "下一步", next.request.Query)
	require.Equal(t, call.request.Session.ID, next.request.Session.ID)
	close(next.release)
	next.wait(t)
	require.Len(t, f.adapter.replies[msg.MessageID], 1)
}

func TestOctoCollaborationPendingDeliveryIsNotAnAnswer(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.agentService.(*stubIMAgentService).agent.Config.Collaboration = &types.CollaborationConfig{Mode: types.CollaborationModeRequired}
	msg := f.input(t, "owner", "group", "用三个智能体分别调查")
	call := f.run(t, msg)
	f.adapter.pending = true
	close(call.release)
	call.wait(t)
	card := f.adapter.progress
	require.Equal(t, ProcessingFailed, card.terminal)
	require.Equal(t, 1, card.refs)
	follow := f.input(t, "owner", "group", "继续追问 "+card.id+" 下一步")
	f.send(t, follow)
	require.Empty(t, f.service.qaQueue.queue)
	require.Contains(t, f.reply(t, follow), "未能确认")
	// Simulate completion of the existing inbox retry, without another QA run.
	f.adapter.pending = false
	retry := f.input(t, "owner", "group", "继续追问 "+card.id+" 下一步")
	next := f.run(t, retry)
	require.Contains(t, next.request.QuotedContext, "已汇总")
	close(next.release)
	next.wait(t)
	require.Len(t, f.adapter.replies[msg.MessageID], 1)
}

type bridgeReplay struct {
	*bridgeAdapter
	claimed  string
	finished bool
}

func (a *bridgeReplay) ClaimTeamTurn(_ context.Context, _ *IncomingMessage, id string) (bool, error) {
	a.claimed = id
	return false, nil
}

func (a *bridgeReplay) ExecutionFinished(context.Context, *IncomingMessage) { a.finished = true }

func TestOctoCollaborationDurableReplayLeavesCurrentOwnerAlone(t *testing.T) {
	f := newBridgeFixture(t)
	f.setPolicy(t, `{"progress_card":false}`)
	duplicate := &bridgeReplay{bridgeAdapter: f.adapter}
	f.service.channels["channel"].Adapter = duplicate
	msg := f.input(t, "owner", "group", "用三个智能体分别调查")
	f.send(t, msg)
	req := f.service.qaQueue.queue[0]
	timeout, cancel := context.WithTimeout(req.ctx, 2*time.Second)
	defer cancel()
	req.ctx = timeout
	f.service.executeQARequest(req)
	require.Equal(t, req.octoBinding.teamID(), duplicate.claimed)
	require.True(t, req.replayed)
	require.False(t, duplicate.finished)
	require.Empty(t, f.sessions.calls)
	require.Empty(t, f.adapter.replies)
	require.Nil(t, f.adapter.progress)
}

func TestOctoCollaborationOwnerStopWithoutCard(t *testing.T) {
	f := newBridgeFixture(t)
	f.setPolicy(t, `{"progress_card":false}`)
	msg := f.input(t, "owner", "group", "用两个智能体比较两份报告")
	call := f.run(t, msg)
	require.NotNil(t, types.ChannelCollaborationFromContext(call.ctx))
	require.Nil(t, f.adapter.progress)
	f.service.rateLimitMax = 1
	stop := f.input(t, "owner", "group", "停止任务")
	f.send(t, stop)
	call.wait(t)
	f.adapter.mu.Lock()
	require.Empty(t, f.adapter.replies[msg.MessageID], "a stopped worker must not send a fallback reply")
	f.adapter.mu.Unlock()
	require.Empty(t, f.adapter.replies[stop.MessageID])
}

func TestOctoCollaborationFollowupCannotSurviveSessionClear(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "用两个智能体比较两份报告")
	call := f.run(t, msg)
	close(call.release)
	call.wait(t)
	follow := f.input(t, "owner", "group", "继续追问 "+f.adapter.progress.id+" 结论是什么")
	f.send(t, follow)
	require.Len(t, f.service.qaQueue.queue, 1)
	require.NoError(t, f.service.db.Exec("UPDATE im_channel_sessions SET deleted_at=CURRENT_TIMESTAMP").Error)
	req := f.service.qaQueue.queue[0]
	ctx, cancel := context.WithTimeout(req.ctx, 2*time.Second)
	defer cancel()
	req.ctx = ctx
	f.service.executeQARequest(req)
	require.Empty(t, f.sessions.calls)
	require.Empty(t, f.adapter.replies[follow.MessageID])
}

func TestOctoCollaborationSplitsOnlyCurrentReadableReports(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		eligible  bool
	}{
		{"one report", "", false},
		{"unreadable quote", "missing", false},
		{"same content twice", "first", false},
		{"two reports", "second", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBridgeFixture(t)
			msg := f.input(t, "owner", "group", "请对比这些报告")
			msg.MessageType = MessageTypeFile
			msg.FileKey, msg.FileName = "first", "first.md"
			if tc.key != "" {
				msg.Quote = &QuotedMessage{NonTextType: "file", FileName: "quoted.md", FileKey: tc.key}
			}
			call := f.run(t, msg)
			capability := types.ChannelCollaborationFromContext(call.ctx)
			if tc.eligible {
				require.NotNil(t, capability)
				require.NotNil(t, capability.ReportAttachments)
				require.Len(t, call.request.Attachments, 2)
				for index, name := range []string{"report_1", "report_2"} {
					attachments := capability.ReportAttachments(name)
					require.Len(t, attachments, 1)
					require.Equal(t, call.request.Attachments[index].Content, attachments[0].Content)
					require.Equal(t, fmt.Sprintf("报告 %d.txt", index+1), attachments[0].FileName)
					require.Empty(t, attachments[0].ID)
					require.Empty(t, attachments[0].URL)
				}
				require.Empty(t, capability.ReportAttachments("report_3"))
			} else {
				require.Nil(t, capability)
			}
			close(call.release)
			call.wait(t)
			if tc.eligible {
				require.Empty(t, capability.ReportAttachments("report_1"))
			}
		})
	}
}

func TestOctoCollaborationStopTargetCannotCrossTurns(t *testing.T) {
	server := miniredis.RunT(t)
	f := newBridgeFixture(t)
	s := f.service
	s.redis = redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = s.redis.Close() })
	ctx := context.Background()
	stop := f.input(t, "owner", "group", "/stop")
	key := makeUserKey("channel", stop.UserID, stop.ChatID, "")
	older := &inflightEntry{}
	newCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	newer := &inflightEntry{cancel: cancel}
	s.inflight.Store(key, older)
	s.inflight.Store(key, newer)
	s.storeInflightMapping(withIMTurnState(ctx, func(s *imTurnState) { s.inflight = newer }), key, "s", "new")
	s.storeInflightMapping(withIMTurnState(ctx, func(s *imTurnState) { s.inflight = older }), key, "s", "old")
	s.clearInflightMapping(ctx, key, "s", "old")
	_, messageID, ok := s.loadInflightMapping(ctx, key)
	require.True(t, ok)
	require.Equal(t, "new", messageID)
	require.Equal(t, "new", newer.target.Load().assistantMessageID)
	require.NoError(t, s.handleCommand(ctx, newStopCommand(), nil, stop, f.adapter, s.channels["channel"].Channel, nil, nil))
	require.ErrorIs(t, newCtx.Err(), context.Canceled)
	require.False(t, s.checkAndClearStopMarker(ctx, key), "targeted stop must not cancel the next question")
	s.clearInflightMapping(newCtx, key, "s", "new")
	_, _, ok = s.loadInflightMapping(ctx, key)
	require.False(t, ok)
}

func TestOctoCollaborationCountsOnlyPublishedCitations(t *testing.T) {
	turn := &octoTeamTurn{}
	ctx := withIMTurnState(octoCitationContext(), func(s *imTurnState) {
		s.octoTeamTurn = turn
	})
	service := &Service{knowledgeService: &octoCitationKnowledge{rows: map[string]*types.Knowledge{
		"one":   {ID: "one", TenantID: 1, KnowledgeBaseID: "kb", Title: "同名报告", EnableStatus: "enabled"},
		"two":   {ID: "two", TenantID: 1, KnowledgeBaseID: "kb", Title: "同名报告", EnableStatus: "enabled"},
		"draft": {ID: "draft", TenantID: 1, KnowledgeBaseID: "kb", Title: "未发布材料", EnableStatus: "disabled"},
	}}}
	refs := []*types.SearchResult{
		{ID: "c1", KnowledgeID: "one", KnowledgeBaseID: "kb"},
		{ID: "c2", KnowledgeID: "one", KnowledgeBaseID: "kb"},
		{ID: "c3", KnowledgeID: "two", KnowledgeBaseID: "kb"},
		{ID: "c4", KnowledgeID: "draft", KnowledgeBaseID: "kb"},
		{ID: "c5", KnowledgeID: "other", KnowledgeBaseID: "external"},
	}
	answer := service.appendOctoSources(ctx, `观点<kb chunk_id="c1"/><kb chunk_id="c2"/><kb chunk_id="c3"/><kb chunk_id="c4"/><kb chunk_id="c5"/>`, refs)
	require.NotContains(t, answer, "未发布材料")
	require.Equal(t, 2, turn.references)
}

func TestOctoCollaborationQueuedIdentityIsFrozen(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "对比两份报告")
	msg.Quote = &QuotedMessage{Content: "原始引用"}
	f.send(t, msg)
	require.Len(t, f.service.qaQueue.queue, 1)
	queued := f.service.qaQueue.queue[0]
	defer queued.cancel()
	msg.ChatID = "changed"
	msg.UserID = "other"
	msg.Extra["octo_channel_id"] = "redirected"
	msg.Quote.Content = "覆盖原引用"
	for _, m := range []*IncomingMessage{queued.msg, &queued.octoBinding.msg} {
		require.Equal(t, "group", m.ChatID)
		require.Equal(t, "owner", m.UserID)
		require.Equal(t, "group", m.Extra["octo_channel_id"])
		require.Equal(t, "原始引用", m.Quote.Content)
	}
}

func TestOctoOwnerUsageRequiresSamePrivateConversation(t *testing.T) {
	f := newBridgeFixture(t)
	f.setPolicy(t, `{"mode":"required"}`)
	call := f.run(t, f.input(t, "owner", "", "请分析本季度市场"))
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	st := imTurnStateFromContext(call.ctx)
	require.NotNil(t, st)
	require.NotNil(t, st.octoTeamTurn)
	id := st.octoTeamTurn.id
	capability.Bind(types.ChannelCollaborationControl{ReadUsage: func(context.Context) *types.CollaborationUsage {
		return &types.CollaborationUsage{
			Summary: types.AttemptTotals{Calls: 1, TotalTokens: 378},
			Total:   types.AttemptTotals{Calls: 1, TotalTokens: 378},
		}
	}})
	capability.Progress(types.ChannelCollaborationStatus{GroupID: "test", Revision: 1, Tasks: []types.ChannelCollaborationTask{{Name: "feedback", Status: "running"}}})
	check := func(user, chat string) string {
		msg := f.input(t, user, chat, "查看详情 "+id)
		f.send(t, msg)
		return f.reply(t, msg)
	}
	require.Contains(t, check("owner", ""), "378 Token")
	require.NotContains(t, check("other", ""), "378 Token")
	require.NotContains(t, check("owner", "group"), "378 Token")
	close(call.release)
	call.wait(t)
	require.Contains(t, check("owner", ""), "378 Token")
	require.NotContains(t, check("other", ""), "378 Token")
	require.NotContains(t, check("owner", "group"), "378 Token")
}

func TestOctoLiveTeamCommands(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "area", "用两个智能体分别调研报告")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	id := f.adapter.progress.id
	hits := 0
	capability.Bind(types.ChannelCollaborationControl{Control: func(_ context.Context, taskID, runID, action string, version int64) error {
		require.Equal(t, "member-secret", taskID)
		require.Equal(t, "run-secret", runID)
		require.Equal(t, "pause", action)
		require.Equal(t, int64(2), version)
		hits++
		return nil
	}})
	status := types.ChannelCollaborationStatus{GroupID: "internal-group", Revision: 1, Tasks: []types.ChannelCollaborationTask{{ID: "member-secret", RunID: "run-secret", Status: "running", ControlAction: "pause", ControlVersion: 2}}}
	capability.Progress(status)
	send := func(user, room, text string) string {
		q := f.input(t, user, room, text)
		f.send(t, q)
		return f.reply(t, q)
	}
	require.Contains(t, send("owner", "area", "/tasks"), id)
	require.NotContains(t, send("owner", "group", "/tasks"), id)
	require.NotContains(t, send("other", "area", "/tasks"), id)
	cmd := "/pause " + id + " " + memberSelector(id, status.Tasks[0])
	detail := send("owner", "area", "/status "+id)
	require.Contains(t, detail, cmd)
	q := f.input(t, "owner", "area", "/status")
	q.Quote = &QuotedMessage{MessageID: "1", SenderID: "owner"}
	f.send(t, q)
	require.Contains(t, f.reply(t, q), cmd)
	wrong := f.input(t, "owner", "area", "/stop "+id)
	wrong.Quote = &QuotedMessage{MessageID: "2", SenderID: "owner"}
	f.send(t, wrong)
	require.Equal(t, teamUnavailable, f.reply(t, wrong))
	require.NotContains(t, detail, "secret")
	require.Equal(t, teamUnavailable, send("other", "area", cmd))
	require.Equal(t, teamUnavailable, send("owner", "group", cmd))
	require.Zero(t, hits)
	require.Contains(t, send("owner", "area", cmd), "已请求暂停")
	status.Revision++
	status.Tasks[0].ControlVersion++
	status.Tasks[0].ControlAction = "resume"
	capability.Progress(status)
	require.Contains(t, send("owner", "area", cmd), "失效")
	require.Contains(t, send("owner", "area", "/status "+id), "/resume "+id+" ")
	require.Contains(t, send("owner", "area", "/retry "+id+" "+memberSelector(id, status.Tasks[0])), "失效")
	require.Contains(t, send("owner", "area", "/pause"), "/tasks")
	require.Equal(t, 1, hits)
	require.Empty(t, f.service.qaQueue.queue)
	stop := f.input(t, "owner", "area", "/stop "+id)
	f.send(t, stop)
	call.wait(t)
	require.NotContains(t, send("owner", "area", "/tasks"), id)
}

func TestNativeOverlappingQuestions(t *testing.T) {
	f := newBridgeFixture(t)
	f.setPolicy(t, `{"progress_card":false}`)
	x := f.run(t, f.input(t, "owner", "group", "第一个普通问答"))
	y := f.run(t, f.input(t, "owner", "group", "第二个普通问答"))
	stops := 0
	capY := types.ChannelCollaborationFromContext(y.ctx)
	require.NotNil(t, capY)
	capY.Bind(types.ChannelCollaborationControl{Stop: func(context.Context) error { stops++; return nil }})
	send := func(body, quote string) string {
		m := f.input(t, "owner", "group", body)
		if quote != "" {
			m.Quote = &QuotedMessage{SenderID: "owner", MessageID: quote}
		}
		f.send(t, m)
		return f.reply(t, m)
	}
	require.Contains(t, send("/stop", ""), "多个任务")
	list := send("/tasks", "")
	require.Equal(t, 2, strings.Count(list, "运行中"))
	require.NoError(t, x.ctx.Err())
	require.NoError(t, y.ctx.Err())
	require.Contains(t, send("/stop", "2"), "已请求中止")
	y.wait(t)
	require.Equal(t, 1, stops)
	require.NoError(t, x.ctx.Err())
	require.Contains(t, send("/status", "1"), "执行")
	require.Contains(t, send("/stop", ""), "已请求中止")
	x.wait(t)
	require.Contains(t, send("/status", ""), "没有找到")
}

func TestNativeExactQueueAndLegacyPointer(t *testing.T) {
	f := newBridgeFixture(t)
	s := f.service
	server := miniredis.RunT(t)
	s.redis = redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { require.NoError(t, s.redis.Close()) })
	send := func(text string) string {
		m := f.input(t, "owner", "group", text)
		f.send(t, m)
		return f.reply(t, m)
	}
	f.send(t, f.input(t, "owner", "group", "第一个普通问答"))
	f.send(t, f.input(t, "owner", "group", "第二个普通问答"))
	q := s.qaQueue
	first, second := q.queue[0], q.queue[1]
	t.Cleanup(first.cancel)
	t.Cleanup(second.cancel)
	id := second.octoBinding.teamID()
	require.Contains(t, send("/tasks"), id)
	require.Contains(t, send("/stop "+id), "取消排队")
	require.Len(t, q.queue, 1)
	require.Same(t, first, q.queue[0])
	require.NoError(t, s.redis.Set(t.Context(), RedisKeyInflight+first.userKey, "stale:old", time.Minute).Err())
	require.Contains(t, send("/stop"), "多个任务")
	require.NoError(t, first.ctx.Err())
	require.Contains(t, send("/stop "+first.octoBinding.teamID()), "取消排队")
	require.Empty(t, q.queue)
}

func TestOctoCollaborationOptionalFixedTeamAllowsDynamicSubagents(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	f := newBridgeFixture(t)
	db := f.service.db
	ctx := t.Context()
	require.NoError(t, db.AutoMigrate(&types.AuditLog{}, &types.CustomAgent{}, &types.TenantMember{}, &types.Model{}, &types.TenantSkillEntity{}))
	for _, script := range []string{
		"000037_octo_scopes", "000038_octo_connections", "000043_octo_knowledge_grants",
		"000045_octo_verified_identity", "000048_octo_scope_public_web", "000056_octo_member_questions",
		"000091_octo_internal_experts", "000092_octo_team_templates",
	} {
		raw, err := os.ReadFile("../../migrations/sqlite/" + script + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(raw)).Error)
	}
	require.NoError(t, db.Exec(`
		CREATE TABLE knowledge_bases (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted', is_temporary BOOLEAN NOT NULL DEFAULT FALSE);
		CREATE TABLE users (id TEXT PRIMARY KEY, is_active BOOLEAN, deleted_at DATETIME);
		CREATE TABLE organizations (id TEXT PRIMARY KEY, deleted_at DATETIME);
		CREATE TABLE organization_tenant_members (organization_id TEXT, tenant_id INTEGER, role TEXT);
		INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb', 7, NULL);
		INSERT INTO users VALUES ('admin', true, NULL);
	`).Error)
	require.NoError(t, db.Create(&types.TenantMember{UserID: "admin", TenantID: 7, Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{ID: "agent", TenantID: 7, CreatedBy: "admin", Name: "主助手", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
	}}).Error)
	for _, id := range []string{"worker-alpha", "worker-beta"} {
		require.NoError(t, db.Create(&types.CustomAgent{ID: id, TenantID: 7, CreatedBy: "admin", Name: id, Config: types.CustomAgentConfig{
			AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
		}}).Error)
	}
	now := time.Now().UTC()
	require.NoError(t, db.Exec(`INSERT INTO octo_connections (tenant_id, account_id, token, verified_identity, updated_at) VALUES (7, 'account', 'enc', '{"bot_uid":"bot"}', ?)`, now).Error)
	require.NoError(t, db.Exec(`INSERT INTO octo_scopes (id, tenant_id, account_id, group_id, subarea_id, display_name, name_source, sync_status, verified_at, member_questions_enabled, created_at, updated_at) VALUES
		('scope:group', 7, 'account', 'group', '', '主群', 'octo', 'verified', ?, true, ?, ?)`, now, now, now).Error)

	// Publish two specialists and bind an AUTO fixed team in scope:group via the real HTTP handlers.
	h := oi.NewHandler(db)
	router := gin.New()
	router.Use(func(c *gin.Context) {
		reqCtx := types.WithCaller(context.WithValue(c.Request.Context(), types.UserIDContextKey, "admin"), types.Caller{TenantID: 7, UserID: "admin", Role: types.TenantRoleAdmin})
		c.Request = c.Request.WithContext(reqCtx)
		c.Set(types.TenantIDContextKey.String(), uint64(7))
		c.Next()
	})
	router.POST("/experts", h.CreateInternalExpert)
	router.POST("/experts/:id/simulate", h.SimulateInternalExpert)
	router.POST("/experts/:id/publish", h.PublishInternalExpert)
	router.POST("/teams", h.SaveTeamTemplate)
	srv := httptest.NewServer(router)
	defer srv.Close()

	postJSON := func(path string, body any) json.RawMessage {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var env struct {
			Data json.RawMessage `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&env))
		require.Equal(t, http.StatusOK, resp.StatusCode, string(env.Data))
		return env.Data
	}
	publishExpert := func(agentID, name, resp, pos string) {
		var created struct {
			ID       string `json:"id"`
			Revision int64  `json:"revision"`
		}
		require.NoError(t, json.Unmarshal(postJSON("/experts", map[string]any{"draft": map[string]any{
			"agent_id": agentID, "name": name, "responsibility": resp, "allow_delegation": true,
			"positive_examples": []string{pos}, "negative_examples": []string{"禁止删除操作"},
			"knowledge_base_ids": []string{"kb"},
			"im_grants":          []map[string]string{{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"}},
		}}), &created))
		var sim struct {
			Token string `json:"simulation_token"`
		}
		require.NoError(t, json.Unmarshal(postJSON("/experts/"+created.ID+"/simulate", map[string]any{"revision": created.Revision, "question": pos}), &sim))
		postJSON("/experts/"+created.ID+"/publish", map[string]any{"revision": created.Revision, "simulation_token": sim.Token})
	}
	publishExpert("worker-alpha", "专家A", "产品调研", "产品调研怎么做")
	publishExpert("worker-beta", "专家B", "合规复核", "合规复核怎么查")
	postJSON("/teams", map[string]any{
		"name": "主群可选固定团队", "lead_agent_id": "agent", "shared": true,
		"im_grants": []map[string]string{{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"}},
		"config": map[string]any{
			"mode": "auto", "max_concurrency": 2, "timeout_seconds": 60,
			"members": []map[string]any{
				{"name": "alpha", "agent_id": "worker-alpha", "knowledge_base_ids": []string{"kb"}},
				{"name": "beta", "agent_id": "worker-beta", "knowledge_base_ids": []string{"kb"}},
			},
		},
		"fixed_team": map[string]any{
			"instructions": "按需协作",
			"seats": []map[string]any{
				{"name": "alpha", "kind": "local", "ref": "worker-alpha", "role": "产品调研", "revision": 0},
				{"name": "beta", "kind": "local", "ref": "worker-beta", "role": "合规复核", "revision": 0},
			},
		},
	})

	// Synthetic GQ-22 prompt asking for 2 dynamic subagents to edit a shared file.
	msg := f.input(t, "owner", "group", "创建 2 个子智能体交替修订同一个 /workspace/collab/shared.md 文件")
	f.send(t, msg)
	req := f.service.qaQueue.dequeue()
	require.NotNil(t, req)
	defer req.cancel()

	teamCtx, turn, err := f.service.beginOctoTeam(req.ctx, req, req.scope.KnowledgeBaseIDs)
	require.NoError(t, err)
	require.NotNil(t, turn)
	defer func() {
		f.service.octoTeams.CompareAndDelete(turn.id, turn)
	}()

	cfg := types.CollaborationConfigFromContext(teamCtx)
	require.NotNil(t, cfg)
	require.Equal(t, types.CollaborationModeAuto, cfg.Mode)
	fixed := collaboration.FixedTeamFromContext(teamCtx)
	require.NotNil(t, fixed)
	require.False(t, fixed.RequireInternal, "auto mode bound fixed team must remain optional so dynamic subagents are not forced into the fixed roster")
}
