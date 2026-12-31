package octointegration

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"

	_ "image/gif"  // register the gif decoder for original media
	_ "image/jpeg" // register the jpeg decoder for original media
	_ "image/png"  // register the png decoder for original media

	_ "golang.org/x/image/bmp" // register the bmp decoder for original media
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	manualExport         = "manual-markdown"
	legacySource         = "legacy-upload"
	maxSourceImageBytes  = 10 << 20
	maxMediaArchiveBytes = 256 << 20
)

// DistributionName is the safe attachment name used for matching and delivery.
func (f OpenFile) DistributionName() string { return originalName(f.Name) }

func originalName(raw string) string { return octocontract.DistributionName(raw) }

// A tenant match alone is insufficient. A legacy upload must be under this
// document's own directory, never an export, external URL or arbitrary file.
func trustedLegacySource(k *types.Knowledge) bool {
	if k.ID == "" || k.TenantID == 0 || k.FileName == "" || strings.ContainsAny(k.FilePath, "\\%?#\x00") || strings.Contains(k.FilePath, "..") || utils.ValidateStoragePathTenant(k.FilePath, k.TenantID) != nil {
		return false
	}
	p := k.FilePath
	if _, inner, ok := utils.SplitStorageBackendPath(p); ok {
		p = inner
	}
	provider, body, ok := strings.Cut(p, "://")
	if !ok || strings.Contains(body, "://") {
		return false
	}
	switch provider {
	case "local", "minio", "s3", "cos", "tos", "oss", "ks3", "obs":
	default:
		return false
	}
	parts := strings.Split(body, "/")
	tenantPos := len(parts) - 3
	// Local and MinIO have fixed layouts. Cloud paths additionally allow
	// a bucket + configured prefix (and a region for COS). Never reinterpret
	// a second tenant after exports, a document directory or a numeric prefix.
	if tenantPos < 0 || parts[tenantPos] != strconv.FormatUint(k.TenantID, 10) || parts[tenantPos+1] != k.ID {
		return false
	}
	if provider == "local" && tenantPos != 0 || provider == "minio" && tenantPos != 1 || provider == "cos" && tenantPos < 2 || provider != "local" && tenantPos < 1 {
		return false
	}
	for i, part := range parts {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, "exports") || strings.TrimSpace(part) != part || strings.Contains(part, ":") {
			return false
		}
		if i < tenantPos {
			if _, err := strconv.ParseUint(part, 10, 64); err == nil {
				return false
			}
		}
	}
	return true
}

type cancellableSource struct {
	ctx    context.Context
	reader io.Reader
}

func (r cancellableSource) Read(data []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(data)
}

func copyKnowledgeBytes(ctx context.Context, src openFileSource, k *types.Knowledge, dst io.Writer) (string, int64, error) {
	ctx = context.WithValue(ctx, types.TenantIDContextKey, k.TenantID)
	stream, _, err := src.GetKnowledgeFile(ctx, k.ID)
	if err != nil {
		return "", 0, err
	}
	if stream == nil {
		return "", 0, io.ErrUnexpectedEOF
	}
	digest := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, digest), cancellableSource{ctx, stream})
	closeErr := stream.Close()
	if err != nil {
		return "", 0, err
	}
	if closeErr != nil {
		return "", 0, closeErr
	}
	return hex.EncodeToString(digest.Sum(nil)), size, nil
}

func resolveLiveOriginal(ctx context.Context, db *gorm.DB, tenant uint64, k *types.Knowledge, src openFileSource) (OpenFile, error) {
	files, err := liveOriginalFiles(ctx, db, tenant, k.KnowledgeBaseID, []string{k.ID}, src)
	if err != nil {
		return OpenFile{}, err
	}
	current := files[0].doc
	if types.KnowledgeDistributionFingerprint(current) != types.KnowledgeDistributionFingerprint(k) ||
		current.FilePath != k.FilePath || current.IsManual() != k.IsManual() {
		return OpenFile{}, types.ErrOriginalNotReleased
	}
	return files[0].OpenFile, nil
}

