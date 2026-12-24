package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

// zeroCountSessions tracks model generations, tool calls, and sandbox preparations
// so post-restart original resend can strictly prove all three remain at zero.
type zeroCountSessions struct {
	*resendSessions
	tools atomic.Int64
}

func (s *zeroCountSessions) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	s.tools.Add(1)
	return s.resendSessions.AgentQA(ctx, req, bus)
}

func newDiskResendFixture(t *testing.T, dbPath string) *resendFixture {
	t.Helper()
	f := newResendFixture(t)
	diskDB, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	require.NoError(t, err)
	raw, err := diskDB.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	for _, sql := range []string{
		"CREATE TABLE IF NOT EXISTS im_channels (id TEXT PRIMARY KEY, tenant_id INTEGER, agent_id TEXT, platform TEXT, enabled BOOLEAN, mode TEXT, session_mode TEXT, credentials BLOB, owner_identity_generation TEXT, deleted_at DATETIME)",
		"CREATE TABLE IF NOT EXISTS im_channel_sessions (id TEXT PRIMARY KEY, im_channel_id TEXT, tenant_id INTEGER, agent_id TEXT, platform TEXT, user_id TEXT, chat_id TEXT, thread_id TEXT NOT NULL DEFAULT '', session_id TEXT, status TEXT, metadata BLOB, updated_at DATETIME, deleted_at DATETIME)",
		"CREATE TABLE IF NOT EXISTS sessions (id TEXT PRIMARY KEY, tenant_id INTEGER, deleted_at DATETIME)",
	} {
		require.NoError(t, diskDB.Exec(sql).Error)
	}
	require.NoError(t, diskDB.Exec(
		"INSERT OR IGNORE INTO im_channels VALUES ('channel',7,'agent','octo',true,'websocket','user',?,'v1',null)",
		[]byte(f.service.channels["channel"].Channel.Credentials),
	).Error)
	require.NoError(t, diskDB.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	oldRaw, err := f.service.db.DB()
	require.NoError(t, err)
	_ = oldRaw.Close()
	f.service.db = diskDB
	f.service.messageService = &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(diskDB)}
	return f
}

