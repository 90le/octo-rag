//go:build windows

package file

import (
	"context"
	"errors"
	"math"

	"golang.org/x/sys/windows"
)

// WorkspaceFreeBytes reports the physical space available for this local
// workspace volume.
func (s *localFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if ctx == nil || ctx.Err() != nil {
		return 0, context.Canceled
	}
	path, err := windows.UTF16PtrFromString(s.baseDir)
	if err != nil {
		return 0, err
	}
	var free, total, totalFree uint64
	if err := windows.GetDiskFreeSpaceEx(path, &free, &total, &totalFree); err != nil {
		return 0, err
	}
	if free > math.MaxInt64 {
		return math.MaxInt64, nil
	}
	return int64(free), nil
}

func (s *resourceCatalogFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if inner, ok := s.inner.(interface {
		WorkspaceFreeBytes(context.Context) (int64, error)
	}); ok {
		return inner.WorkspaceFreeBytes(ctx)
	}
	return 0, errors.New("workspace storage capacity unavailable")
}
