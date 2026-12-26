package im

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type stageTestAdapter struct {
	*resendTestAdapter
	check func(string) error
}

func (a *stageTestAdapter) SendGeneratedFile(ctx context.Context, msg *IncomingMessage, name string, data []byte, mime string) error {
	if err := a.check(name); err != nil {
		return err
	}
	return a.resendTestAdapter.SendGeneratedFile(ctx, msg, name, data, mime)
}

func TestOctoTextStage(t *testing.T) {
	for _, outcome := range []string{"multi", "mixed", "lost_ack", "rollback", "corrupt", "revoked", "tombstone", "replay"} {
		t.Run(outcome, func(t *testing.T) {
			f := newResendFixture(t)
			req := f.admit(t, "owner", "group", "请生成并发送所有文件 report.txt、summary.txt 和 report.pdf", "")
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
			require.NoError(t, db.Exec("INSERT INTO messages VALUES ('answer',?,'assistant',false,NULL)", req.session.ID).Error)
			if outcome == "rollback" {
				require.NoError(t, db.Exec("CREATE TRIGGER ignore_output BEFORE UPDATE OF metadata ON im_channel_sessions BEGIN SELECT RAISE(IGNORE); END").Error)
			}
			f.files.files["report.txt"] = []byte("first")
			f.files.files["summary.txt"] = []byte("second")
			if outcome == "corrupt" {
				f.files.files["report.txt"] = []byte("WRONG")
			}
			if outcome == "revoked" {
				f.files.onRead = func() { f.transport.allow = false }
			}
			rows := func() []types.MessageArtifactRecord {
				var records []types.MessageArtifactRecord
				require.NoError(t, db.Order("position").Find(&records).Error)
				return records
			}
			calls := 0
			req.adapter = &stageTestAdapter{f.transport, func(name string) error {
				calls++
				saved := rows()
				require.Len(t, saved, calls)
				require.Equal(t, name, saved[calls-1].FileName)
				item, err := req.octoBinding.findOutput(req.ctx, req.msg.MessageID)
				require.NoError(t, err)
				require.True(t, item.Staged && item.Uncertain)
				require.Len(t, item.Hashes, calls)
				if outcome == "lost_ack" {
					return errors.New("unconfirmed")
				}
				return nil
			}}
			collector := &deliveredIMArtifactCollector{}
			if outcome == "mixed" {
				collector.artifacts = types.MessageArtifacts{makeTestArtifact("report.pdf", f.data)}
			}
			if outcome == "rollback" || outcome == "lost_ack" {
				collector.artifacts = types.MessageArtifacts{makeTestArtifact("report.txt", []byte("first"))}
			}
			f.service.artifactCollector = collector
			msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant"}
			ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
				s.outputBinding = req.octoBinding
				s.textOutput = &textOutputStage{}
			})
			ctx = f.service.businessContext(ctx, req, req.scope)
			ctx = f.service.beginIMArtifactTurn(ctx, req)
			bindTextOutput(ctx, msg)
			send := func(ctx context.Context, name, content string) bool {
				data, err := json.Marshal(map[string]string{"name": name, "content": content})
				require.NoError(t, err)
				result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, data)
				require.NoError(t, err)
				return result.Success
			}
			ok := send(ctx, "report.txt", "first")
			switch outcome {
			case "rollback", "corrupt", "revoked":
				require.False(t, ok)
				require.Zero(t, calls)
				require.Empty(t, rows())
				if outcome != "revoked" {
					answer := f.service.finalizeIMArtifacts(ctx, msg, "文件已发送", true)
					require.Contains(t, answer, "未能确认保存")
					require.Zero(t, calls)
				}
				_, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
				require.Error(t, err)
				return
			case "lost_ack":
				require.False(t, ok)
				require.Equal(t, 1, calls)
				require.False(t, send(ctx, "report.txt", "first"))
			default:
				require.True(t, ok)
			}
			before := rows()
			require.Len(t, before, 1)
			if outcome == "multi" || outcome == "mixed" {
				require.True(t, send(ctx, "summary.txt", "second"))
				require.Equal(t, before[0].ID, rows()[0].ID)
			}
			if outcome == "tombstone" || outcome == "replay" {
				if outcome == "tombstone" {
					require.NoError(t, db.Exec("UPDATE message_artifacts SET deleted_at=CURRENT_TIMESTAMP").Error)
				} else {
					ctx = withIMTurnState(ctx, func(s *imTurnState) {
						s.textOutput = &textOutputStage{}
					})
					bindTextOutput(ctx, msg)
				}
				require.False(t, send(ctx, "summary.txt", "second"))
				require.Len(t, rows(), 1)
				require.Equal(t, before[0].ID, rows()[0].ID)
				require.Equal(t, 1, calls)
				return
			}
			answer := f.service.finalizeIMArtifacts(ctx, msg, "报告", true)
			if outcome == "lost_ack" {
				require.Contains(t, answer, "发送状态待核实")
			}
			msg.Artifacts = types.MessageArtifacts{}
			msg.IsCompleted = true
			text := f.service.persistIMDeliveredText(ctx, msg)
			require.Nil(t, text)
			require.Nil(t, msg.Artifacts)
			recordOctoOutputs(ctx, msg, text)
			item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.False(t, item.Staged)
			require.Equal(t, outcome == "lost_ack", item.Uncertain)
			var files types.MessageArtifacts
			for _, row := range rows() {
				files = append(files, row.Artifact())
			}
			require.Equal(t, outputVersion(files), item.Version)
			expected := map[string]int{"lost_ack": 1, "multi": 2, "mixed": 3}[outcome]
			require.Equal(t, expected, calls)
			require.Len(t, files, expected)
		})
	}
}
