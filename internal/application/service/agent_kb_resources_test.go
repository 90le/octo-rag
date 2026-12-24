package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"image"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
	"golang.org/x/image/tiff"
)

type fakeKBResLookup struct {
	resources   map[string]*types.StoredResource
	owners      map[string][]kbResourceOwner
	annotations map[string][2]string
}

func (f *fakeKBResLookup) GetActiveResourceByHandle(_ context.Context, handle string) (*types.StoredResource, error) {
	return f.resources[handle], nil
}

func (f *fakeKBResLookup) ListKnowledgeOwners(
	_ context.Context, _ uint64, resourceID, _ string,
) ([]kbResourceOwner, error) {
	return f.owners[resourceID], nil
}

func (f *fakeKBResLookup) LookupImageAnnotation(
	_ context.Context, _ uint64, _, resourceRef string,
) (string, string) {
	if pair, ok := f.annotations[resourceRef]; ok {
		return pair[0], pair[1]
	}
	return "", ""
}

type fakeKBResKnowledgeSvc struct {
	interfaces.KnowledgeService
	docs map[string]*types.Knowledge
}

func (f *fakeKBResKnowledgeSvc) GetKnowledgeByIDOnly(_ context.Context, id string) (*types.Knowledge, error) {
	return f.docs[id], nil
}

type fakeKBResFileSvc struct {
	interfaces.FileService
	files map[string][]byte
}

func (f *fakeKBResFileSvc) GetFile(_ context.Context, filePath string) (io.ReadCloser, error) {
	data, ok := f.files[filePath]
	if !ok {
		return nil, io.EOF
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

type fakeKBStageStore struct {
	sandbox.SessionFileStore
	written map[string][]byte
}

type withdrawnInputStore struct {
	fakeKBStageStore
	revoked bool
}

func (s *withdrawnInputStore) Revalidate(context.Context) error {
	s.revoked = true
	return types.ErrIMSandboxDenied
}
func (*withdrawnInputStore) CanShowCandidates() bool { return false }
func (*withdrawnInputStore) Read(context.Context, *types.Knowledge, int, io.Writer) (types.KnowledgeOriginalRef, error) {
	panic("withdrawn source must not be read")
}

func (*withdrawnInputStore) StageOriginalInput(context.Context, string, io.Reader, types.KnowledgeOriginalRef) (string, error) {
	panic("withdrawn source must not be staged")
}

type baselineResourceFiles struct {
	interfaces.FileService
	path  string
	opens int
}

func (s *baselineResourceFiles) GetFile(_ context.Context, _ string) (io.ReadCloser, error) {
	s.opens++
	return os.Open(s.path)
}

// K01 characterizes the bounded read_file path. A future direct original
// transfer must not remove the allocation guard from this small-file reader.
func TestKBResourceSmallFileBaseline(t *testing.T) {
	const handle = "XlsxHandle123456789012"
	const limit = 15 << 20
	for _, tc := range []struct {
		name             string
		reported, actual int64
		oversize         bool
		opens            int
	}{
		{"below", limit - 1, limit - 1, false, 1},
		{"exact", limit, limit, false, 1},
		{"above", limit + 1, limit + 1, true, 0},
		{"underreported", 1, limit + 1, true, 1},
		{"large-deck", 120 << 20, 120 << 20, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(10000))
			files := &baselineResourceFiles{path: filepath.Join(t.TempDir(), "source.pptx")}
			require.NoError(t, os.WriteFile(files.path, []byte("sample"), 0o600))
			require.NoError(t, os.Truncate(files.path, tc.actual))
			store := &fakeKBStageStore{}
			resource := &types.StoredResource{
				ID: "source", Handle: handle, TenantID: 10000, Kind: "file",
				OriginalName: "source.pptx", Size: tc.reported, PhysicalPath: "local://source.pptx",
			}
			reader := &kbResourceReader{
				lookup: &fakeKBResLookup{
					resources: map[string]*types.StoredResource{handle: resource},
					owners:    map[string][]kbResourceOwner{"source": {{KnowledgeID: "doc", Relation: types.ResourceRelationSourceFile}}},
				},
				knowledgeService: &fakeKBResKnowledgeSvc{docs: map[string]*types.Knowledge{
					"doc": {ID: "doc", TenantID: 10000, KnowledgeBaseID: "kb", EnableStatus: "enabled", ParseStatus: "completed"},
				}},
				fileService:   files,
				searchTargets: types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TenantID: 10000}},
				sessionID:     "test", sandboxStore: store, inputDir: sandbox.SessionInputRoot,
			}
			result, err := reader.ReadKnowledgeResource(ctx, types.BuildResourcePath(handle), true)
			require.NoError(t, err)
			require.Equal(t, tc.opens, files.opens)
			require.Equal(t, int64(limit), result.LimitBytes)
			require.Equal(t, tc.oversize, result.TooLarge)
			require.NotEmpty(t, result.ProofDigest, "every resource result needs replayable provenance")
			if tc.oversize {
				require.Empty(t, result.Data)
				require.Empty(t, result.SourceSHA256, "too-large metadata must not claim byte digests were read")
				require.Empty(t, store.written)
				return
			}
			require.NotEmpty(t, result.SourceSHA256)
			require.Empty(t, result.StageError)
			require.Len(t, store.written[result.StagedPath], int(tc.actual))
			require.True(t, bytes.HasPrefix(store.written[result.StagedPath], []byte("sample")))
		})
	}
}

