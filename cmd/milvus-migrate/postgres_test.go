package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"reflect"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/milvus-io/milvus/client/v2/column"
	client "github.com/milvus-io/milvus/client/v2/milvusclient"
	"github.com/stretchr/testify/require"
)

func TestMilvusPasswordOverride(t *testing.T) {
	t.Setenv("MILVUS_PASSWORD", "environment-value")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "environment-value"},
		{[]string{"--password="}, ""},
		{[]string{"--password=override"}, "override"},
	} {
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		var help bytes.Buffer
		flags.SetOutput(&help)
		password := flags.String("password", "", "Milvus password")
		require.NoError(t, flags.Parse(tc.args))
		applyPasswordDefault(flags, password)
		require.Equal(t, tc.want, *password)
		flags.PrintDefaults()
		require.NotContains(t, help.String(), "environment-value")
	}
}

type batches []client.ResultSet

func (b *batches) Next(context.Context) (client.ResultSet, error) {
	if len(*b) == 0 {
		return client.ResultSet{}, io.EOF
	}
	head := (*b)[0]
	*b = (*b)[1:]
	return head, nil
}

func fixture(kb, id string, enabled bool) client.ResultSet {
	return client.ResultSet{ResultCount: 1, Fields: client.DataSet{
		column.NewColumnVarChar("id", []string{"milvus-" + id}),
		column.NewColumnVarChar("source_id", []string{id}),
		column.NewColumnInt64("source_type", []int64{3}),
		column.NewColumnVarChar("chunk_id", []string{"chunk"}),
		column.NewColumnVarChar("knowledge_id", []string{"doc"}),
		column.NewColumnVarChar("knowledge_base_id", []string{kb}),
		column.NewColumnVarChar("tag_id", []string{"tag"}),
		column.NewColumnBool("is_enabled", []bool{enabled}),
		column.NewColumnVarChar("content", []string{"私有样本文本"}),
		column.NewColumnFloatVector("embedding", 2, [][]float32{{0.25, -0.5}}),
	}}
}

type memoryStore struct {
	rows   map[string]*sourceRow
	writes int
}

func (s *memoryStore) batch(_ context.Context, rows []*sourceRow, write bool) (int64, []difference, error) {
	var added int64
	var diffs []difference
	if write {
		s.writes++
	}
	for _, row := range rows {
		prev := s.rows[row.SourceID]
		switch {
		case write && prev == nil:
			s.rows[row.SourceID] = row
			added++
		case prev == nil:
			diffs = append(diffs, difference{KB: row.KB, Missing: 1})
		case !reflect.DeepEqual(prev, row):
			diffs = append(diffs, difference{KB: row.KB, Changed: 1})
		}
	}
	return added, diffs, nil
}

func (s *memoryStore) counts(context.Context, int) (map[string]int64, error) {
	totals := map[string]int64{}
	for _, row := range s.rows {
		totals[row.KB]++
	}
	return totals, nil
}

func TestDryRunResumeAndPreserveDisabled(t *testing.T) {
	opts := pgOptions{dimension: 2, dryRun: true}
	dst := &memoryStore{rows: map[string]*sourceRow{}}
	a, b := fixture("kb", "a", false), fixture("kb", "b", true)
	var out bytes.Buffer
	run := func(rs ...client.ResultSet) error {
		out.Reset()
		it := batches(rs)
		return transfer(context.Background(), opts, &it, dst, nil, nil, &out)
	}
	require.NoError(t, run(a, b))
	require.Contains(t, out.String(), "missing=2")
	require.Zero(t, dst.writes)
	opts.dryRun = false
	require.Error(t, run(a, client.ResultSet{Err: errors.New("disconnected")}))
	require.Len(t, dst.rows, 1)
	require.Equal(t, &sourceRow{
		SourceID: "a", SourceType: 3, KB: "kb", ChunkID: "chunk", KnowledgeID: "doc",
		TagID: "tag", Enabled: false, Content: "私有样本文本", Vector: []float32{0.25, -0.5},
	}, dst.rows["a"])
	require.NoError(t, run(a, b))
	require.Contains(t, out.String(), "inserted=1")
	dst.rows["b"].Content = "newer"
	require.NoError(t, run(a, b))
	require.Contains(t, out.String(), "inserted=0")
	require.Equal(t, "newer", dst.rows["b"].Content)
	opts.dryRun = true
	require.NoError(t, run(a, b))
	require.Contains(t, out.String(), "missing=0 changed=1")
}

