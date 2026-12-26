package im

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func TestOctoTaskControlVersionCASAndDuplicateStop(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "版本控制任务")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	policy := DefaultOctoTeamPolicy()

	pause, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:pause-cas", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionPause, Content: "selector-a", ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.True(t, pause.Accepted)
	require.EqualValues(t, 1, pause.ResultVersion)

	stale, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:pause-stale", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionPause, Content: "selector-b", ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.False(t, stale.Accepted)
	require.Equal(t, octoOutcomeStale, stale.Outcome)
	require.Equal(t, "control_version_stale", stale.ErrorCode)
	require.EqualValues(t, 1, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)

	stopAtInput := time.Now().Add(-time.Second)
	stop1, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:stop-first", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionStop, ExpectedVersion: 1, ReceivedAt: stopAtInput,
	})
	require.NoError(t, err)
	require.True(t, stop1.Accepted)
	require.EqualValues(t, 2, stop1.ResultVersion)
	firstBarrier := octoTaskRefByID(t, f, ref.TaskID)
	require.NotNil(t, firstBarrier.StopRequestedAt)

	stop2, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:stop-second", TaskID: ref.TaskID, SourceKind: octoSourceCard,
		Action: octoActionStop, ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.False(t, stop2.Accepted)
	require.Equal(t, octoOutcomeStopped, stop2.Outcome)
	require.Equal(t, "duplicate_stop", stop2.ErrorCode)
	require.Equal(t, stop1.ResultVersion, stop2.ResultVersion)
	require.Equal(t, "octo:bot:stop-first", stop2.OriginalRequestMessageID)
	require.True(t, stop2.AcceptedAt.Equal(stop1.AcceptedAt))
	afterSecond := octoTaskRefByID(t, f, ref.TaskID)
	require.Equal(t, firstBarrier.ControlVersion, afterSecond.ControlVersion)
	require.True(t, firstBarrier.StopRequestedAt.Equal(*afterSecond.StopRequestedAt))

	replay2, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:stop-second", TaskID: ref.TaskID, SourceKind: octoSourceCard,
		Action: octoActionStop, ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.True(t, replay2.Replayed)
	require.Equal(t, stop1.ResultVersion, replay2.ResultVersion)
	require.Equal(t, "octo:bot:stop-first", replay2.OriginalRequestMessageID)
	require.True(t, replay2.AcceptedAt.Equal(stop1.AcceptedAt))

	// Two workers on the same shared file database race for one control version:
	// exactly one transaction may win and the other must receive a stale result.
	msg2 := f.input(t, "owner", "group", "并发控制任务")
	f.send(t, msg2)
	req2 := dequeueBridgeRequest(t, f)
	ref2 := octoTaskRefBySource(t, f, msg2.MessageID)
	start := make(chan struct{})
	var wg sync.WaitGroup
	decisions := make([]octoTaskControlDecision, 2)
	errs := make([]error, 2)
	for i := 0; i < 2; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			decisions[i], errs[i] = f.service.acceptOctoTaskControl(
				context.Background(), req2.octoBinding, req2.scope, policy,
				octoTaskControlInput{
					RequestMessageID: "octo:bot:concurrent-" + string(rune('a'+i)),
					TaskID:           ref2.TaskID, SourceKind: octoSourceExplicit,
					Action: octoActionPause, Content: "concurrent", ExpectedVersion: 0,
				})
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	accepted, staleCount := 0, 0
	for _, decision := range decisions {
		if decision.Accepted {
			accepted++
		} else if decision.Outcome == octoOutcomeStale {
			staleCount++
		}
	}
	require.Equal(t, 1, accepted)
	require.Equal(t, 1, staleCount)
	require.EqualValues(t, 1, octoTaskRefByID(t, f, ref2.TaskID).ControlVersion)
}

