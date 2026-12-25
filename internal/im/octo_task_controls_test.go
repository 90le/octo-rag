package im

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func octoTaskRefBySource(t *testing.T, f *bridgeFixture, source string) OctoTaskRef {
	t.Helper()
	var ref OctoTaskRef
	require.NoError(t, f.service.db.WithContext(context.Background()).
		Where("tenant_id = ? AND channel_id = ? AND source_message_id = ?", 7, "channel", source).
		Take(&ref).Error)
	return ref
}

func octoTaskRefByID(t *testing.T, f *bridgeFixture, id string) OctoTaskRef {
	t.Helper()
	var ref OctoTaskRef
	require.NoError(t, f.service.db.WithContext(context.Background()).
		Where("tenant_id = ? AND channel_id = ? AND task_id = ?", 7, "channel", id).
		Take(&ref).Error)
	return ref
}

func octoTaskControlByMessage(t *testing.T, f *bridgeFixture, id string) OctoTaskControl {
	t.Helper()
	var row OctoTaskControl
	require.NoError(t, f.service.db.WithContext(context.Background()).
		Where("tenant_id = ? AND channel_id = ? AND request_message_id = ?", 7, "channel", id).
		Take(&row).Error)
	return row
}

func dequeueBridgeRequest(t *testing.T, f *bridgeFixture) *qaRequest {
	t.Helper()
	q := f.service.qaQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	require.NotEmpty(t, q.queue)
	req := q.queue[0]
	q.queue = q.queue[1:]
	q.perUser[req.userKey]--
	if q.perUser[req.userKey] <= 0 {
		delete(q.perUser, req.userKey)
	}
	return req
}

func restartBridgeService(t *testing.T, f *bridgeFixture) *Service {
	t.Helper()
	s := &Service{
		db: f.service.db, sessionService: f.service.sessionService,
		agentService: f.service.agentService, tenantService: f.service.tenantService,
		channels: map[string]*channelState{
			"channel": {Channel: f.service.channels["channel"].Channel, Adapter: f.adapter},
		},
		rateLimiter: f.service.rateLimiter, rateLimitMax: 100,
		cmdRegistry: NewCommandRegistry(),
	}
	s.qaQueue = newQAQueue(0, 10, 10, 0, s.executeQARequest, nil)
	return s
}

