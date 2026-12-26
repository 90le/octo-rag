package im

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoOutputCommit(t *testing.T) {
	for _, scenario := range []string{"interrupted", "completed", "wrong_session", "write_failure", "corrupt", "partial", "deleted", "changed_path"} {
		t.Run(scenario, func(t *testing.T) {
			f := newResendFixture(t)
			req := f.admit(t, "owner", "group", "生成并发送报告文件", "")
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
			session := req.session.ID
			if scenario == "wrong_session" {
				session = "other"
			}
			require.NoError(t, db.Exec("INSERT INTO messages VALUES ('answer',?,'assistant',false,NULL)", session).Error)
			if scenario == "write_failure" {
				require.NoError(t, db.Exec("CREATE TRIGGER ignore_output BEFORE UPDATE OF metadata ON im_channel_sessions BEGIN SELECT RAISE(IGNORE); END").Error)
			}
			file := makeTestArtifact("report.pdf", f.data)
			if scenario == "corrupt" {
				file.ContentHash = "incorrect"
			}
			collector := &fakeIMArtifactCollector{artifacts: types.MessageArtifacts{file}}
			if scenario == "partial" {
				collector.artifacts = append(collector.artifacts, makeTestArtifact("missing.pdf", f.data))
			}
			f.service.artifactCollector = collector
			ctx := withIMTurnState(req.ctx, func(s *imTurnState) { s.outputBinding = req.octoBinding })
			ctx = f.service.businessContext(ctx, req, req.scope)
			ctx = f.service.beginIMArtifactTurn(ctx, req)
			msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant"}
			answer := f.service.finalizeIMArtifacts(ctx, msg, "[报告](sandbox:report.pdf) [附录](sandbox:missing.pdf)", true)
			if scenario == "partial" {
				require.Contains(t, answer, "部分文件未能收集")
			}
			var rows []types.MessageArtifactRecord
			require.NoError(t, db.Find(&rows).Error)
			if scenario == "wrong_session" || scenario == "write_failure" || scenario == "corrupt" {
				require.Empty(t, f.transport.sent)
				require.Empty(t, rows)
				require.NotContains(t, answer, "已发送文件")
				_, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
				require.Error(t, err)
				return
			}
			require.Len(t, rows, 1, answer)
			require.Equal(t, [][]byte{f.data}, f.transport.sent)
			require.Equal(t, file.ContentHash, rows[0].ContentHash)
			if scenario == "completed" {
				msg.IsCompleted = true
				recordOctoOutputs(ctx, msg, nil)
			}
			// Rebuild the reader from the database, without retaining the collector or sandbox.
			req.cancel()
			f.service.artifactCollector = nil
			f.messages.saved = &types.Message{ID: rows[0].MessageID, SessionID: rows[0].SessionID, Role: "assistant", IsCompleted: msg.IsCompleted, Artifacts: types.MessageArtifacts{rows[0].Artifact()}}
			if scenario == "deleted" {
				f.messages.saved.DeletedAt.Valid = true
			}
			if scenario == "changed_path" {
				f.messages.saved.Artifacts[0].FileName = "other.pdf"
			}
			again := f.admit(t, "owner", "group", "重发文件", "1")
			f.service.executeQARequest(again)
			if scenario != "completed" {
				require.Len(t, f.transport.sent, 1)
				require.Contains(t, f.reply(t, again.msg), "确认重发文件")
				again = f.admit(t, "owner", "group", "确认重发文件", "1")
				f.service.executeQARequest(again)
			}
			if scenario == "deleted" || scenario == "changed_path" {
				require.Len(t, f.transport.sent, 1)
				return
			}
			require.Equal(t, [][]byte{f.data, f.data}, f.transport.sent)
		})
	}
}

func TestOctoTextOutputCheckpoint(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "发送文件 report.txt", "")
	db := f.service.db
	require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
	require.NoError(t, db.Exec("INSERT INTO messages VALUES ('text',?,'assistant',false,NULL)", req.session.ID).Error)
	f.service.artifactCollector = &deliveredIMArtifactCollector{}
	ctx := withIMTurnState(req.ctx, func(s *imTurnState) { s.outputBinding = req.octoBinding })
	ctx = types.WithSessionID(ctx, req.session.ID)
	ctx = f.service.businessContext(ctx, req, req.scope)
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"report.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	msg := &types.Message{ID: "text", SessionID: req.session.ID, Role: "assistant", IsCompleted: true}
	files := f.service.persistIMDeliveredText(ctx, msg)
	require.Len(t, files, 1)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.Staged && item.Uncertain)
	recordOctoOutputs(ctx, msg, files)
	item, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.False(t, item.Staged || item.Uncertain)
	require.Len(t, f.transport.sent, 1)
}

