package service

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"unicode/utf8"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/skills/skillarchive"
	"github.com/Tencent/WeKnora/internal/types"
)

// skillFileTextLimit is how much of a text file the admin browser is given.
// The archive itself may hold up to maxSkillBundleFileBytes; dumping that
// into a JSON response would freeze the settings drawer.
const skillFileTextLimit = 1 << 20 // 1 MiB

// skillFileImageLimit is the decoded size cap for an inline image preview.
const skillFileImageLimit = 2 << 20 // 2 MiB

const (
	skillFileEncodingUTF8   = "utf-8"
	skillFileEncodingBase64 = "base64"
	skillFileEncodingBinary = "binary"
)

// SkillFileContent is one file the admin browser asked to open.
type SkillFileContent struct {
	Path      string `json:"path"`
	Size      int64  `json:"size"`
	Encoding  string `json:"encoding"`
	Content   string `json:"content,omitempty"`
	MediaType string `json:"media_type,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Binary    bool   `json:"binary,omitempty"`
}

// ListSkillFiles lists the stored archive of one installed skill. The files
// come from the uploaded bundle rather than the live image: browsing must
// work while the skill is still installing, and without booting a sandbox.
func (s *TenantSkillService) ListSkillFiles(
	ctx context.Context, tenantID uint64, configID, skillID string,
) ([]SkillFileEntry, error) {
	archive, err := s.skillBundleArchive(ctx, tenantID, configID, skillID)
	if err != nil {
		return nil, err
	}
	return listSkillZipFiles(archive)
}

// ReadSkillFile returns one file from the stored archive. Binary files are
// either inlined as base64 (images small enough to preview) or reported
// without a body so the UI can say they cannot be opened.
func (s *TenantSkillService) ReadSkillFile(
	ctx context.Context, tenantID uint64, configID, skillID, relativePath string,
) (*SkillFileContent, error) {
	clean, err := safeSkillFilePath(relativePath)
	if err != nil {
		return nil, apperrors.NewBadRequestError(err.Error())
	}
	archive, err := s.skillBundleArchive(ctx, tenantID, configID, skillID)
	if err != nil {
		return nil, err
	}
	return previewSkillFile(archive, clean)
}

func previewSkillFile(archive *skillarchive.Archive, clean string) (*SkillFileContent, error) {
	body, err := readSkillZipFile(archive, clean)
	if err != nil {
		if errors.Is(err, errSkillFileMissing) {
			return nil, apperrors.NewNotFoundError("skill file not found")
		}
		return nil, err
	}
	return projectSkillFileContent(clean, body), nil
}

func (s *TenantSkillService) skillBundleArchive(
	ctx context.Context, tenantID uint64, configID, skillID string,
) (*skillarchive.Archive, error) {
	skill, err := s.skills.GetSkill(ctx, tenantID, configID, skillID)
	if err != nil {
		return nil, err
	}
	if skill == nil {
		return nil, apperrors.NewNotFoundError("skill not found")
	}
	// An object named by the row itself is the archive this sandbox was built
	// from, so it answers first and needs no digest check.
	if archive, ok := s.trySkillBundle(ctx, tenantID, skill); ok {
		return archive, nil
	}
	// Otherwise the definition holds the zip. It answers for this install only
	// while the digests agree: registering the skill again replaces the catalog
	// object in place, while every sandbox keeps running the image built from
	// the archive its row names. Serving the newer bytes would show the admin
	// (and read_skill) a tree that image does not have.
	if archive, err := s.sameDigestCatalogArchive(ctx, tenantID, skill); err == nil {
		return archive, nil
	}
	if strings.TrimSpace(skill.BundleSHA256) == "" {
		// A row that recorded no digest predates the catalog and has nothing to
		// check against, so the definition's copy is the only answer available.
		if archive, err := s.anyCatalogArchiveFor(ctx, tenantID, skill); err == nil {
			return archive, nil
		}
	}
	return nil, apperrors.NewNotFoundError("skill files are not available")
}

// anyCatalogArchiveFor resolves the definition an install belongs to without
// checking what it holds. It exists for rows written before the catalog, which
// carry neither a bundle reference nor a digest.
func (s *TenantSkillService) anyCatalogArchiveFor(
	ctx context.Context, tenantID uint64, skill *types.TenantSkillEntity,
) (*skillarchive.Archive, error) {
	if cid := strings.TrimSpace(skill.CatalogID); cid != "" {
		if archive, err := s.loadCatalogArchive(ctx, tenantID, cid); err == nil {
			return archive, nil
		}
	}
	return s.loadCatalogArchive(ctx, tenantID, skill.ID)
}

func (s *TenantSkillService) sameDigestCatalogArchive(
	ctx context.Context, tenantID uint64, skill *types.TenantSkillEntity,
) (*skillarchive.Archive, error) {
	if skill == nil || strings.TrimSpace(skill.BundleSHA256) == "" {
		return nil, apperrors.NewNotFoundError("skill files are not available")
	}
	cid := strings.TrimSpace(skill.CatalogID)
	if cid == "" {
		cid = skill.ID
	}
	archive, err := s.loadCatalogArchive(ctx, tenantID, cid)
	if err != nil {
		return nil, err
	}
	if !archive.MatchesSHA(skill.BundleSHA256) {
		return nil, apperrors.NewNotFoundError("skill files are not available")
	}
	return archive, nil
}

func (s *TenantSkillService) trySkillBundle(
	ctx context.Context, tenantID uint64, skill *types.TenantSkillEntity,
) (*skillarchive.Archive, bool) {
	if skill == nil || strings.TrimSpace(skill.BundleRef) == "" {
		return nil, false
	}
	cache := s.bundleCache
	if cache == nil {
		cache = newSkillBundleArchiveCache()
	}
	key := skillarchive.Key(tenantID, skill.BundleSHA256, skill.BundleRef, skill.CatalogID, skill.ID)
	archive, err := cache.Load(key, func() ([]byte, error) {
		return s.downloadSkillBundle(ctx, tenantID, skill)
	})
	return archive, err == nil
}

func (s *TenantSkillService) downloadSkillBundle(
	ctx context.Context, tenantID uint64, skill *types.TenantSkillEntity,
) ([]byte, error) {
	ref := strings.TrimSpace(skill.BundleRef)
	fs, err := s.fileServiceForTenant(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	reader, err := fs.GetFile(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("download bundle of skill %s: %w", skill.Name, err)
	}
	defer func() { _ = reader.Close() }()
	archive, err := io.ReadAll(io.LimitReader(reader, maxSkillBundleTotalBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read bundle of skill %s: %w", skill.Name, err)
	}
	if len(archive) > maxSkillBundleTotalBytes {
		return nil, fmt.Errorf("skill bundle %s is larger than the upload limit", ref)
	}
	return archive, nil
}

// safeSkillFilePath normalises a caller-supplied relative path and refuses
// anything that leaves the skill directory.
func safeSkillFilePath(relativePath string) (string, error) {
	trimmed := strings.TrimSpace(relativePath)
	if trimmed == "" {
		return "", fmt.Errorf("skill file path is required")
	}
	if strings.Contains(trimmed, "\\") {
		return "", fmt.Errorf("invalid skill file path: %s", relativePath)
	}
	if path.IsAbs(trimmed) {
		return "", fmt.Errorf("invalid skill file path: %s", relativePath)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid skill file path: %s", relativePath)
		}
	}
	clean := path.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return "", fmt.Errorf("invalid skill file path: %s", relativePath)
	}
	return clean, nil
}

func projectSkillFileContent(rel string, body []byte) *SkillFileContent {
	out := &SkillFileContent{
		Path: rel,
		Size: int64(len(body)),
	}
	if mediaType, ok := skillImageMediaType(rel); ok {
		out.MediaType = mediaType
		if len(body) > skillFileImageLimit {
			out.Encoding = skillFileEncodingBinary
			out.Binary = true
			return out
		}
		out.Encoding = skillFileEncodingBase64
		out.Content = base64.StdEncoding.EncodeToString(body)
		return out
	}
	if skillFileLooksBinary(body) {
		out.Encoding = skillFileEncodingBinary
		out.Binary = true
		return out
	}
	out.Encoding = skillFileEncodingUTF8
	if ext := strings.ToLower(path.Ext(rel)); ext != "" {
		out.MediaType = "text/plain"
		if ext == ".md" || ext == ".markdown" {
			out.MediaType = "text/markdown"
		}
	}
	if len(body) > skillFileTextLimit {
		// 在原字节切片上回退到字符边界：先整体转成字符串会为 1 MiB 的预览
		// 复制整个文件，32 MiB 的文本就是 32 MiB 的一次多余分配。
		end := skillFileTextLimit
		for end > 0 && !utf8.RuneStart(body[end]) {
			end--
		}
		out.Content = string(body[:end])
		out.Truncated = true
		return out
	}
	out.Content = string(body)
	return out
}

func skillFileLooksBinary(body []byte) bool {
	if bytes.IndexByte(body, 0) >= 0 {
		return true
	}
	return !utf8.Valid(body)
}

func skillImageMediaType(rel string) (string, bool) {
	switch strings.ToLower(path.Ext(rel)) {
	case ".png":
		return "image/png", true
	case ".jpg", ".jpeg":
		return "image/jpeg", true
	case ".gif":
		return "image/gif", true
	case ".webp":
		return "image/webp", true
	case ".bmp":
		return "image/bmp", true
	case ".ico":
		return "image/x-icon", true
	case ".svg":
		return "image/svg+xml", true
	default:
		return "", false
	}
}