func TestKBResourceProofDigestBindsBytesAndReturnedMetadata(t *testing.T) {
	const handle = "ProofHandle12345678901"
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(10000))
	resource := &types.StoredResource{
		ID: "source", Handle: handle, TenantID: 10000, Kind: "image", MimeType: "image/png",
		OriginalName: "chart.png", Size: 3, PhysicalPath: "local://chart.png",
	}
	files := &fakeKBResFileSvc{files: map[string][]byte{"local://chart.png": []byte("abc")}}
	lookup := &fakeKBResLookup{
		resources: map[string]*types.StoredResource{handle: resource},
		owners:    map[string][]kbResourceOwner{"source": {{KnowledgeID: "doc", Relation: types.ResourceRelationExtractedImage}}},
	}
	reader := &kbResourceReader{
		lookup: lookup,
		knowledgeService: &fakeKBResKnowledgeSvc{docs: map[string]*types.Knowledge{
			"doc": {ID: "doc", TenantID: 10000, KnowledgeBaseID: "kb", Title: "Chart", EnableStatus: "enabled", ParseStatus: "completed"},
		}},
		fileService:   files,
		searchTargets: types.SearchTargets{{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb", TenantID: 10000}},
	}
	first, err := reader.ReadKnowledgeResource(ctx, types.BuildResourcePath(handle), false)
	require.NoError(t, err)
	require.NotEmpty(t, first.ProofDigest)

	files.files["local://chart.png"] = []byte("abd")
	changedBytes, err := reader.ReadKnowledgeResource(ctx, types.BuildResourcePath(handle), false)
	require.NoError(t, err)
	require.NotEqual(t, first.ProofDigest, changedBytes.ProofDigest)

	// Annotation text is returned to the model too, so editing it must not let
	// the old image result resume under the old proof.
	files.files["local://chart.png"] = []byte("abc")
	lookup.annotations = map[string][2]string{
		types.BuildResourcePath(handle): {"old caption", "old OCR"},
	}
	annotated, err := reader.ReadKnowledgeResource(ctx, types.BuildResourcePath(handle), false)
	require.NoError(t, err)
	lookup.annotations[types.BuildResourcePath(handle)] = [2]string{"new caption", "old OCR"}
	changedAnnotation, err := reader.ReadKnowledgeResource(ctx, types.BuildResourcePath(handle), false)
	require.NoError(t, err)
	require.NotEqual(t, annotated.ProofDigest, changedAnnotation.ProofDigest)
}

func (f *fakeKBStageStore) WriteSessionInputFile(_ context.Context, _, filePath string, content []byte) error {
	if f.written == nil {
		f.written = make(map[string][]byte)
	}
	f.written[filePath] = append([]byte(nil), content...)
	return nil
}

type blockedKBStageStore struct {
	sandbox.SessionFileStore
	release chan struct{}
	writes  atomic.Int32
	bytes   atomic.Int64
	fail    bool
}

func (s *blockedKBStageStore) WriteSessionInputFile(ctx context.Context, _, _ string, data []byte) error {
	s.writes.Add(1)
	s.bytes.Add(int64(len(data)))
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release:
		if s.fail {
			return io.ErrShortWrite
		}
		return nil
	}
}