func TestOctoTaskReferencesPersistCandidatesAcrossRestartAndIsolation(t *testing.T) {
	f := newBridgeFixture(t)
	group := f.input(t, "owner", "group", "任务一")
	area := f.input(t, "owner", "area", "任务二")
	other := f.input(t, "other", "group", "任务三")
	direct := f.input(t, "owner", "", "私聊任务")
	for _, msg := range []*IncomingMessage{group, area, other, direct} {
		f.send(t, msg)
	}
	require.Len(t, f.service.qaQueue.queue, 4)
	groupRef := octoTaskRefBySource(t, f, group.MessageID)
	areaRef := octoTaskRefBySource(t, f, area.MessageID)
	otherRef := octoTaskRefBySource(t, f, other.MessageID)
	directRef := octoTaskRefBySource(t, f, direct.MessageID)
	for _, ref := range []OctoTaskRef{groupRef, areaRef, otherRef, directRef} {
		require.EqualValues(t, 7, ref.TenantID)
		require.Equal(t, "channel", ref.ChannelID)
		require.Equal(t, "octo", ref.Platform)
		require.Equal(t, "bot", ref.BotID)
		require.Equal(t, "agent", ref.AgentID)
		require.Equal(t, octoTaskKindSingle, ref.ExecutionKind)
		require.Equal(t, octoTaskStateQueued, ref.State)
		require.False(t, ref.ReceivedAt.IsZero())
		require.False(t, ref.AcceptedAt.IsZero())
	}
	require.Equal(t, "group", groupRef.ChatType)
	require.Equal(t, "area", areaRef.SubareaID)
	require.Equal(t, "direct", directRef.ChatType)
	require.Empty(t, directRef.ChatID)
	require.NotEqual(t, groupRef.TaskID, otherRef.TaskID)

	restarted := restartBridgeService(t, f)
	sendRestarted := func(user, chat, text string) (*IncomingMessage, string) {
		msg := f.input(t, user, chat, text)
		require.NoError(t, restarted.HandleMessage(context.Background(), msg, "channel"))
		f.adapter.mu.Lock()
		defer f.adapter.mu.Unlock()
		return msg, strings.Join(f.adapter.replies[msg.MessageID], "\n")
	}
	_, list := sendRestarted("owner", "group", "/tasks")
	require.Contains(t, list, groupRef.TaskID)
	require.NotContains(t, list, areaRef.TaskID)
	require.NotContains(t, list, otherRef.TaskID)
	require.NotContains(t, list, directRef.TaskID)

	_, areaList := sendRestarted("owner", "area", "/tasks")
	require.Contains(t, areaList, areaRef.TaskID)
	require.NotContains(t, areaList, groupRef.TaskID)
	_, otherList := sendRestarted("other", "group", "/tasks")
	require.Contains(t, otherList, otherRef.TaskID)
	require.NotContains(t, otherList, groupRef.TaskID)

	_, status := sendRestarted("owner", "group", "/status "+groupRef.TaskID)
	require.Contains(t, status, "排队")
	_, denied := sendRestarted("other", "group", "/status "+groupRef.TaskID)
	require.Equal(t, teamUnavailable, denied)
	require.NotContains(t, denied, groupRef.TaskID)
	_, deniedStop := sendRestarted("other", "group", "/stop "+groupRef.TaskID)
	require.Equal(t, teamUnavailable, deniedStop)
	require.NotContains(t, deniedStop, groupRef.TaskID)
	after := octoTaskRefByID(t, f, groupRef.TaskID)
	require.Nil(t, after.StopRequestedAt)
	require.Zero(t, after.ControlVersion)

	for _, req := range f.service.qaQueue.queue {
		req.cancel()
	}
}

func TestOctoTaskCandidatesFilterAuthorizationBeforeBoundedQuery(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "本人任务")
	f.send(t, msg)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	restarted := restartBridgeService(t, f)

	now := time.Now().UTC()
	for i := 0; i < 65; i++ {
		decoy := ref
		decoy.TaskID = fmt.Sprintf("d%011x", i+1)
		decoy.SourceMessageID = fmt.Sprintf("octo:bot:decoy-%d", i+1)
		decoy.OwnerUserID = fmt.Sprintf("other-%d", i+1)
		decoy.OwnerDigest = fmt.Sprintf("%064x", i+1)
		decoy.State = octoTaskStateRunning
		decoy.CreatedAt = now.Add(time.Duration(i+1) * time.Second)
		decoy.UpdatedAt = decoy.CreatedAt
		require.NoError(t, f.service.db.Create(&decoy).Error)
	}

	list := f.input(t, "owner", "group", "/tasks")
	require.NoError(t, restarted.HandleMessage(context.Background(), list, "channel"))
	f.adapter.mu.Lock()
	reply := strings.Join(f.adapter.replies[list.MessageID], "\n")
	f.adapter.mu.Unlock()
	require.Contains(t, reply, ref.TaskID)
	require.NotContains(t, reply, "d00000000001")
}

