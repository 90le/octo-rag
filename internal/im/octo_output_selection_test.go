package im

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func newSelectionFixture(t *testing.T, uncertain bool) *resendFixture {
	t.Helper()
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "请生成并发送两份文件", "")
	defer req.cancel()
	// Same displayed name, different versions and objects.
	second := makeTestArtifact("report.pdf", []byte("second"))
	second.URL = "other-version"
	f.files.files[second.URL] = []byte("second")
	msg := &types.Message{
		ID: "original", SessionID: req.session.ID, Role: "assistant", IsCompleted: true,
		Artifacts: types.MessageArtifacts{makeTestArtifact("report.pdf", f.data), second},
	}
	require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, uncertain))
	f.messages.saved = msg
	return f
}

func TestOctoOutputSelection(t *testing.T) {
	for _, uncertain := range []bool{true, false} {
		t.Run(map[bool]string{true: "unknown", false: "known"}[uncertain], func(t *testing.T) {
			f := newSelectionFixture(t, uncertain)
			list := f.admit(t, "owner", "group", "查看文件", "1")
			f.service.executeQARequest(list)
			content := f.reply(t, list.msg)
			require.Contains(t, content, "1. report.pdf")
			require.Contains(t, content, "2. report.pdf")
			require.NotContains(t, content, "other-version")
			require.Empty(t, f.transport.sent)
			require.Zero(t, f.files.reads)
			req := f.admit(t, "owner", "group", "重发文件 2", "1")
			f.service.executeQARequest(req)
			if uncertain {
				require.Empty(t, f.transport.sent)
				require.Zero(t, f.files.reads)
				require.Contains(t, f.reply(t, req.msg), "确认重发文件 2")
				req = f.admit(t, "owner", "group", "确认重发文件 2", "1")
				f.service.executeQARequest(req)
			}
			require.Equal(t, [][]byte{[]byte("second")}, f.transport.sent)
			require.Equal(t, []string{req.msg.MessageID + "/report.pdf"}, f.transport.target)
			require.Equal(t, 1, f.files.reads)
		})
	}
}

func TestOctoOutputSelectionRejectsAmbiguousRequests(t *testing.T) {
	f := newSelectionFixture(t, false)
	for _, tc := range []struct{ text, quote string }{
		{"查看文件", ""},
		{"重发文件 1", ""},
		{"确认重发文件 2", ""},
		{"重发文件 1", "98"},
		{"重发文件 0", "1"},
		{"重发文件 -1", "1"},
		{"重发文件 +1", "1"},
		{"确认重发文件 01", "1"},
		{"重发文件 3", "1"},
		{"重发文件 1、2", "1"},
		{"重发文件1、2", ""},
		{"确认重发文件", "1"},
		{"重发文件", "1"},
	} {
		req := f.admit(t, "owner", "group", tc.text, tc.quote)
		f.service.executeQARequest(req)
		require.NotContains(t, f.reply(t, req.msg), "report.pdf")
		require.Empty(t, f.transport.sent)
		require.Zero(t, f.files.reads)
	}
}

