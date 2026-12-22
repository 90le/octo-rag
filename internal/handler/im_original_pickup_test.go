package handler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

type pickupResponse struct {
	headers          http.Header
	status, maxWrite int
	n                int64
	interrupt        int64
	digest           hash.Hash
	peak             uint64
}

func (w *pickupResponse) Header() http.Header { return w.headers }
func (w *pickupResponse) WriteHeader(n int)   { w.status = n }
func (w *pickupResponse) Write(b []byte) (int, error) {
	if w.interrupt > 0 && w.n >= w.interrupt {
		return 0, io.ErrClosedPipe
	}
	w.maxWrite = max(w.maxWrite, len(b))
	if w.n%(4<<20) == 0 {
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		w.peak = max(w.peak, stats.HeapAlloc)
	}
	n, err := w.digest.Write(b)
	w.n += int64(n)
	return n, err
}

func TestOriginalPickupDownload(t *testing.T) {
	input := os.Getenv("OCTO_TEST_PPTX_INPUT")
	if input == "" {
		input = filepath.Join(t.TempDir(), "sample.pptx")
		f, err := os.Create(input)
		require.NoError(t, err)
		require.NoError(t, f.Truncate((120<<20)+1))
		_, err = f.WriteAt([]byte("fixture"), 120<<20-6)
		require.NoError(t, err)
		require.NoError(t, f.Close())
	}
	src, err := os.Open(input)
	require.NoError(t, err)
	defer func() { require.NoError(t, src.Close()) }()
	hash := sha256.New()
	size, err := io.Copy(hash, src)
	require.NoError(t, err)
	require.GreaterOrEqual(t, size, int64(120<<20))
	ref := types.KnowledgeOriginalRef{Size: size, SHA256: hex.EncodeToString(hash.Sum(nil))}
	dir := t.TempDir()
	for _, key := range []string{"TMPDIR", "TEMP", "TMP"} {
		t.Setenv(key, dir)
	}
	get := func(span, tag string, limit, interrupt int64, corrupt bool) *pickupResponse {
		w := &pickupResponse{headers: http.Header{}, digest: sha256.New(), interrupt: interrupt}
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodGet, "/pickup", nil)
		c.Request.Header.Set("Range", span)
		c.Request.Header.Set("If-Range", tag)
		stage := func(ctx context.Context) (*os.File, func(), error) {
			want := ref
			if corrupt {
				want.SHA256 = "different"
			}
			return types.StageVerifiedOriginal(ctx, want, limit, func(dst io.Writer) error {
				_, err := io.CopyBuffer(dst, io.NewSectionReader(src, 0, size), make([]byte, 64<<10))
				return err
			})
		}
		serveOriginalPickup(c, "approved.pptx", ref.SHA256, size, stage,
			func(_ context.Context, w io.Writer, f *os.File, start, end int64) error {
				_, err := io.CopyBuffer(w, io.NewSectionReader(f, start, end-start), make([]byte, 64<<10))
				return err
			})
		c.Writer.WriteHeaderNow()
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Empty(t, entries)
		return w
	}
	runtime.GC()
	var initial runtime.MemStats
	runtime.ReadMemStats(&initial)
	full := get("", "", size, 0, false)
	require.Equal(t, 200, full.status)
	require.Equal(t, size, full.n)
	require.Equal(t, ref.SHA256, hex.EncodeToString(full.digest.Sum(nil)))
	require.LessOrEqual(t, full.maxWrite, 64<<10)
	t.Logf("source_bytes=%d largest_write=%d sampled_heap_before=%d sampled_heap_peak=%d", size, full.maxWrite, initial.HeapAlloc, full.peak)
	require.Less(t, full.peak, initial.HeapAlloc+(64<<20))
	tag := strconv.Quote(ref.SHA256)
	require.Equal(t, tag, full.Header().Get("ETag"))
	require.Equal(t, "bytes", full.Header().Get("Accept-Ranges"))
	tail := get("bytes=-7", tag, size, 0, false)
	require.Equal(t, 206, tail.status)
	require.Equal(t, fmt.Sprintf("bytes %d-%d/%d", size-7, size-1, size), tail.Header().Get("Content-Range"))
	expected := make([]byte, 7)
	_, err = src.ReadAt(expected, size-7)
	require.NoError(t, err)
	sum := sha256.Sum256(expected)
	require.Equal(t, sum[:], tail.digest.Sum(nil))
	require.Equal(t, 412, get("bytes=12-", "stale", size, 0, false).status)
	require.Equal(t, 416, get("bytes=0-1,3-4", "", size, 0, false).status)
	require.Equal(t, 507, get("", "", size-1, 0, false).status)
	require.Equal(t, 404, get("", "", size, 0, true).status)
	stopped := get("bytes=0-", tag, size, 64<<10, false)
	require.Equal(t, int64(64<<10), stopped.n)
	require.Equal(t, strconv.FormatInt(size, 10), stopped.Header().Get("Content-Length"))
}
