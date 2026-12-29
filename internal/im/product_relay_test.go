package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

// Use normal message admission, queued reauthorization and the native stop
// command. The product service, retrieval and network are isolated fakes.
type relayBridgeAdapter struct {
	*bridgeAdapter
	discover func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error)
	dispatch func(context.Context, ProductDispatchRequest) (bool, error)
	fixed    func(context.Context, ProductFixedSeatRequest) (bool, error)
	recover  func(context.Context, ProductRecoverRequest) (bool, string, error)
	cards    int
	status   []string
}

func (a *relayBridgeAdapter) DiscoverCapabilities(ctx context.Context, req ProductDiscoverRequest) (ProductDiscoveryResult, error) {
	if a.discover != nil {
		return a.discover(ctx, req)
	}
	return ProductDiscoveryResult{}, nil
}

func (a *relayBridgeAdapter) DispatchAssignments(ctx context.Context, req ProductDispatchRequest) (bool, error) {
	if a.dispatch != nil {
		return a.dispatch(ctx, req)
	}
	return false, nil
}

func (a *relayBridgeAdapter) DispatchFixedSeat(ctx context.Context, req ProductFixedSeatRequest) (bool, error) {
	if a.fixed != nil {
		return a.fixed(ctx, req)
	}
	return false, nil
}

func (a *relayBridgeAdapter) RecoverPendingTurn(ctx context.Context, req ProductRecoverRequest) (bool, string, error) {
	if a.recover != nil {
		return a.recover(ctx, req)
	}
	return false, "", nil
}

type relayBridgeCard struct {
	*bridgeCard
	owner *relayBridgeAdapter
}

func (p *relayBridgeCard) Report(stage string) { p.owner.status = append(p.owner.status, stage) }
func (a *relayBridgeAdapter) StartProcessingProgress(ctx context.Context, msg *IncomingMessage) ProcessingProgress {
	a.cards++
	a.progress = &bridgeCard{id: msg.MessageID, ctx: ctx}
	return &relayBridgeCard{a.progress, a}
}

func relayFixture(t *testing.T) (*bridgeFixture, *relayBridgeAdapter) {
	t.Helper()
	f := newBridgeFixture(t)
	a := &relayBridgeAdapter{bridgeAdapter: f.adapter}
	f.service.channels["channel"].Adapter = a
	return f, a
}

func relayDispatch(t *testing.T, f *bridgeFixture, msg *IncomingMessage) {
	t.Helper()
	f.send(t, msg)
	q := f.service.qaQueue
	require.Len(t, q.queue, 1)
	req := q.queue[0]
	q.queue = nil
	q.perUser[req.userKey]--
	defer req.cancel()
	f.service.executeQARequest(req)
	require.Empty(t, f.sessions.calls)
}

func relayRecoverDispatch(t *testing.T, f *bridgeFixture, msg *IncomingMessage) (string, bool) {
	t.Helper()
	f.send(t, msg)
	q := f.service.qaQueue
	require.Len(t, q.queue, 1)
	req := q.queue[0]
	q.queue = nil
	q.perUser[req.userKey]--
	defer req.cancel()
	ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
		s.resumingTeam = func(context.Context) error { return nil }
	})
	return f.service.recoverProductRelay(ctx, req)
}

func TestOctoProductRelayOriginAndReceipt(t *testing.T) {
	for _, tc := range []string{"success", "unknown", "revoked", "disabled-card"} {
		t.Run(tc, func(t *testing.T) {
			f, a := relayFixture(t)
			if tc == "disabled-card" {
				f.setPolicy(t, `{"progress_card":false}`)
			}
			msg := f.input(t, "owner", "subarea", "Example 如何设置")
			called := false
			var expired ProductRecoverRequest
			a.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
				called = true
				expired = in
				require.Equal(t, "scope:subarea", in.ScopeID)
				require.Equal(t, "s-owner-subarea", in.SessionID)
				require.Equal(t, "agent", in.AgentID)
				channelCapability := types.ChannelCollaborationFromContext(ctx)
				require.NotNil(t, channelCapability)
				require.Equal(t, "owner", channelCapability.SenderID)
				require.NoError(t, channelCapability.Reauthorize(context.Background()))
				in.Progress()
				in.Progress()
				channelCapability.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "private", Status: "succeeded"}}})
				in.Message.MessageID = "foreign"
				in.Message.UserID = "other"
				in.Message.Extra["octo_channel_id"] = "elsewhere"
				if tc == "revoked" {
					a.revoked.Store(true)
				}
				a.pending = tc == "unknown"
				err := in.Reply(ctx, "Answer")
				require.ErrorIs(t, in.Reply(ctx, "again"), ErrScopeDenied)
				if tc == "revoked" || tc == "unknown" {
					require.Error(t, err)
				} else {
					require.NoError(t, err)
				}
				return false, "Answer", err // claiming the reply is itself terminal
			}
			_, handled := relayRecoverDispatch(t, f, msg)
			require.True(t, handled)
			require.True(t, called)
			require.ErrorIs(t, expired.Recheck(context.Background()), ErrScopeDenied)
			require.Empty(t, a.replies["foreign"])
			if tc == "revoked" {
				require.Empty(t, a.replies)
			} else {
				require.Equal(t, "Answer", f.reply(t, msg))
			}
			if tc == "disabled-card" {
				require.Zero(t, a.cards)
				return
			}
			require.Equal(t, 1, a.cards)
			require.Equal(t, msg.MessageID, a.progress.id)
			require.Equal(t, []string{"relay", "relay", "answer"}, a.status)
			if tc == "success" {
				require.Equal(t, ProcessingCompleted, a.progress.terminal)
			} else {
				require.Equal(t, ProcessingFailed, a.progress.terminal)
			}
		})
	}
}