func TestOctoTaskConcurrentStopAndTakeoverAcrossServices(t *testing.T) {
	f := newBridgeFixture(t)
	other := restartBridgeService(t, f)

	stopMsg := f.input(t, "owner", "group", "双实例并发停止")
	f.send(t, stopMsg)
	stopReq := dequeueBridgeRequest(t, f)
	stopRef := octoTaskRefBySource(t, f, stopMsg.MessageID)
	policy := DefaultOctoTeamPolicy()
	start := make(chan struct{})
	var wg sync.WaitGroup
	decisions := make([]octoTaskControlDecision, 2)
	errs := make([]error, 2)
	services := []*Service{f.service, other}
	for i := 0; i < 2; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			decisions[i], errs[i] = services[i].acceptOctoTaskControl(
				context.Background(), stopReq.octoBinding, stopReq.scope, policy,
				octoTaskControlInput{
					RequestMessageID: "octo:bot:dual-stop-" + string(rune('a'+i)),
					TaskID:           stopRef.TaskID, SourceKind: octoSourceExplicit,
					Action: octoActionStop, ExpectedVersion: 0,
				})
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, errs[0])
	require.NoError(t, errs[1])
	accepted, duplicate := 0, 0
	var firstSequence int64
	for _, decision := range decisions {
		switch {
		case decision.Accepted:
			accepted++
			firstSequence = decision.ResultVersion
		case decision.Outcome == octoOutcomeStopped && decision.ErrorCode == "duplicate_stop":
			duplicate++
		}
	}
	require.Equal(t, 1, accepted)
	require.Equal(t, 1, duplicate)
	stoppedRef := octoTaskRefByID(t, f, stopRef.TaskID)
	require.EqualValues(t, 1, stoppedRef.ControlVersion)
	require.EqualValues(t, 1, firstSequence)
	require.Equal(t, octoTaskStateStopping, stoppedRef.State)

	takeoverMsg := f.input(t, "owner", "group", "双实例租约接管")
	f.send(t, takeoverMsg)
	takeoverReq := dequeueBridgeRequest(t, f)
	takeoverRef := octoTaskRefBySource(t, f, takeoverMsg.MessageID)
	oldBinding := *takeoverReq.octoBinding
	run, stopped, err := f.service.beginOctoTaskExecution(context.Background(), &oldBinding)
	require.NoError(t, err)
	require.True(t, run)
	require.False(t, stopped)
	require.EqualValues(t, 1, oldBinding.octoLeaseToken)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			7, "channel", "bot", takeoverRef.TaskID).
		Updates(map[string]any{
			"lease_expires_at": time.Now().UTC().Add(-time.Second),
			"updated_at":       time.Now().UTC().Add(-time.Second),
		}).Error)
	candidateA := *takeoverReq.octoBinding
	candidateA.service = f.service
	candidateB := *takeoverReq.octoBinding
	candidateB.service = other
	candidates := []*octoExecutionBinding{&candidateA, &candidateB}
	takeoverServices := []*Service{f.service, other}
	runs := make([]bool, 2)
	takeoverErrs := make([]error, 2)
	start = make(chan struct{})
	wg = sync.WaitGroup{}
	for i := 0; i < 2; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			runs[i], _, takeoverErrs[i] = takeoverServices[i].beginOctoTaskExecution(context.Background(), candidates[i])
		}()
	}
	close(start)
	wg.Wait()
	require.NoError(t, takeoverErrs[0])
	require.NoError(t, takeoverErrs[1])
	require.NotEqual(t, runs[0], runs[1], "exactly one instance may claim the expired lease")
	var newBinding *octoExecutionBinding
	if runs[0] {
		newBinding = &candidateA
	} else {
		newBinding = &candidateB
	}
	require.EqualValues(t, 2, newBinding.octoLeaseToken)

	// The old worker may still return, but its stale fence cannot publish a
	// completion over the new lease.
	f.service.finishOctoTaskRef(context.Background(), &oldBinding, ProcessingCompleted)
	reported := octoTaskRefByID(t, f, takeoverRef.TaskID)
	require.Equal(t, octoTaskStateRunning, reported.State)
	require.EqualValues(t, 2, reported.LeaseToken)
	require.Equal(t, newBinding.octoLeaseOwner, reported.LeaseOwner)

	if runs[0] {
		f.service.finishOctoTaskRef(context.Background(), newBinding, ProcessingCompleted)
	} else {
		other.finishOctoTaskRef(context.Background(), newBinding, ProcessingCompleted)
	}
	final := octoTaskRefByID(t, f, takeoverRef.TaskID)
	require.Equal(t, octoTaskStateCompleted, final.State)
	require.Equal(t, octoStageCompleted, final.Stage)
}

func TestOctoTaskRevisionPlanFenceAndRuntimeCAS(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.agentService.(*stubIMAgentService).agent.Config.Collaboration = &types.CollaborationConfig{
		Mode:          types.CollaborationModeRequired,
		PolicyVersion: types.CollaborationPolicyVersion,
	}
	msg := f.input(t, "owner", "group", "用三个智能体分别调查市场、定价和渠道")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	st := imTurnStateFromContext(call.ctx)
	require.NotNil(t, st)
	require.NotNil(t, st.octoTeamTurn)
	turn := st.octoTeamTurn
	state := revisionTestStatus()
	turn.mu.Lock()
	turn.assistantID = "team-group"
	turn.status = state
	turn.mu.Unlock()
	revises := 0
	turn.setSyncControlReplay()
	capability.Bind(types.ChannelCollaborationControl{Revise: func(_ context.Context, _ types.ChannelGoalRevision) error {
		revises++
		return nil
	}})
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Updates(map[string]any{"plan_revision": 1, "control_version": 0}).Error)
	ref.PlanRevision, ref.ControlVersion = 1, 0
	binding := turn.binding
	require.NotNil(t, binding)

	command := octoTeamCommand{
		action: teamRevise, id: turn.id, nativeSlash: true, nativeRevision: true, content: "重做第2项",
	}
	prepared, reply, ok := prepareRevisionCommand(command, turn.id, state, "octo:bot:revision-same")
	require.True(t, ok)
	require.Contains(t, reply, "重做第 2 项")
	raw, err := json.Marshal(prepared)
	require.NoError(t, err)
	input := octoTaskControlInput{
		RequestMessageID: "octo:bot:revision-same", TaskID: ref.TaskID,
		SourceKind: octoSourceQuote, Action: octoActionRevise, Content: command.content,
		ExpectedVersion: 0, RuntimeVersion: 1, RuntimePayload: string(raw), NativeRevision: true,
	}
	first, err := f.service.acceptOctoTaskControl(context.Background(), binding, nil, DefaultOctoTeamPolicy(), input)
	require.NoError(t, err)
	require.True(t, first.Accepted)
	require.EqualValues(t, 1, first.ResultVersion)

	staleControl := input
	staleControl.RequestMessageID = "octo:bot:revision-stale-control"
	second, err := f.service.acceptOctoTaskControl(context.Background(), binding, nil, DefaultOctoTeamPolicy(), staleControl)
	require.NoError(t, err)
	require.False(t, second.Accepted)
	require.Equal(t, octoOutcomeStale, second.Outcome)
	require.Equal(t, "control_version_stale", second.ErrorCode)
	require.EqualValues(t, 1, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)

	require.True(t, turn.applyRevisionCommand(context.Background(), prepared, binding))
	require.Equal(t, 1, revises)
	turn.mu.Lock()
	require.EqualValues(t, 2, turn.status.PlanRevision)
	turn.mu.Unlock()
	require.EqualValues(t, 2, octoTaskRefByID(t, f, ref.TaskID).PlanRevision)

	stalePlan := input
	stalePlan.RequestMessageID = "octo:bot:revision-stale-plan"
	stalePlan.ExpectedVersion = 1
	third, err := f.service.acceptOctoTaskControl(context.Background(), binding, nil, DefaultOctoTeamPolicy(), stalePlan)
	require.NoError(t, err)
	require.False(t, third.Accepted)
	require.Equal(t, octoOutcomeStale, third.Outcome)
	require.Equal(t, "plan_revision_stale", third.ErrorCode)
	require.EqualValues(t, 1, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)
	require.False(t, turn.applyRevisionCommand(context.Background(), prepared, binding))
	require.Equal(t, 1, revises, "stale plan revision must be rejected in the runtime CAS")
	close(call.release)
	call.wait(t)
}

