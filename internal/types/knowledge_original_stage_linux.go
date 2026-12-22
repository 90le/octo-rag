package types

import (
	"context"
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func reserveOriginal(ctx context.Context, f *os.File, size int64) error {
	err := unix.Fallocate(int(f.Fd()), 0, 0, size)
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
		return reserveOriginalPortable(ctx, f, size)
	}
	return err
}
