package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type retentionCandidate struct {
	ID        string
	MessageID string
	MappingID string
}

// PurgeExpiredArtifacts soft-deletes un-favorited, un-staged message artifacts
// created after the retention rollout timestamp once their retention window has
// elapsed. Pre-migration history, favorited versions, and in-flight channel
// outputs are always preserved; failed deliveries keep the full retention window.
func (r *messageRepository) PurgeExpiredArtifacts(
	ctx context.Context, now time.Time, retentionDays, batchSize int,
) (int, error) {
	if r == nil || r.db == nil || retentionDays <= 0 {
		return 0, nil
	}
	if batchSize <= 0 {
		batchSize = 200
	}
	db := r.db.WithContext(ctx)
	if !db.Migrator().HasTable("octo_artifact_retention") {
		return 0, nil
	}
	var retention struct {
		StartsAt time.Time `gorm:"column:starts_at"`
	}
	if err := db.Table("octo_artifact_retention").Where("id = 1").Take(&retention).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return 0, nil
		}
		return 0, err
	}
	if retention.StartsAt.IsZero() {
		return 0, nil
	}

	utcNow := now.UTC()
	cutoff := utcNow.AddDate(0, 0, -retentionDays)
	var candidates []retentionCandidate
	err := db.Table("message_artifacts AS ma").
		Select("ma.id AS id, ma.message_id AS message_id, COALESCE(ics.id, '') AS mapping_id").
		Joins("LEFT JOIN im_channel_sessions AS ics ON ics.session_id = ma.session_id AND ics.platform = ?", "octo").
		Where("ma.deleted_at IS NULL AND ma.created_at > ? AND ma.created_at <= ?", retention.StartsAt.UTC(), cutoff).
		Where(`NOT EXISTS (
			SELECT 1 FROM octo_artifact_favorites AS fav
			WHERE fav.session_id = ma.session_id
				AND fav.message_id = ma.message_id
				AND fav.position = ma.position
				AND fav.content_hash = ma.content_hash
		)`).
		Order("ma.created_at ASC, ma.id ASC").
		Limit(batchSize).
		Scan(&candidates).Error
	if err != nil || len(candidates) == 0 {
		return 0, err
	}

	purged := 0
	for _, candidate := range candidates {
		err := db.Transaction(func(tx *gorm.DB) error {
			var row types.MessageArtifactRecord
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND deleted_at IS NULL", candidate.ID).
				Take(&row).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return nil
				}
				return err
			}
			// Re-verify favorite exclusion inside the row lock in case a concurrent
			// bookmark happened after the candidate scan.
			var favCount int64
			if err := tx.Table("octo_artifact_favorites").
				Where("session_id = ? AND message_id = ? AND position = ? AND content_hash = ?",
					row.SessionID, row.MessageID, row.Position, row.ContentHash).
				Count(&favCount).Error; err != nil {
				return err
			}
			if favCount > 0 {
				return nil
			}
			if candidate.MappingID != "" {
				if err := protectStagedArtifacts(tx, candidate.MappingID, []types.MessageArtifactRecord{row}); err != nil {
					// In-flight staged outputs or unreadable IM metadata must never be
					// purged automatically; leave untouched and continue scanning.
					return nil
				}
			}
			res := tx.Model(&types.MessageArtifactRecord{}).
				Where("id = ? AND deleted_at IS NULL", row.ID).
				Update("deleted_at", utcNow)
			if res.Error != nil {
				return res.Error
			}
			purged += int(res.RowsAffected)
			return nil
		})
		if err != nil {
			return purged, err
		}
	}
	return purged, nil
}