func TestOctoProductRelayDeclineAndBypass(t *testing.T) {
	for _, tc := range []string{"unconfigured", "private", "confirmation", "bot", "save_only"} {
		t.Run(tc, func(t *testing.T) {
			f, a := relayFixture(t)
			called := false
			a.discover = func(_ context.Context, _ ProductDiscoverRequest) (ProductDiscoveryResult, error) {
				called = true
				return ProductDiscoveryResult{}, nil
			}
			user, room, text := "owner", "group", "ordinary"
			switch tc {
			case "private":
				room = ""
			case "confirmation":
				text = "确认 OP-11111111-1111-1111-1111-111111111111"
			case "save_only":
				text = "创建三个测试文件，先不要发我，好了告诉我"
			case "bot":
				user = "other_bot"
			}
			msg := f.input(t, user, room, text)
			call := f.run(t, msg)
			close(call.release)
			call.wait(t)
			require.Equal(t, tc == "unconfigured", called)
			require.NotEmpty(t, f.reply(t, msg))
			require.Equal(t, 1, a.cards)
		})
	}
}

func TestOctoProductRelayStop(t *testing.T) {
	f, a := relayFixture(t)
	f.service.cmdRegistry.Register(newStopCommand())
	original := f.input(t, "owner", "group", "Example")
	started := make(chan struct{})
	done := make(chan error, 1)
	a.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
		in.Progress()
		close(started)
		<-ctx.Done()
		return true, "", in.Reply(ctx, "late")
	}
	f.send(t, original)
	q := f.service.qaQueue
	req := q.queue[0]
	q.queue = nil
	q.perUser[req.userKey]--
	defer req.cancel()
	go func() {
		entry := &inflightEntry{
			cancel:    req.cancel,
			sessionID: req.session.ID,
			native: &nativeRun{
				owner:     req.octoBinding.ownerDigest(),
				id:        req.octoBinding.teamID(),
				tenantID:  req.octoBinding.tenantID,
				channelID: req.octoBinding.channelID,
			},
		}
		f.service.inflight.Store(*entry.native, entry)
		defer f.service.inflight.CompareAndDelete(*entry.native, entry)
		ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
			s.inflight = entry
			s.resumingTeam = func(context.Context) error { return nil }
		})
		f.service.recoverProductRelay(ctx, req)
		done <- req.ctx.Err()
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("relay not started")
	}
	stop := f.input(t, "owner", "group", "/stop")
	stop.Content = "/stop"
	f.send(t, stop)
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("stop ignored")
	}
	require.Empty(t, a.replies[original.MessageID])
	require.Equal(t, ProcessingStopped, a.progress.terminal)
	require.False(t, a.progress.cancelledEarly)
	require.Empty(t, f.sessions.calls)
}

type readOnlyRelaySearch struct {
	*bridgeSessions
	hit *types.SearchResult
}

func (s *readOnlyRelaySearch) SearchKnowledge(ctx context.Context, kbs, ids []string, tags []types.TagScope, q string, _ *types.KnowledgeSearchOptions) (*types.RetrievalResult, error) {
	if !types.RequiresCompleteRetrieval(ctx) || len(kbs) != 1 || kbs[0] != "kb" || len(ids) != 0 || len(tags) != 0 || q != "Example" {
		return nil, errors.New("wrong search scope")
	}
	return &types.RetrievalResult{Results: []*types.SearchResult{s.hit}}, nil
}

