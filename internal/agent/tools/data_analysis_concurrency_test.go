package tools

import (
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type countingFileService struct {
	interfaces.FileService
	content string
	delay   time.Duration
	reads   atomic.Int32
}

func (s *countingFileService) GetFile(_ context.Context, _ string) (io.ReadCloser, error) {
	s.reads.Add(1)
	if s.delay > 0 {
		time.Sleep(s.delay)
	}
	return io.NopCloser(strings.NewReader(s.content)), nil
}

type staticKnowledgeService struct {
	interfaces.KnowledgeService
	item *types.Knowledge
}

func (s *staticKnowledgeService) GetKnowledgeByIDOnly(_ context.Context, _ string) (*types.Knowledge, error) {
	return s.item, nil
}

func TestDataAnalysisConcurrentLoadMaterializesOnce(t *testing.T) {
	db := newPlainDuckDB(t)
	csvBody := "region,sales\nNorth,100\nSouth,250\nEast,150\n"
	files := &countingFileService{content: csvBody, delay: 20 * time.Millisecond}
	ks := &staticKnowledgeService{item: &types.Knowledge{
		ID:       "doc-concurrent-1",
		FileType: "csv",
		FilePath: "local://sales.csv",
	}}
	tool := NewDataAnalysisTool(nil, ks, nil, files, db, "sess-da-concurrent")
	t.Cleanup(func() { tool.Cleanup(context.Background()) })

	const workers = 16
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			args, err := json.Marshal(DataAnalysisInput{
				KnowledgeID: "doc-concurrent-1",
				SQL:         `SELECT COUNT(*) AS cnt FROM dataset`,
			})
			if err != nil {
				errs <- err
				return
			}
			res, err := tool.Execute(context.Background(), args)
			if err != nil {
				errs <- err
				return
			}
			if !res.Success || !strings.Contains(res.Output, `"cnt":"3"`) {
				errs <- assert.AnError
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), files.reads.Load(),
		"16 concurrent queries against the same table must materialize the file exactly once")
}

func TestDataAnalysisBatchQueriesConcurrentAndValidated(t *testing.T) {
	db := newPlainDuckDB(t)
	csvBody := "region,sales\nNorth,100\nSouth,250\nEast,150\n"
	files := &countingFileService{content: csvBody}
	ks := &staticKnowledgeService{item: &types.Knowledge{
		ID:       "doc-batch-1",
		FileType: "csv",
		FilePath: "local://sales.csv",
	}}
	tool := NewDataAnalysisTool(nil, ks, nil, files, db, "sess-da-batch")
	t.Cleanup(func() { tool.Cleanup(context.Background()) })

	// 1. Batch of 4 valid read-only queries executes concurrently after a single load.
	args, err := json.Marshal(DataAnalysisInput{
		KnowledgeID: "doc-batch-1",
		Queries: []string{
			`SELECT COUNT(*) AS cnt FROM dataset`,
			`SELECT region FROM dataset WHERE region = 'North'`,
			`SELECT region FROM dataset WHERE region = 'South'`,
			`SELECT SUM(CAST(sales AS INT)) AS total FROM dataset`,
		},
	})
	require.NoError(t, err)
	res, err := tool.Execute(context.Background(), args)
	require.NoError(t, err)
	require.True(t, res.Success, res.Error)
	assert.Contains(t, res.Output, "=== DuckDB Batch Query Results (4 queries) ===")
	assert.Contains(t, res.Output, `"cnt":"3"`)
	assert.Contains(t, res.Output, `"total":"500"`)
	assert.Equal(t, int32(1), files.reads.Load())

	// 2. Non-SELECT query inside batch fails closed before execution.
	badArgs, err := json.Marshal(DataAnalysisInput{
		KnowledgeID: "doc-batch-1",
		Queries: []string{
			`SELECT COUNT(*) FROM dataset`,
			`DROP TABLE dataset`,
		},
	})
	require.NoError(t, err)
	badRes, badErr := tool.Execute(context.Background(), badArgs)
	require.Error(t, badErr)
	require.False(t, badRes.Success)

	// 3. Exceeding max batch size fails closed.
	tooMany := make([]string, maxBatchDataAnalysisQueries+1)
	for i := range tooMany {
		tooMany[i] = `SELECT COUNT(*) FROM dataset`
	}
	overArgs, err := json.Marshal(DataAnalysisInput{
		KnowledgeID: "doc-batch-1",
		Queries:     tooMany,
	})
	require.NoError(t, err)
	overRes, overErr := tool.Execute(context.Background(), overArgs)
	require.Error(t, overErr)
	require.False(t, overRes.Success)
}
