package im

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestOctoNativeClearWhileLimited(t *testing.T) {
	for _, chat := range []string{"group", "area", ""} {
		t.Run("chat-"+chat, func(t *testing.T) {
			f := newBridgeFixture(t)
			f.service.cmdRegistry.Register(newClearCommand())
			m := f.input(t, "owner", chat, "/clear")
			f.input(t, "another", chat, "question")
			f.service.rateLimitMax = 1
			require.True(t, f.service.rateLimiter.Allow(t.Context(), makeUserKey("channel", "owner", chat, ""), 1))
			f.send(t, m)
			require.Contains(t, f.reply(t, m), "新会话")
			var n int64
			require.NoError(t, f.service.db.Model(&ChannelSession{}).Where("user_id = ?", "owner").Count(&n).Error)
			require.Zero(t, n)
			require.NoError(t, f.service.db.Model(&ChannelSession{}).Where("user_id = ?", "another").Count(&n).Error)
			require.Equal(t, int64(1), n)
		})
	}
}

func TestOctoSubareaNewKeepsSiblingMapping(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(&NewSessionCommand{})
	target := f.input(t, "owner", "area-a", "/new")
	_ = f.input(t, "owner", "area-b", "keep this conversation")
	f.send(t, target)
	require.Contains(t, f.reply(t, target), "新会话")
	var active int64
	require.NoError(t, f.service.db.Model(&ChannelSession{}).
		Where("user_id = ? AND chat_id = ? AND deleted_at IS NULL", "owner", "area-a").Count(&active).Error)
	require.Zero(t, active)
	var sibling ChannelSession
	require.NoError(t, f.service.db.
		Where("user_id = ? AND chat_id = ? AND deleted_at IS NULL", "owner", "area-b").First(&sibling).Error)
	require.Equal(t, "s-owner-area-b", sibling.SessionID)
}

func TestOctoSubareaThreadIDTrackCommandsAndProgress(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(&NewSessionCommand{})
	target := f.input(t, "owner", "area-a", "/new")
	_ = f.input(t, "owner", "area-b", "keep this conversation")
	delete(target.Extra, "octo_subarea_id")
	target.ThreadID = "area-a"
	f.send(t, target)
	require.Contains(t, f.reply(t, target), "新会话")
	var active int64
	require.NoError(t, f.service.db.Model(&ChannelSession{}).
		Where("user_id = ? AND chat_id = ? AND deleted_at IS NULL", "owner", "area-a").Count(&active).Error)
	require.Zero(t, active)
	var sibling ChannelSession
	require.NoError(t, f.service.db.
		Where("user_id = ? AND chat_id = ? AND deleted_at IS NULL", "owner", "area-b").First(&sibling).Error)
	require.Equal(t, "s-owner-area-b", sibling.SessionID)

	msg := f.input(t, "owner", "team-area", "用三个智能体分别调查研究")
	call := f.run(t, msg)
	card := f.adapter.progress
	require.NotNil(t, card)
	stop := f.input(t, "owner", "team-area", "停止任务 "+card.id)
	delete(stop.Extra, "octo_subarea_id")
	stop.ThreadID = "team-area"
	stop.Content = stop.Extra[OctoQuestionTextKey]
	f.send(t, stop)
	call.wait(t)
	require.Equal(t, ProcessingStopped, card.terminal)
}

func TestOctoSessionCommandFailure(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(&NewSessionCommand{})
	require.NoError(t, f.service.db.Exec("CREATE TRIGGER refuse_reset BEFORE UPDATE ON im_channel_sessions BEGIN SELECT RAISE(ABORT,'reset refused'); END").Error)
	m := f.input(t, "owner", "area", "/new")
	f.send(t, m)
	require.Contains(t, f.reply(t, m), "未能确认")
	var n int64
	require.NoError(t, f.service.db.Model(&ChannelSession{}).Count(&n).Error)
	require.Equal(t, int64(1), n)
	f.send(t, m)
	require.Len(t, f.adapter.replies[m.MessageID], 1)
}