func TestOctoOutputSelectionRejectsStaleAndUnauthorizedFiles(t *testing.T) {
	for _, change := range []string{"wrong-user", "subarea", "another-quote", "revoked", "cancelled", "expired", "duplicate", "legacy", "changed-prefix", "reordered", "deleted", "during-read", "changed-bytes", "changed-pointer", "deleted-message"} {
		t.Run(change, func(t *testing.T) {
			f := newSelectionFixture(t, false)
			user, chat := "owner", "group"
			if change == "wrong-user" {
				user = "other"
			}
			if change == "subarea" {
				chat = "subarea"
			}
			req := f.admit(t, user, chat, "重发文件 2", "1")
			mutate := func(change string) {
				b := req.octoBinding
				var row ChannelSession
				require.NoError(t, b.outputMapping(f.service.db).First(&row).Error)
				metadata, list, err := outputPointers(row, b.scopeDigest)
				require.NoError(t, err)
				switch change {
				case "expired":
					list[0].Expires = time.Now().Add(-time.Minute).Unix()
				case "duplicate":
					list = append(list, list[0])
				case "legacy":
					list[0].Version = ""
				case "changed-pointer":
					list[0].Uncertain = true
				}
				data, err := json.Marshal(list)
				require.NoError(t, err)
				metadata[outputPointersKey] = string(data)
				data, err = json.Marshal(metadata)
				require.NoError(t, err)
				require.NoError(t, f.service.db.Model(&row).UpdateColumn("metadata", types.JSON(data)).Error)
			}
			files := f.messages.saved.Artifacts
			now := time.Now()
			switch change {
			case "another-quote":
				req.msg.Quote.SenderID = "bot"
			case "revoked":
				f.adapter.revoked.Store(true)
			case "cancelled":
				req.cancel()
			case "expired", "duplicate", "legacy":
				mutate(change)
			case "changed-prefix":
				files[0].FileName = "stale.pdf"
			case "reordered":
				files[0], files[1] = files[1], files[0]
			case "deleted":
				files[1].DeletedAt = &now
			case "during-read":
				f.files.onRead = func() { files[1].DeletedAt = &now }
			case "changed-bytes":
				f.files.files[files[1].URL] = []byte("forged")
			case "changed-pointer":
				f.files.onRead = func() { mutate(change) }
			case "deleted-message":
				f.messages.saved.DeletedAt.Valid = true
			}
			ctx := f.service.businessContext(req.ctx, req, req.scope)
			require.True(t, f.service.handleOctoResend(ctx, req))
			require.Empty(t, f.transport.sent)
			if change != "during-read" && change != "changed-bytes" && change != "changed-pointer" {
				require.Zero(t, f.files.reads)
			}
		})
	}
}

func TestOctoOutputSelectionListRetainsDeletedPositions(t *testing.T) {
	f := newSelectionFixture(t, false)
	now := time.Now()
	f.messages.saved.Artifacts[0].DeletedAt = &now
	req := f.admit(t, "owner", "group", "查看文件清单", "1")
	f.service.executeQARequest(req)
	reply := f.reply(t, req.msg)
	require.Contains(t, reply, "1. 已删除")
	require.Contains(t, reply, "2. report.pdf")
	require.Empty(t, f.transport.sent)
	req = f.admit(t, "owner", "group", "重发文件2", "1")
	f.service.executeQARequest(req)
	require.Equal(t, [][]byte{[]byte("second")}, f.transport.sent)
}

func TestOriginalArtifactListSanitizesNames(t *testing.T) {
	files := types.MessageArtifacts{
		{FileName: "/internal/private"},
		{FileName: "abc\n@all"},
		{FileName: "https://example.com"},
		{FileName: "[click](data:payload)"},
	}
	got := originalArtifactList(files, time.Now().Unix(), false)
	for _, secret := range []string{"private", "@all", "https://", "data:payload", "\n@"} {
		require.NotContains(t, got, secret)
	}
}

func TestOctoOutputSelectionLeavesGeneralQuestionsAlone(t *testing.T) {
	for _, text := range []string{"重发文件失败怎么办", "查看文件内容", "如何重发文件 2"} {
		require.Empty(t, resendCommand(&IncomingMessage{
			Platform: platformOcto, MessageType: MessageTypeText, Content: text,
		}))
	}
}

func TestOctoOutputSelectionOnlyResendsConfirmedVersionOfThree(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "请生成并发送三份文件", "")
	defer req.cancel()
	msg := &types.Message{ID: "original", SessionID: req.session.ID, Role: "assistant", IsCompleted: true}
	for _, version := range []string{"first", "second", "third"} {
		file := makeTestArtifact("report.pdf", []byte(version))
		file.URL = "version-" + version
		f.files.files[file.URL] = []byte(version)
		msg.Artifacts = append(msg.Artifacts, file)
	}
	require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, true))
	f.messages.saved = msg

	retry := f.admit(t, "owner", "group", "重发文件 2", "1")
	f.service.executeQARequest(retry)
	require.Empty(t, f.transport.sent)
	require.Zero(t, f.files.reads)
	require.Contains(t, f.reply(t, retry.msg), "确认重发文件 2")
	confirmed := f.admit(t, "owner", "group", "确认重发文件 2", "1")
	f.service.executeQARequest(confirmed)
	require.Equal(t, [][]byte{[]byte("second")}, f.transport.sent)
	require.Equal(t, []string{confirmed.msg.MessageID + "/report.pdf"}, f.transport.target)
	require.Equal(t, 1, f.files.reads)
}
