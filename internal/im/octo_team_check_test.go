package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"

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
	cap := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, cap)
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
	cap.Bind(types.ChannelCollaborationControl{Supplement: func(in context.Context, key, content string) error {
		return runtime.Supplement(parent.Context(in), scope, key, content)
	}})
	g, err := store.Read(ctx, scope)
	require.NoError(t, err)
	status := types.ChannelCollaborationStatus{GroupID: g.Scope.ID, Revision: g.Revision}
	for _, item := range g.StatusView().Tasks {
		status.Tasks = append(status.Tasks, types.ChannelCollaborationTask{ID: item.ID, RunID: item.RunID, Name: item.Name, Status: item.Status})
	}
	cap.Progress(status)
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
	cap.Progress(status)
	stale := f.input(t, "owner", "group", old)
	f.send(t, stale)
	require.Contains(t, f.reply(t, stale), "未修改任务")
	currentCommand := getCommand()
	require.NotEqual(t, old, currentCommand)
	accepted := f.input(t, "owner", "group", currentCommand)
	f.send(t, accepted)
	require.Contains(t, f.reply(t, accepted), "仅保留成员 2")
	observed, err := collaboration.NewStore(f.service.db).Read(ctx, scope)
	require.NoError(t, err)
	require.Len(t, observed.Changes, 1)
	require.Equal(t, status.Tasks[1].RunID, observed.Changes[0].RetainedRun)
	require.Equal(t, "cancelled", observed.StatusView().Tasks[0].Status)
	require.False(t, teamFilesBlocked(call.ctx))
	forbid := f.input(t, "owner", "group", "补充指令 "+f.adapter.progress.id+" 不发附件")
	f.send(t, forbid)
	require.Contains(t, f.reply(t, forbid), "已禁止继续发送附件")
	require.True(t, teamFilesBlocked(call.ctx))
	require.False(t, call.ctx.Value(octoTeamTurnKey{}).(*octoTeamTurn).mayExport(call.ctx))
}
