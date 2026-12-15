package im

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoTeamCoverageAtDelivery(t *testing.T) {
	team := &octoTeamTurn{status: types.ChannelCollaborationStatus{GroupID: "group", Tasks: []types.ChannelCollaborationTask{{RunID: "one", Status: "succeeded"}, {RunID: "two", Status: "timed_out"}}}}
	require.Contains(t, team.checkedAnswer("result"), "成员 2")
	team.retainedRun = "one"
	require.Equal(t, "result", team.checkedAnswer("result"))
	team.deliveryGap = "待核对"
	require.Contains(t, team.checkedAnswer("result"), "待核对")
	require.Equal(t, "NO_REPLY", team.checkedAnswer("NO_REPLY"))
	for _, q := range []string{"只保留第一项", "只保留第1项。"} {
		i, parsed := keepTaskIndex(q)
		require.True(t, parsed)
		require.Zero(t, i)
	}
	_, ok := keepTaskIndex("请解释只保留第一项")
	require.False(t, ok)
	for _, q := range []string{"只保留第01项", "只保留第1项还是第2项", "只保留第1项并转发"} {
		i, parsed := keepTaskIndex(q)
		require.True(t, parsed)
		require.Equal(t, -1, i)
	}
}

func TestOctoTeamKeepOnlyAdmittedMember(t *testing.T) {
	f := newBridgeFixture(t)
	require.NoError(t, f.service.db.AutoMigrate(&collaboration.Record{}))
	call := f.run(t, f.input(t, "owner", "group", "用三个智能体分别调查客户反馈、产品数据、竞品"))
	defer func() { close(call.release); call.wait(t) }()
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	store := collaboration.NewStore(f.service.db)
	runtime := collaboration.New(store, nil)
	scope := collaboration.Scope{TenantID: 7, UserID: "imc:owner", SessionID: call.request.Session.ID, ID: "test-goals"}
	parent, err := runtime.AcquireLocalParent(call.ctx, scope)
	require.NoError(t, err)
	defer parent.End(false)
	ctx := parent.Context(call.ctx)
	require.NoError(t, runtime.ConfigureLocal(ctx, scope, parent.ParentOwner, nil))
	_, err = runtime.SpawnBatch(ctx, scope, []collaboration.SpawnRequest{{Key: "a", Name: "first", Query: "a"}, {Key: "b", Name: "second", Query: "b"}})
	require.NoError(t, err)
	capability.Bind(types.ChannelCollaborationControl{Supplement: func(in context.Context, key, content string) error {
		return runtime.Supplement(parent.Context(in), scope, key, content)
	}})
	g, err := store.Read(ctx, scope)
	require.NoError(t, err)
	status := types.ChannelCollaborationStatus{GroupID: g.Scope.ID, Revision: g.Revision}
	for _, item := range g.StatusView().Tasks {
		status.Tasks = append(status.Tasks, types.ChannelCollaborationTask{ID: item.ID, RunID: item.RunID, Name: item.Name, Status: item.Status})
	}
	capability.Progress(status)
	command := "补充指令 " + f.adapter.progress.id + " 只保留第二项"
	denied := f.input(t, "other", "group", command)
	f.send(t, denied)
	require.Equal(t, teamUnavailable, f.reply(t, denied))
	ambiguous := f.input(t, "owner", "group", command)
	f.send(t, ambiguous)
	require.Contains(t, f.reply(t, ambiguous), "未修改任务")
	getCommand := func() string {
		detail := f.input(t, "owner", "group", "查看详情 "+f.adapter.progress.id)
		f.send(t, detail)
		reply := f.reply(t, detail)
		require.NotContains(t, reply, status.Tasks[1].RunID)
		for _, line := range strings.Split(reply, "\n") {
			if strings.Contains(line, "只保留第2项 ") {
				return line
			}
		}
		t.Fatal("missing versioned command")
		return ""
	}
	old := getCommand()
	require.NoError(t, store.Change(ctx, scope, func(g *collaboration.Group) error {
		g.Members[1].Runs = append(g.Members[1].Runs, &collaboration.Run{ID: "retried-run", State: "queued"})
		return nil
	}))
	g, err = store.Read(ctx, scope)
	require.NoError(t, err)
	status.Revision = g.Revision
	status.Tasks[1].RunID = g.StatusView().Tasks[1].RunID
	capability.Progress(status)
	stale := f.input(t, "owner", "group", old)
	f.send(t, stale)
	require.Contains(t, f.reply(t, stale), "未修改任务")
	currentCommand := getCommand()
	require.NotEqual(t, old, currentCommand)
	rejected := f.input(t, "owner", "group", currentCommand+" 改投其他群")
	f.send(t, rejected)
	require.Contains(t, f.reply(t, rejected), "未修改任务")
	accepted := f.input(t, "owner", "group", currentCommand+" 只给三点结论，不发附件")
	f.send(t, accepted)
	require.Contains(t, f.reply(t, accepted), "仅保留成员 2")
	observed, err := collaboration.NewStore(f.service.db).Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, observed.Changes, 1)
	require.Equal(t, status.Tasks[1].RunID, observed.Changes[0].RetainedRun)
	require.Equal(t, "cancelled", observed.StatusView().Tasks[0].Status)
	require.True(t, teamFilesBlocked(call.ctx))
	require.True(t, observed.Changes[0].NoFiles)
	require.Contains(t, observed.Events[len(observed.Events)-1].Content, "只给三点结论，不发附件")
	forbid := f.input(t, "owner", "group", "补充指令 "+f.adapter.progress.id+" 不发附件")
	f.send(t, forbid)
	require.Contains(t, f.reply(t, forbid), "已禁止继续发送附件")
	require.True(t, teamFilesBlocked(call.ctx))
	require.False(t, call.ctx.Value(octoTeamTurnKey{}).(*octoTeamTurn).mayExport(call.ctx))
}

