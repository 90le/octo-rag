package types

import (
	"context"
	"slices"
	"time"

	"github.com/google/uuid"
)

// OriginalBatchEntry carries a turn-local reference. Never persist its handle.
type OriginalBatchEntry struct {
	Folder, Handle string
	Ref            KnowledgeOriginalRef
}

// OriginalBatch is a server-bound selection, never decoded from model arguments.
type OriginalBatch struct {
	KnowledgeBaseID, Folder string
	Entries                 []OriginalBatchEntry
	Omitted                 []string
	expires                 time.Time
}

// SelectBatch accepts only single original handles already checked in this turn.
func (c *KnowledgeOriginalCatalog) SelectBatch(ctx context.Context, b OriginalBatch) (string, error) {
	if c.Check(ctx) != nil || b.Folder == "" || b.KnowledgeBaseID == "" || !IMOriginalScopeAllows(ctx, b.KnowledgeBaseID) || len(b.Entries) == 0 {
		return "", errOriginalUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	b.expires = time.Now().Add(2 * time.Minute)
	for _, x := range b.Entries {
		e, ok := c.entries[x.Handle]
		if !ok || e.ref != x.Ref || e.ref.Kind != "original" || e.ref.KnowledgeBaseID != b.KnowledgeBaseID {
			return "", errOriginalUnavailable
		}
		if e.expires.Before(b.expires) {
			b.expires = e.expires
		}
	}
	if !time.Now().Before(b.expires) {
		return "", errOriginalUnavailable
	}
	h := "original://" + uuid.NewString()
	if c.batches == nil {
		c.batches = map[string]OriginalBatch{}
	}
	b.Entries = slices.Clone(b.Entries)
	b.Omitted = slices.Clone(b.Omitted)
	c.batches[h] = b
	return h, nil
}

// SelectedBatch retrieves only a live selection in the same authorization context.
func SelectedBatch(ctx context.Context, h string) (OriginalBatch, bool) {
	c := OriginalCatalog(ctx)
	if c == nil {
		return OriginalBatch{}, false
	}
	c.mu.Lock()
	b, ok := c.batches[h]
	c.mu.Unlock()
	if !ok || !IMOriginalScopeAllows(ctx, b.KnowledgeBaseID) || !time.Now().Before(b.expires) || c.Check(ctx) != nil {
		return OriginalBatch{}, false
	}
	b.Entries = slices.Clone(b.Entries)
	b.Omitted = slices.Clone(b.Omitted)
	return b, true
}
