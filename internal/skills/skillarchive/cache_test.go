package skillarchive

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/require"
)

func testArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range []string{"notes.txt", "SKILL.md"} {
		f, err := w.Create(name)
		require.NoError(t, err)
		_, err = f.Write([]byte(name))
		require.NoError(t, err)
	}
	require.NoError(t, w.Close())
	return buf.Bytes()
}

func testIndex(reader *zip.Reader) (map[string]*zip.File, error) {
	files := make(map[string]*zip.File)
	for _, file := range reader.File {
		files[file.Name] = file
	}
	return files, nil
}

func TestConcurrentReadersShareOneLoadAndIndex(t *testing.T) {
	raw := testArchive(t)
	synctest.Test(t, func(t *testing.T) {
		var downloads, builds atomic.Int32
		cache := NewCache(2, CacheBytes, func(reader *zip.Reader) (map[string]*zip.File, error) {
			builds.Add(1)
			return testIndex(reader)
		})
		ready := make(chan struct{})
		download := func() ([]byte, error) {
			downloads.Add(1)
			<-ready
			return raw, nil
		}
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				archive, err := cache.Load("one", download)
				if err != nil {
					t.Error(err)
					return
				}
				index, err := archive.Index()
				if err != nil {
					t.Error(err)
					return
				}
				body, err := index.Read("notes.txt")
				if err != nil || string(body) != "notes.txt" {
					t.Errorf("read %q, %v", body, err)
				}
			})
		}
		synctest.Wait()
		// Cold downloads for other tenants must not wait for the first one.
		_, err := cache.Load("other", func() ([]byte, error) { return raw, nil })
		close(ready)
		wg.Wait()
		require.NoError(t, err)
		require.Equal(t, int32(1), downloads.Load())
		require.Equal(t, int32(1), builds.Load(), "unopened archives are not indexed")
	})
}

func TestIndexDoesNotShareMutableResults(t *testing.T) {
	raw := testArchive(t)
	cache := NewCache(1, CacheBytes, testIndex)
	archive, err := cache.Load("one", func() ([]byte, error) { return raw, nil })
	require.NoError(t, err)
	require.True(t, archive.MatchesSHA(fmt.Sprintf(" %x ", sha256.Sum256(raw))))
	require.False(t, archive.MatchesSHA("other"))
	require.False(t, archive.MatchesSHA(""))

	index, err := archive.Index()
	require.NoError(t, err)
	names := index.Names()
	require.Equal(t, []string{"SKILL.md", "notes.txt"}, names)
	names[0] = "changed"
	body, err := index.Read("notes.txt")
	require.NoError(t, err)
	body[0] = 'X'

	next, err := archive.Index()
	require.NoError(t, err)
	require.Same(t, index, next)
	require.Equal(t, []string{"SKILL.md", "notes.txt"}, next.Names())
	fresh, err := next.Read("notes.txt")
	require.NoError(t, err)
	require.Equal(t, "notes.txt", string(fresh))
	require.Equal(t, int64(len(fresh)), next.Size("notes.txt"))
	_, err = next.Read("missing")
	require.ErrorIs(t, err, ErrMissing)
}

func TestCacheSeparatesRevisionsAndRetriesDownloads(t *testing.T) {
	key := Key(1, "revision", "old", "", "")
	require.Equal(t, key, Key(1, " revision ", "new", "", ""))
	require.NotEqual(t, key, Key(2, "revision", "", "", ""))
	require.NotEqual(t, key, Key(1, "other", "old", "", ""))
	require.NotEqual(t, key, Key(1, "", "revision", "", ""))
	require.NotEqual(t, Key(1, "", "", "id", ""), Key(1, "", "", "", "id"))
	require.Empty(t, Key(1, "", " ", "", ""))
	cache := NewCache(2, CacheBytes, testIndex)
	failure := errors.New("unavailable")
	_, err := cache.Load(key, func() ([]byte, error) { return nil, failure })
	require.ErrorIs(t, err, failure)
	_, err = cache.Load(key, func() ([]byte, error) { return nil, nil })
	require.Error(t, err)
	require.Nil(t, cache.Get(key))

	download := func() ([]byte, error) { return []byte("not an archive"), nil }
	archive, err := cache.Load(key, download)
	require.NoError(t, err)
	_, err = archive.Index()
	require.ErrorIs(t, err, zip.ErrFormat)
	_, err = cache.Load("", download)
	require.NoError(t, err)
	require.Nil(t, cache.Get(""))
}

func TestIndexWeightEvictsAndReleasesOldArchives(t *testing.T) {
	raw := testArchive(t)
	download := func() ([]byte, error) { return raw, nil }
	// Both archives fit until a central directory is retained.
	cache := NewCache(3, 2*cap(raw), testIndex)
	a, err := cache.Load("a", download)
	require.NoError(t, err)
	b, err := cache.Load("b", download)
	require.NoError(t, err)
	require.Same(t, a, cache.Get("a"))
	_, err = a.Index()
	require.NoError(t, err)
	require.Nil(t, cache.Get("b"))
	require.Same(t, a, cache.Get("a"))
	for _, slot := range cache.entries[len(cache.entries):cap(cache.entries)] {
		require.Nil(t, slot.archive, "eviction must free the backing slice's references")
	}
	// A concurrent reader that began before eviction may still finish safely.
	index, err := b.Index()
	require.NoError(t, err)
	body, err := index.Read("notes.txt")
	require.NoError(t, err)
	require.Equal(t, "notes.txt", string(body))
	require.Nil(t, cache.Get("b"), "a late index must not resurrect an evicted entry")
	require.Same(t, a, cache.Get("a"))
}
