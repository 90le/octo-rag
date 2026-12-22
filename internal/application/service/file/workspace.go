package file

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/google/uuid"
)

// Private workspace writes need an exclusive, pre-journaled object key.
// Providers without this guarantee cannot use the generic exports uploader.
type workspaceDriver interface {
	CreateWorkspaceObject(context.Context, uint64, string) (io.WriteCloser, error)
	RemoveWorkspaceObject(context.Context, uint64, string) error
}

// WorkspaceStoreKey restricts detached cleanup to the configured storage root.
func (s *localFileService) WorkspaceStoreKey() string {
	absolute, err := filepath.Abs(s.baseDir)
	if err != nil {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte("local:"+resolved)))
}

func (s *resourceCatalogFileService) WorkspaceStoreKey() string {
	if inner, ok := s.inner.(*localFileService); ok {
		return inner.WorkspaceStoreKey()
	}
	return ""
}

func (s *localFileService) SupportsWorkspaceObjects() bool { return true }

func (s *resourceCatalogFileService) SupportsWorkspaceObjects() bool {
	_, ok := s.inner.(*localFileService)
	return ok
}

func (s *resourceCatalogFileService) CreateWorkspaceObject(ctx context.Context, tenant uint64, key string) (io.WriteCloser, error) {
	driver, ok := s.inner.(workspaceDriver)
	if !ok {
		return nil, os.ErrInvalid
	}
	return driver.CreateWorkspaceObject(ctx, tenant, key)
}

func (s *resourceCatalogFileService) RemoveWorkspaceObject(ctx context.Context, tenant uint64, key string) error {
	driver, ok := s.inner.(workspaceDriver)
	if !ok {
		return os.ErrInvalid
	}
	return driver.RemoveWorkspaceObject(ctx, tenant, key)
}

func workspaceKey(key string) bool {
	id, err := uuid.Parse(key)
	return err == nil && id != uuid.Nil && id.String() == key
}

func (s *localFileService) workspaceRoot(ctx context.Context, tenant uint64, create bool) (*os.Root, error) {
	if ctx.Err() != nil || tenant == 0 {
		return nil, os.ErrInvalid
	}
	root, err := os.OpenRoot(s.baseDir)
	if err != nil {
		return nil, err
	}
	for _, part := range []string{fmt.Sprint(tenant), "workspace"} {
		if create {
			if err = root.Mkdir(part, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				_ = root.Close()
				return nil, err
			}
		}
		info, err := root.Lstat(part)
		if err != nil || !info.IsDir() {
			_ = root.Close()
			if err != nil {
				return nil, err
			}
			return nil, os.ErrInvalid
		}
		child, err := root.OpenRoot(part)
		_ = root.Close()
		if err != nil {
			return nil, err
		}
		actual, err := child.Stat(".")
		if err != nil || !os.SameFile(info, actual) {
			_ = child.Close()
			return nil, os.ErrInvalid
		}
		root = child
	}
	return root, nil
}

func (s *localFileService) CreateWorkspaceObject(ctx context.Context, tenant uint64, key string) (io.WriteCloser, error) {
	if !workspaceKey(key) {
		return nil, os.ErrInvalid
	}
	root, err := s.workspaceRoot(ctx, tenant, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.OpenFile(key, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func (s *localFileService) RemoveWorkspaceObject(ctx context.Context, tenant uint64, key string) error {
	if !workspaceKey(key) {
		return os.ErrInvalid
	}
	root, err := s.workspaceRoot(ctx, tenant, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err = root.Remove(key); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Reject links and replacements even when a symlink target is still inside
// the configured storage root. The verified descriptor pins the opened file.
func (s *localFileService) readWorkspaceObject(ctx context.Context, raw string) (io.ReadCloser, error) {
	parts := strings.Split(strings.TrimPrefix(trimStorageScope(raw), localScheme), "/")
	if len(parts) != 3 || parts[1] != "workspace" || filepath.Base(parts[2]) != parts[2] {
		return nil, os.ErrInvalid
	}
	var tenant uint64
	if _, err := fmt.Sscan(parts[0], &tenant); err != nil || fmt.Sprint(tenant) != parts[0] {
		return nil, os.ErrInvalid
	}
	// Older catalog names are not UUIDs. Only the directory is opened here.
	root, err := s.workspaceRoot(ctx, tenant, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	before, err := root.Lstat(parts[2])
	if err != nil || !before.Mode().IsRegular() {
		return nil, os.ErrInvalid
	}
	file, err := root.Open(parts[2])
	if err != nil {
		return nil, err
	}
	actual, err := file.Stat()
	if err != nil || !os.SameFile(before, actual) {
		_ = file.Close()
		return nil, os.ErrInvalid
	}
	return file, nil
}
