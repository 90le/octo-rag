package im

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

// The sandbox inventory, AgentQA and IM transport are scripted. Text collection,
// object storage, the message repository, queue and delivery journal are real.
type restartCollector struct {
	fakeIMArtifactCollector
	imDeliveredTextCollector
}

type restartOriginal struct {
	name string
	data []byte
}

type restartGenerator struct {
	*bridgeSessions
	files              interfaces.FileService
	collector          *restartCollector
	outputs            []restartOriginal
	prepares, released int
}

func (s *restartGenerator) PrepareIMSandboxTurn(ctx context.Context) (context.Context, error) {
	s.prepares++
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok {
		return ctx, errors.New("missing sandbox grant")
	}
	track, done, err := grant.TurnBarrier.Begin()
	if err != nil {
		return ctx, err
	}
	track("synthetic", func(context.Context) error {
		s.released++
		s.collector.artifacts = nil
		return nil
	})
	done()
	return ctx, nil
}

func (s *restartGenerator) AgentQA(ctx context.Context, req *types.QARequest, bus *event.EventBus) error {
	answer := "产品介绍样例"
	if req.Query == "这份材料能查到吗？" {
		return bus.Emit(ctx, event.Event{
			ID: "failed", Type: event.EventAgentFinalAnswer, SessionID: req.Session.ID,
			Data: event.AgentFinalAnswerData{Content: "未找到相关资料", Done: true, IsFallback: true},
		})
	}
	for _, out := range s.outputs {
		if filepath.Ext(out.name) == ".txt" {
			args, err := json.Marshal(map[string]string{"name": out.name, "content": string(out.data)})
			if err != nil {
				return err
			}
			result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, args)
			if err != nil {
				return err
			}
			if !result.Success {
				return fmt.Errorf("text output: %v", result.Error)
			}
			continue
		}
		artifact := makeTestArtifact(out.name, out.data)
		url, err := s.files.SaveBytes(ctx, out.data, req.Session.TenantID, out.name, false)
		if err != nil {
			return err
		}
		artifact.URL = url
		s.collector.artifacts = append(s.collector.artifacts, artifact)
	}
	if len(s.outputs) != 0 {
		// A save-only reply must not repeat a model's delivery claim or link.
		answer = "已发送附件 [下载](sandbox:fake.pdf)"
	}
	return bus.Emit(ctx, event.Event{
		ID: "done", Type: event.EventAgentComplete, SessionID: req.Session.ID,
		Data: event.AgentCompleteData{FinalAnswer: answer},
	})
}

type restartSessions struct {
	*resendSessions
	searches int
}

func (s *restartSessions) SearchKnowledge(context.Context, []string, []string, []types.TagScope, string, *types.KnowledgeSearchOptions) (*types.RetrievalResult, error) {
	s.searches++
	return nil, errors.New("unexpected retrieval")
}

type restartFiles struct {
	interfaces.FileService
	reads, writes int
}

func (f *restartFiles) GetFile(ctx context.Context, key string) (io.ReadCloser, error) {
	f.reads++
	return f.FileService.GetFile(ctx, key)
}

func (f *restartFiles) SaveBytes(context.Context, []byte, uint64, string, bool) (string, error) {
	f.writes++
	return "", errors.New("unexpected new file after restart")
}