func TestKBResourceConcurrentStaging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &blockedKBStageStore{release: make(chan struct{})}
		data := make([]byte, 512<<10)
		size := int64(len(data))
		reader := &kbResourceReader{
			sessionID: "s", sandboxStore: store, inputDir: sandbox.SessionInputRoot,
			totalStagedBytes: maxSessionKBStagedBytes - 2*size,
		}
		type result struct {
			file string
			err  error
		}
		start := func(handle string) <-chan result {
			ch := make(chan result, 1)
			go func() {
				file, err := reader.stageIntoSandbox(t.Context(), handle, "a.png", "image/png", true, data)
				ch <- result{file, err}
			}()
			return ch
		}
		var same [8]<-chan result
		for i := range same {
			same[i] = start("a")
		}
		synctest.Wait()
		t.Logf("same resource: callers=%d writes=%d bytes=%d", len(same), store.writes.Load(), store.bytes.Load())
		other := start("b")
		synctest.Wait()
		overQuota := start("c")
		synctest.Wait()
		close(store.release)
		for _, ch := range same {
			got := <-ch
			require.NoError(t, got.err)
			require.Equal(t, sandbox.SessionInputRoot+"/kb/a.png", got.file)
		}
		require.NoError(t, (<-other).err)
		excess := <-overQuota
		t.Logf("including two other resources: writes=%d bytes=%d", store.writes.Load(), store.bytes.Load())
		require.ErrorContains(t, excess.err, "quota exceeded")
		require.Empty(t, excess.file)
		require.Equal(t, int32(2), store.writes.Load())
		require.Equal(t, 2*size, store.bytes.Load())
		require.Equal(t, maxSessionKBStagedBytes, reader.totalStagedBytes)
	})
}

func TestKBResourceStagingFailureAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &blockedKBStageStore{release: make(chan struct{}), fail: true}
		reader := &kbResourceReader{
			sessionID: "s", sandboxStore: store, inputDir: sandbox.SessionInputRoot,
			totalStagedBytes: maxSessionKBStagedBytes - 1,
		}
		stage := func(ctx context.Context) error {
			_, err := reader.stageIntoSandbox(ctx, "a", "a.png", "image/png", true, []byte{1})
			return err
		}
		done := make(chan error, 2)
		go func() { done <- stage(t.Context()) }()
		synctest.Wait()
		ctx, cancel := context.WithCancel(t.Context())
		go func() { done <- stage(ctx) }()
		go func() { done <- stage(t.Context()) }()
		synctest.Wait()
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
		close(store.release)
		require.ErrorIs(t, <-done, io.ErrShortWrite)
		require.ErrorIs(t, <-done, io.ErrShortWrite)
		require.Equal(t, maxSessionKBStagedBytes-1, reader.totalStagedBytes)
		store.fail = false
		require.NoError(t, stage(t.Context()))
		require.Equal(t, int32(2), store.writes.Load())
		require.Equal(t, maxSessionKBStagedBytes, reader.totalStagedBytes)
	})
}