func TestOctoTaskQueryAndStopAreDurableDuringLongTool(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.SetOctoTaskIntentResolver(func(_ context.Context, msg *IncomingMessage) (OctoTaskIntent, bool, error) {
		if strings.TrimSpace(imQuestionText(msg)) == "做到哪了" {
			return OctoTaskIntent{Action: OctoTaskIntentStatus}, true, nil
		}
		return OctoTaskIntent{}, false, nil
	})
	taskMsg := f.input(t, "owner", "group", "执行一个长工具")
	f.send(t, taskMsg)
	req := dequeueBridgeRequest(t, f)
	taskID := octoTaskRefBySource(t, f, taskMsg.MessageID).TaskID
	started := make(chan struct{})
	observed := make(chan struct {
		ref  OctoTaskRef
		ctrl OctoTaskControl
		err  error
	}, 1)
	f.sessions.run = func(ctx context.Context, _ *types.QARequest, _ *event.EventBus) error {
		close(started)
		<-ctx.Done()
		var ref OctoTaskRef
		var ctrl OctoTaskControl
		err := f.service.db.WithContext(context.Background()).
			Where("tenant_id = ? AND channel_id = ? AND task_id = ?", 7, "channel", taskID).Take(&ref).Error
		if err == nil {
			err = f.service.db.WithContext(context.Background()).
				Where("tenant_id = ? AND channel_id = ? AND task_id = ? AND action = ?", 7, "channel", taskID, octoActionStop).
				Take(&ctrl).Error
		}
		observed <- struct {
			ref  OctoTaskRef
			ctrl OctoTaskControl
			err  error
		}{ref: ref, ctrl: ctrl, err: err}
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f.service.executeQARequest(req)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("long tool did not start")
	}
	require.Eventually(t, func() bool {
		ref := octoTaskRefByID(t, f, taskID)
		return ref.State == octoTaskStateRunning
	}, 5*time.Second, 10*time.Millisecond)

	query := f.input(t, "owner", "group", "做到哪了")
	f.send(t, query)
	require.Contains(t, f.reply(t, query), taskID)
	statusControl := octoTaskControlByMessage(t, f, query.MessageID)
	require.Equal(t, octoActionStatus, statusControl.Action)
	require.Equal(t, taskID, statusControl.TaskID)
	require.False(t, statusControl.AcceptedAt.IsZero())
	require.NotNil(t, statusControl.QuiescentAt)
	require.NotNil(t, statusControl.IsolationReleasedAt)

	stop := f.input(t, "owner", "group", "/stop "+taskID)
	f.send(t, stop)
	select {
	case seen := <-observed:
		require.NoError(t, seen.err)
		require.NotNil(t, seen.ref.StopRequestedAt, "stop barrier must be durable before cancellation")
		require.Equal(t, octoActionStop, seen.ctrl.Action)
		require.False(t, seen.ctrl.AcceptedAt.IsZero())
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not observe cancellation")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("long task did not terminate")
	}
	finalRef := octoTaskRefByID(t, f, taskID)
	require.Equal(t, octoTaskStateStopped, finalRef.State)
	require.NotNil(t, finalRef.QuiescentAt)
	require.NotNil(t, finalRef.IsolationReleasedAt)
	finalStop := octoTaskControlByMessage(t, f, stop.MessageID)
	require.Equal(t, octoControlReleased, finalStop.State)
	require.False(t, finalStop.AcceptedAt.Before(finalStop.ReceivedAt))
	require.NotNil(t, finalStop.QuiescentAt)
	require.NotNil(t, finalStop.IsolationReleasedAt)

	// A restarted dispatcher must still deduplicate the same authenticated
	// message through the durable ledger rather than the in-memory dedup cache.
	restarted := restartBridgeService(t, f)
	require.NoError(t, restarted.HandleMessage(context.Background(), stop, "channel"))
	f.adapter.mu.Lock()
	stopReplies := append([]string(nil), f.adapter.replies[stop.MessageID]...)
	f.adapter.mu.Unlock()
	require.Len(t, stopReplies, 2)
	require.Contains(t, stopReplies[1], "未重复停止")
	var stops int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND task_id = ? AND action = ?", 7, "channel", taskID, octoActionStop).
		Count(&stops).Error)
	require.EqualValues(t, 1, stops)

	before := octoTaskRefByID(t, f, taskID)
	decision, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope,
		DefaultOctoTeamPolicy(), octoTaskControlInput{
			RequestMessageID: "octo:bot:after-stop", TaskID: taskID, SourceKind: octoSourceExplicit,
			Action: octoActionResume, Content: "resume", ExpectedVersion: before.ControlVersion,
		})
	require.NoError(t, err)
	require.False(t, decision.Accepted)
	require.Equal(t, octoOutcomeStopped, decision.Outcome)
	after := octoTaskRefByID(t, f, taskID)
	require.Equal(t, before.ControlVersion, after.ControlVersion)
}

