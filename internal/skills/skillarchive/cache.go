// Package skillarchive shares compressed skill bundles and their ZIP indexes.
// A cache belongs to one service or one agent run. It never holds permissions,
// resolved skill rows, or uncompressed file bodies.
package skillarchive

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"
	"sync"

	"golang.org/x/sync/singleflight"
)

const (
	// MaxZipEntries counts the raw ZIP, including directories and repository extras.
	MaxZipEntries = 100_000
	// MaxFiles counts files retained under the skill root.
	MaxFiles = 20_000
	// MaxFileBytes bounds one decompressed resource.
	MaxFileBytes = 32 << 20
	// MaxBytes bounds the upload and the sum of extracted file sizes.
	MaxBytes = 512 << 20
	// CacheBytes is the budget for compressed archives and index metadata.
	CacheBytes = 64 << 20
)

// Indexer applies the caller's validation and root selection rules. Installed
// skills can be wrapped in repository archives; the upload browser is stricter.
type Indexer func(*zip.Reader) (map[string]*zip.File, error)

// Archive is immutable after loading. A caller installing a skill only needs
// the bytes; parsing is deferred until the first list or file request.
type Archive struct {
	data   []byte
	digest func() string
	index  func() (*Index, error)
}

// Bytes returns the original compressed data, which callers must not modify.
func (a *Archive) Bytes() []byte { return a.data }