func TestKBResourceStagingRevalidatesIMWaiters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &blockedKBStageStore{release: make(chan struct{})}
		reader := &kbResourceReader{sessionID: "s", sandboxStore: store, inputDir: sandbox.SessionInputRoot}
		scope := types.WithIMKnowledgeScope(t.Context(), []string{"kb"})
		var revoked atomic.Bool
		grant := types.IMSandboxGrant{
			SessionID: "s", TenantID: 10000, ConfigID: "cfg", AllowSkills: true,
			Revalidate: func(context.Context) error {
				if revoked.Load() {
					return types.ErrIMSandboxDenied
				}
				return nil
			},
		}
		ctx := types.WithIMSandboxGrant(scope, grant)
		stage := func(ctx context.Context) error {
			_, err := reader.stageIntoSandbox(ctx, "a", "a.png", "image/png", true, []byte{1})
			return err
		}
		done := make(chan error, 2)
		for range 2 {
			go func() { done <- stage(ctx) }()
		}
		synctest.Wait()
		revoked.Store(true)
		close(store.release)
		require.ErrorIs(t, <-done, types.ErrIMSandboxDenied)
		require.ErrorIs(t, <-done, types.ErrIMSandboxDenied)
		require.ErrorIs(t, stage(ctx), types.ErrIMSandboxDenied)
		require.ErrorContains(t, stage(scope), "not authorized")
		revoked.Store(false)
		grant.SessionID = "other"
		require.ErrorContains(t, stage(types.WithIMSandboxGrant(scope, grant)), "not authorized")
		require.Equal(t, int32(1), store.writes.Load())
	})
}

