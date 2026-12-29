//go:build linux || darwin || freebsd

package file

import (
	"context"
	"math"

	"golang.org/x/sys/unix"
)

// WorkspaceFreeBytes reports the physical space available for this local
// workspace volume. Callers still enforce their own tenant/user/session
// reservations under the catalog transaction lock.
func (s *localFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if ctx == nil || ctx.Err() != nil {
		return 0, context.Canceled
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(s.baseDir, &stat); err != nil {
		return 0, err
	}
	free := uint64(stat.Bavail) * uint64(stat.Bsize)
	if free > math.MaxInt64 {
		return math.MaxInt64, nil
	}
	return int64(free), nil
}

func (s *backendScopedFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if local, ok := s.validWorkspaceLocal(); ok {
		return local.WorkspaceFreeBytes(ctx)
	}
	return 0, unix.ENOTSUP
}

func (s *resourceCatalogFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if inner, ok := s.inner.(interface {
		WorkspaceFreeBytes(context.Context) (int64, error)
	}); ok {
		return inner.WorkspaceFreeBytes(ctx)
	}
	return 0, unix.ENOTSUP
}

func (s *localFileService) WorkspaceWritable(ctx context.Context) error {
	if ctx == nil || ctx.Err() != nil {
		return context.Canceled
	}
	return unix.Access(s.baseDir, unix.W_OK|unix.X_OK)
}

func (s *backendScopedFileService) WorkspaceWritable(ctx context.Context) error {
	if local, ok := s.validWorkspaceLocal(); ok {
		return local.WorkspaceWritable(ctx)
	}
	return unix.ENOTSUP
}

func (s *resourceCatalogFileService) WorkspaceWritable(ctx context.Context) error {
	if inner, ok := s.inner.(interface {
		WorkspaceWritable(context.Context) error
	}); ok {
		return inner.WorkspaceWritable(ctx)
	}
	return unix.ENOTSUP
}
