package types

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
)

// KnowledgeDistributionFingerprint pins publication decisions separately
// from the content fingerprint used by the approval record itself.
func KnowledgeDistributionFingerprint(k *Knowledge) string {
	base := KnowledgeFingerprint(k)
	if k.OctoLifecycle == nil {
		return base
	}
	var life KnowledgeLifecycle
	if json.Unmarshal([]byte(*k.OctoLifecycle), &life) != nil {
		return ""
	}
	raw, _ := json.Marshal([]any{base, life})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// KnowledgeOriginalRef is a server-side content identity, not a bearer grant.
// Persist the immutable provenance only; resolving it always requires a live turn.
type KnowledgeOriginalRef struct {
	TenantID        uint64
	KnowledgeBaseID string
	KnowledgeID     string
	ResourceID      string
	PolicyRevision  string
	SourceRevision  string
	SourceSHA256    string
	SHA256          string
	Size            int64
	Name            string
	Kind            string
	Version         string
	ImageIndex      int
}

// KnowledgeOriginalReader is bound by the channel to a trusted, current turn.
// It must check policy before reading bytes and again before returning success.
type KnowledgeOriginalReader interface {
	CanShowCandidates() bool
	Revalidate(context.Context) error
	Read(context.Context, *Knowledge, int, io.Writer) (KnowledgeOriginalRef, error)
}

type (
	originalCatalogKey struct{}
	originalEntry      struct {
		ref     KnowledgeOriginalRef
		recheck func(context.Context) (*Knowledge, error)
		// Compatibility with staging and batch consumers that still compare a timestamp.
		expires time.Time
	}
)

// KnowledgeOriginalCatalog holds opaque selections for a single turn.
type KnowledgeOriginalCatalog struct {
	mu      sync.Mutex
	reader  KnowledgeOriginalReader
	entries map[string]originalEntry
	inputs  map[string]KnowledgeOriginalRef
	batches map[string]OriginalBatch
}

// WithKnowledgeOriginals binds an original-reader capability to one channel turn.
func WithKnowledgeOriginals(ctx context.Context, r KnowledgeOriginalReader) context.Context {
	return context.WithValue(ctx, originalCatalogKey{}, &KnowledgeOriginalCatalog{reader: r, entries: make(map[string]originalEntry)})
}

// OriginalCatalog requires a live IM release. Text-only workers have no catalog.
func OriginalCatalog(ctx context.Context) *KnowledgeOriginalCatalog {
	rev, ok := IMOriginalsFromContext(ctx)
	if !ok || rev == "" {
		return nil
	}
	c, _ := ctx.Value(originalCatalogKey{}).(*KnowledgeOriginalCatalog)
	return c
}

// ErrOriginalNotReleased means a release snapshot explicitly has no
// distributable original. I/O and authorization errors must not use it.
var ErrOriginalNotReleased = errors.New("no approved original in release")

// ErrOriginalVersionChanged means the selected document changed during this turn.
// Discard any staged bytes and select the document again before delivery.
var ErrOriginalVersionChanged = errors.New("knowledge original version changed during turn")

var errOriginalUnavailable = errors.New("knowledge original unavailable")

// Preserve errors.Is for authorization failures without exposing storage errors.
type originalFailure struct{ cause error }

// Error keeps source details out of delivery errors.
func (originalFailure) Error() string { return errOriginalUnavailable.Error() }

// Unwrap preserves the underlying failure for scope and receipt checks.
func (e originalFailure) Unwrap() error { return e.cause }

// Is retains the existing unavailable classification.
func (originalFailure) Is(target error) bool { return target == errOriginalUnavailable }

// CanShowCandidates checks the server-bound recipient intent, never a model flag.
func (c *KnowledgeOriginalCatalog) CanShowCandidates() bool {
	return c != nil && c.reader != nil && c.reader.CanShowCandidates()
}

// Check authorizes listing metadata, including ambiguity candidates.
func (c *KnowledgeOriginalCatalog) Check(ctx context.Context) error {
	if c == nil || c != OriginalCatalog(ctx) || ctx.Err() != nil || c.reader == nil {
		return errOriginalUnavailable
	}
	return c.reader.Revalidate(ctx)
}

// Select mints a handle only after verifying the selected bytes. recheck
// resolves the same authorized document from the turn's exact mention scope.
func (c *KnowledgeOriginalCatalog) Select(ctx context.Context, imageIndex int, recheck func(context.Context) (*Knowledge, error)) (string, KnowledgeOriginalRef, error) {
	if c.Check(ctx) != nil || recheck == nil {
		return "", KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	k, err := recheck(ctx)
	if err != nil || k == nil || !IMOriginalScopeAllows(ctx, k.KnowledgeBaseID) {
		return "", KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	ref, err := c.reader.Read(ctx, k, imageIndex, io.Discard)
	if errors.Is(err, ErrOriginalNotReleased) {
		return "", KnowledgeOriginalRef{}, ErrOriginalNotReleased
	}
	if err != nil || ref.SHA256 == "" || ref.KnowledgeID != k.ID || ref.KnowledgeBaseID != k.KnowledgeBaseID || ref.TenantID != k.TenantID {
		return "", KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	handle := "original://" + uuid.NewString()
	c.entries[handle] = originalEntry{ref: ref, recheck: recheck, expires: time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)}
	return handle, ref, nil
}

// SelectedOriginal returns the frozen metadata for sizing a bounded staging
// destination. It does not authorize delivery; callers must resolve again.
func SelectedOriginal(ctx context.Context, handle string) (KnowledgeOriginalRef, error) {
	c := OriginalCatalog(ctx)
	if c.Check(ctx) != nil {
		return KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[handle]
	if !ok || !IMOriginalScopeAllows(ctx, e.ref.KnowledgeBaseID) {
		return KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	return e.ref, nil
}

// OriginalBatchForDelivery retrieves a frozen batch for the lifetime of its
// issuing turn. Unlike the legacy timed lookup, it checks every handle against
// the turn catalog. Each file still requires ResolveKnowledgeOriginal.
func OriginalBatchForDelivery(ctx context.Context, handle string) (OriginalBatch, bool) {
	c := OriginalCatalog(ctx)
	if c == nil {
		return OriginalBatch{}, false
	}
	c.mu.Lock()
	b, ok := c.batches[handle]
	c.mu.Unlock()
	if !ok || !IMOriginalScopeAllows(ctx, b.KnowledgeBaseID) || c.Check(ctx) != nil {
		return OriginalBatch{}, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range b.Entries {
		entry, found := c.entries[item.Handle]
		if !found || entry.ref != item.Ref || entry.ref.KnowledgeBaseID != b.KnowledgeBaseID {
			return OriginalBatch{}, false
		}
	}
	b.Entries = slices.Clone(b.Entries)
	b.Omitted = slices.Clone(b.Omitted)
	return b, true
}

// ResolveKnowledgeOriginal verifies the exact selected object, never the latest
// replacement. The writer MUST be a staging destination, discarded on error.
func ResolveKnowledgeOriginal(ctx context.Context, handle string, stage io.Writer) (KnowledgeOriginalRef, error) {
	c := OriginalCatalog(ctx)
	if err := c.Check(ctx); err != nil {
		return KnowledgeOriginalRef{}, originalFailure{err}
	}
	if stage == nil {
		return KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	c.mu.Lock()
	entry, found := c.entries[handle]
	c.mu.Unlock()
	if !found || !IMOriginalScopeAllows(ctx, entry.ref.KnowledgeBaseID) {
		return KnowledgeOriginalRef{}, errOriginalUnavailable
	}
	k, err := entry.recheck(ctx)
	if err != nil || k == nil || !IMOriginalScopeAllows(ctx, k.KnowledgeBaseID) {
		return KnowledgeOriginalRef{}, originalFailure{err}
	}
	ref, err := c.reader.Read(ctx, k, entry.ref.ImageIndex, stage)
	if err != nil {
		return KnowledgeOriginalRef{}, originalFailure{err}
	}
	if ref != entry.ref {
		return KnowledgeOriginalRef{}, ErrOriginalVersionChanged
	}
	return ref, nil
}