func TestIMSaveOnly(t *testing.T) {
	t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", "3")
	t.Setenv("OCTO_RAG_ARTIFACT_EXPIRY_NOTICE_DAYS", "7")
	require.Equal(t, 3, types.ArtifactExpiryNoticeDays())
	for _, mode := range []string{"complete", "write_failure", "missing_binding", "revoked", "empty", "over_limit", "unsafe_names"} {
		t.Run(mode, func(t *testing.T) {
			f := newResendFixture(t)
			req := f.admit(t, "owner", "group", "在沙箱创建3个文件先不要发我。好了告诉我。", "")
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&types.MessageArtifactRecord{}))
			require.NoError(t, db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
			require.NoError(t, db.Exec("INSERT INTO messages VALUES ('answer',?,'assistant',false,NULL)", req.session.ID).Error)
			if mode == "write_failure" {
				require.NoError(t, db.Exec("CREATE TRIGGER ignore_output BEFORE UPDATE OF metadata ON im_channel_sessions BEGIN SELECT RAISE(IGNORE); END").Error)
			}
			collector := &fakeIMArtifactCollector{}
			if mode != "empty" {
				for _, name := range []string{"report.pdf", "notes.md", "data.csv"} {
					data := []byte(name)
					f.files.files[name] = data
					collector.artifacts = append(collector.artifacts, makeTestArtifact(name, data))
				}
			}
			if mode == "unsafe_names" {
				collector.artifacts = nil
				for _, name := range []string{"a\n@all.md", "https://example.com/file", "[x](target)", "www.example.com", "C:\\private.txt", strings.Repeat("长", 55)} {
					f.files.files[name] = []byte(name)
					collector.artifacts = append(collector.artifacts, makeTestArtifact(name, []byte(name)))
				}
			}
			if mode == "over_limit" {
				for len(collector.artifacts) <= 50 {
					name := fmt.Sprintf("item-%d.csv", len(collector.artifacts))
					f.files.files[name] = []byte(name)
					collector.artifacts = append(collector.artifacts, makeTestArtifact(name, []byte(name)))
				}
			}
			f.service.artifactCollector = collector
			ctx := req.ctx
			if mode != "missing_binding" {
				ctx = withIMTurnState(ctx, func(s *imTurnState) { s.outputBinding = req.octoBinding })
			}
			ctx = f.service.beginIMArtifactTurn(f.service.businessContext(ctx, req, req.scope), req)
			if mode == "revoked" {
				f.transport.allow = false
			}
			msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant"}
			answer := f.service.finalizeIMArtifacts(ctx, msg, "文件已保存，已发送 [下载](sandbox:report.pdf)", true)
			require.Empty(t, f.transport.sent)
			require.NotContains(t, answer, "已发送")
			require.NotContains(t, answer, "sandbox:")
			var rows []types.MessageArtifactRecord
			require.NoError(t, db.Find(&rows).Error)
			if mode == "unsafe_names" {
				require.Len(t, rows, 6)
				require.Contains(t, answer, strings.Repeat("长", 48))
				for _, forbidden := range []string{"\n", "@", "https:", "example.com", "target", "private", strings.Repeat("长", 49)} {
					require.NotContains(t, answer, forbidden)
				}
				return
			}
			if mode != "complete" {
				require.Empty(t, rows)
				require.NotContains(t, answer, "已保存")
				return
			}
			require.Len(t, rows, 3, answer)
			require.Contains(t, answer, "未发送")
			require.Contains(t, answer, "原会话取件期限至")
			msg.IsCompleted = true
			recordOctoOutputs(ctx, msg, nil)
			f.service.artifactCollector = nil
			item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.False(t, item.Staged || item.Uncertain)
			require.Len(t, item.Hashes, 3)
			require.WithinDuration(t, time.Now().Add(72*time.Hour), time.Unix(item.Expires, 0), time.Minute)
			for _, row := range rows {
				require.Contains(t, answer, row.FileName)
				data, err := f.service.readIMArtifact(ctx, row.Artifact())
				require.NoError(t, err)
				require.Equal(t, []byte(row.FileName), data)
				require.Contains(t, item.Hashes, row.ContentHash)
			}
			f.messages.saved = msg
			mismatch := f.admit(t, "owner", "group", "把刚才两个文件都发来", "")
			f.service.executeQARequest(mismatch)
			require.Empty(t, f.transport.sent)
			require.Contains(t, f.reply(t, mismatch.msg), "数量不符")
			for range 2 {
				action := f.admit(t, "owner", "group", "文件发我？", "")
				f.service.executeQARequest(action)
				require.Equal(t, [][]byte{[]byte("report.pdf"), []byte("notes.md"), []byte("data.csv")}, f.transport.sent)
			}
		})
	}
}