func TestOctoNaturalLanguageAndTrustedReferenceResolution(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.SetOctoTaskIntentResolver(func(_ context.Context, msg *IncomingMessage) (OctoTaskIntent, bool, error) {
		text := strings.TrimSpace(imQuestionText(msg))
		switch {
		case text == "做到哪了":
			return OctoTaskIntent{Action: OctoTaskIntentStatus}, true, nil
		case text == "停止":
			return OctoTaskIntent{Action: OctoTaskIntentStop}, true, nil
		case strings.HasPrefix(text, "任务 "):
			fields := strings.Fields(text)
			if len(fields) == 3 && fields[2] == "进度" {
				return OctoTaskIntent{Action: OctoTaskIntentStatus, TaskID: fields[1]}, true, nil
			}
		}
		return OctoTaskIntent{}, false, nil
	})
	msgA := f.input(t, "owner", "group", "任务A")
	callA := f.run(t, msgA)
	refA := octoTaskRefBySource(t, f, msgA.MessageID)
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, refA.TaskID).State == octoTaskStateRunning
	}, 5*time.Second, 10*time.Millisecond)

	statusQuery := f.input(t, "owner", "group", "做到哪了")
	f.send(t, statusQuery)
	require.Contains(t, f.reply(t, statusQuery), refA.TaskID)
	unique := octoTaskControlByMessage(t, f, statusQuery.MessageID)
	require.Equal(t, octoSourceUnique, unique.SourceKind)
	require.Equal(t, refA.TaskID, unique.TaskID)

	msgB := f.input(t, "owner", "group", "任务B")
	callB := f.run(t, msgB)
	refB := octoTaskRefBySource(t, f, msgB.MessageID)
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, refB.TaskID).State == octoTaskStateRunning
	}, 5*time.Second, 10*time.Millisecond)

	ambiguous := f.input(t, "owner", "group", "做到哪了")
	f.send(t, ambiguous)
	require.Contains(t, f.reply(t, ambiguous), refA.TaskID)
	require.Contains(t, f.reply(t, ambiguous), refB.TaskID)
	require.Contains(t, f.reply(t, ambiguous), "多个任务")
	var ambiguousControls int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND request_message_id = ?", 7, "channel", ambiguous.MessageID).
		Count(&ambiguousControls).Error)
	require.Zero(t, ambiguousControls)

	quoteID := strings.TrimPrefix(msgA.MessageID, "octo:bot:")
	quoted := f.input(t, "owner", "group", "/status")
	quoted.Quote = &QuotedMessage{SenderID: "owner", MessageID: quoteID}
	f.send(t, quoted)
	require.Contains(t, f.reply(t, quoted), "执行")
	quotedControl := octoTaskControlByMessage(t, f, quoted.MessageID)
	require.Equal(t, octoSourceQuote, quotedControl.SourceKind)
	require.Equal(t, refA.TaskID, quotedControl.TaskID)

	conflict := f.input(t, "owner", "group", "/status "+refB.TaskID)
	conflict.Quote = &QuotedMessage{SenderID: "owner", MessageID: quoteID}
	f.send(t, conflict)
	require.Equal(t, teamUnavailable, f.reply(t, conflict))
	var conflictControls int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND request_message_id = ?", 7, "channel", conflict.MessageID).
		Count(&conflictControls).Error)
	require.Zero(t, conflictControls)

	explicit := f.input(t, "owner", "group", "任务 "+refB.TaskID+" 进度")
	f.send(t, explicit)
	require.Contains(t, f.reply(t, explicit), refB.TaskID)
	explicitControl := octoTaskControlByMessage(t, f, explicit.MessageID)
	require.Equal(t, octoSourceExplicit, explicitControl.SourceKind)
	require.Equal(t, refB.TaskID, explicitControl.TaskID)

	denied := f.input(t, "other", "group", "/status "+refA.TaskID)
	f.send(t, denied)
	require.Equal(t, teamUnavailable, f.reply(t, denied))
	require.NotContains(t, f.reply(t, denied), refA.TaskID)

	stopAmbiguous := f.input(t, "owner", "group", "停止")
	f.send(t, stopAmbiguous)
	require.Contains(t, f.reply(t, stopAmbiguous), refA.TaskID)
	require.Contains(t, f.reply(t, stopAmbiguous), refB.TaskID)
	require.Nil(t, octoTaskRefByID(t, f, refA.TaskID).StopRequestedAt)
	require.Nil(t, octoTaskRefByID(t, f, refB.TaskID).StopRequestedAt)

	// Finish B, leaving A as the sole active task; the natural stop now takes
	// exactly that target and leaves an auditable stop control.
	close(callB.release)
	callB.wait(t)
	stopA := f.input(t, "owner", "group", "停止")
	f.send(t, stopA)
	callA.wait(t)
	f.adapter.mu.Lock()
	stopReplies := append([]string(nil), f.adapter.replies[stopA.MessageID]...)
	f.adapter.mu.Unlock()
	require.True(t, len(stopReplies) == 0 || strings.Contains(strings.Join(stopReplies, "\n"), "已请求中止"))
	stopped := octoTaskControlByMessage(t, f, stopA.MessageID)
	require.Equal(t, refA.TaskID, stopped.TaskID)
	require.Equal(t, octoSourceUnique, stopped.SourceKind)
}