func makeTinyTIFF(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 6, 6))
	for y := 0; y < 6; y++ {
		for x := 0; x < 6; x++ {
			img.Set(x, y, color.RGBA{R: 16, G: 185, B: 129, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, tiff.Encode(&buf, img, nil))
	return buf.Bytes()
}

func TestKBResourceReaderAuthorizationStagingAndQuota(t *testing.T) {
	const (
		handleImg   = "AbCdEfGhIjKlMnOpQrStUv"
		handleTIFF  = "TiffHandle123456789012"
		handleXLSX  = "XlsxHandle123456789012"
		handleBig   = "BigPptxHandle123456789"
		handleOther = "OtherKBHandle123456789"
		handleDraft = "DraftKBHandle123456789"
		handleMsg   = "MsgArtifact12345678901"
	)

	tiffBytes := makeTinyTIFF(t)
	lookup := &fakeKBResLookup{
		resources: map[string]*types.StoredResource{
			handleImg: {
				ID: "r-img", Handle: handleImg, TenantID: 10000, Kind: "image", MimeType: "image/png",
				OriginalName: "ui.png", PhysicalPath: "local://ui.png", Size: 16,
			},
			handleTIFF: {
				ID: "r-tif", Handle: handleTIFF, TenantID: 10000, Kind: "image", MimeType: "image/tiff",
				OriginalName: "legacy.tiff", PhysicalPath: "local://legacy.tiff", Size: int64(len(tiffBytes)),
			},
			handleXLSX: {
				ID: "r-xls", Handle: handleXLSX, TenantID: 10000, Kind: "file",
				MimeType:     "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
				OriginalName: "报价表 2026.xlsx", PhysicalPath: "local://quote.xlsx", Size: 12,
			},
			handleBig: {
				ID: "r-big", Handle: handleBig, TenantID: 10000, Kind: "file",
				MimeType:     "application/vnd.openxmlformats-officedocument.presentationml.presentation",
				OriginalName: "huge.pptx", PhysicalPath: "local://huge.pptx", Size: 50 << 20,
			},
			handleOther: {
				ID: "r-oth", Handle: handleOther, TenantID: 10000, Kind: "image", MimeType: "image/png",
				OriginalName: "secret.png", PhysicalPath: "local://secret.png", Size: 8,
			},
			handleDraft: {
				ID: "r-drf", Handle: handleDraft, TenantID: 10000, Kind: "image", MimeType: "image/png",
				OriginalName: "draft.png", PhysicalPath: "local://draft.png", Size: 8,
			},
			handleMsg: {
				ID: "r-msg", Handle: handleMsg, TenantID: 10000, Kind: "file", MimeType: "application/zip",
				OriginalName: "skill.zip", PhysicalPath: "local://skill.zip", Size: 8,
			},
		},
		owners: map[string][]kbResourceOwner{
			"r-img": {{KnowledgeID: "k-allowed", Relation: types.ResourceRelationExtractedImage}},
			"r-tif": {{KnowledgeID: "k-allowed", Relation: types.ResourceRelationExtractedImage}},
			"r-xls": {{KnowledgeID: "k-allowed", Relation: types.ResourceRelationSourceFile}},
			"r-big": {{KnowledgeID: "k-allowed", Relation: types.ResourceRelationSourceFile}},
			"r-oth": {{KnowledgeID: "k-denied-kb", Relation: types.ResourceRelationExtractedImage}},
			"r-drf": {{KnowledgeID: "k-draft", Relation: types.ResourceRelationExtractedImage}},
			// r-msg intentionally has no knowledge owner (e.g. message artifact or skill zip)
		},
	}

	kSvc := &fakeKBResKnowledgeSvc{
		docs: map[string]*types.Knowledge{
			"k-allowed": {
				ID: "k-allowed", TenantID: 10000, KnowledgeBaseID: "kb-allowed",
				Title: "Media Studio 介绍", EnableStatus: "enabled", ParseStatus: "completed",
			},
			"k-denied-kb": {
				ID: "k-denied-kb", TenantID: 10000, KnowledgeBaseID: "kb-secret",
				Title: "机密库", EnableStatus: "enabled", ParseStatus: "completed",
			},
			"k-draft": {
				ID: "k-draft", TenantID: 10000, KnowledgeBaseID: "kb-allowed",
				Title: "未发布草稿", EnableStatus: "disabled", ParseStatus: "completed",
			},
		},
	}

	fSvc := &fakeKBResFileSvc{
		files: map[string][]byte{
			"local://ui.png":      []byte("\x89PNG\r\n\x1a\n12345678"),
			"local://legacy.tiff": tiffBytes,
			"local://quote.xlsx":  []byte("PK\x03\x04xlsxdata"),
			"local://secret.png":  []byte("topsecret"),
			"local://draft.png":   []byte("draftonly"),
		},
	}

	store := &fakeKBStageStore{}
	reader := &kbResourceReader{
		lookup:           lookup,
		knowledgeService: kSvc,
		fileService:      fSvc,
		searchTargets: types.SearchTargets{
			{Type: types.SearchTargetTypeKnowledgeBase, KnowledgeBaseID: "kb-allowed", TenantID: 10000},
		},
		sessionID:    "sess-1",
		sandboxStore: store,
		inputDir:     sandbox.SessionInputRoot,
	}

	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(10000))

	t.Run("open originals are version bound", func(t *testing.T) {
		digest := sha256.Sum256(fSvc.files["local://quote.xlsx"])
		original := hex.EncodeToString(digest[:])
		open := types.WithIMOriginals(ctx, "v1")
		_, err := reader.ReadKnowledgeResource(open, types.BuildResourcePath(handleXLSX), false)
		require.Error(t, err, "without live authorization")
		big, err := reader.ReadKnowledgeResource(open, types.BuildResourcePath(handleBig), true)
		require.Error(t, err, "denied large objects cannot expose filename or size")
		require.Nil(t, big)
		calls := 0
		open = types.WithIMOriginalCheck(open, func(_ context.Context, kb, id, res string) (string, error) {
			calls++
			require.Equal(t, "r-xls", res)
			require.Equal(t, "k-allowed", id)
			require.Equal(t, "kb-allowed", kb)
			return original, nil
		})
		result, err := reader.ReadKnowledgeResource(open, types.BuildResourcePath(handleXLSX), false)
		require.NoError(t, err)
		require.Equal(t, fSvc.files["local://quote.xlsx"], result.Data)
		require.Equal(t, 3, calls)
		t.Run("withdrawn before the first stage is registered", func(t *testing.T) {
			first := &withdrawnInputStore{}
			stageReader := &kbResourceReader{
				lookup: lookup, knowledgeService: kSvc, fileService: fSvc, searchTargets: reader.searchTargets,
				sessionID: "sess-1", sandboxStore: first, inputDir: sandbox.SessionInputRoot,
			}
			checks := 0
			turn := types.WithIMOriginalCheck(open, func(context.Context, string, string, string) (string, error) {
				checks++
				if first.revoked {
					return "", types.ErrIMSandboxDenied
				}
				return original, nil
			})
			turn = types.WithIMSandboxGrant(turn, types.IMSandboxGrant{TenantID: 10000, SessionID: "sess-1", ConfigID: "office", AllowSkills: true, Revalidate: func(context.Context) error { return nil }})
			turn = types.WithKnowledgeOriginals(turn, first)
			value, err := stageReader.ReadKnowledgeResource(turn, types.BuildResourcePath(handleXLSX), true)
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			require.Nil(t, value)
			require.True(t, first.revoked)
			require.Equal(t, 3, checks)
			require.NoError(t, types.CheckOriginalInputs(turn))
		})
		_, err = reader.ReadKnowledgeResource(open, types.BuildResourcePath(handleImg), true)
		require.Error(t, err, "old extracted image is not an approved original")
		original = "stale"
		stale := open
		_, err = reader.ReadKnowledgeResource(stale, types.BuildResourcePath(handleXLSX), true)
		require.Error(t, err)
		require.Empty(t, store.written)
	})
	// 1. Authorized PNG image stages cleanly to /workspace/input/kb/<handle>.png
	res, err := reader.ReadKnowledgeResource(ctx, "resource://"+handleImg, true)
	require.NoError(t, err)
	require.Equal(t, "/workspace/input/kb/"+handleImg+".png", res.StagedPath)
	require.Contains(t, store.written, "/workspace/input/kb/"+handleImg+".png")

	// 2. Authorized TIFF image auto-transcodes to PNG and stages as .png
	tifRes, err := reader.ReadKnowledgeResource(ctx, "resource://"+handleTIFF, true)
	require.NoError(t, err)
	require.Equal(t, "image/png", tifRes.MimeType)
	require.Equal(t, "/workspace/input/kb/"+handleTIFF+".png", tifRes.StagedPath)
	require.True(t, bytes.HasPrefix(tifRes.Data, []byte("\x89PNG")))

	// 3. Authorized lightweight .xlsx stages cleanly with sanitized name
	xlsRes, err := reader.ReadKnowledgeResource(ctx, "resource://"+handleXLSX, true)
	require.NoError(t, err)
	require.Equal(t, "/workspace/input/kb/"+handleXLSX+"_报价表_2026.xlsx", xlsRes.StagedPath)
	require.Contains(t, store.written, xlsRes.StagedPath)

	// 4. Oversized 50 MiB .pptx is NOT staged and returns TooLarge=true
	bigRes, err := reader.ReadKnowledgeResource(ctx, "resource://"+handleBig, true)
	require.NoError(t, err)
	require.True(t, bigRes.TooLarge)
	require.Empty(t, bigRes.StagedPath)

	// 5. Cross-KB resource is strictly denied
	_, err = reader.ReadKnowledgeResource(ctx, "resource://"+handleOther, true)
	require.ErrorContains(t, err, "authorized knowledge scope")
	require.NotContains(t, store.written, "/workspace/input/kb/"+handleOther+".png")

	// 6. Non-knowledge resource (message artifact / skill zip) is strictly denied
	_, err = reader.ReadKnowledgeResource(ctx, "resource://"+handleMsg, true)
	require.ErrorContains(t, err, "authorized knowledge scope")

	// 7. IM scope blocks unpublished/disabled knowledge even in an allowed KB
	imCtx := types.WithIMKnowledgeScope(ctx, []string{"kb-allowed"})
	imCtx = types.WithIMSandboxGrant(imCtx, types.IMSandboxGrant{
		SessionID:  "sess-1",
		TenantID:   10000,
		ConfigID:   "cfg-1",
		AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	})
	_, err = reader.ReadKnowledgeResource(imCtx, "resource://"+handleDraft, true)
	require.ErrorContains(t, err, "authorized knowledge scope")
}
