package service

import (
	"io/fs"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestDefaultDatasetMissingSamples(t *testing.T) {
	t.Chdir(t.TempDir())
	_, err := defaultDataset()
	require.ErrorIs(t, err, fs.ErrNotExist)
	svc := NewDatasetService()
	rows, err := svc.GetDatasetByID(t.Context(), "default")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.Nil(t, rows)
	kb := &evaluationCleanupKB{}
	evaluation := EvaluationService{dataset: svc, knowledgeBaseService: kb}
	detail := &types.EvaluationDetail{Task: &types.EvaluationTask{ID: "task", DatasetID: "default"}}
	err = evaluation.EvalDataset(t.Context(), detail, "temp-kb")
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.Equal(t, []string{"temp-kb"}, kb.deletedIDs)
}