// ReadOriginal resolves only an authorized document supplied by the native
// turn after checking its current mention scope. Never pass a network writer.
func (s *Store) ReadOriginal(ctx context.Context, src openFileSource, k *types.Knowledge, index int, stage io.Writer) (types.KnowledgeOriginalRef, error) {
	var empty types.KnowledgeOriginalRef
	if src == nil {
		src = s.fileSource(ctx)
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	revision, open := types.IMOriginalsFromContext(ctx)
	if !open || revision == "" || src == nil || stage == nil || tenant == 0 || k == nil || k.TenantID != tenant || !types.IsCurrentReferenceDocument(k) || !types.IMOriginalScopeAllows(ctx, k.KnowledgeBaseID) || index < 0 {
		return empty, ErrInvalid
	}
	var approved OpenFile
	if types.IsIMOriginalsLiveMode(revision) {
		var err error
		approved, err = resolveLiveOriginal(ctx, s.db, tenant, k, src)
		if err != nil {
			return empty, err
		}
	} else if err := s.db.WithContext(ctx).Table("octo_open_knowledge_files").Where("tenant_id=? AND policy_revision=? AND knowledge_base_id=? AND knowledge_id=?", tenant, revision, k.KnowledgeBaseID, k.ID).Take(&approved).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return empty, types.ErrOriginalNotReleased
		}
		return empty, ErrInvalid
	}
	if approved.ResourceID == "" || approved.SHA256 == "" {
		return empty, types.ErrOriginalNotReleased
	}
	verify := func() error {
		digest, err := types.RecheckIMOriginal(ctx, k.KnowledgeBaseID, k.ID, approved.ResourceID)
		if err != nil || digest == "" || digest != approved.SHA256 {
			return ErrInvalid
		}
		return nil
	}
	if verify() != nil {
		return empty, ErrInvalid
	}
	ref := types.KnowledgeOriginalRef{TenantID: tenant, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, ResourceID: approved.ResourceID, PolicyRevision: revision, SourceRevision: approved.Revision, SourceSHA256: approved.SHA256, Name: approved.DistributionName(), Kind: "original", ImageIndex: index}
	if k.OctoLifecycle != nil {
		var life types.KnowledgeLifecycle
		if json.Unmarshal([]byte(*k.OctoLifecycle), &life) != nil {
			return empty, ErrInvalid
		}
		ref.Version = life.Version
	}
	if k.IsManual() {
		ref.Kind = "markdown_export"
	}
	if index > 0 {
		file, err := os.CreateTemp("", "octo-original-*")
		if err != nil {
			return empty, err
		}
		defer func() { _ = file.Close(); _ = os.Remove(file.Name()) }()
		digest, size, err := copyKnowledgeBytes(ctx, src, k, &limitedMediaWriter{w: file, remaining: maxMediaArchiveBytes})
		if err != nil || digest != approved.SHA256 || verify() != nil {
			return empty, ErrInvalid
		}
		data, name, err := extractSourceImage(file, size, index)
		if err != nil {
			return empty, err
		}
		ref.Kind, ref.Name = "source_image", name
		sum := sha256.Sum256(data)
		ref.SHA256, ref.Size = hex.EncodeToString(sum[:]), int64(len(data))
		if n, err := stage.Write(data); err != nil || n != len(data) {
			return empty, ErrInvalid
		}
	} else {
		var err error
		ref.SHA256, ref.Size, err = copyKnowledgeBytes(ctx, src, k, stage)
		if err != nil || ref.SHA256 != approved.SHA256 {
			return empty, ErrInvalid
		}
	}
	if verify() != nil {
		return empty, ErrInvalid
	}
	return ref, nil
}

type limitedMediaWriter struct {
	w         io.Writer
	remaining int64
}

func (w *limitedMediaWriter) Write(p []byte) (int, error) {
	if int64(len(p)) > w.remaining {
		return 0, ErrInvalid
	}
	w.remaining -= int64(len(p))
	return w.w.Write(p)
}

// Extract exact bytes from this approved OOXML archive, never an OCR cache,
// thumbnail, a linked external file, or a client-chosen ZIP path.
func extractSourceImage(src io.ReaderAt, size int64, index int) ([]byte, string, error) {
	z, err := zip.NewReader(src, size)
	if err != nil || index < 1 || len(z.File) > 20000 {
		return nil, "", ErrInvalid
	}
	var media []*zip.File
	seen := map[string]bool{}
	for _, file := range z.File {
		switch path.Dir(file.Name) {
		case "ppt/media", "word/media", "xl/media":
		default:
			continue
		}
		if !file.Mode().IsRegular() || path.Clean(file.Name) != file.Name || strings.Contains(file.Name, "\\") || seen[file.Name] {
			return nil, "", ErrInvalid
		}
		seen[file.Name] = true
		media = append(media, file)
	}
	if len(media) < index {
		return nil, "", ErrInvalid
	}
	sort.Slice(media, func(i, j int) bool { return media[i].Name < media[j].Name })
	f := media[index-1]
	if f.UncompressedSize64 > maxSourceImageBytes {
		return nil, "", ErrInvalid
	}
	r, err := f.Open()
	if err != nil {
		return nil, "", err
	}
	data, err := io.ReadAll(io.LimitReader(r, maxSourceImageBytes+1))
	closeErr := r.Close()
	if err != nil || closeErr != nil || len(data) > maxSourceImageBytes {
		return nil, "", ErrInvalid
	}
	_, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, "", ErrInvalid
	}
	return data, fmt.Sprintf("image-%d.%s", index, format), nil
}
