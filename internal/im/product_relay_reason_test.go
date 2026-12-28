package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type stubProductRelayAdapter struct{ Adapter }

func (stubProductRelayAdapter) DiscoverCapabilities(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
	return ProductDiscoveryResult{}, nil
}

func (stubProductRelayAdapter) DispatchAssignments(context.Context, ProductDispatchRequest) (bool, error) {
	return false, nil
}

func (stubProductRelayAdapter) DispatchFixedSeat(context.Context, ProductFixedSeatRequest) (bool, error) {
	return false, nil
}

func (stubProductRelayAdapter) RecoverPendingTurn(context.Context, ProductRecoverRequest) (bool, string, error) {
	return false, "", nil
}

type relayDownloaderAdapter struct{ *relayBridgeAdapter }

func (a *relayDownloaderAdapter) DownloadFile(context.Context, *IncomingMessage) (io.ReadCloser, string, error) {
	return io.NopCloser(strings.NewReader("附件正文示例")), "secret.txt", nil
}

func TestProductConsultationUnavailableReasonGranularity(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	setupDB := func(t *testing.T, channelMode string) (*gorm.DB, string) {
		t.Helper()
		db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "reason.db")), &gorm.Config{})
		require.NoError(t, err)
		sqlDB, err := db.DB()
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
		require.NoError(t, db.Exec(`CREATE TABLE im_channels (id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, credentials TEXT, updated_at DATETIME, deleted_at DATETIME)`).Error)
		creds := `{"account_id":"acc","bot_uid":"source_bot","collaboration":{"mode":"` + channelMode + `"}}`
		require.NoError(t, db.Exec(`INSERT INTO im_channels VALUES ('ch-1',1,'agent-1','octo',1,?,CURRENT_TIMESTAMP,NULL)`, creds).Error)
		require.NoError(t, db.AutoMigrate(&types.CustomAgent{}, &oi.Scope{}, &oi.Connection{}, &oi.RelayTarget{}, &oi.ExpertPolicy{}))
		verifiedAt := time.Now().UTC().Truncate(time.Microsecond)
		encToken, err := utils.EncryptAESGCM("synthetic-bot-token", utils.GetAESKey())
		require.NoError(t, err)
		require.NoError(t, db.Create(&oi.Connection{
			TenantID: 1, AccountID: "acc", Token: encToken,
			VerifiedIdentity: types.JSON(`{"bot_uid":"source_bot","owner_uid":"owner_1"}`),
			UpdatedAt:        verifiedAt,
		}).Error)
		sum := sha256.Sum256([]byte("conn-rev/v2\x00acc\x00source_bot\x00owner_1"))
		connRev := hex.EncodeToString(sum[:])
		require.NoError(t, db.Create(&oi.Scope{
			TenantID: 1, ID: "scope-1", AccountID: "acc", GroupID: "aaaabbbbccccdddd1111222233334444",
			DisplayName: "Fixture Group", NameSource: "octo", SyncStatus: "verified",
			VerifiedAt: &verifiedAt, MemberQuestionsEnabled: true,
		}).Error)
		require.NoError(t, db.Create(&types.CustomAgent{
			TenantID: 1, ID: "agent-1", Name: "alpha",
			Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning},
		}).Error)
		require.NoError(t, db.Exec(`ALTER TABLE octo_relay_targets ADD COLUMN rule_json TEXT`).Error)
		require.NoError(t, db.Exec(`CREATE TABLE octo_relay_grants (tenant_id INTEGER, target_id TEXT, revision INTEGER, grant_digest TEXT)`).Error)
		require.NoError(t, db.Exec(`CREATE TABLE octo_relay_claims (tenant_id INTEGER, kind TEXT, request_key TEXT, target_id TEXT, revision INTEGER, child TEXT, receipt TEXT, seq INTEGER)`).Error)
		return db, connRev
	}

	makeReq := func(db *gorm.DB, agentPolicy *types.CollaborationConfig, chatType ChatType, msgType MessageType) *qaRequest {
		svc := &Service{db: db}
		wireTestOctoService(svc)
		chatID := "aaaabbbbccccdddd1111222233334444"
		scopeID := "scope-1"
		extra := map[string]string{
			"octo_addressed":    "true",
			"octo_channel_id":   chatID,
			"octo_group_id":     chatID,
			"octo_channel_type": "2",
		}
		if chatType == ChatTypeDirect {
			chatID = ""
			scopeID = "dm:alice"
			extra = map[string]string{"octo_channel_type": "1"}
		}
		return &qaRequest{
			adapter: stubProductRelayAdapter{},
			scope:   &ExecutionScope{KnowledgeBaseIDs: []string{"kb-1"}},
			agent:   &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning, Collaboration: agentPolicy}},
			octoBinding: &octoExecutionBinding{
				service:   svc,
				tenantID:  1,
				channelID: "ch-1",
				agentID:   "agent-1",
				mappingID: "map-1",
				sessionID: "sess-1",
				accountID: "acc",
				scopeID:   scopeID,
				msg: IncomingMessage{
					Platform:     platformOcto,
					MessageID:    "octo:source_bot:42",
					UserID:       "alice",
					ChatID:       chatID,
					ChatType:     chatType,
					MessageType:  msgType,
					Extra:        extra,
					octoIdentity: []byte(`{"account_id":"acc","bot_uid":"source_bot"}`),
				},
			},
		}
	}

	t.Run("non_im_channel", func(t *testing.T) {
		code, _ := productConsultationUnavailableReason(&qaRequest{})
		require.Equal(t, tools.ReasonNotIMChannel, code)
	})

	t.Run("dm_not_supported", func(t *testing.T) {
		code, _ := productConsultationUnavailableReason(makeReq(nil, nil, ChatTypeDirect, MessageTypeText))
		require.Equal(t, tools.ReasonDMNotSupported, code)
	})

	t.Run("dm_live_toggle", func(t *testing.T) {
		db, _ := setupDB(t, "auto")
		req := makeReq(db, nil, ChatTypeDirect, MessageTypeText)
		req.octoBinding.msg.Extra["octo_addressed"] = "false"
		code, hint := productConsultationUnavailableReason(req)
		require.Equal(t, tools.ReasonDMNotSupported, code)
		require.Equal(t, OctoExternalAccessFixPath(OctoAccessBlockerDMNotSupported), hint)
		require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.collaboration.allow_dm_external_relay',json('true'))`).Error)
		code, _ = productConsultationUnavailableReason(req)
		require.Equal(t, tools.ReasonNoAuthorizedTargets, code)
		require.NoError(t, db.Exec(`UPDATE im_channels SET credentials=json_set(credentials,'$.collaboration.mode','off')`).Error)
		code, _ = productConsultationUnavailableReason(req)
		require.Equal(t, tools.ReasonDMNotSupported, code)
	})

	t.Run("attachment_turn", func(t *testing.T) {
		code, _ := productConsultationUnavailableReason(makeReq(nil, nil, ChatTypeGroup, MessageTypeFile))
		require.Equal(t, tools.ReasonAttachmentTurnUnsupported, code)
	})

	t.Run("collaboration_off_without_db_returns_no_targets", func(t *testing.T) {
		code, _ := productConsultationUnavailableReason(makeReq(nil, &types.CollaborationConfig{Mode: types.CollaborationModeOff}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonNoAuthorizedTargets, code)
	})

	t.Run("channel_off", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeOff)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonChannelDisabled, code)
	})

	t.Run("agent_policy_disabled", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		require.NoError(t, db.Create(&oi.ExpertPolicy{
			TenantID: 1, Kind: "agent", OwnerID: "agent-1",
			Mode: "disabled", TargetIDs: `[]`, Strategy: "inherit", Revision: 1,
		}).Error)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeOff}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonPolicyDisabled, code)
	})

	t.Run("collaboration_off_with_no_targets", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeOff}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonNoAuthorizedTargets, code)
	})

	t.Run("local_only", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		require.NoError(t, db.Create(&oi.ExpertPolicy{
			TenantID: 1, Kind: "agent", OwnerID: "agent-1",
			Mode: "selected", TargetIDs: `["t1"]`, Strategy: "local_only", Revision: 1,
		}).Error)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonLocalOnly, code)
	})

	t.Run("no_targets", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonNoAuthorizedTargets, code)
	})

	t.Run("target_cooldown", func(t *testing.T) {
		db, connRev := setupDB(t, types.CollaborationModeAuto)
		rule, err := json.Marshal(oi.RelayRule{
			Name: "alpha-bot", ScopeIDs: []string{"scope-1"}, Roles: []string{"member"},
			Strategy: "auto", Responsibility: "alpha help",
		})
		require.NoError(t, err)
		require.NoError(t, db.Create(&oi.RelayTarget{
			TenantID: 1, ID: "t1", AccountID: "acc", GroupID: "g1", BotUID: "alpha_bot",
			ConnectionRevision: connRev, Enabled: true, Revision: 2,
		}).Error)
		require.NoError(t, db.Exec(`UPDATE octo_relay_targets SET rule_json = ? WHERE id = 't1'`, string(rule)).Error)
		require.NoError(t, db.Exec(`INSERT INTO octo_relay_grants VALUES (1,'t1',2,'synthetic')`).Error)
		future := strconv.FormatInt(time.Now().Add(5*time.Minute).UnixNano(), 10)
		require.NoError(t, db.Exec(`INSERT INTO octo_relay_claims VALUES (1,'health','hk','t1',2,?,'',3)`, future).Error)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonTargetCooldown, code)
	})

	t.Run("preflight_unverified_scope", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		require.NoError(t, db.Exec(`UPDATE octo_scopes SET member_questions_enabled = 0 WHERE id = 'scope-1'`).Error)
		code, _ := productConsultationUnavailableReason(makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeText))
		require.Equal(t, tools.ReasonPreflightUnavailable, code)
	})

	t.Run("attachment_synthetic_only_blocked", func(t *testing.T) {
		db, _ := setupDB(t, types.CollaborationModeAuto)
		req := makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeFile)
		req.octoBinding.msg.FileKey = "https://cdn.invalid/report.pdf"
		req.octoBinding.msg.FileName = "report.pdf"
		req.octoBinding.msg.Content = fileOnlyQAContent("report.pdf")
		code, _ := productConsultationUnavailableReason(req)
		require.Equal(t, tools.ReasonAttachmentTurnUnsupported, code)

		imgReq := makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeImage)
		imgReq.octoBinding.msg.FileKey = "https://cdn.invalid/img.png"
		imgReq.octoBinding.msg.Extra[OctoQuestionTextKey] = "[图片]"
		code, _ = productConsultationUnavailableReason(imgReq)
		require.Equal(t, tools.ReasonAttachmentTurnUnsupported, code)
	})

	t.Run("attachment_with_explicit_text_allows_text_only_consult", func(t *testing.T) {
		db, connRev := setupDB(t, types.CollaborationModeAuto)
		rule, err := json.Marshal(oi.RelayRule{
			Name: "alpha-bot", ScopeIDs: []string{"scope-1"}, Roles: []string{"member"},
			Strategy: "auto", Responsibility: "alpha help",
		})
		require.NoError(t, err)
		require.NoError(t, db.Create(&oi.RelayTarget{
			TenantID: 1, ID: "t1", AccountID: "acc", GroupID: "g1", BotUID: "alpha_bot",
			ConnectionRevision: connRev, Enabled: true, Revision: 2,
		}).Error)
		require.NoError(t, db.Exec(`UPDATE octo_relay_targets SET rule_json = ? WHERE id = 't1'`, string(rule)).Error)
		require.NoError(t, db.Exec(`INSERT INTO octo_relay_grants VALUES (1,'t1',2,'synthetic')`).Error)

		// Touch Connection.UpdatedAt to confirm stable ConnectionRevision stays valid.
		require.NoError(t, db.Exec(`UPDATE octo_connections SET updated_at = ? WHERE tenant_id = 1 AND account_id = 'acc'`, time.Now().Add(time.Hour)).Error)

		req := makeReq(db, &types.CollaborationConfig{Mode: types.CollaborationModeAuto}, ChatTypeGroup, MessageTypeFile)
		req.octoBinding.msg.FileKey = "https://cdn.invalid/secret.pdf"
		req.octoBinding.msg.FileName = "secret.pdf"
		req.octoBinding.msg.FileSize = 1024
		req.octoBinding.msg.Extra[OctoQuestionTextKey] = "请核实产品甲的口径说明"

		decision, err := octoRelayAccessDecision(req, false, false)
		require.NoError(t, err)
		require.True(t, decision.Enabled)
		require.True(t, decision.TextOnlyMode)
		require.True(t, decision.AttachmentsStripped)
		require.Equal(t, OctoAccessBlockerNone, decision.PrimaryBlocker)
	})

	t.Run("attachment_request_blocker_mapping", func(t *testing.T) {
		require.Equal(t, tools.ReasonAttachmentRequestBlocked, accessBlockerReasonCode(OctoAccessBlockerAttachmentRequest))
	})

	t.Run("attachment_request_blocked_allows_subsequent_consult", func(t *testing.T) {
		f, a := relayFixture(t)
		f.service.channels["channel"].Adapter = &relayDownloaderAdapter{relayBridgeAdapter: a}
		target := OctoRelayTarget{ID: "private-target", Enabled: true, Revision: 3}
		var dispatched atomic.Int32
		var seenTextOnly atomic.Bool
		a.discover = func(context.Context, ProductDiscoverRequest) (ProductDiscoveryResult, error) {
			return ProductDiscoveryResult{Capabilities: []ProductCapability{{Ref: "live-ref", Summary: "口径助手", Target: target}}}, nil
		}
		a.dispatch = func(ctx context.Context, in ProductDispatchRequest) (bool, error) {
			dispatched.Add(1)
			seenTextOnly.Store(in.TextOnlyMode && in.AttachmentsStripped)
			if len(in.Assignments) != 1 || in.Assignments[0].Intent == OctoRelayRequest {
				return true, ErrScopeDenied
			}
			in.Progress()
			answer, err := in.Review(ctx, "仅文本核实结果")
			if err != nil {
				return true, err
			}
			return true, in.Reply(ctx, answer)
		}
		msg := f.input(t, "owner", "group", "请核实产品甲的计费口径")
		msg.MessageType = MessageTypeFile
		msg.FileKey = "https://cdn.invalid/secret.pdf"
		msg.FileName = "secret.pdf"
		msg.FileSize = 1024

		call := f.run(t, msg)
		sid := call.request.Session.ID
		tool := tools.ProductConsultationFromContext(call.ctx, sid)
		require.NotNil(t, tool)
		require.Contains(t, tool.Description(), "只读 consult")

		execCtx := tools.WithToolExecContext(call.ctx, &tools.ToolExecContext{SessionID: sid})
		reqRes, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"live-ref","question":"请核实产品甲的计费口径","intent":"request"}]}`))
		require.NoError(t, err)
		require.False(t, reqRes.Success)
		require.Equal(t, "clarify", reqRes.Data["code"])
		require.Equal(t, "none", reqRes.Data["dispatch"])
		require.Equal(t, tools.ReasonAttachmentRequestBlocked, reqRes.Data["reason"])
		require.Zero(t, dispatched.Load(), "blocked request must not spawn relay or latch l.started")

		// Subsequent read-only consult on the exact same leadConsultation must succeed.
		consultRes, err := tool.Execute(execCtx, json.RawMessage(`{"assignments":[{"ref":"live-ref","question":"请核实产品甲的计费口径","intent":"consult"}]}`))
		require.NoError(t, err)
		require.True(t, consultRes.Success)
		require.Equal(t, "仅文本核实结果", consultRes.Output)
		require.EqualValues(t, 1, dispatched.Load())
		require.True(t, seenTextOnly.Load())

		close(call.release)
		call.wait(t)
		require.Contains(t, f.reply(t, msg), "已汇总两份报告")
	})
}