func TestOctoProductRelayLocalSourceChange(t *testing.T) {
	f, a := relayFixture(t)
	msg := f.input(t, "owner", "group", "Example")
	hit := &types.SearchResult{ID: "part", KnowledgeID: "used", KnowledgeBaseID: "kb", Content: "authorized"}
	f.service.sessionService = &readOnlyRelaySearch{f.sessions, hit}
	db := f.service.db
	require.NoError(t, db.Exec("CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, knowledge_id TEXT, content TEXT, is_enabled BOOLEAN, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("INSERT INTO chunks VALUES ('part',7,'kb','used','authorized',true,null)").Error)
	a.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
		local, err := in.Local(types.WithRequireCompleteRetrieval(ctx))
		require.NoError(t, err)
		require.Equal(t, "《调研摘要》authorized", local)
		require.NoError(t, db.Exec("UPDATE chunks SET is_enabled=false").Error)
		require.ErrorIs(t, in.Reply(ctx, local), ErrScopeDenied)
		return true, "", ErrScopeDenied
	}
	_, handled := relayRecoverDispatch(t, f, msg)
	require.True(t, handled)
	require.Empty(t, a.replies)
}

type jointRelaySearch struct {
	*bridgeSessions
	hit *types.SearchResult
}

func (s *jointRelaySearch) SearchKnowledge(ctx context.Context, kbs, ids []string, tags []types.TagScope, q string, _ *types.KnowledgeSearchOptions) (*types.RetrievalResult, error) {
	if types.RequiresCompleteRetrieval(ctx) || len(kbs) != 1 || kbs[0] != "kb" || len(ids) != 0 || len(tags) != 0 || q != "Example 如何配置" {
		return nil, errors.New("wrong search scope")
	}
	return &types.RetrievalResult{Results: []*types.SearchResult{s.hit}}, nil
}

func TestOctoJointRelayRealLocalExpertSameCardAndOriginalResend(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	f, a := relayFixture(t)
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
		CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, knowledge_id TEXT, content TEXT, is_enabled BOOLEAN, deleted_at DATETIME);
		INSERT INTO knowledge_bases(id,tenant_id,deleted_at) VALUES ('kb', 7, NULL);
		INSERT INTO users VALUES ('admin', true, NULL);
		INSERT INTO chunks VALUES ('part', 7, 'kb', 'used', '本地专家校准口径', true, NULL);
	`).Error)
	require.NoError(t, db.Create(&types.TenantMember{UserID: "admin", TenantID: 7, Role: types.TenantRoleAdmin, Status: types.TenantMemberStatusActive}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{ID: "agent-local", TenantID: 7, CreatedBy: "admin", Name: "口径专家", Config: types.CustomAgentConfig{
		AgentMode: types.AgentModeSmartReasoning, KBSelectionMode: "selected", KnowledgeBases: []string{"kb"},
	}}).Error)
	now := time.Now().UTC()
	require.NoError(t, db.Exec(`INSERT INTO octo_connections (tenant_id, account_id, token, verified_identity, updated_at) VALUES (7, 'account', 'enc', '{"bot_uid":"bot"}', ?)`, now).Error)
	require.NoError(t, db.Exec(`INSERT INTO octo_scopes (id, tenant_id, account_id, group_id, subarea_id, display_name, name_source, sync_status, verified_at, member_questions_enabled, created_at, updated_at) VALUES
		('scope:group', 7, 'account', 'group', '', '主群', 'octo', 'verified', ?, true, ?, ?)`, now, now, now).Error)

	// Publish a real SQLite InternalExpert authorized for owner in scope:group.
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
	srv := httptest.NewServer(router)
	defer srv.Close()

	postJSON := func(path string, body any) map[string]any {
		raw, err := json.Marshal(body)
		require.NoError(t, err)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+path, bytes.NewReader(raw))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		resp, err := srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var env struct {
			Data map[string]any `json:"data"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&env))
		require.Equal(t, http.StatusOK, resp.StatusCode)
		return env.Data
	}
	created := postJSON("/experts", map[string]any{"draft": map[string]any{
		"agent_id": "agent-local", "name": "口径专家", "responsibility": "核对口径差异",
		"allow_delegation": true, "positive_examples": []string{"Example 如何配置"},
		"negative_examples": []string{"删除账户"}, "knowledge_base_ids": []string{"kb"},
		"im_grants": []map[string]string{{"account_id": "account", "scope_id": "scope:group", "user_id": "owner"}},
	}})
	expertID := created["id"].(string)
	sim := postJSON("/experts/"+expertID+"/simulate", map[string]any{"revision": 1, "question": "Example 如何配置"})
	postJSON("/experts/"+expertID+"/publish", map[string]any{"revision": 1, "simulation_token": sim["simulation_token"]})

	f.service.agentService.(*stubIMAgentService).agent.Config.AllowedTools = []string{tools.ToolSearchKnowledge}
	f.service.sessionService = &jointRelaySearch{
		bridgeSessions: f.sessions,
		hit:            &types.SearchResult{ID: "part", KnowledgeID: "used", KnowledgeBaseID: "kb", Content: "本地专家校准口径"},
	}

	msg := f.input(t, "owner", "group", "Example 如何配置")
	a.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
		require.Equal(t, types.CollaborationModeAuto, in.JointPolicy().Mode)
		local, err := in.Local(ctx)
		require.NoError(t, err)
		require.Equal(t, "《调研摘要》本地专家校准口径", local)
		in.Progress()
		cb := types.ChannelCollaborationFromContext(ctx)
		cb.Progress(types.ChannelCollaborationStatus{Tasks: []types.ChannelCollaborationTask{{Name: "local", Status: "succeeded"}}})
		ans := "汇总结果：\n- 内部结论：" + local + "\n- 外部反馈：以新口径为准（已标注差异）"
		require.NoError(t, in.Reply(ctx, ans))
		require.ErrorIs(t, in.Reply(ctx, "重复提交"), ErrScopeDenied)
		return true, ans, nil
	}
	_, handled := relayRecoverDispatch(t, f, msg)
	require.True(t, handled)
	require.Equal(t, 1, a.cards)
	require.Equal(t, []string{"relay", "answer"}, a.status)
	reply := f.reply(t, msg)
	require.Contains(t, reply, "本地专家校准口径")
	require.Contains(t, reply, "以新口径为准")

	t.Run("original_file_resend", func(t *testing.T) {
		rf := newResendFixture(t)
		reportBytes := []byte("# 联合交付报告\n\n- 内部专家：《调研摘要》本地专家校准口径\n- 外部助手：已核实新版口径\n")
		rf.files.files["joint-report.md"] = reportBytes
		saveReq := rf.admit(t, "owner", "group", "生成并发送报告", "")
		artifact := types.MessageArtifact{
			URL: "joint-report.md", FileName: "joint-report.md", FileType: ".md",
			FileSize: int64(len(reportBytes)), ContentHash: func() string { sum := sha256.Sum256(reportBytes); return fmt.Sprintf("%x", sum) }(),
			CreatedAt: time.Now(),
		}
		savedMsg := &types.Message{
			ID: "joint-msg-1", SessionID: saveReq.session.ID, Role: "assistant", IsCompleted: true,
			Artifacts: types.MessageArtifacts{artifact}, CreatedAt: time.Now(),
		}
		rf.messages.saved = savedMsg
		require.NoError(t, saveReq.octoBinding.rememberOutputs(saveReq.ctx, savedMsg, savedMsg.Artifacts, false))
		saveReq.cancel()

		otherReq := rf.admit(t, "other", "group", "重发文件", "1")
		rf.service.executeQARequest(otherReq)
		require.Empty(t, rf.transport.sent)

		ownerReq := rf.admit(t, "owner", "group", "重发文件", "1")
		rf.service.executeQARequest(ownerReq)
		require.Len(t, rf.transport.sent, 1)
		require.Equal(t, sha256.Sum256(reportBytes), sha256.Sum256(rf.transport.sent[0]))
		require.Contains(t, rf.reply(t, ownerReq.msg), "原件")
	})
}

