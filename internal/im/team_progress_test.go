package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestUsageDetailsRemainPrivate(t *testing.T) {
	b := &octoExecutionBinding{msg: IncomingMessage{ChatType: ChatTypeGroup}}
	calls := 0
	read := func(context.Context) *types.CollaborationUsage {
		calls++
		return &types.CollaborationUsage{Total: types.AttemptTotals{Calls: 1, Unknown: 1}}
	}
	require.Nil(t, directTeamUsage(t.Context(), b, read))
	require.Zero(t, calls)
	b.msg.ChatType = ChatTypeDirect
	require.Nil(t, directTeamUsage(t.Context(), b, read))
	b.msg.UserID = "owner"
	u := directTeamUsage(t.Context(), b, read)
	require.Equal(t, 1, calls)
	require.Contains(t, teamUsageText(b, u), "未知")
	b.msg.ChatType = ChatTypeGroup
	require.Empty(t, teamUsageText(b, u))
}

func TestTeamProgressBlockedParentWithoutChildren(t *testing.T) {
	text := TeamProgressSummary("012345abcdef", types.ChannelCollaborationStatus{StopReason: "no_progress"}, OctoTeamPolicy{})
	require.Contains(t, text, "没有进展")
	require.NotContains(t, text, "等待任务进度")
}

func TestTeamProgressBlockedBranch(t *testing.T) {
	status := types.ChannelCollaborationStatus{
		FirstIssue: "no_progress",
		Tasks:      []types.ChannelCollaborationTask{{Status: "succeeded"}, {Status: "needs_attention", Failure: "no_progress"}},
	}
	text := TeamProgressSummary("012345abcdef", status, OctoTeamPolicy{})
	require.Contains(t, text, "已完成 1/2")
	require.Contains(t, text, "没有进展")
	require.NotContains(t, text, "用户停止")
	require.Contains(t, imQAFailureReply(types.ErrAgentNoProgress), "调整要求")
}

func TestTeamProgressParentNoProgressCopy(t *testing.T) {
	status := types.ChannelCollaborationStatus{
		FirstIssue: "no_progress",
		StopReason: "no_progress",
		Tasks:      []types.ChannelCollaborationTask{{Status: "succeeded", Started: true}},
	}
	text := TeamProgressSummary("012345abcdef", status, OctoTeamPolicy{})
	require.Contains(t, text, "已完成 1/1")
	require.Contains(t, text, "主流程重复调用")
	require.Contains(t, text, "已完成的子任务结果已保留")
	require.NotContains(t, text, "已暂停该分支")
}

func TestTeamProgressKeepsFirstCauseAndSeparateStop(t *testing.T) {
	status := types.ChannelCollaborationStatus{
		FirstIssue: "lease_lost", StopReason: "user_stop", Tasks: []types.ChannelCollaborationTask{
			{Status: "succeeded"}, {Status: "failed", Failure: "access_changed"}, {Status: "cancelled", Failure: "private"},
		},
	}
	text := TeamProgressSummary("012345abcdef", status, OctoTeamPolicy{})
	for _, s := range []string{"已完成 1/3", "执行权失效", "用户停止", "权限校验未通过"} {
		require.Contains(t, text, s)
	}
	require.NotContains(t, text, "private")
	require.Empty(t, TeamIncidentSummary("raw", "raw"))
}

