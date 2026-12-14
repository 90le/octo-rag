package im

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type editMessages struct {
	interfaces.MessageService
	repo interfaces.MessageRepository
}

func (s *editMessages) CreateMessage(ctx context.Context, msg *types.Message) (*types.Message, error) {
	return s.repo.CreateMessage(ctx, msg)
}

func (s *editMessages) UpdateMessage(ctx context.Context, msg *types.Message) error {
	return s.repo.UpdateMessage(ctx, msg)
}

func (s *editMessages) GetMessage(ctx context.Context, sessionID, id string) (*types.Message, error) {
	return s.repo.GetMessage(ctx, sessionID, id)
}

type editObjects struct {
	*resendFiles
	fail   bool
	writes int
}

func (f *editObjects) SaveBytes(_ context.Context, data []byte, tenant uint64, key string, temporary bool) (string, error) {
	f.writes++
	if f.fail || tenant != 7 || temporary || f.files[key] != nil {
		return "", errors.New("write denied")
	}
	f.files[key] = append([]byte(nil), data...)
	return key, nil
}

func newOutputEditFixture(t *testing.T) (*resendFixture, *editObjects, *types.Message) {
	t.Helper()
	f := newResendFixture(t)
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	files := &editObjects{resendFiles: f.files}
	f.service.defaultFileSvc = files
	f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
	req := f.admit(t, "owner", "group", "生成并发送四份资料", "")
	defer req.cancel()
	msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
	f.service.messageService = msgs
	files.files["note.md"] = []byte("旧标题\n正文")
	files.files["data.csv"] = []byte("区域,人数\n东,12")
	files.files["note.txt"] = []byte("aaa")
	msg, err := msgs.CreateMessage(req.ctx, &types.Message{
		SessionID: req.session.ID, Role: "assistant", IsCompleted: true, Content: "原始答案",
		Artifacts: types.MessageArtifacts{
			makeTestArtifact("report.pdf", f.data),
			makeTestArtifact("note.md", files.files["note.md"]),
			makeTestArtifact("data.csv", files.files["data.csv"]),
			makeTestArtifact("note.txt", files.files["note.txt"]),
		},
	})
	require.NoError(t, err)
	require.NoError(t, req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, false))
	return f, files, msg
}

func TestOctoOutputEditDelivery(t *testing.T) {
	for _, tc := range []struct{ command, expected, ext string }{
		{"修改文件 2 追加 新段落。", "旧标题\n正文\n新段落。", ".md"},
		{"修改文件 2 替换 旧标题 => 新标题", "新标题\n正文", ".md"},
		{"修改文件 3 追加 西,10", "区域,人数\n东,12\n西,10", ".csv"},
		{"修改文件4 追加 新段落", "aaa\n新段落", ".txt"},
	} {
		t.Run(tc.command, func(t *testing.T) {
			f, files, source := newOutputEditFixture(t)
			req := f.admit(t, "owner", "group", tc.command, "1")
			ctx := t.Context()
			b := req.octoBinding
			before, err := b.findOutput(ctx, "octo:bot:1")
			require.NoError(t, err)
			req.adapter = &stageTestAdapter{f.transport, func(name string) error {
				require.True(t, strings.HasSuffix(name, tc.ext))
				ptr, err := b.findOutput(ctx, req.msg.MessageID)
				require.NoError(t, err)
				require.True(t, ptr.Staged && ptr.Uncertain)
				persisted, err := f.service.messageService.GetMessage(ctx, source.SessionID, ptr.Message)
				require.NoError(t, err)
				require.Len(t, persisted.Artifacts, 1)
				require.Equal(t, tc.expected, string(files.files[persisted.Artifacts[0].URL]))
				return nil
			}}
			f.service.executeQARequest(req)
			require.Contains(t, f.reply(t, req.msg), "新版已保存并发送")
			require.Equal(t, [][]byte{[]byte(tc.expected)}, f.transport.sent)
			require.Equal(t, 1, files.writes)
			after, err := b.findOutput(ctx, "octo:bot:1")
			require.NoError(t, err)
			require.Equal(t, before, after)
			origin, err := f.service.messageService.GetMessage(ctx, source.SessionID, source.ID)
			require.NoError(t, err)
			require.Equal(t, before.Version, outputVersion(origin.Artifacts))
			require.Equal(t, "原始答案", origin.Content)
			require.Equal(t, "旧标题\n正文", string(files.files["note.md"]))
			require.Equal(t, "区域,人数\n东,12", string(files.files["data.csv"]))
			ptr, err := b.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.False(t, ptr.Staged || ptr.Uncertain)
			require.NotEqual(t, ptr.Message, source.ID)
			revised, err := f.service.messageService.GetMessage(ctx, source.SessionID, ptr.Message)
			require.NoError(t, err)
			require.True(t, revised.IsCompleted)
			require.Equal(t, ptr.Version, outputVersion(revised.Artifacts))
			require.Len(t, revised.Artifacts, 1)
			require.Equal(t, tc.expected, string(files.files[revised.Artifacts[0].URL]))
			// A redelivered command has a fresh execution context but keeps
			// its native ID. It must not create another revision or send.
			replay := *req
			replay.ctx, replay.cancel = context.WithCancel(context.WithoutCancel(req.ctx))
			f.service.executeQARequest(&replay)
			require.Len(t, f.transport.sent, 1)
			require.Equal(t, 1, files.writes)
		})
	}
}