func TestOctoArtifactRestartSavedOriginals(t *testing.T) {
	for _, tc := range []struct {
		name         string
		text, binary int
	}{
		{"text", 3, 0},
		{"sandbox", 0, 3},
		{"mixed", 1, 2},
		{"single_text", 1, 0},
		{"single_sandbox", 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			root := t.TempDir()
			f := newDiskResendFixture(t, path)
			files := file.NewLocalFileService(root, "")
			collector := &restartCollector{
				imDeliveredTextCollector: appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}),
			}
			model := &restartGenerator{bridgeSessions: f.sessions, files: files, collector: collector}
			f.service.defaultFileSvc = files
			f.service.artifactCollector = collector
			f.service.sessionService = model
			run := func(question string, useSandbox bool, outputs ...restartOriginal) *qaRequest {
				t.Helper()
				req := f.admit(t, "owner", "group", question, "")
				if !useSandbox {
					req.ctx = types.WithoutIMSandboxExecution(req.ctx)
				}
				model.outputs = outputs
				f.service.executeQARequest(req)
				return req
			}

			old := run("生成并发送报告文件", false, restartOriginal{"old.txt", []byte("上一批")})
			require.Equal(t, [][]byte{[]byte("上一批")}, f.transport.sent, f.reply(t, old.msg))
			previous, err := old.octoBinding.findOutput(t.Context(), old.msg.MessageID)
			require.NoError(t, err)
			require.Equal(t, []string{"sent"}, previous.deliveryStates())
			run("这份材料能查到吗？", false)
			topic := run("介绍一下产品", false)
			require.Contains(t, f.reply(t, topic.msg), "产品介绍样例")
			var failed int64
			require.NoError(t, f.service.db.Model(&types.Message{}).
				Where("session_id = ? AND is_fallback = ?", topic.session.ID, true).Count(&failed).Error)
			require.EqualValues(t, 1, failed)

			n := tc.text + tc.binary
			var want []restartOriginal
			for i := range n {
				if i < tc.text {
					want = append(want, restartOriginal{fmt.Sprintf("draft%d.txt", i), []byte(fmt.Sprintf("正文-%d", i))})
				} else {
					want = append(want, restartOriginal{fmt.Sprintf("draft%d.pdf", i), []byte{0, byte(i), 255}})
				}
			}
			prompt := "创建三个测试文件，先不要发我，好了告诉我"
			if n == 1 {
				prompt = "创建一个测试文件，先不要发我，好了告诉我"
			}
			staged := run(prompt, tc.binary > 0, want...)
			answer := f.reply(t, staged.msg)
			require.Contains(t, answer, "未发送")
			require.NotContains(t, answer, "已发送")
			require.NotContains(t, answer, "sandbox:")
			require.NotContains(t, answer, "产品介绍样例")
			require.Len(t, f.transport.sent, 1)
			if tc.binary == 0 {
				require.Zero(t, model.prepares)
				require.Zero(t, collector.snapshots)
				require.Zero(t, collector.collects)
			} else {
				require.Equal(t, 1, model.prepares)
				require.Equal(t, 1, model.released)
				require.Equal(t, 1, collector.collects)
				grant, ok := types.IMSandboxGrantFromContext(staged.ctx)
				require.True(t, ok)
				_, _, err := grant.TurnBarrier.Begin()
				require.Error(t, err)
			}
			saved, err := staged.octoBinding.findOutput(t.Context(), staged.msg.MessageID)
			require.NoError(t, err)
			require.True(t, saved.savedBatch())
			require.Empty(t, saved.Resends)
			require.Len(t, saved.Hashes, n)
			msg, err := f.service.messageService.GetMessage(t.Context(), staged.session.ID, saved.Message)
			require.NoError(t, err)
			require.Len(t, msg.Artifacts, n)
			require.Equal(t, saved.Version, outputVersion(msg.Artifacts))
			for i, out := range want {
				require.Contains(t, answer, out.name)
				require.Equal(t, out.name, msg.Artifacts[i].FileName)
				require.Equal(t, fmt.Sprintf("%x", sha256.Sum256(out.data)), saved.Hashes[i])
			}

			// Close before copying: each wording gets the same pre-delivery
			// database, not the receipt left behind by the previous wording.
			db, err := f.service.db.DB()
			require.NoError(t, err)
			require.NoError(t, db.Close())
			snapshot, err := os.ReadFile(path)
			require.NoError(t, err)
			questions := []string{"文件发我？", "把刚才三个都发来", "把暂存的三个文件发给我", "现在发我吧", "把暂存的那几个发出来"}
			if n == 1 {
				questions = append(questions, "把刚才那个发来", "把暂存的那个文件发给我")
			}
			for _, question := range questions {
				t.Run(question, func(t *testing.T) {
					copyPath := filepath.Join(t.TempDir(), "replay.db")
					require.NoError(t, os.WriteFile(copyPath, snapshot, 0o600))
					r := newDiskResendFixture(t, copyPath)
					r.serial = f.serial
					store := &restartFiles{FileService: file.NewLocalFileService(root, "")}
					sessions := &restartSessions{resendSessions: r.service.sessionService.(*resendSessions)}
					r.service.defaultFileSvc = store
					r.service.sessionService = sessions
					r.service.artifactCollector = nil
					req := r.admit(t, "owner", "group", question, "")
					r.service.executeQARequest(req)
					require.Zero(t, sessions.models)
					require.Zero(t, sessions.prepares)
					require.Zero(t, sessions.searches)
					require.Zero(t, store.writes)
					unchanged, err := req.octoBinding.findOutput(t.Context(), previous.Input)
					require.NoError(t, err)
					require.Equal(t, previous, unchanged)
					current, err := req.octoBinding.findOutput(t.Context(), saved.Input)
					require.NoError(t, err)
					require.Equal(t, saved.Version, current.Version)
					require.Equal(t, saved.Message, current.Message)
					require.Equal(t, saved.Hashes, current.Hashes)
					if n == 1 && (question == "把刚才三个都发来" || question == "把暂存的三个文件发给我") {
						require.Empty(t, r.transport.sent)
						require.Zero(t, store.reads)
						require.Equal(t, saved, current)
						require.Contains(t, r.reply(t, req.msg), "数量不符")
						return
					}
					require.Len(t, r.transport.sent, n, r.reply(t, req.msg))
					require.Len(t, r.transport.target, n)
					require.Equal(t, n, store.reads)
					require.Len(t, current.Resends, n)
					for i, out := range want {
						require.Equal(t, req.msg.MessageID+"/"+out.name, r.transport.target[i])
						require.Equal(t, out.data, r.transport.sent[i])
						require.Equal(t, saved.Hashes[i], fmt.Sprintf("%x", sha256.Sum256(r.transport.sent[i])))
						require.Equal(t, "sent", current.Resends[i].State)
					}
				})
			}
		})
	}
}