// TestOctoArtifactE2EReplayExcelReleaseRestartZeroCounts runs a full T0542 E2E replay:
// 1. Persist a synthetic Excel artifact, seal/release the sandbox container.
// 2. Restart the IM service on the persisted SQLite DB with zero live collector/sandbox.
// 3. Reject cross-group (distinct second group), cross-subarea, cross-user, cross-tenant, and revoked attempts.
// 4. Quote original message as owner and deliver identical SHA-256 Excel with 0 model/tool/sandbox calls.
func TestOctoArtifactE2EReplayExcelReleaseRestartZeroCounts(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "e2e-replay.db")
	excelBytes := []byte("PK\x03\x04\x14\x00\x00\x00\x08\x00synthetic-xlsx-report-content")
	origHash := sha256.Sum256(excelBytes)

	f := newDiskResendFixture(t, dbPath)
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	collector := appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{})
	f.service.ConfigureArtifactCollector(collector)

	req := f.admit(t, "owner", "group", "生成并发送月度财务报表.xlsx", "")
	grant, ok := types.IMSandboxGrantFromContext(req.ctx)
	require.True(t, ok)
	track, done, err := grant.TurnBarrier.Begin()
	require.NoError(t, err)
	sandboxReleased := 0
	track("e2b-container-1", func(context.Context) error { sandboxReleased++; return nil })
	done()

	// Persist synthetic Excel through ArtifactCollector.CopyChannelArtifact into session message & object store.
	childFile := types.MessageArtifact{
		URL: "child-raw-url", FileName: "财务报表.xlsx", FileType: ".xlsx",
		FileSize: int64(len(excelBytes)), ContentHash: hex.EncodeToString(origHash[:]),
	}
	files.files["child-raw-url"] = excelBytes
	msg, err := f.service.messageService.CreateMessage(req.ctx, &types.Message{
		SessionID: req.session.ID, Role: "assistant", Content: "已完成",
	})
	require.NoError(t, err)
	sessCtx := types.WithSessionID(req.ctx, req.session.ID)
	sessCtx = context.WithValue(sessCtx, types.SessionTenantIDContextKey, uint64(7))
	persisted, err := collector.CopyChannelArtifact(sessCtx, req.session.ID, msg.ID, 7, childFile, excelBytes, func(context.Context) error { return nil })
	require.NoError(t, err)
	msg.Artifacts = types.MessageArtifacts{persisted}
	msg.IsCompleted = true
	require.NoError(t, f.service.messageService.UpdateMessage(req.ctx, msg))
	require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, false))

	// Release sandbox container and shut down original request + DB handle (simulating container recycle & service restart).
	require.NoError(t, types.SealIMSandboxTurn(req.ctx))
	require.Equal(t, 1, sandboxReleased)
	_, _, err = grant.TurnBarrier.Begin()
	require.Error(t, err)
	req.cancel()
	rawDB, err := f.service.db.DB()
	require.NoError(t, err)
	require.NoError(t, rawDB.Close())

	// Restart service against the same disk SQLite DB, zero collector, and zero-count instrumented session stub.
	f2 := newDiskResendFixture(t, dbPath)
	f2.serial = 1
	f2.files.files = files.files
	baseResendSessions := f2.service.sessionService.(*resendSessions)
	zeroSessions := &zeroCountSessions{resendSessions: baseResendSessions}
	f2.service.sessionService = zeroSessions
	f2.service.artifactCollector = nil

	// Unauthorized denials FIRST: distinct second group, cross-subarea, cross-user, cross-tenant, revoked.
	distinctGroup := f2.input(t, "owner", "other-group", "重发一下")
	distinctGroup.Extra["octo_group_id"] = "other-group"
	delete(distinctGroup.Extra, "octo_subarea_id")
	distinctGroup.Quote = &QuotedMessage{MessageID: "1", SenderID: "owner"}
	baseScope, err := f2.adapter.AuthorizeExecution(t.Context(), nil, distinctGroup)
	require.NoError(t, err)
	liveScope, err := f2.transport.AuthorizeExecution(t.Context(), nil, distinctGroup)
	require.NoError(t, err)
	require.NoError(t, f2.service.db.Exec(
		"UPDATE im_channel_sessions SET metadata=? WHERE id=? AND metadata=?",
		[]byte(sessionScopeMetadata(liveScope)), "m-s-owner-other-group", []byte(sessionScopeMetadata(baseScope)),
	).Error)
	f2.send(t, distinctGroup)
	require.Len(t, f2.service.qaQueue.queue, 1)
	distinctReq := f2.service.qaQueue.dequeue()
	t.Cleanup(distinctReq.cancel)
	f2.service.executeQARequest(distinctReq)
	require.Empty(t, f2.transport.sent)

	for _, denial := range []struct {
		user, chat string
		tenant     uint64
		revoke     bool
	}{
		{"owner", "child", 7, false},
		{"other", "group", 7, false},
		{"owner", "group", 8, false},
		{"owner", "group", 7, true},
	} {
		bad := f2.admit(t, denial.user, denial.chat, "重发一下", "1")
		if denial.revoke {
			f2.adapter.revoked.Store(true)
		}
		if denial.tenant != 7 {
			bad.octoBinding.tenantID = denial.tenant
		}
		f2.service.executeQARequest(bad)
		require.Empty(t, f2.transport.sent)
		f2.adapter.revoked.Store(false)
	}

	// Authorized owner quotes original question and asks to resend.
	resendReq := f2.admit(t, "owner", "group", "重发一下", "1")
	f2.service.executeQARequest(resendReq)
	require.Len(t, f2.transport.sent, 1)
	require.Equal(t, origHash, sha256.Sum256(f2.transport.sent[0]))
	require.Equal(t, []string{resendReq.msg.MessageID + "/财务报表.xlsx"}, f2.transport.target)
	require.Zero(t, zeroSessions.models)
	require.Zero(t, zeroSessions.tools.Load())
	require.Zero(t, zeroSessions.prepares)
}