func TestOctoTaskRecoveryReconcilesExpiredLeases(t *testing.T) {
	t.Run("expired running", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "崩溃中的长任务")
		f.send(t, msg)
		req := dequeueBridgeRequest(t, f)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		run, _, err := f.service.beginOctoTaskExecution(context.Background(), req.octoBinding)
		require.NoError(t, err)
		require.True(t, run)
		oldWorker := *req.octoBinding
		past := time.Now().UTC().Add(-2 * time.Minute)
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
			Updates(map[string]any{"lease_expires_at": past, "updated_at": past}).Error)
		restarted := restartBridgeService(t, f)
		require.NoError(t, restarted.RecoverOctoTaskControls(context.Background()))
		restarted.finishOctoTaskRef(context.Background(), &oldWorker, ProcessingCompleted)
		got := octoTaskRefByID(t, f, ref.TaskID)
		require.Equal(t, octoTaskStateInterrupted, got.State)
		require.Equal(t, octoStageInterrupted, got.Stage)
		require.Equal(t, "lease_expired", got.BlockedReason)
		require.Equal(t, octoDeliveryNeedsReconcile, got.DeliveryState)
		require.Empty(t, got.LeaseOwner)
		require.Nil(t, got.LeaseExpiresAt)
		require.Nil(t, got.QuiescentAt)
		status := f.input(t, "owner", "group", "/status "+ref.TaskID)
		require.NoError(t, restarted.HandleMessage(context.Background(), status, "channel"))
		f.adapter.mu.Lock()
		reply := strings.Join(f.adapter.replies[status.MessageID], "\n")
		f.adapter.mu.Unlock()
		require.Contains(t, reply, "执行中断")
		require.Contains(t, reply, "交付待核")
		require.NotContains(t, reply, "正在执行")
	})

	t.Run("queued and stopping", func(t *testing.T) {
		f := newBridgeFixture(t)
		queuedMsg := f.input(t, "owner", "group", "排队遗留任务")
		f.send(t, queuedMsg)
		queuedRef := octoTaskRefBySource(t, f, queuedMsg.MessageID)
		past := time.Now().UTC().Add(-2 * time.Minute)
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", queuedRef.TaskID).
			Update("updated_at", past).Error)

		stopMsg := f.input(t, "owner", "group", "停止遗留任务")
		f.send(t, stopMsg)
		_ = dequeueBridgeRequest(t, f)
		stopReq := dequeueBridgeRequest(t, f)
		stopRef := octoTaskRefBySource(t, f, stopMsg.MessageID)
		accepted, err := f.service.acceptOctoTaskControl(context.Background(), stopReq.octoBinding, stopReq.scope, DefaultOctoTeamPolicy(), octoTaskControlInput{
			RequestMessageID: "octo:bot:legacy-stop", TaskID: stopRef.TaskID, SourceKind: octoSourceExplicit,
			Action: octoActionStop, ExpectedVersion: 0,
		})
		require.NoError(t, err)
		require.True(t, accepted.Accepted)

		restarted := restartBridgeService(t, f)
		require.NoError(t, restarted.RecoverOctoTaskControls(context.Background()))
		queuedAfter := octoTaskRefByID(t, f, queuedRef.TaskID)
		require.Equal(t, octoTaskStateRecoverable, queuedAfter.State)
		require.Equal(t, "recovery_pending", queuedAfter.BlockedReason)
		require.Equal(t, octoDeliveryNotStarted, queuedAfter.DeliveryState)
		stoppedAfter := octoTaskRefByID(t, f, stopRef.TaskID)
		require.Equal(t, octoTaskStateStopped, stoppedAfter.State)
		require.Equal(t, octoStageStopped, stoppedAfter.Stage)
		require.NotNil(t, stoppedAfter.QuiescentAt)
		require.NotNil(t, stoppedAfter.IsolationReleasedAt)
		stopControl := octoTaskControlByMessage(t, f, "octo:bot:legacy-stop")
		require.Equal(t, octoControlReleased, stopControl.State)
		require.Equal(t, octoOutcomeStopped, stopControl.Outcome)
		require.NotNil(t, stopControl.IsolationReleasedAt)
	})

	t.Run("completed is untouched", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "已完成任务")
		f.send(t, msg)
		require.Len(t, f.service.qaQueue.queue, 1)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		finished := time.Now().UTC().Add(-time.Hour)
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
			Updates(map[string]any{
				"state": octoTaskStateCompleted, "stage": octoStageCompleted,
				"delivery_state": octoDeliveryPending, "updated_at": finished,
			}).Error)
		restarted := restartBridgeService(t, f)
		require.NoError(t, restarted.RecoverOctoTaskControls(context.Background()))
		got := octoTaskRefByID(t, f, ref.TaskID)
		require.Equal(t, octoTaskStateCompleted, got.State)
		require.Equal(t, octoStageCompleted, got.Stage)
		require.Equal(t, octoDeliveryPending, got.DeliveryState)
	})
}

