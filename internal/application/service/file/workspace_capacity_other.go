//go:build !linux && !darwin && !freebsd && !windows

package file

import (
	"context"
	"errors"
)

func (s *localFileService) WorkspaceFreeBytes(context.Context) (int64, error) {
	return 0, errors.New("workspace storage capacity unavailable")
}

func (s *backendScopedFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	if local, ok := s.validWorkspaceLocal(); ok {
		return local.WorkspaceFreeBytes(ctx)
	}
	return 0, errors.New("workspace storage capacity unavailable")
}

func (s *resourceCatalogFileService) WorkspaceFreeBytes(ctx context.Context) (int64, error) {
	return 0, errors.New("workspace storage capacity unavailable")
}

func (s *localFileService) WorkspaceWritable(context.Context) error {
	return errors.New("workspace storage capacity unavailable")
}

func (s *backendScopedFileService) WorkspaceWritable(ctx context.Context) error {
	if local, ok := s.validWorkspaceLocal(); ok {
		return local.WorkspaceWritable(ctx)
	}
	return errors.New("workspace storage capacity unavailable")
}

func (s *resourceCatalogFileService) WorkspaceWritable(ctx context.Context) error {
	if inner, ok := s.inner.(interface {
		WorkspaceWritable(context.Context) error
	}); ok {
		return inner.WorkspaceWritable(ctx)
	}
	return errors.New("workspace storage capacity unavailable")
}
