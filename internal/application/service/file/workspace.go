package file

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/google/uuid"
)

// Private workspace writes need an exclusive, pre-journaled object key.
// Providers without this guarantee cannot use the generic exports uploader.
type workspaceDriver interface {
	SupportsWorkspaceObjects() bool
	WorkspaceStoreKey(bool) string
	WorkspaceBackendID() string
	WorkspaceObjectPath(uint64, string) string
	CreateWorkspaceObject(context.Context, uint64, string, string) (io.WriteCloser, error)
	RemoveWorkspaceObject(context.Context, uint64, string, string) error
}

const workspaceVolumeMarker = ".octo-workspace-volume"

// Only an admitted new writer can initialize a private volume. Never repair,
// replace or create a marker during cleanup. Pin the open root for every I/O.
func workspaceVolume(root *os.Root, initialize bool) string {
	info, err := root.Lstat(workspaceVolumeMarker)
	if errors.Is(err, os.ErrNotExist) && initialize {
		f, createErr := root.OpenFile(workspaceVolumeMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if createErr == nil {
			_, writeErr := f.WriteString(uuid.NewString())
			syncErr := f.Sync()
			closeErr := f.Close()
			if writeErr != nil || syncErr != nil || closeErr != nil {
				return ""
			}
		} else if !errors.Is(createErr, os.ErrExist) {
			return ""
		}
		info, err = root.Lstat(workspaceVolumeMarker)
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != 36 || runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		return ""
	}
	f, err := root.Open(workspaceVolumeMarker)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return ""
	}
	id, err := io.ReadAll(io.LimitReader(f, 37))
	if err != nil || !workspaceKey(string(id)) {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(append([]byte("local-volume:"), id...)))
}

func (s *localFileService) WorkspaceStoreKey(initialize bool) string {
	root, err := os.OpenRoot(s.baseDir)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	return workspaceVolume(root, initialize)
}

func (s *localFileService) SupportsWorkspaceObjects() bool { return true }
func (s *localFileService) WorkspaceBackendID() string     { return "" }

func (s *localFileService) WorkspaceObjectPath(tenant uint64, key string) string {
	if tenant == 0 || !workspaceKey(key) {
		return ""
	}
	return fmt.Sprintf("local://%d/workspace/%s", tenant, key)
}

func (s *backendScopedFileService) validWorkspaceLocal() (*localFileService, bool) {
	if s == nil || s.backendID == "" || strings.ContainsAny(s.backendID, ":/\\\x00") ||
		s.backendID == "." || s.backendID == ".." || strings.TrimSpace(s.backendID) != s.backendID {
		return nil, false
	}
	local, ok := s.inner.(*localFileService)
	return local, ok && local != nil
}

func (s *backendScopedFileService) SupportsWorkspaceObjects() bool {
	_, ok := s.validWorkspaceLocal()
	return ok
}

func (s *backendScopedFileService) WorkspaceBackendID() string {
	if _, ok := s.validWorkspaceLocal(); ok {
		return s.backendID
	}
	return ""
}

func (s *backendScopedFileService) WorkspaceStoreKey(initialize bool) string {
	local, ok := s.validWorkspaceLocal()
	if !ok {
		return ""
	}
	innerKey := local.WorkspaceStoreKey(initialize)
	if innerKey == "" {
		return ""
	}
	return s.deriveStoreKey(innerKey)
}

func (s *backendScopedFileService) deriveStoreKey(innerKey string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte("backend-local-volume:"+s.backendID+"\x00"+innerKey)))
}

func (s *backendScopedFileService) WorkspaceObjectPath(tenant uint64, key string) string {
	local, ok := s.validWorkspaceLocal()
	if !ok {
		return ""
	}
	innerPath := local.WorkspaceObjectPath(tenant, key)
	if innerPath == "" {
		return ""
	}
	return s.wrap(innerPath)
}

func (s *backendScopedFileService) CreateWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) (io.WriteCloser, error) {
	local, ok := s.validWorkspaceLocal()
	if !ok || volume == "" {
		return nil, os.ErrInvalid
	}
	innerVolume := local.WorkspaceStoreKey(false)
	if innerVolume == "" || s.deriveStoreKey(innerVolume) != volume {
		return nil, os.ErrInvalid
	}
	return local.CreateWorkspaceObject(ctx, tenant, innerVolume, key)
}