func TestOctoTaskPendingControlsRecoverFromLedgerAfterRebuild(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "重建后恢复控制")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Update("plan_revision", 1).Error)
	ref.PlanRevision = 1
	policy := DefaultOctoTeamPolicy()

	supplement, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:supplement-recover", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionSupplement, Content: "补充新的口径", ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.True(t, supplement.Accepted)

	pause, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:pause-recover", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionPause, Content: "member-selector", ExpectedVersion: 1,
		RuntimeVersion: 7, MemberTaskID: "member-a", MemberRunID: "run-a",
	})
	require.NoError(t, err)
	require.True(t, pause.Accepted)

	resume, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:resume-recover", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionResume, Content: "member-selector-resume", ExpectedVersion: 2,
		RuntimeVersion: 8, MemberTaskID: "member-a", MemberRunID: "run-a",
	})
	require.NoError(t, err)
	require.True(t, resume.Accepted)

	retry, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:retry-recover", TaskID: ref.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionRetry, Content: "member-selector-retry", ExpectedVersion: 3,
		RuntimeVersion: 9, MemberTaskID: "member-a", MemberRunID: "run-a",
	})
	require.NoError(t, err)
	require.True(t, retry.Accepted)

	state := revisionTestStatus()
	prepared, _, ok := prepareRevisionCommand(octoTeamCommand{
		action: teamRevise, id: req.octoBinding.teamID(), nativeSlash: true, nativeRevision: true, content: "重做第2项",
	}, req.octoBinding.teamID(), state, "octo:bot:revise-recover")
	require.True(t, ok)
	raw, err := json.Marshal(prepared)
	require.NoError(t, err)
	revise, err := f.service.acceptOctoTaskControl(context.Background(), req.octoBinding, req.scope, policy, octoTaskControlInput{
		RequestMessageID: "octo:bot:revise-recover", TaskID: ref.TaskID, SourceKind: octoSourceCard,
		Action: octoActionRevise, Content: "重做第2项", ExpectedVersion: 4,
		RuntimeVersion: 1, RuntimePayload: string(raw), NativeRevision: true,
	})
	require.NoError(t, err)
	require.True(t, revise.Accepted)

	rebuilt := restartBridgeService(t, f)
	b := *req.octoBinding
	b.service = rebuilt
	ctx := context.Background()
	run, stopped, err := rebuilt.beginOctoTaskExecution(ctx, &b)
	require.NoError(t, err)
	require.True(t, run)
	require.False(t, stopped)
	turn := &octoTeamTurn{
		id: b.teamID(), owner: b.ownerDigest(), room: b.room(), assistantID: "team-group",
		status: state, guarded: true, binding: &b,
		authorize: func(context.Context) error { return nil },
	}
	var mu sync.Mutex
	var supplementCalls, controlCalls, reviseCalls int
	var gotSupplement, gotRevision string
	var gotControls []string
	ctx = turn.attach(ctx, &b)
	turn.bind(types.ChannelCollaborationControl{
		ControlWithRequestID: func(_ context.Context, requestID, taskID, runID, action string, version int64) error {
			mu.Lock()
			defer mu.Unlock()
			controlCalls++
			gotControls = append(gotControls, requestID+":"+taskID+":"+runID+":"+action+":"+time.Unix(version, 0).String())
			return nil
		},
		Supplement: func(_ context.Context, requestID, content string) error {
			mu.Lock()
			defer mu.Unlock()
			supplementCalls++
			gotSupplement = requestID + ":" + content
			return nil
		},
		Revise: func(_ context.Context, cmd types.ChannelGoalRevision) error {
			mu.Lock()
			defer mu.Unlock()
			reviseCalls++
			gotRevision = cmd.RequestID + ":" + cmd.Goal
			return nil
		},
	})
	require.Eventually(t, func() bool {
		var applied int64
		require.NoError(t, rebuilt.db.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ? AND state = ?",
				7, "channel", "bot", ref.TaskID, octoControlApplied).Count(&applied).Error)
		mu.Lock()
		defer mu.Unlock()
		return applied == 5 && supplementCalls == 1 && controlCalls == 3 && reviseCalls == 1
	}, 5*time.Second, 20*time.Millisecond)
	mu.Lock()
	require.Contains(t, gotSupplement, "octo:bot:supplement-recover:补充新的口径")
	require.Len(t, gotControls, 3)
	require.Contains(t, gotControls[0], "octo:bot:pause-recover:member-a:run-a:pause:")
	require.Contains(t, gotControls[1], "octo:bot:resume-recover:member-a:run-a:resume:")
	require.Contains(t, gotControls[2], "octo:bot:retry-recover:member-a:run-a:retry:")
	require.Contains(t, gotRevision, "octo:bot:revise-recover:")
	mu.Unlock()
	appliedRef := octoTaskRefByID(t, f, ref.TaskID)
	require.EqualValues(t, 5, appliedRef.AppliedControlVersion)

	require.NoError(t, rebuilt.applyPendingOctoTaskControls(ctx, &b, turn))
	mu.Lock()
	require.Equal(t, 1, supplementCalls)
	require.Equal(t, 3, controlCalls)
	require.Equal(t, 1, reviseCalls)
	mu.Unlock()
	rebuilt.finishOctoTaskRef(ctx, &b, ProcessingCompleted)
	rebuilt.markOctoTaskIsolationReleased(ctx, &b)
}

