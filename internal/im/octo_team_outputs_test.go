package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type teamFileFailure struct{}

// Error describes a rejected test delivery.
func (teamFileFailure) Error() string { return "rejected" }

// DeliveryOutcome models a definite failure rather than a missing acknowledgement.
func (teamFileFailure) DeliveryOutcome() string { return "failed" }

// TestTeamFileRequestIsolation checks export intent and disallows paths in prose.
func TestTeamFileRequestIsolation(t *testing.T) {
	require.True(t, wantsTeamOutputs("请各位专家分别生成并发送报告文件"))
	for _, q := range []string{"请发送一份报告文件", "多智能体分别调查", "每个子任务写一份文件但不要发送文件", "请专家分别调查，汇总成一份报告文件发送"} {
		require.False(t, wantsTeamOutputs(q), q)
	}
	_, body := teamTextResult("分别生成报告文件", "sandbox:/workspace/output/wrong.pdf")
	require.Nil(t, body)
	_, body = teamTextResult("分别生成 PDF 文件", "draft")
	require.Nil(t, body)
	_, body = teamTextResult("分别生成并发送报告文件", "<think>private</think>资料")
	require.Equal(t, []byte("资料"), body)
}

// TestOctoTeamOutputsRecoverOriginal resends only the failed version after a restart.
func TestOctoTeamOutputsRecoverOriginal(t *testing.T) {
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs
	req := f.admit(t, "owner", "group", "请各位专家分别生成并发送报告文件", "")
	attempts := 0
	req.octoBinding.adapter = &stageTestAdapter{f.transport, func(_ string) error {
		attempts++
		if attempts == 2 {
			return teamFileFailure{}
		}
		return nil
	}}
	msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant", Content: "draft"})
	require.NoError(t, err)
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	ctx = context.WithValue(ctx, outputBindingKey{}, req.octoBinding)
	ctx = context.WithValue(ctx, textOutputKey{}, &textOutputStage{})
	bindTextOutput(ctx, msg)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	require.True(t, ok)
	track, done, err := grant.TurnBarrier.Begin()
	require.NoError(t, err)
	stopped := 0
	track("isolated", func(context.Context) error { stopped++; return nil })
	done()
	team := &octoTeamTurn{authorize: func(context.Context) error { return nil }}
	ctx = team.attach(ctx, req.octoBinding)
	c := types.ChannelCollaborationFromContext(ctx)
	p, ok := types.PrincipalFromContext(ctx)
	require.True(t, ok)
	identity, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.ThreadID, c.ScopeID, c.SessionID, msg.ID})
	require.NoError(t, err)
	digest := sha256.Sum256(identity)
	scope := collaboration.Scope{TenantID: 7, UserID: "imc:" + hex.EncodeToString(digest[:16]), SessionID: c.SessionID, ID: msg.ID}
	g := collaboration.Group{Scope: scope, Status: "completed", LocalOwner: "worker"}
	for i, answer := range []string{"first", "second", "third", "failed", "forged"} {
		id := fmt.Sprint(i + 1)
		run := &collaboration.Run{ID: id, State: "succeeded"}
		if i == 3 {
			run.CancelRequested = true
		}
		if i == 4 {
			answer = "sandbox:/workspace/output/wrong.pdf"
		}
		g.Members = append(g.Members, &collaboration.Member{ID: id, Name: id, SessionID: "child" + id, Runs: []*collaboration.Run{run}})
		g.Events = append(g.Events, collaboration.Event{From: id, RunID: id, Kind: "succeeded", Content: fmt.Sprintf(`{"session_id":"child%s","result":{"answer":"%s"}}`, id, answer)})
	}
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Create(&collaboration.Record{ID: scope.ID, TenantID: 7, UserID: scope.UserID, SessionID: scope.SessionID, Data: string(raw), Status: g.Status, Version: 1}).Error)
	answer := f.service.finalizeIMArtifacts(ctx, msg, "result", true)
	require.Contains(t, answer, "2. 协作报告.md（失败）")
	require.Equal(t, 3, attempts)
	require.Equal(t, [][]byte{[]byte("first"), []byte("third")}, f.transport.sent)
	msg.Content, msg.IsCompleted = answer, true
	f.service.persistIMDeliveredText(ctx, msg)
	require.NoError(t, msgs.UpdateMessage(ctx, msg))
	recordOctoOutputs(ctx, msg, nil)
	pointer, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"sent", "failed", "sent"}, pointer.States)
	require.Len(t, pointer.Origins, 3)
	require.NotEqual(t, pointer.Origins[0], pointer.Origins[1])
	require.False(t, pointer.Staged)
	require.NoError(t, types.SealIMSandboxTurn(ctx))
	require.Equal(t, 1, stopped)
	_, _, err = grant.TurnBarrier.Begin()
	require.Error(t, err)
	req.cancel()
	var location struct{ File string }
	require.NoError(t, db.Raw("PRAGMA database_list").Scan(&location).Error)
	conn, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	reopened, err := gorm.Open(sqlite.Open(location.File), &gorm.Config{})
	require.NoError(t, err)
	fresh, err := reopened.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, fresh.Close()) })
	// A new service receives the same durable mappings and object bytes, not
	// any live team, message cache, sandbox or attachment collector.
	f = newResendFixture(t)
	f.serial = 1
	f.service.db = reopened
	f.files.files = files.files
	f.service.messageService = &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(reopened)}
	f.service.artifactCollector = nil
	for _, v := range []struct{ actor, chat string }{{"other", "group"}, {"owner", "child"}} {
		bad := f.admit(t, v.actor, v.chat, "重发文件 2", "1")
		f.service.executeQARequest(bad)
		require.Empty(t, f.transport.sent)
	}
	foreign := f.admit(t, "owner", "group", "重发文件 2", "1")
	foreign.octoBinding.tenantID = 8
	f.service.executeQARequest(foreign)
	require.Empty(t, f.transport.sent)
	retry := f.admit(t, "owner", "group", "重发文件 2", "1")
	f.service.executeQARequest(retry)
	require.Len(t, f.transport.sent, 1)
	require.Equal(t, sha256.Sum256([]byte("second")), sha256.Sum256(f.transport.sent[0]))
	require.Equal(t, 3, files.writes)
	require.Contains(t, f.reply(t, retry.msg), "原件")
}
