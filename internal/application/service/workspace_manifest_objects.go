package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"gorm.io/gorm"
)

// WorkspaceObjectDirectory is the reserved namespace used with the physical
// FileService.SaveFile. Do not use SaveBytes (its exports URLs are shareable)
// or the knowledge binder. Register the physical result with its size and hash.
const WorkspaceObjectDirectory = "workspace"

func workspaceObjectLocation(tx *gorm.DB, obj types.StoredResource) bool {
	raw := obj.PhysicalPath
	if obj.LocationHash != resourceLocationHash(raw) || strings.ContainsAny(raw, "\\%?#\x00") ||
		utils.ValidateStoragePathTenant(raw, obj.TenantID) != nil {
		return false
	}
	backend, inner, scoped := types.ParseStorageBackendPath(raw)
	if scoped {
		if !workspaceID(backend) || strings.ContainsAny(backend, ":/") || backend == "." || backend == ".." ||
			backend != obj.StorageBackendID || strings.HasPrefix(inner, "storage://") {
			return false
		}
		var count int64
		if tx.Model(&types.StorageBackend{}).Where("tenant_id = ? AND id = ? AND provider = ? AND status = ?",
			obj.TenantID, backend, obj.Provider, types.StorageBackendStatusActive).Count(&count).Error != nil || count != 1 {
			return false
		}
		raw = inner
	} else if obj.StorageBackendID != "" || obj.Provider != "local" {
		return false
	}
	provider, relative, ok := strings.Cut(raw, "://")
	if !ok || provider == "" || provider != obj.Provider || types.ParseProviderScheme(raw) != provider ||
		!safeWorkspacePath(relative) {
		return false
	}
	parts := strings.Split(relative, "/")
	n := len(parts)
	if n < 3 || (provider == "local" && n != 3) || parts[n-3] != strconv.FormatUint(obj.TenantID, 10) ||
		parts[n-2] != WorkspaceObjectDirectory {
		return false
	}
	for i, part := range parts {
		if !workspaceID(part) || strings.EqualFold(part, "exports") {
			return false
		}
		if i < n-3 {
			if _, err := strconv.ParseUint(part, 10, 64); err == nil {
				return false
			}
		}
	}
	return true
}

type (
	workspaceObjectReadKey struct{}
	workspaceObject        struct {
		ID, LocationHash, PhysicalPath, ContentHash string
		Size                                        int64
	}
)

func (s *WorkspaceManifestStore) verifyBytes(ctx context.Context, objects map[string]workspaceObject) error {
	for _, obj := range objects {
		if err := ctx.Err(); err != nil {
			return err
		}
		reader, err := s.files.GetFile(context.WithValue(ctx, workspaceObjectReadKey{}, obj.PhysicalPath), obj.PhysicalPath)
		if err != nil || reader == nil {
			return ErrWorkspaceUnavailable
		}
		h := sha256.New()
		n, readErr := io.Copy(h, io.LimitReader(reader, obj.Size+1))
		closeErr := reader.Close()
		if readErr != nil || closeErr != nil || n != obj.Size || hex.EncodeToString(h.Sum(nil)) != obj.ContentHash {
			return ErrWorkspaceUnavailable
		}
	}
	return nil
}

func (s *WorkspaceManifestStore) prior(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, h workspaceHead, op, digest string) (*WorkspaceManifest, error) {
	var prior workspaceRevision
	err := tx.Where("scope_key = ? AND operation_id = ?", h.ScopeKey, op).Take(&prior).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if prior.PayloadHash != digest {
		return nil, ErrWorkspaceConflict
	}
	return s.load(ctx, tx, scope, h, prior.ID, "read")
}

// A live binding and claim on the exact immutable version are required for
// reuse. A resource that merely has the same name or digest is not sufficient.
func workspaceReusable(tx *gorm.DB, scopeKey string, file WorkspaceFile, obj workspaceObject) (bool, error) {
	var n int64
	err := tx.Table("octo_workspace_claims AS wc").
		Joins("JOIN resource_bindings AS rb ON rb.resource_id = wc.resource_id AND rb.owner_type = ? AND rb.owner_id = wc.revision_id", types.ResourceOwnerWorkspaceRevision).
		Where("wc.scope_key = ? AND wc.file_id = ? AND wc.version_id = ? AND wc.resource_id = ? AND wc.location_hash = ? AND wc.byte_size = ?", scopeKey, file.FileID, file.VersionID, obj.ID, obj.LocationHash, obj.Size).
		Count(&n).Error
	return n > 0, err
}