func TestOctoAdminUnaddressedStopRequiresExplicitTarget(t *testing.T) {
	f := newBridgeFixture(t)
	ownerMsg := f.input(t, "owner", "area", "成员任务")
	f.send(t, ownerMsg)
	ref := octoTaskRefBySource(t, f, ownerMsg.MessageID)

	managerStop := f.input(t, "manager", "area", "/stop")
	f.send(t, managerStop)
	reply := f.reply(t, managerStop)
	require.Contains(t, reply, "指定任务号")
	require.Contains(t, reply, ref.TaskID)
	require.Nil(t, octoTaskRefByID(t, f, ref.TaskID).StopRequestedAt)
	var controls int64
	require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
		Where("tenant_id = ? AND channel_id = ? AND request_message_id = ?", 7, "channel", managerStop.MessageID).
		Count(&controls).Error)
	require.Zero(t, controls)

	ownerStop := f.input(t, "owner", "area", "/stop")
	f.send(t, ownerStop)
	require.Contains(t, f.reply(t, ownerStop), "取消排队")
	stopped := octoTaskRefByID(t, f, ref.TaskID)
	require.NotNil(t, stopped.StopRequestedAt)
	require.Equal(t, octoTaskStateStopped, stopped.State)
}

func TestOctoAdminControlAuthorizationIsActionSpecific(t *testing.T) {
	f := newBridgeFixture(t)
	managerMsg := f.input(t, "manager", "area", "准备")
	f.send(t, managerMsg)
	managerReq := dequeueBridgeRequest(t, f)
	managerReq.cancel()
	ownerMsg := f.input(t, "owner", "area", "管理员动作边界")
	f.send(t, ownerMsg)
	ref := octoTaskRefBySource(t, f, ownerMsg.MessageID)
	policy := DefaultOctoTeamPolicy()
	for _, action := range []string{
		octoActionStatus, octoActionPause, octoActionResume, octoActionRetry,
		octoActionRevise, octoActionSupplement,
	} {
		decision, err := f.service.acceptOctoTaskControl(
			context.Background(), managerReq.octoBinding, managerReq.scope, policy,
			octoTaskControlInput{
				RequestMessageID: "octo:bot:admin-" + action, TaskID: ref.TaskID,
				SourceKind: octoSourceExplicit, Action: action, ExpectedVersion: 0,
			})
		require.NoError(t, err, action)
		require.False(t, decision.Accepted, action)
		require.Equal(t, octoOutcomeDenied, decision.Outcome, action)
		require.Equal(t, "admin_action_denied", decision.ErrorCode, action)
	}
	require.Zero(t, octoTaskRefByID(t, f, ref.TaskID).ControlVersion)
	stop, err := f.service.acceptOctoTaskControl(
		context.Background(), managerReq.octoBinding, managerReq.scope, policy,
		octoTaskControlInput{
			RequestMessageID: "octo:bot:admin-stop-allowed", TaskID: ref.TaskID,
			SourceKind: octoSourceCard, Action: octoActionStop, ExpectedVersion: 0,
		})
	require.NoError(t, err)
	require.True(t, stop.Accepted)
	require.EqualValues(t, 1, stop.ResultVersion)
	require.Equal(t, octoTaskStateStopping, octoTaskRefByID(t, f, ref.TaskID).State)
}

func TestOctoRawNaturalLanguageIsNotKeywordControl(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "长期运行任务")
	call := f.run(t, msg)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	for _, text := range []string{"停止", "先停一下", "停止一下", "先停止", "做到哪了"} {
		probe := f.input(t, "owner", "group", text)
		f.send(t, probe)
		require.Nil(t, octoTaskRefByID(t, f, ref.TaskID).StopRequestedAt)
		var controls int64
		require.NoError(t, f.service.db.Model(&OctoTaskControl{}).
			Where("tenant_id = ? AND channel_id = ? AND request_message_id = ?", 7, "channel", probe.MessageID).
			Count(&controls).Error)
		require.Zero(t, controls, text)
		queued := dequeueBridgeRequest(t, f)
		queued.cancel()
		f.service.finishOctoTaskRef(context.Background(), queued.octoBinding, ProcessingStopped)
	}
	stop := f.input(t, "owner", "group", "/stop")
	f.send(t, stop)
	call.wait(t)
	got := octoTaskRefByID(t, f, ref.TaskID)
	require.NotNil(t, got.StopRequestedAt)
	require.Equal(t, octoTaskStateStopped, got.State)
	require.Equal(t, octoActionStop, octoTaskControlByMessage(t, f, stop.MessageID).Action)
}

func TestOctoStopRecoverySettlesWithoutLiveLeaseAndWaitsForLiveLease(t *testing.T) {
	t.Run("no live lease without worker ack waits for isolation", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "中断任务")
		f.send(t, msg)
		_ = dequeueBridgeRequest(t, f)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
			Updates(map[string]any{
				"state": octoTaskStateInterrupted, "stage": octoStageInterrupted,
				"lease_owner": "", "lease_token": 4, "lease_expires_at": nil,
				"execution_started_at": time.Now().UTC().Add(-time.Minute),
				"delivery_state":       octoDeliveryNeedsReconcile,
			}).Error)
		stop := f.input(t, "owner", "group", "/stop "+ref.TaskID)
		f.send(t, stop)
		reply := f.reply(t, stop)
		require.Contains(t, reply, "等待执行端确认")
		require.NotContains(t, reply, "任务已停止")
		got := octoTaskRefByID(t, f, ref.TaskID)
		require.Equal(t, octoTaskStateStopping, got.State)
		require.Empty(t, got.LeaseOwner)
		require.Nil(t, got.QuiescentAt, "expired lease is not a worker acknowledgement")
		require.Nil(t, got.IsolationReleasedAt, "isolation cannot be declared without confirmation")
		control := octoTaskControlByMessage(t, f, stop.MessageID)
		require.Equal(t, octoControlAccepted, control.State)
		require.NotNil(t, control.StopAt)
		status := f.input(t, "owner", "group", "/status "+ref.TaskID)
		f.send(t, status)
		require.Contains(t, f.reply(t, status), "隔离状态待核")
	})

	t.Run("live lease reports stopping", func(t *testing.T) {
		f := newBridgeFixture(t)
		msg := f.input(t, "owner", "group", "其他实例执行任务")
		f.send(t, msg)
		_ = dequeueBridgeRequest(t, f)
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		expires := time.Now().UTC().Add(time.Minute)
		require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
			Updates(map[string]any{
				"state": octoTaskStateRunning, "stage": octoStageExecuting,
				"lease_owner": "other-instance", "lease_token": 4,
				"lease_expires_at": expires,
			}).Error)
		stop := f.input(t, "owner", "group", "/stop "+ref.TaskID)
		f.send(t, stop)
		reply := f.reply(t, stop)
		require.Contains(t, reply, "等待执行端确认")
		require.NotContains(t, reply, "任务已停止")
		got := octoTaskRefByID(t, f, ref.TaskID)
		require.Equal(t, octoTaskStateStopping, got.State)
		require.Equal(t, "other-instance", got.LeaseOwner)
	})
}