func TestOctoAdminCandidatesMatchAdminStopAbility(t *testing.T) {
	f := newBridgeFixture(t)
	msgA := f.input(t, "owner", "area", "管理员可见任务A")
	f.send(t, msgA)
	refA := octoTaskRefBySource(t, f, msgA.MessageID)

	list := f.input(t, "manager", "area", "/tasks")
	f.send(t, list)
	require.Contains(t, f.reply(t, list), refA.TaskID)
	require.Contains(t, f.reply(t, list), "组内成员任务")
	otherArea := f.input(t, "manager", "other", "/tasks")
	f.send(t, otherArea)
	require.NotContains(t, f.reply(t, otherArea), refA.TaskID)

	stop := f.input(t, "manager", "area", "/stop "+refA.TaskID)
	f.send(t, stop)
	require.Contains(t, f.reply(t, stop), "取消排队")
	stopped := octoTaskRefByID(t, f, refA.TaskID)
	require.NotNil(t, stopped.StopRequestedAt)
	require.Equal(t, octoTaskStateStopped, stopped.State)

	f.setPolicy(t, `{"allow_admin_stop":false}`)
	msgB := f.input(t, "owner", "area", "管理员不可见任务B")
	f.send(t, msgB)
	refB := octoTaskRefBySource(t, f, msgB.MessageID)
	require.False(t, refB.AdminStopAllowed)
	hidden := f.input(t, "manager", "area", "/tasks")
	f.send(t, hidden)
	require.NotContains(t, f.reply(t, hidden), refB.TaskID)
	denied := f.input(t, "manager", "area", "/stop "+refB.TaskID)
	f.send(t, denied)
	require.Equal(t, teamUnavailable, f.reply(t, denied))
	require.Nil(t, octoTaskRefByID(t, f, refB.TaskID).StopRequestedAt)
	for _, req := range f.service.qaQueue.queue {
		req.cancel()
	}
}

