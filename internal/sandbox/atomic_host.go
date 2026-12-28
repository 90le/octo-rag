package sandbox

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// HostFileStore adds conditional replacement to a Lite adapter. The adapter's
// PathGuard must authorize both reading and replacing this exact file and
// open its parent directory. Never interpret a model path as an OS path.
type HostFileStore struct {
	SessionFileStore
	SessionWorkspaceLayoutProvider
	OpenForReplacement func(context.Context, string, string) (dir *os.Root, base string, err error)
}

// WriteSessionWorkspaceFileIfMatch serializes authorized replacements across host processes.
func (h *HostFileStore) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, file string, body []byte, expected string) error {
	if h.OpenForReplacement == nil || strings.TrimSpace(sid) == "" || types.IsIMSandboxTurn(ctx) || (expected != "" && !validIMSkillHex(expected, 64)) || len(body) > 8<<20 {
		return os.ErrPermission
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, name, err := h.OpenForReplacement(ctx, sid, file)
	if err != nil {
		return err
	}
	if dir == nil {
		return os.ErrPermission
	}
	defer func() { _ = dir.Close() }()
	if !filepath.IsLocal(name) || filepath.Base(name) != name {
		return os.ErrPermission
	}
	// The directory lock survives replacement of the target inode. Never
	// steal a stale lock after an interrupted host process.
	lock := ".octo-cas-lock"
	wait, stop := context.WithTimeout(ctx, 5*time.Second)
	defer stop()
	for {
		err = dir.Mkdir(lock, 0o700)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		select {
		case <-wait.Done():
			return wait.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	defer func() { _ = dir.Remove(lock) }()
	info, err := dir.Lstat(name)
	missing := errors.Is(err, os.ErrNotExist)
	mode := os.FileMode(0o600)
	switch {
	case missing:
		if expected != "" {
			return ErrSandboxFileConflict
		}
	case err != nil:
		return err
	case !info.Mode().IsRegular() || info.Size() > 8<<20:
		return os.ErrPermission
	default:
		mode = info.Mode().Perm() & 0o700
	}
	if expected != "" {
		current, err := dir.Open(name)
		if err != nil {
			return err
		}
		opened, err := current.Stat()
		if err != nil || !os.SameFile(info, opened) {
			_ = current.Close()
			return os.ErrPermission
		}
		hash := sha256.New()
		n, err := io.Copy(hash, io.LimitReader(current, (8<<20)+1))
		err = errors.Join(err, current.Close())
		if err != nil {
			return err
		}
		if n != info.Size() || fmt.Sprintf("%x", hash.Sum(nil)) != expected {
			return ErrSandboxFileConflict
		}
	}
	tmp := ".cas-" + rand.Text()
	out, err := dir.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Remove(tmp) }()
	_, err = out.Write(body)
	closeErr := out.Close()
	if err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if missing {
		err = dir.Link(tmp, name)
		if errors.Is(err, os.ErrExist) {
			return ErrSandboxFileConflict
		}
		return err
	}
	latest, err := dir.Lstat(name)
	if err != nil || !os.SameFile(info, latest) {
		return ErrSandboxFileConflict
	}
	return dir.Rename(tmp, name)
}