func TestOctoCrossInstanceQueuedLeasePreventsFalseRecovery(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.instanceID = "instance-a"
	msg := f.input(t, "owner", "group", "跨实例排队任务")
	f.send(t, msg)
	ref := octoTaskRefBySource(t, f, msg.MessageID)
	require.Equal(t, "instance-a", ref.LeaseOwner)
	require.NotNil(t, ref.LeaseExpiresAt)
	past := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Updates(map[string]any{"updated_at": past}).Error)

	other := restartBridgeService(t, f)
	other.instanceID = "instance-b"
	require.NoError(t, other.RecoverOctoTaskControls(context.Background()))
	require.Equal(t, octoTaskStateQueued, octoTaskRefByID(t, f, ref.TaskID).State,
		"a queued task with a live shared queue lease belongs to another instance")

	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?", 7, "channel", "bot", ref.TaskID).
		Updates(map[string]any{"lease_expires_at": past, "updated_at": past}).Error)
	require.NoError(t, other.RecoverOctoTaskControls(context.Background()))
	require.Equal(t, octoTaskStateRecoverable, octoTaskRefByID(t, f, ref.TaskID).State)

	t.Run("same instance claims its live queue lease", func(t *testing.T) {
		local := newBridgeFixture(t)
		local.service.instanceID = "instance-a"
		localMsg := local.input(t, "owner", "group", "本实例排队任务")
		local.send(t, localMsg)
		localReq := dequeueBridgeRequest(t, local)
		run, stopped, err := local.service.beginOctoTaskExecution(context.Background(), localReq.octoBinding)
		require.NoError(t, err)
		require.True(t, run)
		require.False(t, stopped)
		require.EqualValues(t, 2, localReq.octoBinding.octoLeaseToken)
	})
}

func TestOctoTaskExecutionClaimDatabaseErrorIsRetryableAndFenced(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "数据库错误可重试")
	f.send(t, msg)
	req := dequeueBridgeRequest(t, f)
	ref := octoTaskRefBySource(t, f, msg.MessageID)

	var fail atomic.Bool
	fail.Store(true)
	injected := context.DeadlineExceeded
	require.NoError(t, f.service.db.Callback().Query().Before("gorm:query").Register("test_octo_task_ref_failure", func(tx *gorm.DB) {
		if fail.Load() && tx.Statement != nil && tx.Statement.Table == "octo_task_refs" {
			_ = tx.AddError(injected)
		}
	}))
	run, stopped, err := f.service.beginOctoTaskExecution(context.Background(), req.octoBinding)
	require.ErrorIs(t, err, injected)
	require.False(t, run)
	require.False(t, stopped)
	require.Zero(t, req.octoBinding.octoLeaseToken)
	fail.Store(false)
	require.Equal(t, octoTaskStateQueued, octoTaskRefByID(t, f, ref.TaskID).State)

	run, stopped, err = f.service.beginOctoTaskExecution(context.Background(), req.octoBinding)
	require.NoError(t, err)
	require.True(t, run)
	require.False(t, stopped)
	require.EqualValues(t, 1, req.octoBinding.octoLeaseToken)
	f.service.finishOctoTaskRef(context.Background(), req.octoBinding, ProcessingCompleted)
	f.service.markOctoTaskIsolationReleased(context.Background(), req.octoBinding)

	stopMsg := f.input(t, "owner", "group", "停止后数据库错误")
	f.send(t, stopMsg)
	stopReq := dequeueBridgeRequest(t, f)
	stopRef := octoTaskRefBySource(t, f, stopMsg.MessageID)
	accepted, err := f.service.acceptOctoTaskControl(context.Background(), stopReq.octoBinding, stopReq.scope, DefaultOctoTeamPolicy(), octoTaskControlInput{
		RequestMessageID: "octo:bot:stop-db-error", TaskID: stopRef.TaskID, SourceKind: octoSourceExplicit,
		Action: octoActionStop, ExpectedVersion: 0,
	})
	require.NoError(t, err)
	require.True(t, accepted.Accepted)
	fail.Store(true)
	run, stopped, err = f.service.beginOctoTaskExecution(context.Background(), stopReq.octoBinding)
	require.ErrorIs(t, err, injected)
	require.False(t, run)
	require.False(t, stopped)
	fail.Store(false)
	run, stopped, err = f.service.beginOctoTaskExecution(context.Background(), stopReq.octoBinding)
	require.NoError(t, err)
	require.False(t, run)
	require.True(t, stopped)
}

