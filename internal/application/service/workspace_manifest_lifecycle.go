package service

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workspaceDelivery struct {
	ScopeKey, RevisionID, MessageID, ArtifactSHA256 string
	ArtifactIndex                                   int
}

func (workspaceDelivery) TableName() string { return "octo_workspace_deliveries" }

// BindDelivery only associates an already persisted message artifact. It never
// sends anything, nor does it let a new revision retarget an old message slot.
func (s *WorkspaceManifestStore) BindDelivery(ctx context.Context, scope WorkspaceScope, revisionID, messageID string, index int, digest string) error {
	if !workspaceID(messageID) || index < 0 || !workspaceHash.MatchString(digest) {
		return ErrWorkspaceManifest
	}
	return s.within(ctx, scope, "bind", func(tx *gorm.DB, h workspaceHead) error {
		revision, err := s.load(ctx, tx, scope, h, revisionID, "read")
		if err != nil {
			return err
		}
		var artifact types.MessageArtifactRecord
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(
			"session_id = ? AND message_id = ? AND position = ? AND deleted_at IS NULL",
			scope.SessionID, messageID, index).Take(&artifact).Error; err != nil || artifact.ContentHash != digest {
			return ErrWorkspaceUnavailable
		}
		// Only exact revision members can be associated. Exported derivatives
		// require a separate trusted provenance record before linking.
		member := false
		for _, file := range revision.Files {
			if file.Resource == artifact.URL && file.SHA256 == artifact.ContentHash && file.Size == artifact.FileSize {
				member = true
				break
			}
		}
		if !member || revision.TurnID != messageID {
			return ErrWorkspaceConflict
		}
		revision.Delivery = &WorkspaceDeliveryRef{MessageID: messageID, ArtifactIndex: index, SHA256: digest}
		if _, err = s.permit(ctx, tx, scope, "bind", revision); err != nil {
			return err
		}
		link := workspaceDelivery{ScopeKey: h.ScopeKey, RevisionID: revisionID, MessageID: messageID, ArtifactIndex: index, ArtifactSHA256: digest}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&link).Error; err != nil {
			return err
		}
		var saved workspaceDelivery
		if err := tx.Where("message_id = ? AND artifact_index = ?", messageID, index).Take(&saved).Error; err != nil || saved != link {
			return ErrWorkspaceConflict
		}
		return nil
	})
}

// Usage counts a version only once per project, regardless of shared objects
// in other projects or artifacts. Recycle-bin revisions still retain claims.
func (s *WorkspaceManifestStore) Usage(ctx context.Context, scope WorkspaceScope) (int64, error) {
	var used int64
	err := s.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
		versions := tx.Model(&workspaceClaim{}).Select("file_id, version_id, MAX(byte_size) AS size_bytes").
			Where("scope_key = ?", h.ScopeKey).Group("file_id, version_id")
		return tx.Table("(?) AS versions", versions).Select("COALESCE(SUM(size_bytes),0)").Scan(&used).Error
	})
	if err != nil {
		return 0, err
	}
	return used, nil
}

// Retire removes the revision's logical claims only after an authorized expiry
// decision. No provider delete runs here. Retain the operation tombstone so
// retries cannot resurrect a revision or reclaim an unrelated owner's bytes.
func (s *WorkspaceManifestStore) Retire(ctx context.Context, scope WorkspaceScope, id string) error {
	return s.within(ctx, scope, "retire", func(tx *gorm.DB, h workspaceHead) error {
		if id == "" || id == h.CurrentID {
			return ErrWorkspaceConflict
		}
		var row workspaceRevision
		if err := tx.Where("scope_key = ? AND id = ?", h.ScopeKey, id).Take(&row).Error; err != nil {
			return ErrWorkspaceUnavailable
		}
		if row.RetiredAt != nil {
			return nil
		}
		if _, err := s.permit(ctx, tx, scope, "retire", &WorkspaceManifest{RevisionID: id, Sequence: row.SequenceNo}); err != nil {
			return err
		}
		if s.audit {
			if err := releaseWorkspaceUsage(tx, scope, h, id); err != nil {
				return err
			}
		}
		if err := tx.Where("scope_key = ? AND revision_id = ?", h.ScopeKey, id).Delete(&workspaceClaim{}).Error; err != nil {
			return err
		}
		if err := tx.Where("tenant_id = ? AND owner_type = ? AND owner_id = ?", scope.TenantID, types.ResourceOwnerWorkspaceRevision, id).Delete(&types.ResourceBinding{}).Error; err != nil {
			return err
		}
		update := tx.Model(&workspaceRevision{}).Where("scope_key = ? AND id = ? AND retired_at IS NULL", h.ScopeKey, id).
			Updates(map[string]any{"retired_at": time.Now().UTC(), "manifest_json": ""})
		if update.Error != nil {
			return update.Error
		}
		if update.RowsAffected != 1 {
			return errors.New("workspace retirement lost")
		}
		return nil
	})
}