func TestOctoTeamEvidenceAndReceiptCoverage(t *testing.T) {
	tasks := []types.ChannelCollaborationTask{
		{RunID: "alpha", Status: "succeeded"},
		{RunID: "beta", Status: "succeeded"},
		{RunID: "gamma", Status: "succeeded"},
	}
	team := &octoTeamTurn{status: types.ChannelCollaborationStatus{GroupID: "current", Tasks: tasks}}
	e := &teamEvidence{group: "current", results: map[string]appservice.ChannelTaskOutput{}}
	for _, task := range tasks {
		e.results[task.RunID] = appservice.ChannelTaskOutput{RunID: task.RunID, Answer: "verified"}
	}
	require.Equal(t, "answer", team.checkedGoals("answer", e))
	delete(e.results, "beta")
	require.Contains(t, team.checkedGoals("answer", e), "成员 2 结果依据未核实")
	team.retainedRun = "alpha"
	require.Equal(t, "answer", team.checkedGoals("answer", e))
	e.files = true
	e.results["alpha"] = appservice.ChannelTaskOutput{RunID: "alpha", Files: types.MessageArtifacts{{FileName: "a.md"}, {FileName: "b.csv"}}}
	origin := func(run string, index int, hash string) string {
		digest := sha256.Sum256([]byte(fmt.Sprintf("current/%s/%d/%s", run, index, hash)))
		return fmt.Sprintf("%x", digest[:])
	}
	e.batch = outputPointer{Message: "current", Hashes: []string{"h1", "h2"}, Origins: []string{origin("alpha", 0, "h1"), origin("alpha", 1, "h2")}, States: []string{"sent", "failed"}}
	require.Contains(t, team.checkedGoals("answer", e), "第 2 件发送失败")
	e.batch.States[1] = "unknown"
	require.Contains(t, team.checkedGoals("answer", e), "第 2 件回执待核实")
	e.batch.States[1] = "sent"
	require.Equal(t, "answer", team.checkedGoals("answer", e))
	e.batch.Origins[1] = origin("other", 1, "h2")
	require.Contains(t, team.checkedGoals("answer", e), "第 2 件未核实保存")
	team.retainedRun = "revoked"
	require.Contains(t, team.checkedGoals("answer", e), "当前计划的执行记录待核实")
}
