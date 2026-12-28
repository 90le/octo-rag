package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	client "github.com/milvus-io/milvus/client/v2/milvusclient"
)

type destination interface {
	batch(context.Context, []*sourceRow, bool) (int64, []difference, error)
	counts(context.Context, int) (map[string]int64, error)
}

type retriever interface {
	Retrieve(context.Context, types.RetrieveParams) ([]*types.RetrieveResult, error)
}

type kbReport struct {
	total, missing, changed int64
	seen                    map[sourceKey]struct{}
	eligible                int
	samples                 []*sourceRow
}

// Reservoir sampling avoids concentrating all queries in the first document.
// Retain only a short keyword query and an independent copy of its vector.
func (r *kbReport) sample(row *sourceRow, n int, rng *rand.Rand) {
	if !row.Enabled || strings.TrimSpace(row.Content) == "" {
		return
	}
	r.eligible++
	slot := len(r.samples)
	if slot == n {
		slot = rng.IntN(r.eligible)
		if slot >= n {
			return
		}
	}
	text := []rune(strings.TrimSpace(row.Content))
	query := &sourceRow{Content: string(text[:min(32, len(text))]), Vector: slices.Clone(row.Vector)}
	if slot == len(r.samples) {
		r.samples = append(r.samples, query)
	} else {
		r.samples[slot] = query
	}
}

func transfer(ctx context.Context, opts pgOptions, it client.QueryIterator, dst destination,
	milvus, pg retriever, out io.Writer,
) error {
	reports := make(map[string]*kbReport)
	report := func(kb string) *kbReport {
		if reports[kb] == nil {
			reports[kb] = &kbReport{seen: make(map[sourceKey]struct{})}
		}
		return reports[kb]
	}
	write := !opts.dryRun && !opts.verify
	// PostgreSQL enforces uniqueness across KBs, not just within one KB.
	seen := make(map[sourceKey]struct{})
	rng := rand.New(rand.NewPCG(1, 2))
	var scanned, inserted int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		rs, err := it.Next(ctx)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || rs.Err != nil {
			return fmt.Errorf("milvus scan failed after %d rows", scanned)
		}
		if rs.ResultCount == 0 {
			break
		}
		rows, err := decodeBatch(rs, opts.dimension)
		if err != nil {
			return fmt.Errorf("after %d rows: %w", scanned, err)
		}
		// Check the entire batch before writing. Milvus UUID order must
		// never decide which duplicate source key is retained.
		for offset, row := range rows {
			key := sourceKey{row.SourceID, row.SourceType}
			if _, exists := seen[key]; write && exists {
				return fmt.Errorf("duplicate source key in Milvus at batch offset %d after %d rows (%d inserted), "+
					"batch not written: deduplicate the source and inspect target rows before retrying", offset, scanned, inserted)
			}
			seen[key] = struct{}{}
			r := report(row.KB)
			r.total++
			if _, exists := r.seen[key]; exists {
				continue
			}
			r.seen[key] = struct{}{}
			if opts.verify {
				r.sample(row, opts.samples, rng)
			}
		}
		added, diff, err := dst.batch(ctx, rows, write)
		if err != nil {
			return fmt.Errorf("postgres batch failed after %d rows (%d inserted), check schema and input", scanned, inserted)
		}
		inserted += added
		scanned += int64(len(rows))
		for _, d := range diff {
			r := report(d.KB)
			r.missing += d.Missing
			r.changed += d.Changed
		}
	}
	counts, err := dst.counts(ctx, opts.dimension)
	if err != nil {
		return errors.New("postgres count failed")
	}
	for kb := range counts {
		report(kb)
	}
	unique := int64(len(seen))
	if _, err := fmt.Fprintf(out, "dimension=%d write=%t scanned=%d inserted=%d unique=%d duplicates=%d\n",
		opts.dimension, write, scanned, inserted, unique, scanned-unique); err != nil {
		return err
	}
	failed := scanned != unique
	for _, kb := range slices.Sorted(maps.Keys(reports)) {
		r := reports[kb]
		unique := int64(len(r.seen))
		duplicates := r.total - unique
		diff := ""
		if !write {
			diff = fmt.Sprintf(" missing=%d changed=%d", r.missing, r.changed)
		}
		if _, err := fmt.Fprintf(out, "kb=%q milvus=%d postgres=%d%s unique=%d duplicates=%d\n",
			kb, r.total, counts[kb], diff, unique, duplicates); err != nil {
			return err
		}
		if !opts.verify {
			continue
		}
		if duplicates != 0 || unique != counts[kb] || r.missing != 0 || r.changed != 0 {
			failed = true
		}
		if len(r.samples) == 0 {
			if _, err := fmt.Fprintf(out, "kb=%q samples=0 overlap=unavailable\n", kb); err != nil {
				return err
			}
			failed = true
			continue
		}
		for _, kind := range []types.RetrieverType{types.VectorRetrieverType, types.KeywordsRetrieverType} {
			if err := compare(ctx, out, kb, kind, r.samples, milvus, pg); err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if _, writeErr := fmt.Fprintf(out, "kb=%q mode=%s error=%q\n", kb, kind, err); writeErr != nil {
					return writeErr
				}
				failed = true
			}
		}
	}
	if opts.verify && (scanned == 0 || failed) {
		return errors.New("incomplete parity evidence or data mismatch")
	}
	return nil
}

