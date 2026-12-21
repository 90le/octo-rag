// Package secrets stores and retrieves credentials. Production wires
// KeyringStore (OS keychain, primary) with FileStore (0600 plaintext under
// $XDG_CONFIG_HOME/weknora/secrets/, used as a fallback when no keyring
// backend is available).
//
// Namespace convention: "weknora:<profile>:<key>" where key is "access",
// "refresh", or "api_key".
package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Tencent/WeKnora/cli/internal/xdg"
)

// ErrNotFound is returned when the requested secret does not exist.
var ErrNotFound = errors.New("secret: not found")

// Store is the abstraction CLI commands depend on; tests inject in-memory impls.
//
// Ref returns a stable URI (e.g. file://<profile>/<key> or
// keychain://weknora/<profile>/<key>) describing where a saved secret lives.
// Backends own their scheme so commands never need to type-assert the
// concrete implementation.
type Store interface {
	Get(profile, key string) (string, error)
	Set(profile, key, value string) error
	Delete(profile, key string) error
	Ref(profile, key string) string
}

// FileStore writes 0600 plain-text files under $XDG_CONFIG_HOME/weknora/secrets/<profile>.
// It is the headless / CI default and the keychain fallback.
type FileStore struct {
	root string
}

// NewFileStore returns a FileStore rooted at $XDG_CONFIG_HOME/weknora/secrets
// (or ~/.config/weknora/secrets if XDG_CONFIG_HOME is unset). Same convention
// as config.Path - see that file for the rationale (CLI convention).
func NewFileStore() (*FileStore, error) {
	root, err := defaultRoot()
	if err != nil {
		return nil, err
	}
	return &FileStore{root: root}, nil
}

func defaultRoot() (string, error) {
	return xdg.Path("XDG_CONFIG_HOME", ".config", "secrets")
}

func (f *FileStore) path(profile, key string) string {
	return filepath.Join(f.root, profile, key)
}

// Keep the legacy access/refresh slot names as profile references. The
// presence of one atomic file supersedes both old slots, even if corrupt:
// falling back to one stale token could cross account or rotation boundaries.
type tokenPair struct {
	Access  string `json:"access"`
	Refresh string `json:"refresh"`
}

const pairFile = "tokens.json"

func (f *FileStore) readPair(profile string) (*tokenPair, error) {
	data, err := os.ReadFile(f.path(profile, pairFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read token pair: %w", err)
	}
	var pair tokenPair
	if json.Unmarshal(data, &pair) != nil || (pair.Access == "" && pair.Refresh == "") {
		return nil, errors.New("invalid token pair")
	}
	return &pair, nil
}

// SetTokenPair commits one generation before retiring the legacy files.
// Existing profiles and API keys retain their original logical references.
func (f *FileStore) SetTokenPair(profile, access, refresh string) error {
	if access == "" && refresh == "" {
		return errors.New("empty token pair")
	}
	// Migration first publishes the previous generation. If deleting an
	// obsolete slot fails, readers still see the original account. A failed
	// final rename likewise leaves that generation intact.
	path := f.path(profile, pairFile)
	if info, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		var old tokenPair
		for key, dst := range map[string]*string{"access": &old.Access, "refresh": &old.Refresh} {
			data, readErr := os.ReadFile(f.path(profile, key))
			if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
				return readErr
			}
			*dst = string(data)
		}
		if old.Access != "" || old.Refresh != "" {
			if err := old.write(path); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	} else if !info.Mode().IsRegular() {
		return errors.New("invalid token pair destination")
	}
	if err := f.removeLegacyTokens(profile); err != nil {
		return err
	}
	return (tokenPair{Access: access, Refresh: refresh}).write(path)
}

func (pair tokenPair) write(path string) error {
	data, err := json.Marshal(pair)
	if err != nil {
		return err
	}
	return xdg.WriteAtomic(path, data)
}

func (f *FileStore) removeLegacyTokens(profile string) error {
	for _, key := range []string{"access", "refresh"} {
		if err := os.Remove(f.path(profile, key)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove obsolete token: %w", err)
		}
	}
	return nil
}

func (f *FileStore) Get(profile, key string) (string, error) {
	if key == "access" || key == "refresh" {
		pair, err := f.readPair(profile)
		if err != nil {
			return "", err
		}
		if pair != nil {
			value := pair.Access
			if key == "refresh" {
				value = pair.Refresh
			}
			if value == "" {
				return "", ErrNotFound
			}
			return value, nil
		}
	}
	data, err := os.ReadFile(f.path(profile, key))
	if errors.Is(err, os.ErrNotExist) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read secret: %w", err)
	}
	return string(data), nil
}

func (f *FileStore) Set(profile, key, value string) error {
	if key == "access" || key == "refresh" {
		pair, err := f.readPair(profile)
		if err != nil {
			return err
		}
		if pair != nil {
			if key == "access" {
				pair.Access = value
			} else {
				pair.Refresh = value
			}
			return f.SetTokenPair(profile, pair.Access, pair.Refresh)
		}
	}
	return xdg.WriteAtomic(f.path(profile, key), []byte(value))
}

// DeleteTokenPair removes the complete credential without decoding or
// rewriting it. Retire old slots before removing the authoritative file so
// a failed or interrupted cleanup cannot reactivate older credentials.
func (f *FileStore) DeleteTokenPair(profile string) error {
	if err := f.removeLegacyTokens(profile); err != nil {
		return err
	}
	return f.Delete(profile, pairFile)
}

func (f *FileStore) Delete(profile, key string) error {
	if key == "access" || key == "refresh" {
		pair, err := f.readPair(profile)
		if err != nil {
			return err
		}
		if pair != nil {
			if key == "access" {
				pair.Access = ""
			} else {
				pair.Refresh = ""
			}
			if pair.Access != "" || pair.Refresh != "" {
				return f.SetTokenPair(profile, pair.Access, pair.Refresh)
			}
			return f.DeleteTokenPair(profile)
		}
	}
	err := os.Remove(f.path(profile, key))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// Ref returns the file:// URI under which a secret would be stored. Path
// component is forward-slash-normalized per RFC 8089 (file:///path on Unix,
// file:///C:/... on Windows) - the wire format must not depend on platform
// path separator since this string is persisted to config.yaml and may be
// consumed by tooling on a different OS.
func (f *FileStore) Ref(profile, key string) string {
	p := filepath.ToSlash(f.path(profile, key))
	if !strings.HasPrefix(p, "/") {
		// Windows absolute path "C:/..." needs a leading slash to form a
		// proper file:/// URI ("file:///C:/...").
		p = "/" + p
	}
	return "file://" + p
}

// MemStore is an in-memory implementation of Store used by tests across
// packages. It is intentionally exported (not _test.go-only) so that
// downstream packages can compose it without copying the same 20 lines.
type MemStore struct{ m map[string]string }

// NewMemStore returns an empty in-memory secrets store.
func NewMemStore() *MemStore { return &MemStore{m: map[string]string{}} }

func (m *MemStore) k(c, key string) string { return c + ":" + key }

func (m *MemStore) Get(c, key string) (string, error) {
	v, ok := m.m[m.k(c, key)]
	if !ok {
		return "", ErrNotFound
	}
	return v, nil
}

func (m *MemStore) Set(c, key, value string) error { m.m[m.k(c, key)] = value; return nil }

func (m *MemStore) Delete(c, key string) error { delete(m.m, m.k(c, key)); return nil }

// Ref returns a mem:// URI; meaningful only inside tests.
func (m *MemStore) Ref(c, key string) string { return "mem://" + c + "/" + key }