func TestTeamProgressSummaryOnlyUsesCatalogAndFixedStages(t *testing.T) {
	policy := DefaultOctoTeamPolicy()
	status := types.ChannelCollaborationStatus{GroupID: "private-group", Tasks: []types.ChannelCollaborationTask{
		{Name: "feedback", Role: "private-role", ID: "private-id", Status: "running", Started: true, Phase: "tool_running", ToolName: "search_knowledge"},
		{Name: "private-name", RunID: "private-run", Status: "queued", Phase: "tool_running", ToolName: "private-tool"},
		{Name: "competitors", Status: "waiting", Started: true},
		{Name: "strategy", Status: "succeeded", Started: true},
		{Name: "report_1", Status: "cancelled", RunID: "queued-with-run-id"},
	}}
	text := TeamProgressSummary("012345abcdef", status, policy)
	for _, label := range []string{"已启动 3/5", "已完成 1/5", "成员 1 · 客户反馈", "正在检索知识库", "成员 2", "排队中", "等待审批", "已停止"} {
		require.Contains(t, text, label)
	}
	require.NotContains(t, text, "private")
	require.NotContains(t, text, "queued-with-run-id")
	require.Empty(t, TeamProgressSummary("fake\n@everyone", status, policy))
	policy.ShowNames, policy.ShowTools = false, false
	text = TeamProgressSummary("012345abcdef", status, policy)
	require.NotContains(t, text, "竞品研究")
	require.NotContains(t, text, "检索知识库")
	require.Contains(t, text, "分析中")
	require.Contains(t, text, "成员 2")
}

func TestTeamProgressViewDistinguishesFailuresAndHumanIntervention(t *testing.T) {
	states := []string{"failed", "timed_out", "interrupted", "taken_over", "succeeded"}
	var tasks []types.ChannelCollaborationTask
	for _, state := range states {
		tasks = append(tasks, types.ChannelCollaborationTask{Status: state, Started: true})
	}
	view := NewTeamProgressView(tasks, DefaultOctoTeamPolicy())
	require.True(t, view.ChildrenEnded())
	require.Equal(t, 1, view.Succeeded)
	require.Equal(t, 5, view.Ended)
	require.Equal(t, 1, view.TakenOver)
	require.Equal(t, 1, view.TimedOut)
	require.Equal(t, 2, view.Failed)
	for _, status := range []string{"queued", "running", "waiting", "paused", "cancelling", "needs_attention", "unexpected"} {
		tasks[0].Status = status
		view = NewTeamProgressView(tasks, DefaultOctoTeamPolicy())
		require.False(t, view.ChildrenEnded(), status)
		require.NotContains(t, view.Members[0].Stage, "unexpected")
	}
	require.Empty(t, NewTeamProgressView(make([]types.ChannelCollaborationTask, types.MaxCollaborationMembers+1), DefaultOctoTeamPolicy()).Members)
}

type teamProgressProbe struct {
	reported    int
	refs, files int
}

func (p *teamProgressProbe) ReportTeamProgress(_ string, _ types.ChannelCollaborationStatus) bool {
	p.reported++
	return true
}
func (p *teamProgressProbe) ReportTeamResult(refs, files int) { p.refs, p.files = refs, files }

func TestTeamProgressConfigIsTurnLocalAndOptional(t *testing.T) {
	ctx := context.Background()
	require.False(t, ReportTeamProgress(ctx, "012345abcdef", types.ChannelCollaborationStatus{}))
	ReportTeamResult(ctx, 2, 1)
	original := []string{"strategy"}
	cfg := DefaultOctoTeamPolicy()
	ctx = WithTeamProgressConfig(ctx, "012345abcdef", cfg, original...)
	original[0] = "changed"
	parsed, ok := TeamProgressConfigFromContext(ctx)
	require.True(t, ok && parsed.Enabled())
	parsed.PlannedNames[0] = "mutated"
	parsed, _ = TeamProgressConfigFromContext(ctx)
	require.Equal(t, "strategy", parsed.PlannedNames[0])
	for _, id := range []string{"", strings.Repeat("0", 13), "not-a-number", "012345ABCDEF"} {
		parsed.TaskID = id
		require.False(t, parsed.Enabled())
	}
	parsed.TaskID = "012345abcdef"
	parsed.Policy.Mode = types.CollaborationModeOff
	require.False(t, parsed.Enabled())
	parsed.Policy.Mode = types.CollaborationModeAuto
	parsed.Policy.ProgressCard = false
	require.False(t, parsed.Enabled())
	probe := &teamProgressProbe{}
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.processingProgress = probe
	})
	require.True(t, ReportTeamProgress(ctx, "012345abcdef", types.ChannelCollaborationStatus{}))
	ReportTeamResult(ctx, 7, 0)
	require.Equal(t, teamProgressProbe{1, 7, 0}, *probe)
}