func TestRejectMalformedBatch(t *testing.T) {
	rs := fixture("kb", "a", true)
	_, err := decodeBatch(rs, 2560)
	require.Error(t, err)
	rs.Fields = append(rs.Fields[:7], rs.Fields[8:]...)
	_, err = decodeBatch(rs, 2)
	require.ErrorContains(t, err, "is_enabled")
}

func TestVarcharPreflight(t *testing.T) {
	for _, tc := range []struct {
		field string
		limit int
	}{
		{"source_id", 64},
		{"chunk_id", 64},
		{"knowledge_id", 64},
		{"knowledge_base_id", 64},
		{"tag_id", 36},
	} {
		t.Run(tc.field, func(t *testing.T) {
			rs := fixture("kb", "a", true)
			for i, col := range rs.Fields {
				if col.Name() != tc.field {
					continue
				}
				valid := strings.Repeat("文", tc.limit)
				rs.Fields[i] = column.NewColumnVarChar(tc.field, []string{valid})
				_, err := decodeBatch(rs, 2)
				require.NoError(t, err)
				rs.Fields[i] = column.NewColumnVarChar(tc.field, []string{valid + "密"})
			}
			for _, opts := range []pgOptions{{dimension: 2, dryRun: true}, {dimension: 2, verify: true, samples: 1}} {
				it := batches{rs}
				engine := &fakeSearch{keys: []string{"a"}}
				err := transfer(context.Background(), opts, &it, &memoryStore{}, engine, engine, io.Discard)
				require.ErrorContains(t, err, tc.field)
				require.ErrorContains(t, err, "batch offset 0")
				require.NotContains(t, err.Error(), "文")
			}
		})
	}
}

type fakeSearch struct {
	calls   []types.RetrieveParams
	keys    []string
	partial error
}

func (s *fakeSearch) Retrieve(_ context.Context, p types.RetrieveParams) ([]*types.RetrieveResult, error) {
	s.calls = append(s.calls, p)
	set := &types.RetrieveResult{Error: s.partial}
	for _, key := range s.keys {
		set.Results = append(set.Results, &types.IndexWithScore{KnowledgeBaseID: p.KnowledgeBaseIDs[0], SourceID: key})
	}
	return []*types.RetrieveResult{set}, nil
}

func TestParityRejectsDuplicatesMaskingStaleRow(t *testing.T) {
	// Two different Milvus primary keys for A, but PG contains A and stale B.
	a, b := fixture("kb", "a", true), fixture("kb", "b", true)
	dst := &memoryStore{rows: map[string]*sourceRow{}}
	seed := batches{a, b}
	require.NoError(t, transfer(context.Background(), pgOptions{dimension: 2}, &seed, dst, nil, nil, io.Discard))
	duplicate := fixture("kb", "a", true)
	duplicate.Fields[0] = column.NewColumnVarChar("id", []string{"another-uuid"})
	it := batches{a, duplicate}
	engine := &fakeSearch{keys: []string{"a"}}
	var out bytes.Buffer
	opts := pgOptions{dimension: 2, verify: true, samples: 1}
	err := transfer(context.Background(), opts, &it, dst, engine, engine, &out)
	require.ErrorContains(t, err, "data mismatch")
	require.Contains(t, out.String(), `kb="kb" milvus=2 postgres=2 missing=0 changed=0 unique=1 duplicates=1`)
}

func TestWriteRejectsDuplicateBeforeBatch(t *testing.T) {
	pair := func(first, second client.ResultSet) client.ResultSet {
		t.Helper()
		for i, col := range first.Fields {
			v, err := second.Fields[i].Get(0)
			require.NoError(t, err)
			require.NoError(t, col.AppendValue(v))
		}
		first.ResultCount++
		return first
	}
	duplicate := fixture("other", "a", false)
	duplicate.Fields[0] = column.NewColumnVarChar("id", []string{"another-uuid"})
	for _, tc := range []struct {
		name   string
		it     batches
		writes int
	}{
		{"same batch", batches{pair(fixture("kb", "a", true), duplicate)}, 0},
		{"later batch", batches{fixture("kb", "a", true), pair(fixture("kb", "b", true), duplicate)}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := &memoryStore{rows: map[string]*sourceRow{}}
			err := transfer(context.Background(), pgOptions{dimension: 2}, &tc.it, dst, nil, nil, io.Discard)
			require.ErrorContains(t, err, "duplicate source key")
			require.ErrorContains(t, err, "deduplicate")
			require.ErrorContains(t, err, "inspect target rows")
			require.Equal(t, tc.writes, dst.writes)
			require.Len(t, dst.rows, tc.writes)
			require.NotContains(t, dst.rows, "b")
		})
	}
}

