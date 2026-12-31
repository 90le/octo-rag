package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/hibiken/asynq"
	"github.com/stretchr/testify/require"
)

func publishManualDoc(t *testing.T, f *documentWriteFixture) {
	t.Helper()
	row, err := f.repo.GetKnowledgeByID(f.ctx, 7, "doc")
	require.NoError(t, err)
	require.NoError(
		t,
		row.SetManualMetadata(types.NewManualKnowledgeMetadata("# content", types.ManualKnowledgeStatusPublish, 1)),
	)
	row.ParseStatus = types.ParseStatusCompleted
	row.EnableStatus = "enabled"
	require.NoError(t, f.repo.UpdateKnowledge(f.ctx, row))
}

func enqueuedLanguage(t *testing.T, q *autoTagRecordingQueue) string {
	t.Helper()
	require.NotNil(t, q.task)
	var payload struct {
		Language string `json:"language"`
	}
	require.NoError(t, json.Unmarshal(q.task.Payload(), &payload))
	return payload.Language
}

func TestReparseTaskPreservesLanguage(t *testing.T) {
	for _, language := range []string{"ru-RU", ""} {
		t.Run("language="+language, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			publishManualDoc(t, f)
			q := &autoTagRecordingQueue{}
			f.svc.task = q
			raw, err := json.Marshal(types.KnowledgeListReparsePayload{
				TenantID: 7, KnowledgeBaseID: "kb", KnowledgeIDs: []string{"doc"}, Language: language,
			})
			require.NoError(t, err)
			require.NoError(t, f.svc.ProcessKnowledgeListReparse(
				context.Background(), asynq.NewTask(types.TypeKnowledgeListReparse, raw),
			))
			require.Equal(t, types.TypeManualProcess, q.task.Type())
			want := language
			if want == "" {
				want = types.DefaultLanguage()
			}
			require.Equal(t, want, enqueuedLanguage(t, q))
		})
	}
}

func TestMoveReparsePreservesLanguage(t *testing.T) {
	f := transferFixture(t, access.KBTransferMove)
	publishManualDoc(t, f)
	q := &autoTagRecordingQueue{}
	f.svc.task = q
	raw, err := json.Marshal(types.KnowledgeMovePayload{
		TenantID: 7, TaskID: "transfer-task", SourceKBID: "kb", TargetKBID: "other",
		KnowledgeIDs: []string{"doc"}, Mode: "reparse", Language: "ru-RU",
	})
	require.NoError(t, err)
	require.NoError(t, f.svc.ProcessKnowledgeMove(context.Background(), asynq.NewTask(types.TypeKnowledgeMove, raw)))
	require.Equal(t, types.TypeManualProcess, q.task.Type())
	require.Equal(t, "ru-RU", enqueuedLanguage(t, q))
}

func TestDeleteTaskPreservesWikiRetractLanguage(t *testing.T) {
	for _, tt := range []struct {
		name     string
		language string
	}{
		{name: "request language", language: "ru-RU"},
		{name: "legacy payload"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			f.kbs.values["kb"].IndexingStrategy.WikiEnabled = true
			f.svc.wikiRepo = &moveWikiPageRepo{}
			f.svc.wikiService = &moveWikiMetaService{}
			pending := &moveWikiPendingRepo{}
			f.svc.taskPendingRepo = pending
			f.svc.task = &autoTagRecordingQueue{}
			payload := map[string]interface{}{
				"tenant_id": 7, "knowledge_base_id": "kb", "knowledge_ids": []string{"doc"},
			}
			if tt.language != "" {
				payload["language"] = tt.language
			}
			raw, err := json.Marshal(payload)
			require.NoError(t, err)
			ctx := context.Background()
			require.NoError(t, f.svc.ProcessKnowledgeListDelete(ctx, asynq.NewTask(types.TypeKnowledgeListDelete, raw)))
			require.NotEmpty(t, pending.ops)
			var op WikiPendingOp
			require.NoError(t, json.Unmarshal(pending.ops[0].Payload, &op))
			require.Equal(t, WikiOpRetract, op.Op)
			want := tt.language
			if want == "" {
				want = types.DefaultLanguage()
			}
			require.Equal(t, want, op.Language)
		})
	}
}

func TestWikiDeletionRequiresRetractionBeforeCommit(t *testing.T) {
	for _, stage := range []string{"lookup", "queue", "row"} {
		t.Run(stage, func(t *testing.T) {
			f := newDocumentWriteFixture(t)
			kb := f.kbs.values["kb"]
			kb.IndexingStrategy.WikiEnabled = true
			require.NoError(t, f.db.AutoMigrate(&types.KnowledgeBase{}, &types.Tenant{}, &types.TaskPendingOp{}))
			require.NoError(t, f.db.Create(kb).Error)
			require.NoError(t, f.db.Create(&types.Tenant{ID: 7, Name: "workspace"}).Error)
			wiki := &moveWikiPageRepo{}
			f.svc.wikiRepo = wiki
			f.svc.wikiService = &moveWikiMetaService{}
			f.svc.task = &autoTagRecordingQueue{}
			f.svc.taskPendingRepo = repository.NewTaskPendingOpsRepository(f.db)
			switch stage {
			case "lookup":
				wiki.listErr = errors.New("lookup failed")
			case "queue":
				require.NoError(t, f.db.Exec("CREATE TRIGGER fail_commit BEFORE INSERT ON task_pending_ops BEGIN SELECT RAISE(ABORT,'unavailable'); END").Error)
			case "row":
				require.NoError(t, f.db.Exec("CREATE TRIGGER fail_commit BEFORE UPDATE OF deleted_at ON knowledges BEGIN SELECT RAISE(ABORT,'unavailable'); END").Error)
			}
			require.Error(t, f.svc.DeleteKnowledge(f.ctx, "doc"))
			_, err := f.repo.GetKnowledgeByID(f.ctx, 7, "doc")
			require.NoError(t, err)
			_, err = f.chunkRepo.GetChunkByID(f.ctx, 7, "chunk")
			require.NoError(t, err)
			var count int64
			require.NoError(t, f.db.Model(&types.TaskPendingOp{}).Count(&count).Error)
			require.Zero(t, count)
			wiki.listErr = nil
			require.NoError(t, f.db.Exec("DROP TRIGGER IF EXISTS fail_commit").Error)
			require.NoError(t, f.svc.DeleteKnowledge(f.ctx, "doc"))
			require.NoError(t, f.db.Model(&types.TaskPendingOp{}).Where("op = ? AND dedup_key = ?", WikiOpRetract, "doc").Count(&count).Error)
			require.Equal(t, int64(1), count)
		})
	}
}
