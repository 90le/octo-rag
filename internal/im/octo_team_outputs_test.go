package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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

// TestTeamFileRequestIsolation verifies deterministic artifact filename checks
// and confirms plain-text child outputs never fabricate attachments from prompt keywords.
func TestTeamFileRequestIsolation(t *testing.T) {
	require.True(t, teamFileNameAllowed("report.xlsx"))
	require.True(t, teamFileNameAllowed("对比调研报告.md"))
	require.False(t, teamFileNameAllowed("../secret.md"))
	require.False(t, teamFileNameAllowed("tmp/draft.md"))
	require.False(t, teamFileNameAllowed(".hidden.md"))
	require.False(t, teamFileNameAllowed("run.sh"))

	require.False(t, hasChannelOutputFiles(nil))
	require.False(t, hasChannelOutputFiles([]appservice.ChannelTaskOutput{{RunID: "r1", Answer: "plain text only"}}))
	require.True(t, hasChannelOutputFiles([]appservice.ChannelTaskOutput{{
		RunID: "r1",
		Files: types.MessageArtifacts{{FileName: "report.md"}},
	}}))
}

func seedChildArtifactOutputs(
	t *testing.T, db *gorm.DB, files *editObjects, scope collaboration.Scope,
	name string, payloads [][]byte,
) collaboration.Group {
	t.Helper()
	g := collaboration.Group{Scope: scope, Status: "completed", LocalOwner: "worker"}
	for i, body := range payloads {
		childSess := &types.Session{TenantID: scope.TenantID, UserID: scope.UserID, Kind: types.SessionKindAgentDelegated}
		require.NoError(t, db.Create(childSess).Error)
		childMsg := &types.Message{SessionID: childSess.ID, Role: "assistant", IsCompleted: true}
		require.NoError(t, db.Create(childMsg).Error)

		h := sha256.Sum256(body)
		srcKey := fmt.Sprintf("child-%d/%s", i+1, name)
		files.files[srcKey] = body
		art := types.MessageArtifact{
			URL: srcKey, FileName: name, FileType: ".md",
			FileSize: int64(len(body)), ContentHash: hex.EncodeToString(h[:]),
		}
		rec := types.NewMessageArtifactRecords(childSess.ID, childMsg.ID, types.MessageArtifacts{art})
		require.NoError(t, db.Create(&rec).Error)

		result := collaboration.Result{MessageID: childMsg.ID, Answer: fmt.Sprintf("子任务 %d 已完成", i+1), Artifacts: types.MessageArtifacts{art}}
		evtPayload, err := json.Marshal(map[string]any{"session_id": childSess.ID, "result": result})
		require.NoError(t, err)
		run := &collaboration.Run{ID: childMsg.ID, State: "succeeded", Result: result}
		g.Members = append(g.Members, &collaboration.Member{ID: fmt.Sprint(i + 1), Name: fmt.Sprint(i + 1), SessionID: childSess.ID, Runs: []*collaboration.Run{run}})
		g.NextSequence++
		g.Events = append(g.Events, collaboration.Event{Sequence: g.NextSequence, From: fmt.Sprint(i + 1), RunID: childMsg.ID, Kind: "succeeded", Content: string(evtPayload)})
	}
	return g
}

// TestOctoTeamOutputsPlainTextNeverFabricatesAttachment confirms that subagents
// returning only text never trigger automatic attachment fabrication, even when
// the user prompt contains words like "子任务", "逐个", or "输出一份报告".
func TestOctoTeamOutputsPlainTextNeverFabricatesAttachment(t *testing.T) {
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs

	prompt := "请帮我检索相关文档与 Wiki 页面（尽量同一轮并发检索，不要逐个慢查）；如需分模块并行摘录要点，请优先使用轻量只读子任务（lightweight=true）并发整理，再由你统一汇总，输出一份对比调研报告。"
	req := f.admit(t, "owner", "group", prompt, "")
	msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant", Content: "draft"})
	require.NoError(t, err)
	ctx := f.service.businessContext(req.ctx, req, req.scope)
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.outputBinding = req.octoBinding
		s.textOutput = &textOutputStage{}
	})
	bindTextOutput(ctx, msg)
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
	run := &collaboration.Run{ID: "run-1", State: "succeeded"}
	g.Members = append(g.Members, &collaboration.Member{ID: "1", Name: "mod_1", SessionID: "child1", Runs: []*collaboration.Run{run}})
	g.Events = append(g.Events, collaboration.Event{From: "mod_1", RunID: "run-1", Kind: "succeeded", Content: `{"session_id":"child1","result":{"answer":"模块一调研要点"}}`})
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Create(&collaboration.Record{ID: scope.ID, TenantID: 7, UserID: scope.UserID, SessionID: scope.SessionID, Data: string(raw), Status: g.Status, Version: 1}).Error)

	answer := f.service.finalizeIMArtifacts(ctx, msg, "最终对比调研报告正文", true)
	require.Equal(t, "最终对比调研报告正文", answer)
	require.Empty(t, f.transport.sent)
	require.Zero(t, files.writes)
}