type sourceKey struct {
	id   string
	kind int64
}

func search(ctx context.Context, engine retriever, params types.RetrieveParams) (map[sourceKey]bool, time.Duration, error) {
	start := time.Now()
	sets, err := engine.Retrieve(ctx, params)
	elapsed := time.Since(start)
	if err != nil {
		return nil, elapsed, errors.New("retrieval failed")
	}
	keys := make(map[sourceKey]bool)
	for _, set := range sets {
		if set == nil || set.Error != nil {
			return nil, elapsed, errors.New("partial retrieval")
		}
		for _, hit := range set.Results {
			if hit == nil || hit.KnowledgeBaseID != params.KnowledgeBaseIDs[0] || hit.SourceID == "" {
				return nil, elapsed, errors.New("unexpected KB or missing source key")
			}
			keys[sourceKey{hit.SourceID, int64(hit.SourceType)}] = true
		}
	}
	return keys, elapsed, nil
}

func compare(ctx context.Context, out io.Writer, kb string, kind types.RetrieverType, samples []*sourceRow, milvus, pg retriever) error {
	var overlap float64
	var mvTime, pgTime time.Duration
	for _, sample := range samples {
		params := types.RetrieveParams{KnowledgeBaseIDs: []string{kb}, RetrieverType: kind, TopK: 10}
		if kind == types.VectorRetrieverType {
			params.Embedding = sample.Vector
			params.Threshold = -1 // include the full cosine range
		} else {
			params.Query = sample.Content
		}
		a, t, err := search(ctx, milvus, params)
		if err != nil {
			return fmt.Errorf("milvus: %w", err)
		}
		mvTime += t
		b, t, err := search(ctx, pg, params)
		if err != nil {
			return fmt.Errorf("postgres: %w", err)
		}
		pgTime += t
		if len(a) == 0 && len(b) == 0 {
			return errors.New("both Top-10 sets empty")
		}
		common := 0
		for key := range a {
			if b[key] {
				common++
			}
		}
		overlap += float64(common) / float64(max(len(a), len(b)))
	}
	n := float64(len(samples))
	_, err := fmt.Fprintf(out, "kb=%q mode=%s samples=%d overlap@10=%.4f milvus_mean_ms=%.3f postgres_mean_ms=%.3f\n",
		kb, kind, len(samples), overlap/n, float64(mvTime)/n/1e6, float64(pgTime)/n/1e6)
	return err
}
