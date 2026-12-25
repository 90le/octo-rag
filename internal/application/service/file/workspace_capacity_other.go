//go:build !linux && !darwin && !freebsd && !windows

package file

import (
	"context"
	"errors"
)

func (s *localFileService) WorkspaceFreeBytes(context.Context) (int64, error) {
	return 0, errors.New("workspace storage capacity unavailable")
}

func (s *resourceCatalogFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	return 0, errors.New("workspace storage capacity unavailable")
}