func TestOctoTaskRemoveQueuedAndCancelLocalRequireExactScope(t *testing.T) {
	f := newBridgeFixture(t)
	otherMsg := f.input(t, "other", "group", "其他人的排队任务")
	f.send(t, otherMsg)
	otherReq := dequeueBridgeRequest(t, f)

	ownerMsg := f.input(t, "owner", "group", "本人排队任务")
	f.send(t, ownerMsg)
	ownerRef := octoTaskRefBySource(t, f, ownerMsg.MessageID)
	f.service.qaQueue.mu.Lock()
	require.Len(t, f.service.qaQueue.queue, 1)
	ownerBinding := f.service.qaQueue.queue[0].octoBinding
	f.service.qaQueue.mu.Unlock()

	require.False(t, f.service.removeQueuedOctoTask(otherReq.octoBinding, ownerRef.TaskID, ownerRef.OwnerDigest, false))
	wrongTenant := *otherReq.octoBinding
	wrongTenant.tenantID = 8
	require.False(t, f.service.removeQueuedOctoTask(&wrongTenant, ownerRef.TaskID, ownerRef.OwnerDigest, true))
	wrongChannel := *otherReq.octoBinding
	wrongChannel.channelID = "other-channel"
	require.False(t, f.service.removeQueuedOctoTask(&wrongChannel, ownerRef.TaskID, ownerRef.OwnerDigest, true))
	require.True(t, f.service.removeQueuedOctoTask(ownerBinding, ownerRef.TaskID, ownerRef.OwnerDigest, false))
	require.Empty(t, f.service.qaQueue.queue)

	cancelCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	run := nativeRun{
		owner: ownerBinding.ownerDigest(), id: ownerRef.TaskID,
		tenantID: ownerBinding.tenantID, channelID: ownerBinding.channelID,
	}
	entry := &inflightEntry{cancel: cancel}
	f.service.inflight.Store(run, entry)
	t.Cleanup(func() { f.service.inflight.Delete(run) })
	wrongOwner := *ownerBinding
	wrongOwner.stableIdentity = strings.Repeat("f", 64)
	require.False(t, f.service.cancelLocalOctoTask(&wrongOwner, ownerRef.TaskID, ownerRef.OwnerDigest, false))
	require.True(t, f.service.cancelLocalOctoTask(ownerBinding, ownerRef.TaskID, ownerRef.OwnerDigest, false))
	select {
	case <-cancelCtx.Done():
	case <-time.After(time.Second):
		t.Fatal("exact local task was not cancelled")
	}
}