func TestOctoControlWordsInUntrustedContentDoNotTargetTasks(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "请处理一个长任务")
	call := f.run(t, msg)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, ref.TaskID).State == octoTaskStateRunning
	}, 5*time.Second, 10*time.Millisecond)

	// Ordinary text containing control words is a new question, not a control.
	question := f.input(t, "owner", "group", "请解释文档里的停止任务 "+ref.TaskID+" 和 /stop")
	f.send(t, question)
	questionReq := dequeueBridgeRequest(t, f)
	questionReq.cancel()
	questionRef := octoTaskRefBySource(t, f, question.MessageID)
	require.NotEqual(t, ref.TaskID, questionRef.TaskID)
	require.Nil(t, octoTaskRefByID(t, f, ref.TaskID).StopRequestedAt)
	require.Zero(t, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)

	// An attachment caption is data, never a control command.
	fileMsg := f.input(t, "owner", "group", "placeholder")
	fileMsg.MessageType = MessageTypeFile
	fileMsg.FileKey = "first"
	fileMsg.FileName = "first.txt"
	fileMsg.Content = "@机器人 停止"
	fileMsg.Extra[OctoQuestionTextKey] = "停止"
	fileMsg.Extra["octo_command_text"] = "停止"
	f.send(t, fileMsg)
	fileReq := dequeueBridgeRequest(t, f)
	fileReq.cancel()
	require.Nil(t, octoTaskRefByID(t, f, ref.TaskID).StopRequestedAt)
	var controls int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND task_id = ?", 7, "channel", ref.TaskID).
		Count(&controls).Error)
	require.Zero(t, controls)

	// Retrieved content and model output can contain command-looking text but
	// never re-enter the inbound parser.
	modelMsg := f.input(t, "owner", "group", "请总结知识库中的内容")
	f.send(t, modelMsg)
	modelReq := dequeueBridgeRequest(t, f)
	f.sessions.run = func(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete, SessionID: req.Session.ID,
			Data: event.AgentCompleteData{
				MessageID:   req.AssistantMessageID,
				FinalAnswer: "知识库说明：停止任务 " + ref.TaskID + " /stop",
			},
		})
	}
	modelDone := make(chan struct{})
	go func() {
		defer close(modelDone)
		f.service.executeQARequest(modelReq)
	}()
	select {
	case <-modelDone:
	case <-time.After(5 * time.Second):
		t.Fatal("model answer did not finish")
	}
	require.Nil(t, octoTaskRefByID(t, f, ref.TaskID).StopRequestedAt)
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND task_id = ?", 7, "channel", ref.TaskID).
		Count(&controls).Error)
	require.Zero(t, controls)
	close(call.release)
	call.wait(t)
}

func TestOctoTaskControlLedgerIdempotencyStopPrecedenceAndTimes(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "账本任务")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	policy := DefaultOctoTeamPolicy()
	input := octoTaskControlInput{
		RequestMessageID: "octo:bot:pause-1", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionPause, Content: "selector", ReceivedAt: time.Now().Add(-time.Second),
	}
	first, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, input)
	require.NoError(t, err)
	require.True(t, first.Accepted)
	require.EqualValues(t, 1, first.ResultVersion)
	second, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, input)
	require.NoError(t, err)
	require.True(t, second.Replayed)
	require.True(t, second.Accepted)
	require.Equal(t, first.ResultVersion, second.ResultVersion)
	changed := input
	changed.Content = "different-selector"
	conflict, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, changed)
	require.NoError(t, err)
	require.True(t, conflict.DigestMismatch)
	require.Equal(t, octoOutcomeConflict, conflict.Outcome)
	require.EqualValues(t, 1, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)

	stop, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:stop-1", TaskID: ref.TaskID, SourceKind: octoSourceExplicit, Action: octoActionStop,
		ExpectedVersion: 1,
	})
	require.NoError(t, err)
	require.True(t, stop.Accepted)
	require.EqualValues(t, 2, stop.ResultVersion)
	stopping := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, octoTaskStateStopping, stopping.State)
	require.NotNil(t, stopping.StopRequestedAt)
	afterStop, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:resume-1", TaskID: ref.TaskID, SourceKind: octoSourceExplicit, Action: octoActionResume,
		ExpectedVersion: 2,
	})
	require.NoError(t, err)
	require.False(t, afterStop.Accepted)
	require.Equal(t, octoOutcomeStopped, afterStop.Outcome)
	require.EqualValues(t, 2, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)

	var count int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND task_id = ?", 7, "channel", ref.TaskID).Count(&count).Error)
	require.EqualValues(t, 3, count)

	f.service.finishOctoTaskRef(context.Background(), req.octoBinding, ProcessingStopped)
	f.service.markOctoTaskIsolationReleased(context.Background(), req.octoBinding)
	stopRow := octoTaskControlByMessage(t, f, "octo:bot:stop-1")
	require.Equal(t, octoControlReleased, stopRow.State)
	require.False(t, stopRow.AcceptedAt.Before(stopRow.ReceivedAt))
	require.NotNil(t, stopRow.QuiescentAt)
	require.NotNil(t, stopRow.IsolationReleasedAt)
	final := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, octoTaskStateStopped, final.State)
	require.NotNil(t, final.QuiescentAt)
	require.NotNil(t, final.IsolationReleasedAt)
}