func TestOctoCommandSource(t *testing.T) {
	f := newBridgeFixture(t)
	ch := f.service.channels["channel"].Channel
	m := f.input(t, "owner", "group", "/new")
	require.Equal(t, "/new", slashCommandText(ch, m))
	m.MessageType = MessageTypeFile
	require.Empty(t, slashCommandText(ch, m))
	m.MessageType = MessageTypeText
	m.Extra["octo_addressed"] = "false"
	require.Empty(t, slashCommandText(ch, m))
	m.Extra["octo_addressed"] = "true"
	m.Content = "@机器人 普通问题"
	require.Empty(t, slashCommandText(ch, m))
	delete(m.Extra, "octo_command_text")
	m.Content = "@机器人 /new"
	require.Empty(t, slashCommandText(ch, m))
	require.False(t, LooksLikeCommand("/api/v2/docs"))
}

func TestOctoCommandArguments(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(&NewSessionCommand{})
	f.service.cmdRegistry.Register(newStopCommand())
	for _, cmd := range []string{"/new other", "/stop other", "/unknown"} {
		m := f.input(t, "owner", "group", cmd)
		f.send(t, m)
		require.NotEmpty(t, f.reply(t, m))
		require.NotContains(t, f.reply(t, m), "下条消息")
	}
	var n int64
	require.NoError(t, f.service.db.Model(&ChannelSession{}).Count(&n).Error)
	require.Equal(t, int64(1), n)
	m := f.input(t, "owner", "group", "/new")
	f.send(t, m)
	require.Contains(t, f.reply(t, m), "新会话")
	require.NoError(t, f.service.db.Model(&ChannelSession{}).Count(&n).Error)
	require.Zero(t, n)
	require.NoError(t, f.service.db.Table("sessions").Where("deleted_at IS NULL").Count(&n).Error)
	require.Equal(t, int64(1), n)
}

func TestOctoScopedQueueCommands(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(newStopCommand())
	f.service.cmdRegistry.Register(statusCommand{})
	send := func(user, command string) string {
		m := f.input(t, user, "group", command)
		f.send(t, m)
		return f.reply(t, m)
	}
	require.Contains(t, send("owner", "/stop"), "没有找到")
	f.send(t, f.input(t, "owner", "group", "任务甲"))
	require.Contains(t, send("owner", "/status"), "排队")
	require.Contains(t, send("other", "/stop"), "没有找到")
	require.Len(t, f.service.qaQueue.queue, 1)
	require.Contains(t, send("owner", "/stop"), "已取消")
	require.Empty(t, f.service.qaQueue.queue)
	f.send(t, f.input(t, "owner", "group", "任务乙"))
	f.send(t, f.input(t, "owner", "group", "任务丙"))
	require.Contains(t, send("owner", "/stop"), "多个任务")
	require.Len(t, f.service.qaQueue.queue, 2)
	for _, r := range f.service.qaQueue.queue {
		r.cancel()
	}
}

func TestOctoNewCancelsOwnInflightTaskWithoutAffectingOthers(t *testing.T) {
	f := newBridgeFixture(t)
	f.service.cmdRegistry.Register(&NewSessionCommand{})

	// Start an in-flight task for owner in area-a.
	ownerMsg := f.input(t, "owner", "area-a", "长时间分析任务")
	call := f.run(t, ownerMsg)
	ref := octoTaskRefBySource(t, f, ownerMsg.MessageID)

	// Queue a separate task for another user in the same chat and another subarea for owner.
	otherMsg := f.input(t, "other", "area-a", "他人任务")
	f.send(t, otherMsg)
	siblingMsg := f.input(t, "owner", "area-b", "另一子区任务")
	f.send(t, siblingMsg)
	require.Len(t, f.service.qaQueue.queue, 2)

	// /new in area-a resets owner's area-a session and requests stop for its in-flight task.
	clearMsg := f.input(t, "owner", "area-a", "/new")
	f.send(t, clearMsg)
	reply := f.reply(t, clearMsg)
	require.Contains(t, reply, "新会话")
	require.Contains(t, reply, "原会话中仍在运行的任务已请求中止")

	call.wait(t)
	got := octoTaskRefByID(t, f, ref.TaskID)
	require.NotNil(t, got.StopRequestedAt)
	require.Equal(t, octoTaskStateStopped, got.State)

	// Sibling subarea and other user's queued tasks remain untouched.
	require.Len(t, f.service.qaQueue.queue, 2)
	for _, r := range f.service.qaQueue.queue {
		r.cancel()
	}
}