func TestOctoOutputEditRejectsUnsafeRequests(t *testing.T) {
	f, files, _ := newOutputEditFixture(t)
	for _, tc := range []struct{ command, quote string }{
		{"修改文件 2 追加 新段", ""},
		{"修改文件 2 追加 新段", "999"},
		{"修改文件 1 追加 内容", "1"},
		{"修改文件 2 重新生成", "1"},
		{"修改文件 2 替换 缺失 => 新文", "1"},
		{"修改文件 03 追加 新段", "1"},
		{"修改文件 2 追加 不要发送文件", "1"},
		{"修改文件 4 替换 aa => b", "1"},
		{"修改文件 2", "1"},
		{"修改文件 3 追加 西,=1+1", "1"},
		{"修改文件 3 追加 三,列,内容", "1"},
	} {
		req := f.admit(t, "owner", "group", tc.command, tc.quote)
		f.service.executeQARequest(req)
		require.Empty(t, f.transport.sent)
		require.Zero(t, files.writes)
		require.NotEmpty(t, f.reply(t, req.msg))
	}
}

func TestOctoOutputEditFailureBoundaries(t *testing.T) {
	for _, scenario := range []string{"save", "rollback", "deleted", "revoked", "unknown", "changed", "stop"} {
		t.Run(scenario, func(t *testing.T) {
			f, files, source := newOutputEditFixture(t)
			req := f.admit(t, "owner", "group", "修改文件 2 追加 新段落", "1")
			switch scenario {
			case "save":
				files.fail = true
			case "rollback":
				require.NoError(t, f.service.db.Exec("CREATE TRIGGER prevent_output BEFORE UPDATE OF metadata ON im_channel_sessions BEGIN SELECT RAISE(IGNORE); END").Error)
			case "deleted":
				files.onRead = func() {
					require.NoError(t, f.service.db.Model(&types.MessageArtifactRecord{}).Where("message_id = ? AND position = ?", source.ID, 1).UpdateColumn("deleted_at", time.Now()).Error)
				}
			case "revoked":
				files.onRead = func() { f.adapter.revoked.Store(true) }
			case "stop":
				files.onRead = req.cancel
			case "changed":
				files.files["note.md"] = []byte("tampered")
			case "unknown":
				req.adapter = &stageTestAdapter{f.transport, func(string) error { return errors.New("ack lost") }}
			}
			f.service.executeQARequest(req)
			require.Empty(t, f.transport.sent)
			ptr, err := req.octoBinding.findOutput(t.Context(), req.msg.MessageID)
			if scenario == "unknown" {
				require.NoError(t, err)
				require.True(t, ptr.Uncertain)
				require.Contains(t, f.reply(t, req.msg), "待核实")
			} else {
				require.Error(t, err)
				if scenario != "rollback" && scenario != "save" {
					require.Zero(t, files.writes)
				}
			}
		})
	}
}
