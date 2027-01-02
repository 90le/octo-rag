package im

import (
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoTeamCoverageAtDelivery(t *testing.T) {
	team := &octoTeamTurn{status: types.ChannelCollaborationStatus{GroupID: "group", Tasks: []types.ChannelCollaborationTask{{RunID: "one", Status: "succeeded"}, {RunID: "two", Status: "timed_out"}}}}
	require.Contains(t, team.checkedAnswer("result"), "成员 2")
	team.status.Tasks[1].Status = "succeeded"
	require.Equal(t, "result", team.checkedAnswer("result"))
	team.deliveryGap = "待核对"
	require.Contains(t, team.checkedAnswer("result"), "待核对")
	require.Equal(t, "NO_REPLY", team.checkedAnswer("NO_REPLY"))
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
	team.status.Tasks = tasks[:1]
	require.Equal(t, "answer", team.checkedGoals("answer", e))
	e.files = true
	e.results["alpha"] = appservice.ChannelTaskOutput{RunID: "alpha", Files: types.MessageArtifacts{{FileName: "a.md", ContentHash: "h1"}, {FileName: "b.csv", ContentHash: "h2"}}}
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
	e.batch.Hashes[1] = "different"
	e.batch.Origins[1] = origin("alpha", 1, "different")
	require.Contains(t, team.checkedGoals("answer", e), "第 2 件未核实保存")
	team.status.Tasks = nil
	require.Contains(t, team.checkedGoals("answer", e), "当前计划的执行记录待核实")
}

func TestOctoTeamGoalReviewIgnoresWithdrawnWorkOnly(t *testing.T) {
	turn := &octoTeamTurn{status: types.ChannelCollaborationStatus{GroupID: "turn", PlanRevision: 1, Tasks: []types.ChannelCollaborationTask{
		{ID: "a", RunID: "removed", Status: "cancelled"},
		{ID: "b", RunID: "kept", Status: "succeeded"},
	}}}
	e := &teamEvidence{group: "turn", files: true, results: map[string]appservice.ChannelTaskOutput{
		"kept": {RunID: "kept", Answer: "done", Files: types.MessageArtifacts{{FileName: "kept.md", ContentHash: "h1"}}},
	}}
	current := collaboration.GoalReview{Items: []collaboration.GoalItem{{TaskID: "b", RunID: "kept"}}}
	e.onlyCurrent(current, false)
	require.Equal(t, "done", turn.checkedGoals("done", e))
	e.files = true
	e.onlyCurrent(current, true)
	detail := turn.checkedGoals("done", e)
	require.Contains(t, detail, "成员 2 第 1 件待核实")
	require.NotContains(t, detail, "成员 1")
	e.files = false
	turn.status.Tasks[1].RunID = "stale"
	require.Contains(t, turn.checkedGoals("done", e), "执行记录待核实")
	e.onlyCurrent(collaboration.GoalReview{}, false)
	require.Equal(t, "done", turn.checkedGoals("done", e))
}