type dmAccessPort struct{ OctoIntegrationPort }

func (dmAccessPort) ResolveExternalAccess(_ context.Context, req OctoExternalAccessRequest) (OctoExternalAccessDecision, error) {
	return OctoExternalAccessDecision{Enabled: req.DM && req.AllowDM && req.ScopeID == "dm:owner" && !req.ChannelOff}, nil
}

func TestProductRelayDMLiveRevocation(t *testing.T) {
	for _, why := range []string{"friend", "toggle"} {
		t.Run(why, func(t *testing.T) {
			f, _ := relayFixture(t)
			f.service.octoIntegration = dmAccessPort{f.service.octoIntegration}
			f.setPolicy(t, `{"allow_dm_external_relay":true}`)
			m := f.input(t, "owner", "", "Example 如何设置")
			m.Extra["octo_addressed"], m.Extra["octo_channel_type"], m.Extra["octo_channel_id"] = "false", "1", "owner"
			f.send(t, m)
			require.Len(t, f.service.qaQueue.queue, 1)
			req := f.service.qaQueue.queue[0]
			defer req.cancel()
			called := false
			f.service.withProductRelayTurn(req.ctx, req, nil, func(_ ProductRelay, ctx, _ context.Context, _ *productRelayTurn, base ProductRelayTurnBase) (bool, error) {
				called = true
				require.True(t, base.AllowDM)
				require.NoError(t, base.Recheck(ctx))
				if why == "friend" {
					f.adapter.revoked.Store(true)
				} else {
					f.setPolicy(t, `{"allow_dm_external_relay":false}`)
				}
				require.ErrorIs(t, base.Recheck(ctx), ErrScopeDenied)
				return true, nil
			})
			require.True(t, called)
			require.Empty(t, f.adapter.replies)
		})
	}
}
