package im

import (
	"context"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func revisionTestStatus() types.ChannelCollaborationStatus {
	return types.ChannelCollaborationStatus{
		GroupID: "team-group", Revision: 2, PlanRevision: 1,
		Tasks: []types.ChannelCollaborationTask{
			{ID: "member-a", RunID: "run-a", Name: "research", Status: "succeeded"},
			{ID: "member-b", RunID: "run-b", Name: "industry", Status: "succeeded"},
			{ID: "member-c", RunID: "run-c", Name: "review", Status: "succeeded"},
		},
	}
}

func TestT0451RevisionSelectionRedoAndLegacyKeep(t *testing.T) {
	state := revisionTestStatus()
	state.PlanRevision = 1
	// Native quoted reply: redo one member.
	goal, keep, redo, ok := revisionSelection(octoTeamCommand{
		action: teamRevise, nativeSlash: true, nativeRevision: true, content: "重做第2项",
	}, "team-id", state)
	require.True(t, ok)
	require.Empty(t, keep)
	require.Equal(t, map[int]bool{2: true}, redo)
	require.Contains(t, goal, "重做第2项")
	require.Equal(t, "其他原要求保持不变。重做第2项", goal)

	// The copyable advanced command accepts "重做2 <goal>".
	token := revisionToken("team-id", state)
	goal, keep, redo, ok = revisionSelection(octoTeamCommand{
		action: teamRevise, nativeSlash: true, content: token + " 重做2 改成突出投放效率",
	}, "team-id", state)
	require.True(t, ok)
	require.Empty(t, keep)
	require.Equal(t, map[int]bool{2: true}, redo)
	require.Equal(t, "改成突出投放效率", goal)

	// Advanced redo without a new goal carries an empty goal; revise() refuses it.
	goal, _, redo, ok = revisionSelection(octoTeamCommand{
		action: teamRevise, nativeSlash: true, content: token + " 重做2",
	}, "team-id", state)
	require.True(t, ok)
	require.Equal(t, map[int]bool{2: true}, redo)
	require.Empty(t, goal)

	// Legacy keep/drop selection still behaves identically.
	goal, keep, redo, ok = revisionSelection(octoTeamCommand{
		action: teamRevise, nativeSlash: true, nativeRevision: true, content: "只要第一项，不发文件",
	}, "team-id", state)
	require.True(t, ok)
	require.Empty(t, redo)
	require.Equal(t, map[int]bool{1: true}, keep)
	require.Equal(t, "只要第一项，不发文件", goal)

	goal, keep, redo, ok = revisionSelection(octoTeamCommand{
		action: teamRevise, nativeSlash: true, nativeRevision: true, content: "去掉第2项",
	}, "team-id", state)
	require.True(t, ok)
	require.Empty(t, redo)
	require.Equal(t, map[int]bool{1: true, 3: true}, keep)
	require.Contains(t, goal, "去掉第2项")

	// Contradictory or out-of-range selections never apply.
	for _, text := range []string{"重做第2项，重做第3项", "重做第9项", "重做第2项，只要第一项"} {
		_, _, _, ok = revisionSelection(octoTeamCommand{
			action: teamRevise, nativeSlash: true, nativeRevision: true, content: text,
		}, "team-id", state)
		require.False(t, ok, text)
	}
}

func TestT0451RevisionIntentOnlyRecognizesExplicitControls(t *testing.T) {
	for _, text := range []string{"重做第2项", "请重做第2项", "重算第1项", "重新做第3项"} {
		require.True(t, revisionIntent(text), text)
	}
	for _, text := range []string{"请说明如何重做第2项", "资料里说要重做第2项", "把报告发我"} {
		require.False(t, revisionIntent(text), text)
	}
}

func TestT0451QuotedRedoRevisionPassesAffectedRunsAndRejectsOthers(t *testing.T) {
	f := newBridgeFixture(t)
	msg := f.input(t, "owner", "group", "用三个智能体分别调查市场、定价和渠道")
	call := f.run(t, msg)
	capability := types.ChannelCollaborationFromContext(call.ctx)
	require.NotNil(t, capability)
	st := imTurnStateFromContext(call.ctx)
	require.NotNil(t, st)
	require.NotNil(t, st.octoTeamTurn)
	turn := st.octoTeamTurn
	turn.mu.Lock()
	turn.assistantID = "team-group"
	turn.status = revisionTestStatus()
	turn.mu.Unlock()

	var got types.ChannelGoalRevision
	revises := 0
	capability.Bind(types.ChannelCollaborationControl{Revise: func(_ context.Context, cmd types.ChannelGoalRevision) error {
		revises++
		got = cmd
		return nil
	}})
	serial := strings.TrimPrefix(msg.MessageID, "octo:bot:")
	require.NotEmpty(t, serial)

	// A group member quoting the owner's question cannot revise the goal.
	foreign := f.input(t, "other", "group", "重做第2项")
	foreign.Quote = &QuotedMessage{MessageID: serial, SenderID: "owner", Content: "原始问题"}
	f.send(t, foreign)
	require.Equal(t, teamUnavailable, f.reply(t, foreign))
	require.Zero(t, revises)

	// The owner's native quoted reply maps the displayed second member to its
	// exact member/run reference.
	redo := f.input(t, "owner", "group", "重做第2项")
	redo.Quote = &QuotedMessage{MessageID: serial, SenderID: "owner", Content: "原始问题"}
	f.send(t, redo)
	require.Contains(t, f.reply(t, redo), "重做第 2 项")
	require.Equal(t, 1, revises)
	require.Equal(t, int64(1), got.Expected)
	require.Equal(t, "其他原要求保持不变。重做第2项", got.Goal)
	require.Equal(t, []types.ChannelRunRef{{TaskID: "member-b", RunID: "run-b"}}, got.Affected)
	require.Empty(t, got.Keep)

	// The copyable /revise command carries the same intent and version.
	turn.mu.Lock()
	token := revisionToken(turn.id, turn.status)
	turn.mu.Unlock()
	command := "/revise " + turn.id + " " + token + " 重做1 改成突出投放效率"
	advanced := f.input(t, "owner", "group", command)
	f.send(t, advanced)
	require.Contains(t, f.reply(t, advanced), "重做第 1 项")
	require.Equal(t, 2, revises)
	require.Equal(t, int64(2), got.Expected)
	require.Equal(t, "改成突出投放效率", got.Goal)
	require.Equal(t, []types.ChannelRunRef{{TaskID: "member-a", RunID: "run-a"}}, got.Affected)
	require.Empty(t, got.Keep)

	// Unrelated text that happens to contain control words is not a control.
	ordinary := f.input(t, "owner", "group", "请说明如何重做第2项")
	f.send(t, ordinary)
	require.Equal(t, 2, revises)
	require.Len(t, f.service.qaQueue.queue, 1)
	f.service.qaQueue.queue[0].cancel()
	close(call.release)
	call.wait(t)
}

func TestT0451RevisionHintKeepsRedoCopyableForm(t *testing.T) {
	token := revisionToken("team-id", revisionTestStatus())
	hint := revisionHint("team-id", revisionTestStatus())
	require.Contains(t, hint, "重做第2项")
	require.Contains(t, hint, token+" 保留1 新目标")
	require.Contains(t, hint, "重做写「重做2」")
}