// TestOctoArtifactE2EFaultInjection covers failure injection scenarios specified by T0542:
// storage interruption, oversized file limit, uncertain receipt (no auto duplicate), and inbound button replay.
func TestOctoArtifactE2EFaultInjection(t *testing.T) {
	t.Run("storage_interruption", func(t *testing.T) {
		f := newResendFixture(t)
		require.NoError(t, f.service.db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
		files := &editObjects{resendFiles: f.files, fail: true}
		f.service.defaultFileSvc = files
		collector := appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{})
		req := f.admit(t, "owner", "group", "请生成并发送 report.txt", "")
		ctx := f.service.businessContext(req.ctx, req, req.scope)
		ctx = context.WithValue(ctx, outputBindingKey{}, req.octoBinding)
		ctx = context.WithValue(ctx, textOutputKey{}, &textOutputStage{})
		msg := &types.Message{ID: "msg-storage-fail", SessionID: req.session.ID, Role: "assistant"}
		bindTextOutput(ctx, msg)
		f.service.artifactCollector = collector

		out, err := collector.CopyChannelArtifact(
			types.WithSessionID(context.WithValue(ctx, types.SessionTenantIDContextKey, uint64(7)), req.session.ID),
			req.session.ID, msg.ID, 7,
			types.MessageArtifact{URL: "src", FileName: "r.txt", FileSize: 3, ContentHash: "11"}, []byte("abc"),
			func(context.Context) error { return nil },
		)
		require.Error(t, err)
		require.Empty(t, out.URL)
		require.Empty(t, f.transport.sent)
	})

	t.Run("oversized_file_rejected", func(t *testing.T) {
		f := newResendFixture(t)
		collector := appservice.NewArtifactCollector(nil, f.files, nil, nil, appservice.ArtifactCollectorConfig{})
		req := f.admit(t, "owner", "group", "重发文件", "")
		oversized := make([]byte, maxIMBundleZipBytes+1)
		h := sha256.Sum256(oversized[:16])
		_, err := collector.CopyChannelArtifact(
			types.WithSessionID(context.WithValue(req.ctx, types.SessionTenantIDContextKey, uint64(7)), req.session.ID),
			req.session.ID, "msg-big", 7,
			types.MessageArtifact{URL: "src", FileName: "big.xlsx", FileSize: int64(len(oversized)), ContentHash: hex.EncodeToString(h[:])},
			oversized, func(context.Context) error { return nil },
		)
		require.Error(t, err)
		require.Empty(t, f.transport.sent)
	})

	t.Run("uncertain_receipt_no_auto_duplicate", func(t *testing.T) {
		f := newResendFixture(t)
		req := f.admit(t, "owner", "group", "生成报告", "")
		file := makeTestArtifact("report.pdf", f.data)
		file.CreatedAt = time.Now()
		msg := &types.Message{ID: "original-answer", SessionID: req.session.ID, Role: "assistant", IsCompleted: true, Artifacts: types.MessageArtifacts{file}, CreatedAt: time.Now()}
		f.messages.saved = msg
		require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, true))

		// Unconfirmed resend must withhold and prompt for explicit confirmation.
		unconfirmed := f.admit(t, "owner", "group", "重发文件", "1")
		f.service.executeQARequest(unconfirmed)
		require.Empty(t, f.transport.sent)
		require.Contains(t, f.reply(t, unconfirmed.msg), "确认重发文件")

		// Confirmed resend succeeds once with the exact saved bytes.
		confirmed := f.admit(t, "owner", "group", "确认重发文件", "1")
		f.service.executeQARequest(confirmed)
		require.Len(t, f.transport.sent, 1)
		require.Equal(t, f.data, f.transport.sent[0])
	})

	t.Run("button_replay_idempotent", func(t *testing.T) {
		f := newResendFixture(t)
		f.save(t, false)
		replayMsg := f.input(t, "owner", "group", "重发文件")
		replayMsg.Quote = &QuotedMessage{MessageID: "1", SenderID: "owner"}
		// Send the exact same inbound MessageID twice through Service.HandleMessage.
		f.send(t, replayMsg)
		f.send(t, replayMsg)
		// Inbound dedup must enqueue only one QA request and send the file at most once.
		require.Len(t, f.service.qaQueue.queue, 1)
		req := f.service.qaQueue.dequeue()
		t.Cleanup(req.cancel)
		f.service.executeQARequest(req)
		require.Len(t, f.transport.sent, 1)
		require.Equal(t, f.data, f.transport.sent[0])
	})
}