func TestGlobalSourceKeysIncludeTypeAndSpanKBs(t *testing.T) {
	other := fixture("x", "a", true)
	other.Fields[2] = column.NewColumnInt64("source_type", []int64{4})
	it := batches{fixture("x", "a", true), other, fixture("y", "a", true)}
	var out bytes.Buffer
	err := transfer(context.Background(), pgOptions{dimension: 2, dryRun: true}, &it, &memoryStore{}, nil, nil, &out)
	require.NoError(t, err)
	require.Contains(t, out.String(), "scanned=3 inserted=0 unique=2 duplicates=1")
	require.Contains(t, out.String(), `kb="x" milvus=2 postgres=0 missing=2 changed=0 unique=2 duplicates=0`)
	require.Contains(t, out.String(), `kb="y" milvus=1 postgres=0 missing=1 changed=0 unique=1 duplicates=0`)
}

func TestReportWriteFailure(t *testing.T) {
	reader, writer := io.Pipe()
	require.NoError(t, reader.Close())
	defer func() { _ = writer.Close() }()
	it := batches{fixture("x", "a", true)}
	err := transfer(context.Background(), pgOptions{dimension: 2, dryRun: true}, &it, &memoryStore{}, nil, nil, writer)
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

func TestParityUsesBothEnginesAndRejectsIncompleteEvidence(t *testing.T) {
	opts := pgOptions{dimension: 2, verify: true, samples: 1}
	src := &fakeSearch{keys: []string{"a", "b", "b"}}
	pg := &fakeSearch{keys: []string{"b", "c"}}
	dst := &memoryStore{rows: map[string]*sourceRow{}}
	var out bytes.Buffer
	run := func() error {
		out.Reset()
		it := batches{fixture("x", "a", true), fixture("y", "b", true), fixture("y", "c", false)}
		return transfer(context.Background(), opts, &it, dst, src, pg, &out)
	}
	require.Error(t, run())
	require.Contains(t, out.String(), `kb="y" milvus=2 postgres=0 missing=2`)
	require.Zero(t, dst.writes)
	opts.verify = false
	require.NoError(t, run())
	opts.verify = true
	src.calls = nil
	pg.calls = nil
	require.NoError(t, run())
	require.Equal(t, 3, dst.writes)
	require.Equal(t, src.calls, pg.calls)
	require.Len(t, src.calls, 4)
	require.Equal(t, 10, src.calls[0].TopK)
	require.Equal(t, []float32{0.25, -0.5}, src.calls[0].Embedding)
	require.Equal(t, "私有样本文本", src.calls[1].Query)
	require.Contains(t, out.String(), `kb="x" mode=vector samples=1 overlap@10=0.5000`)
	require.Contains(t, out.String(), `kb="y" mode=keywords samples=1 overlap@10=0.5000`)
	require.Contains(t, out.String(), "postgres_mean_ms=")
	require.NotContains(t, out.String(), "私有")
	dst.rows["a"].Enabled = false
	require.Error(t, run())
	require.Contains(t, out.String(), "changed=1")
	dst.rows["a"].Enabled = true
	pg.partial = errors.New("partial")
	require.Error(t, run())
	require.Contains(t, out.String(), "partial retrieval")
	pg.partial = nil
	dst.rows["extra"] = &sourceRow{KB: "z"}
	require.Error(t, run())
	require.Contains(t, out.String(), `kb="z" milvus=0 postgres=1`)
}

func TestHasPGOnlyFlagRequiresPGMode(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want bool
	}{
		{"none", nil, false},
		{"dimension", []string{"--dimension=1024"}, true},
		{"samples", []string{"--samples=5"}, true},
		{"dry-run", []string{"--dry-run"}, true},
		{"legacy batch only", []string{"--batch-size=32"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fs := flag.NewFlagSet("milvus-migrate", flag.ContinueOnError)
			fs.Int("dimension", 2560, "")
			fs.Int("samples", 10, "")
			fs.Bool("dry-run", false, "")
			fs.Int("batch-size", 64, "")
			require.NoError(t, fs.Parse(tc.args))
			require.Equal(t, tc.want, hasPGOnlyFlag(fs))
		})
	}
}
