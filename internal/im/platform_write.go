package im

import (
	"context"
	"errors"
)

// CheckPlatformWrite revalidates stopping and source evidence immediately
// before an adapter performs a platform write. Adapters call this at every
// real transport boundary because a caller-level check cannot cover token
// acquisition, chunking, uploads, or retries performed inside an adapter.
func CheckPlatformWrite(ctx context.Context) error {
	return authorizeIMPlatformWrite(ctx)
}

// IsPlatformWriteBlocked reports whether an error is a terminal stop or
// authorization denial that must not be converted into a fallback write.
func IsPlatformWriteBlocked(err error) bool {
	return errors.Is(err, ErrScopeDenied) ||
		errors.Is(err, context.Canceled) ||
		errors.Is(err, context.DeadlineExceeded)
}