// TestOctoTeamOutputsRecoverOriginal resends only the failed version after a restart.
func TestOctoTeamOutputsRecoverOriginal(t *testing.T) {
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs
	req := f.admit(t, "owner", "group", "请各位专家整理输出报告", "")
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
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.outputBinding = req.octoBinding
		s.textOutput = &textOutputStage{}
	})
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
	g := seedChildArtifactOutputs(t, db, files, scope, "协作报告.md", [][]byte{[]byte("first"), []byte("second"), []byte("third")})
	// Add a cancelled child run (must be ignored).
	g.Members = append(g.Members, &collaboration.Member{ID: "4", Name: "4", SessionID: "child4", Runs: []*collaboration.Run{{ID: "4", State: "succeeded", CancelRequested: true}}})
	g.Events = append(g.Events, collaboration.Event{From: "4", RunID: "4", Kind: "succeeded", Content: `{"session_id":"child4","result":{"answer":"failed"}}`})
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
	fresh.SetMaxOpenConns(1)
	require.NoError(t, reopened.Exec("PRAGMA busy_timeout = 5000").Error)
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

// TestOctoTeamOutputsSameNamedChildFilesPartialResend checks multi-worker handoff
// when workers submit binary files sharing the exact same file name (report.xlsx):
// CopyChannelArtifact isolates each parent copy, failure #2 keeps #1/#3 sent and
// only #2 failed, and post-restart resend targets #2's exact bytes without rewrite.
func TestOctoTeamOutputsSameNamedChildFilesPartialResend(t *testing.T) {
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs

	req := f.admit(t, "owner", "group", "请各位专家分别生成并发送 report.xlsx", "")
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
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.outputBinding = req.octoBinding
		s.textOutput = &textOutputStage{}
	})
	team := &octoTeamTurn{guarded: true, authorize: func(context.Context) error { return nil }}
	ctx = team.attach(ctx, req.octoBinding)
	bindTextOutput(ctx, msg)

	c := types.ChannelCollaborationFromContext(ctx)
	p, ok := types.PrincipalFromContext(ctx)
	require.True(t, ok)
	identity, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.ThreadID, c.ScopeID, c.SessionID, msg.ID})
	require.NoError(t, err)
	digest := sha256.Sum256(identity)
	scope := collaboration.Scope{TenantID: 7, UserID: "imc:" + hex.EncodeToString(digest[:16]), SessionID: c.SessionID, ID: msg.ID}

	payloads := [][]byte{
		[]byte("PK\x03\x04worker-1-xlsx"),
		[]byte("PK\x03\x04worker-2-xlsx"),
		[]byte("PK\x03\x04worker-3-xlsx"),
	}
	g := collaboration.Group{Scope: scope, Status: "completed", LocalOwner: "worker"}
	team.status.GroupID = msg.ID
	for i, body := range payloads {
		childSess := &types.Session{TenantID: 7, UserID: scope.UserID, Kind: types.SessionKindAgentDelegated}
		require.NoError(t, db.Create(childSess).Error)
		childMsg := &types.Message{SessionID: childSess.ID, Role: "assistant", IsCompleted: true}
		require.NoError(t, db.Create(childMsg).Error)

		h := sha256.Sum256(body)
		srcKey := fmt.Sprintf("child-%d/report.xlsx", i+1)
		files.files[srcKey] = body
		art := types.MessageArtifact{
			URL: srcKey, FileName: "report.xlsx", FileType: ".xlsx",
			FileSize: int64(len(body)), ContentHash: hex.EncodeToString(h[:]),
		}
		rec := types.NewMessageArtifactRecords(childSess.ID, childMsg.ID, types.MessageArtifacts{art})
		require.NoError(t, db.Create(&rec).Error)

		result := collaboration.Result{MessageID: childMsg.ID, Answer: fmt.Sprintf("子任务 %d 已生成", i+1), Artifacts: types.MessageArtifacts{art}}
		evtPayload, err := json.Marshal(map[string]any{"session_id": childSess.ID, "result": result})
		require.NoError(t, err)
		run := &collaboration.Run{ID: childMsg.ID, State: "succeeded", Result: result}
		g.Members = append(g.Members, &collaboration.Member{ID: fmt.Sprint(i + 1), Name: fmt.Sprint(i + 1), SessionID: childSess.ID, Runs: []*collaboration.Run{run}})
		team.status.Tasks = append(team.status.Tasks, types.ChannelCollaborationTask{ID: fmt.Sprint(i + 1), RunID: run.ID, Status: run.State})
		g.NextSequence++
		g.Events = append(g.Events, collaboration.Event{Sequence: g.NextSequence, From: fmt.Sprint(i + 1), RunID: childMsg.ID, Kind: "succeeded", Content: string(evtPayload)})
	}
	raw, err := json.Marshal(g)
	require.NoError(t, err)
	require.NoError(t, db.Create(&collaboration.Record{
		ID: scope.ID, TenantID: 7, UserID: scope.UserID, SessionID: scope.SessionID, Data: string(raw), Status: g.Status, Version: 1,
	}).Error)

	answer := f.service.finalizeIMArtifacts(ctx, msg, "summary", true)
	require.Contains(t, answer, "1. report.xlsx（已确认）")
	require.Contains(t, answer, "2. report.xlsx（失败）")
	require.Contains(t, answer, "3. report.xlsx（已确认）")
	require.Equal(t, 3, files.writes)
	require.Equal(t, [][]byte{payloads[0], payloads[2]}, f.transport.sent)

	plan, err := currentTeamPlan(ctx)
	require.NoError(t, err)
	require.NotNil(t, plan)
	stored, err := collaboration.NewStore(db).Read(ctx, scope)
	require.NoError(t, err)
	require.False(t, stored.ReviewGoals(nil).Complete)
	require.Len(t, stored.DeliveryReceipts(), 3)
	// Mirror runQA: the batch is still staged until persistence succeeds.
	msg.Content, msg.IsCompleted = answer, true
	textArtifacts := f.service.persistIMDeliveredText(ctx, msg)
	require.NoError(t, msgs.UpdateMessage(ctx, msg))
	recordOctoOutputs(ctx, msg, textArtifacts)
	reply := &ReplyMessage{Content: answer}
	require.NoError(t, plan.review(ctx, reply))
	require.Equal(t, 1, strings.Count(reply.Content, "部分完成"))
	require.Contains(t, reply.Content, "成员 2 第 1 件发送失败")
	require.NotContains(t, reply.Content, "成员 1 第")
	require.NotContains(t, reply.Content, "成员 3 第")
	finish, err := plan.claim(ctx, bodyReceipt(reply.Content))
	require.NoError(t, err)
	require.NoError(t, finish("sent"))
	_, err = plan.claim(ctx, bodyReceipt("stale answer"))
	require.Error(t, err)

	pointer, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"sent", "failed", "sent"}, pointer.States)
	require.Len(t, pointer.Origins, 3)
	require.NotEqual(t, pointer.Origins[0], pointer.Origins[1])
	require.NotEqual(t, pointer.Origins[1], pointer.Origins[2])

	var location struct{ File string }
	require.NoError(t, db.Raw("PRAGMA database_list").Scan(&location).Error)
	conn, err := db.DB()
	require.NoError(t, err)
	require.NoError(t, conn.Close())
	reopened, err := gorm.Open(sqlite.Open(location.File), &gorm.Config{})
	require.NoError(t, err)
	fresh, err := reopened.DB()
	require.NoError(t, err)
	fresh.SetMaxOpenConns(1)
	require.NoError(t, reopened.Exec("PRAGMA busy_timeout = 5000").Error)
	t.Cleanup(func() { _ = fresh.Close() })

	f2 := newResendFixture(t)
	f2.serial = 1
	f2.service.db = reopened
	f2.files.files = files.files
	f2.service.messageService = &editMessages{MessageService: f2.service.messageService, repo: repository.NewMessageRepository(reopened)}
	f2.service.artifactCollector = nil
	retry := f2.admit(t, "owner", "group", "重发文件 2", "1")
	f2.service.executeQARequest(retry)
	require.Len(t, f2.transport.sent, 1)
	require.Equal(t, sha256.Sum256(payloads[1]), sha256.Sum256(f2.transport.sent[0]))
	require.Equal(t, 3, files.writes)
	stored, err = collaboration.NewStore(reopened).Read(t.Context(), scope)
	require.NoError(t, err)
	require.True(t, stored.ReviewGoals(nil).Complete, stored.DeliveryReceipts())
}