func (s *backendScopedFileService) RemoveWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) error {
	local, ok := s.validWorkspaceLocal()
	if !ok || volume == "" {
		return os.ErrInvalid
	}
	innerVolume := local.WorkspaceStoreKey(false)
	if innerVolume == "" || s.deriveStoreKey(innerVolume) != volume {
		return os.ErrInvalid
	}
	return local.RemoveWorkspaceObject(ctx, tenant, innerVolume, key)
}

func (s *resourceCatalogFileService) SupportsWorkspaceObjects() bool {
	driver, ok := s.inner.(workspaceDriver)
	return ok && driver.SupportsWorkspaceObjects()
}

func (s *resourceCatalogFileService) WorkspaceStoreKey(initialize bool) string {
	if driver, ok := s.inner.(workspaceDriver); ok && driver.SupportsWorkspaceObjects() {
		return driver.WorkspaceStoreKey(initialize)
	}
	return ""
}

func (s *resourceCatalogFileService) WorkspaceBackendID() string {
	if driver, ok := s.inner.(workspaceDriver); ok && driver.SupportsWorkspaceObjects() {
		return driver.WorkspaceBackendID()
	}
	return ""
}

func (s *resourceCatalogFileService) WorkspaceObjectPath(tenant uint64, key string) string {
	if driver, ok := s.inner.(workspaceDriver); ok && driver.SupportsWorkspaceObjects() {
		return driver.WorkspaceObjectPath(tenant, key)
	}
	return ""
}

func (s *resourceCatalogFileService) CreateWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) (io.WriteCloser, error) {
	driver, ok := s.inner.(workspaceDriver)
	if !ok || !driver.SupportsWorkspaceObjects() {
		return nil, os.ErrInvalid
	}
	return driver.CreateWorkspaceObject(ctx, tenant, volume, key)
}

func (s *resourceCatalogFileService) RemoveWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) error {
	driver, ok := s.inner.(workspaceDriver)
	if !ok || !driver.SupportsWorkspaceObjects() {
		return os.ErrInvalid
	}
	return driver.RemoveWorkspaceObject(ctx, tenant, volume, key)
}

func workspaceKey(key string) bool {
	id, err := uuid.Parse(key)
	return err == nil && id != uuid.Nil && id.String() == key
}

func (s *localFileService) workspaceRoot(ctx context.Context, tenant uint64, volume string, create bool) (*os.Root, error) {
	if ctx.Err() != nil || tenant == 0 {
		return nil, os.ErrInvalid
	}
	root, err := os.OpenRoot(s.baseDir)
	if err != nil {
		return nil, os.ErrInvalid
	}
	if volume != "" && workspaceVolume(root, false) != volume {
		_ = root.Close()
		return nil, os.ErrInvalid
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

func (s *localFileService) CreateWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) (io.WriteCloser, error) {
	if volume == "" || !workspaceKey(key) {
		return nil, os.ErrInvalid
	}
	root, err := s.workspaceRoot(ctx, tenant, volume, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return root.OpenFile(key, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func (s *localFileService) RemoveWorkspaceObject(ctx context.Context, tenant uint64, volume, key string) error {
	if volume == "" || !workspaceKey(key) {
		return os.ErrInvalid
	}
	root, err := s.workspaceRoot(ctx, tenant, volume, false)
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
	if !strings.HasPrefix(raw, localScheme) {
		return nil, os.ErrInvalid
	}
	parts := strings.Split(strings.TrimPrefix(raw, localScheme), "/")
	if len(parts) != 3 || parts[1] != "workspace" || filepath.Base(parts[2]) != parts[2] {
		return nil, os.ErrInvalid
	}
	var tenant uint64
	if _, err := fmt.Sscan(parts[0], &tenant); err != nil || fmt.Sprint(tenant) != parts[0] {
		return nil, os.ErrInvalid
	}
	// Older catalog names are not UUIDs. Only the directory is opened here.
	root, err := s.workspaceRoot(ctx, tenant, "", false)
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
