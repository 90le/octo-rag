//go:build !linux

package types

import (
	"context"
	"os"
)

func reserveOriginal(ctx context.Context, f *os.File, size int64) error {
	return reserveOriginalPortable(ctx, f, size)
}