// TestOctoTeamOutputsUncertainAndReceiptFailureStopsRemaining verifies:
// 1) uncertain transport errors mark receipt "unknown" and demand explicit confirmation;
// 2) a failed noteTeamReceipt persistence immediately halts remaining deliveries.
func TestOctoTeamOutputsUncertainAndReceiptFailureStopsRemaining(t *testing.T) {
	setup := func(t *testing.T, check func(string) error, onSend func()) (*resendFixture, *qaRequest, *types.Message, context.Context) {
		t.Helper()
		f := newResendFixture(t)
		db := f.service.db
		require.NoError(t, db.AutoMigrate(&types.Session{}, &types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
		files := &editObjects{resendFiles: f.files}
		f.service.defaultFileSvc = files
		f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
		msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
		f.service.messageService = msgs
		req := f.admit(t, "owner", "group", "请各位专家整理输出报告", "")
		req.octoBinding.adapter = &stageTestAdapter{f.transport, func(name string) error {
			if onSend != nil {
				onSend()
			}
			return check(name)
		}}
		msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant", Content: "draft"})
		require.NoError(t, err)
		ctx := f.service.businessContext(req.ctx, req, req.scope)
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.outputBinding = req.octoBinding
			s.textOutput = &textOutputStage{}
		})
		bindTextOutput(ctx, msg)
		team := &octoTeamTurn{authorize: func(context.Context) error { return nil }}
		ctx = team.attach(ctx, req.octoBinding)
		c := types.ChannelCollaborationFromContext(ctx)
		p, ok := types.PrincipalFromContext(ctx)
		require.True(t, ok)
		identity, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.ThreadID, c.ScopeID, c.SessionID, msg.ID})
		require.NoError(t, err)
		digest := sha256.Sum256(identity)
		scope := collaboration.Scope{TenantID: 7, UserID: "imc:" + hex.EncodeToString(digest[:16]), SessionID: c.SessionID, ID: msg.ID}
		g := seedChildArtifactOutputs(t, db, files, scope, "协作报告.md", [][]byte{[]byte("first-body"), []byte("second-body")})
		raw, err := json.Marshal(g)
		require.NoError(t, err)
		require.NoError(t, db.Create(&collaboration.Record{
			ID: scope.ID, TenantID: 7, UserID: scope.UserID, SessionID: scope.SessionID, Data: string(raw), Status: g.Status, Version: 1,
		}).Error)
		return f, req, msg, ctx
	}

	t.Run("uncertain receipt requires confirmation before resend", func(t *testing.T) {
		calls := 0
		f, req, msg, ctx := setup(t, func(string) error {
			calls++
			if calls == 1 {
				return errors.New("gateway ack timeout")
			}
			return nil
		}, nil)
		answer := f.service.finalizeIMArtifacts(ctx, msg, "result", true)
		require.Contains(t, answer, "1. 协作报告.md（待核实）")
		require.Contains(t, answer, "2. 协作报告.md（已确认）")
		msg.Content, msg.IsCompleted = answer, true
		f.service.persistIMDeliveredText(ctx, msg)
		require.NoError(t, f.service.messageService.UpdateMessage(ctx, msg))
		recordOctoOutputs(ctx, msg, nil)
		ptr, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
		require.NoError(t, err)
		require.Equal(t, []string{"unknown", "sent"}, ptr.States)
		team := imTurnStateFromContext(ctx).octoTeamTurn
		require.Contains(t, team.checkedAnswer(answer), "渠道确认接受 1 份")

		// Unconfirmed resend of uncertain #1 refuses to resend blindly.
		unconfirmed := f.admit(t, "owner", "group", "重发文件 1", "1")
		f.service.executeQARequest(unconfirmed)
		require.Contains(t, f.reply(t, unconfirmed.msg), "确认重发文件 1")
		require.Len(t, f.transport.sent, 1) // still only #2 from initial turn

		confirmed := f.admit(t, "owner", "group", "确认重发文件 1", "1")
		f.service.executeQARequest(confirmed)
		require.Len(t, f.transport.sent, 2)
		require.Equal(t, []byte("first-body"), f.transport.sent[1])
	})

	t.Run("receipt persistence failure stops remaining files", func(t *testing.T) {
		var fRef *resendFixture
		var reqRef *qaRequest
		attempts := 0
		f, req, msg, ctx := setup(t, func(string) error { return nil }, func() {
			attempts++
			if attempts == 1 && fRef != nil && reqRef != nil {
				require.NoError(t, fRef.service.db.Exec("UPDATE im_channel_sessions SET status='revoked' WHERE id=?", reqRef.octoBinding.mappingID).Error)
			}
		})
		fRef, reqRef = f, req
		answer := f.service.finalizeIMArtifacts(ctx, msg, "result", true)
		require.Contains(t, answer, "回执保存未确认，已停止后续发送。")
		require.Equal(t, 1, attempts, "second file must never be sent after noteTeamReceipt fails")
		require.Len(t, f.transport.sent, 1)
	})
}