func TestOctoProductionStartupRecoveryAndCallbackReplay(t *testing.T) {
	f := newBridgeFixture(t)
	calls := make(chan *bridgeCall, 4)
	f.sessions.run = func(ctx context.Context, _ *types.QARequest, _ *event.EventBus) error {
		call := &bridgeCall{ctx: ctx, release: make(chan struct{})}
		calls <- call
		// Simulate a worker that is blocked in a long tool and does not return
		// until the test releases it, even after another instance fences it.
		<-call.release
		return ctx.Err()
	}
	channel := *f.service.channels["channel"].Channel
	newOctoService := func() *Service {
		s := NewService(f.service.db, f.sessions, f.service.messageService, f.service.tenantService,
			f.service.agentService, f.service.knowledgeService, nil, f.service.streamManager,
			nil, nil, nil, nil, nil, nil, nil, nil)
		old := s.qaQueue
		s.qaQueue = newQAQueue(0, 10, 10, 0, s.executeQARequest, nil)
		old.Stop()
		s.RegisterAdapterFactory("octo", func(
			context.Context, *IMChannel, func(context.Context, *IncomingMessage) error,
		) (Adapter, context.CancelFunc, error) {
			return f.adapter, nil, nil
		})
		t.Cleanup(s.Stop)
		require.NoError(t, s.StartChannel(&channel))
		return s
	}

	prod := newOctoService()
	inbox := &bridgeFixture{service: prod, adapter: f.adapter, sessions: f.sessions}
	startTask := func(text string) (*IncomingMessage, *qaRequest, *bridgeCall, chan struct{}) {
		msg := f.input(t, "owner", "group", text)
		require.NoError(t, prod.HandleMessage(context.Background(), msg, "channel"))
		req := dequeueBridgeRequest(t, inbox)
		require.NotNil(t, req.octoBinding)
		done := make(chan struct{})
		go func() {
			defer close(done)
			prod.executeQARequest(req)
		}()
		var call *bridgeCall
		select {
		case call = <-calls:
		case <-time.After(5 * time.Second):
			t.Fatal("production worker did not reach the blocked tool")
		}
		ref := octoTaskRefBySource(t, f, msg.MessageID)
		require.Eventually(t, func() bool {
			return octoTaskRefByID(t, f, ref.TaskID).State == octoTaskStateRunning
		}, 5*time.Second, 10*time.Millisecond)
		return msg, req, call, done
	}

	stopMsg, stopReq, lateStopCall, stopDone := startTask("生产链路停止恢复任务")
	stopRef := octoTaskRefBySource(t, f, stopMsg.MessageID)
	require.Contains(t, stopRef.LeaseOwner, prod.instanceID+":")
	oldStopToken := stopReq.octoBinding.octoLeaseToken

	supplementMsg, supplementReq, lateSupplementCall, supplementDone := startTask("生产链路未完成控制任务")
	supplementRef := octoTaskRefBySource(t, f, supplementMsg.MessageID)
	policy := DefaultOctoTeamPolicy()
	accepted, err := prod.acceptOctoTaskControl(context.Background(), supplementReq.octoBinding,
		supplementReq.scope, policy, octoTaskControlInput{
			RequestMessageID: "octo:bot:production-supplement", TaskID: supplementRef.TaskID,
			SourceKind: octoSourceExplicit, Action: octoActionSupplement,
			Content: "补充新的验收口径", ExpectedVersion: 0,
		})
	require.NoError(t, err)
	require.True(t, accepted.Accepted)
	require.EqualValues(t, 1, accepted.ResultVersion)

	// A second production instance starts while both leases are live. Its
	// startup reconciliation must leave live tasks alone, and an inbox /stop
	// writes the durable barrier but cannot claim the foreign lease.
	peer := newOctoService()
	require.NoError(t, peer.RecoverOctoTaskControls(context.Background()))
	require.Equal(t, octoTaskStateRunning, octoTaskRefByID(t, f, stopRef.TaskID).State)
	require.Equal(t, octoTaskStateRunning, octoTaskRefByID(t, f, supplementRef.TaskID).State)
	stopMsg2 := f.input(t, "owner", "group", "/stop "+stopRef.TaskID)
	require.NoError(t, peer.HandleMessage(context.Background(), stopMsg2, "channel"))
	require.Contains(t, f.reply(t, stopMsg2), "等待执行端确认")
	stopping := octoTaskRefByID(t, f, stopRef.TaskID)
	require.Equal(t, octoTaskStateStopping, stopping.State)
	require.NotNil(t, stopping.StopRequestedAt)
	require.NotNil(t, octoTaskControlByMessage(t, f, stopMsg2.MessageID).StopAt)

	// Simulate a hard crash: the owning instance's leases expire, then a new
	// production instance starts and its Octo recovery loop runs immediately.
	past := time.Now().UTC().Add(-time.Hour)
	require.NoError(t, f.service.db.Model(&OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id IN ?",
			7, "channel", "bot", []string{stopRef.TaskID, supplementRef.TaskID}).
		Updates(map[string]any{
			"lease_expires_at": past, "heartbeat_at": past, "updated_at": past,
		}).Error)
	restarted := newOctoService()
	require.Eventually(t, func() bool {
		ref := octoTaskRefByID(t, f, stopRef.TaskID)
		return ref.State == octoTaskStateStopping && ref.BlockedReason == "isolation_unconfirmed"
	}, 5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, supplementRef.TaskID).State == octoTaskStateInterrupted
	}, 5*time.Second, 10*time.Millisecond)
	stopped := octoTaskRefByID(t, f, stopRef.TaskID)
	require.Empty(t, stopped.LeaseOwner)
	require.Nil(t, stopped.QuiescentAt, "no worker ack yet")
	require.Nil(t, stopped.IsolationReleasedAt, "no isolation confirmation yet")
	stopControl := octoTaskControlByMessage(t, f, stopMsg2.MessageID)
	require.Equal(t, octoControlAccepted, stopControl.State)
	require.NotNil(t, stopControl.StopAt)
	pending := octoTaskControlByMessage(t, f, "octo:bot:production-supplement")
	require.Equal(t, octoControlAccepted, pending.State)
	require.Nil(t, pending.AppliedAt)

	// The blocked stop worker may finally acknowledge quiescence. Only after
	// that ack and the non-sandbox isolation check may the task become stopped.
	close(lateStopCall.release)
	select {
	case <-stopDone:
	case <-time.After(5 * time.Second):
		t.Fatal("stale stop worker did not return")
	}
	require.Eventually(t, func() bool {
		return octoTaskRefByID(t, f, stopRef.TaskID).State == octoTaskStateStopped
	}, 5*time.Second, 10*time.Millisecond)
	stopped = octoTaskRefByID(t, f, stopRef.TaskID)
	require.NotNil(t, stopped.QuiescentAt)
	require.NotNil(t, stopped.IsolationReleasedAt)
	require.Greater(t, stopped.LeaseToken, oldStopToken)
	stopControl = octoTaskControlByMessage(t, f, stopMsg2.MessageID)
	require.Equal(t, octoControlReleased, stopControl.State)
	require.Equal(t, octoOutcomeStopped, stopControl.Outcome)

	// The other stale worker holds a rotated token and cannot publish over the
	// interrupted recovery result.
	close(lateSupplementCall.release)
	select {
	case <-supplementDone:
	case <-time.After(5 * time.Second):
		t.Fatal("stale supplement worker did not return")
	}
	require.Equal(t, octoTaskStateInterrupted, octoTaskRefByID(t, f, supplementRef.TaskID).State)

	// A recovered execution binds the production callback surface. The turn's
	// bind path launches applyPendingOctoTaskControls for the pending supplement.
	recoveredBinding := *supplementReq.octoBinding
	recoveredBinding.service = restarted
	run, wasStopped, err := restarted.beginOctoTaskExecution(context.Background(), &recoveredBinding)
	require.NoError(t, err)
	require.True(t, run)
	require.False(t, wasStopped)
	state := revisionTestStatus()
	turn := &octoTeamTurn{
		id: recoveredBinding.teamID(), owner: recoveredBinding.ownerDigest(), room: recoveredBinding.room(),
		assistantID: "team-production", status: state, guarded: true, binding: &recoveredBinding,
		authorize: func(context.Context) error { return nil },
	}
	var mu sync.Mutex
	var gotSupplement string
	ctx := turn.attach(context.Background(), &recoveredBinding)
	turn.bind(types.ChannelCollaborationControl{
		Supplement: func(_ context.Context, requestID, content string) error {
			mu.Lock()
			defer mu.Unlock()
			gotSupplement = requestID + ":" + content
			return nil
		},
	})
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return octoTaskControlByMessage(t, f, "octo:bot:production-supplement").State == octoControlApplied
	}, 5*time.Second, 10*time.Millisecond)
	mu.Lock()
	require.Equal(t, "octo:bot:production-supplement:补充新的验收口径", gotSupplement)
	mu.Unlock()
	require.EqualValues(t, 1, octoTaskRefByID(t, f, supplementRef.TaskID).AppliedControlVersion)
	restarted.finishOctoTaskRef(ctx, &recoveredBinding, ProcessingCompleted)
	restarted.markOctoTaskIsolationReleased(ctx, &recoveredBinding)
	require.Equal(t, octoTaskStateCompleted, octoTaskRefByID(t, f, supplementRef.TaskID).State)
	require.NotNil(t, octoTaskRefByID(t, f, supplementRef.TaskID).IsolationReleasedAt)
}
