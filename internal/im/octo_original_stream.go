package im

import (
	"context"
	"io"
	"os"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Stage verifies the actual source before sending any HTTP body, even for
// Range requests. No download can splice unverified object-store bytes into
// a previous version.
func (p *OriginalPickup) Stage(ctx context.Context) (*os.File, func(), error) {
	if p == nil || p.service == nil || p.service.knowledgeService == nil || p.Check(ctx) != nil {
		return nil, nil, ErrScopeDenied
	}
	ref := p.snap.Ref
	ctx = types.WithIMKnowledgeScope(ctx, []string{ref.KnowledgeBaseID})
	ctx = types.WithIMOriginalScope(ctx, ref.PolicyRevision, []string{ref.KnowledgeBaseID})
	ctx = types.WithIMOriginalCheck(ctx, func(ctx context.Context, kb, id, resource string) (string, error) {
		if kb != ref.KnowledgeBaseID || id != ref.KnowledgeID || resource != ref.ResourceID || p.Check(ctx) != nil {
			return "", ErrScopeDenied
		}
		return ref.SHA256, nil
	})
	k, err := p.service.knowledgeService.GetKnowledgeByIDOnly(ctx, ref.KnowledgeID)
	if err != nil || k == nil {
		return nil, nil, ErrScopeDenied
	}
	return types.StageVerifiedOriginal(ctx, ref, maxPickupBytes, func(w io.Writer) error {
		gate := &pickupGuard{ctx: ctx, w: w, check: p.Check, expires: p.row.ExpiresAt}
		verified, err := p.service.integrationPort().ReadOriginal(ctx, k, 0, gate)
		if err != nil || verified != ref {
			return ErrScopeDenied
		}
		return nil
	})
}

type pickupGuard struct {
	ctx           context.Context
	w             io.Writer
	check         func(context.Context) error
	next, expires time.Time
	remaining     int64
}

func (g *pickupGuard) Write(b []byte) (int, error) {
	if g.ctx.Err() != nil || !time.Now().Before(g.expires) {
		return 0, ErrScopeDenied
	}
	if g.remaining <= 0 || time.Now().After(g.next) {
		if g.check(g.ctx) != nil {
			return 0, ErrScopeDenied
		}
		g.next = time.Now().Add(2 * time.Second)
		g.remaining = 8 << 20
	}
	n, err := g.w.Write(b)
	g.remaining -= int64(n)
	return n, err
}

// Stream sends one range from a staged copy with a bounded working set and
// periodic membership checks. An authorization failure truncates the response.
func (p *OriginalPickup) Stream(ctx context.Context, w io.Writer, f *os.File, start, end int64) error {
	if p == nil || p.service == nil || p.service.db == nil || f == nil || start < 0 || start >= end || end > p.Size {
		return ErrScopeDenied
	}
	gate := &pickupGuard{ctx: ctx, w: w, check: p.Check, expires: p.row.ExpiresAt}
	n, err := io.CopyBuffer(gate, io.NewSectionReader(f, start, end-start), make([]byte, 64<<10))
	if n > 0 {
		if recordErr := p.record(ctx, start, start+n); recordErr != nil {
			return recordErr
		}
	}
	if err != nil || n != end-start {
		return ErrScopeDenied
	}
	return nil
}