// SHA256 computes the lowercase digest recorded for an uploaded skill.
func SHA256(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// MatchesSHA verifies the downloaded bytes, not the advertised digest in a
// cache key. Each request supplies the currently expected digest.
func (a *Archive) MatchesSHA(want string) bool {
	want = strings.TrimSpace(want)
	return want != "" && len(a.data) > 0 && a.digest() == want
}

// Index returns the same read-only index to concurrent callers.
func (a *Archive) Index() (*Index, error) { return a.index() }

// Index exposes ZIP metadata and independent per-file reads.
type Index struct {
	files map[string]*zip.File
	names []string
}

// Names returns a sorted copy. Staging code may sort or edit its own list.
func (i *Index) Names() []string { return slices.Clone(i.names) }

// Size returns the declared uncompressed size of an entry from Names.
func (i *Index) Size(name string) int64 {
	if entry := i.files[name]; entry != nil {
		return entry.FileInfo().Size()
	}
	return 0
}

// ErrMissing indicates that the archive is valid, but the requested file is absent.
var ErrMissing = errors.New("skill file not found")

// Read opens a new bounded reader for each request, including concurrent reads.
func (i *Index) Read(name string) ([]byte, error) {
	entry := i.files[name]
	if entry == nil {
		return nil, ErrMissing
	}
	return ReadFile(entry)
}

// ReadFile enforces the actual output size independently of ZIP metadata.
func ReadFile(entry *zip.File) ([]byte, error) {
	rc, err := entry.Open()
	if err != nil {
		return nil, fmt.Errorf("cannot read %q: %w", entry.Name, err)
	}
	// A validated upper bound avoids repeatedly growing and copying large
	// resources. Read through EOF so the ZIP reader also checks length and CRC.
	var buf bytes.Buffer
	if entry.UncompressedSize64 <= MaxFileBytes {
		buf.Grow(int(entry.UncompressedSize64) + bytes.MinRead)
	}
	_, err = buf.ReadFrom(io.LimitReader(rc, MaxFileBytes+1))
	content := buf.Bytes()
	_ = rc.Close()
	if err != nil {
		return nil, fmt.Errorf("cannot read %q: %w", entry.Name, err)
	}
	if len(content) > MaxFileBytes {
		return nil, fmt.Errorf("entry %q is too large", entry.Name)
	}
	return content, nil
}

// Cache is a small LRU. Keys must include the tenant and immutable revision.
// Retain one oversize archive alone so repeated reads do not redownload it.
type Cache struct {
	mu       sync.Mutex
	entries  []entry
	slots    int
	maxBytes int64
	build    Indexer
	load     singleflight.Group
}

type entry struct {
	key     string
	archive *Archive
	weight  int64
}

// NewCache uses a separate cache for each scope and validation policy.
func NewCache(slots, maxBytes int, build Indexer) *Cache {
	return &Cache{slots: slots, maxBytes: int64(maxBytes), build: build}
}

// Key namespaces revisions by tenant and identity type. Legacy rows without a
// digest fall back to the storage reference, catalog ID or installation ID.
func Key(tenantID uint64, digest, ref, catalogID, id string) string {
	for pos, value := range [...]string{digest, ref, catalogID, id} {
		if v := strings.TrimSpace(value); v != "" {
			return fmt.Sprintf("%d:%d:%s", tenantID, pos, v)
		}
	}
	return ""
}

// Get returns the most recent archive for key, or nil for a miss.
func (c *Cache) Get(key string) *Archive {
	c.mu.Lock()
	defer c.mu.Unlock()
	for pos, e := range c.entries {
		if e.key == key {
			copy(c.entries[1:pos+1], c.entries[:pos])
			c.entries[0] = e
			return e.archive
		}
	}
	return nil
}

// Load coalesces cold loads for the same key only. A failed download can be
// retried, and rows without a stable identity bypass sharing altogether.
// The downloader must leave the returned byte slice immutable after success.
func (c *Cache) Load(key string, download func() ([]byte, error)) (*Archive, error) {
	if key == "" {
		return c.fetch("", download)
	}
	if a := c.Get(key); a != nil {
		return a, nil
	}
	value, err, _ := c.load.Do(key, func() (any, error) {
		if a := c.Get(key); a != nil {
			return a, nil
		}
		return c.fetch(key, download)
	})
	if err != nil {
		return nil, err
	}
	return value.(*Archive), nil
}

func (c *Cache) fetch(key string, download func() ([]byte, error)) (*Archive, error) {
	raw, err := download()
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, errors.New("skill archive is empty")
	}
	a := &Archive{data: raw}
	a.digest = sync.OnceValue(func() string { return SHA256(raw) })
	a.index = sync.OnceValues(func() (*Index, error) {
		r, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
		if err != nil {
			return nil, fmt.Errorf("not a readable zip archive: %w", err)
		}
		files, err := c.build(r)
		if err != nil {
			return nil, err
		}
		names := make([]string, 0, len(files))
		for name := range files {
			names = append(names, name)
		}
		sort.Strings(names)
		c.accountIndex(a, r)
		return &Index{files: files, names: names}, nil
	})
	if key != "" && len(raw) <= MaxBytes {
		c.mu.Lock()
		c.entries = append(c.entries, entry{})
		copy(c.entries[1:], c.entries[:len(c.entries)-1])
		c.entries[0] = entry{key: key, archive: a, weight: int64(cap(raw))}
		c.trim()
		c.mu.Unlock()
	}
	return a, nil
}

// Each zip.File retains the whole Reader, including unselected directory
// entries. Charge for every header, name and extra field, plus an estimate of
// map and descriptor overhead. Never reinsert an archive evicted mid-parse.
func (c *Cache) accountIndex(a *Archive, r *zip.Reader) {
	const perEntry = 512
	weight := int64(len(r.File))*perEntry + int64(len(r.Comment))
	for _, f := range r.File {
		weight += int64(len(f.Name) + len(f.Extra) + len(f.Comment))
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, e := range c.entries {
		if e.archive == a {
			c.entries[i].weight += weight
			c.trim()
			return
		}
	}
}

func (c *Cache) trim() {
	var total int64
	for i, e := range c.entries {
		total += e.weight
		if i > 0 && (i >= c.slots || total > c.maxBytes) {
			// Shortening the slice alone would keep evicted zips alive.
			clear(c.entries[i:])
			c.entries = c.entries[:i]
			return
		}
	}
}
