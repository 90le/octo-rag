package types

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"time"
)

// ErrOriginalCapacity indicates that a verified working copy cannot fit.
var ErrOriginalCapacity = errors.New("insufficient temporary storage for knowledge original")

// StageKnowledgeOriginal creates a private random-access copy for an authorized
// turn. Always defer the returned cleanup on success. Never expose its pathname.
func StageKnowledgeOriginal(ctx context.Context, handle string, maxBytes int64) (*os.File, KnowledgeOriginalRef, func(), error) {
	c := OriginalCatalog(ctx)
	if c.Check(ctx) != nil {
		return nil, KnowledgeOriginalRef{}, nil, errOriginalUnavailable
	}
	c.mu.Lock()
	e, ok := c.entries[handle]
	c.mu.Unlock()
	if !ok || !time.Now().Before(e.expires) {
		return nil, KnowledgeOriginalRef{}, nil, errOriginalUnavailable
	}
	f, done, err := StageVerifiedOriginal(ctx, e.ref, maxBytes, func(w io.Writer) error {
		_, err := ResolveKnowledgeOriginal(ctx, handle, w)
		return err
	})
	if err != nil {
		return nil, KnowledgeOriginalRef{}, nil, err
	}
	return f, e.ref, done, nil
}

type originalStageWriter struct {
	ctx  context.Context
	w    io.Writer
	left int64
}

func (w *originalStageWriter) Write(b []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(b)) > w.left {
		return 0, errOriginalUnavailable
	}
	n, err := w.w.Write(b)
	w.left -= int64(n)
	return n, err
}

// StageVerifiedOriginal reserves storage before reading and never returns
// unverified bytes. The caller is responsible for live authorization.
func StageVerifiedOriginal(ctx context.Context, ref KnowledgeOriginalRef, maxBytes int64, read func(io.Writer) error) (*os.File, func(), error) {
	if ctx.Err() != nil || ref.Size <= 0 || ref.SHA256 == "" || read == nil {
		return nil, nil, errOriginalUnavailable
	}
	if ref.Size > maxBytes {
		return nil, nil, ErrOriginalCapacity
	}
	f, err := os.CreateTemp("", "octo-pickup-*")
	if err != nil {
		return nil, nil, ErrOriginalCapacity
	}
	done := func() { _ = f.Close(); _ = os.Remove(f.Name()) }
	success := false
	defer func() {
		if !success {
			done()
		}
	}()
	if err := reserveOriginal(ctx, f, ref.Size); err != nil {
		return nil, nil, ErrOriginalCapacity
	}
	hash := sha256.New()
	w := &originalStageWriter{ctx: ctx, w: io.MultiWriter(f, hash), left: ref.Size}
	if err := read(w); err != nil {
		return nil, nil, err
	}
	if w.left != 0 || hex.EncodeToString(hash.Sum(nil)) != ref.SHA256 || ctx.Err() != nil {
		return nil, nil, errOriginalUnavailable
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return nil, nil, ErrOriginalCapacity
	}
	success = true
	return f, done, nil
}

func reserveOriginalPortable(ctx context.Context, f *os.File, size int64) error {
	buf := make([]byte, 64<<10)
	for size > 0 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n, err := f.Write(buf[:min(int64(len(buf)), size)])
		if err != nil {
			return err
		}
		size -= int64(n)
	}
	_, err := f.Seek(0, io.SeekStart)
	return err
}
