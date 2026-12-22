package octo

import (
	"context"
	"encoding/json"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type batchObjectKey struct{}

func (b *batchTransfer) key(hash string) string {
	return batchDigest([]string{"octo.original.batch.v1", b.row.RootMessageID, hash})
}

func (b *batchTransfer) sign() {
	raw, _ := json.Marshal(b.list)
	b.row.Manifest = string(raw)
	b.row.ManifestHash = batchDigest(b.list)
}

// intersect keeps the original physical names, even if one of two equal
// sources is revoked. It never adds a later upload or substitutes a revision.
func (b *batchTransfer) intersect(root batchManifest) error {
	if root.Audience != b.list.Audience || root.KB != b.list.KB || root.Folder != b.list.Folder || root.Partial != b.list.Partial {
		return errBatchUnavailable
	}
	current := map[string]batchEntry{}
	for _, item := range b.list.Items {
		current[item.KnowledgeID] = item
	}
	b.list.Items = nil
	b.list.Omitted = root.Omitted
	for _, old := range root.Items {
		item, ok := current[old.KnowledgeID]
		item.Path = old.Path
		if !ok || item != old {
			if !root.Partial {
				return errBatchUnavailable
			}
			b.list.Omitted++
			continue
		}
		b.list.Items = append(b.list.Items, old)
	}
	if len(b.list.Items) == 0 {
		return errBatchUnavailable
	}
	return nil
}

// Bind each recovery to the original native message. The root pointer fences
// concurrent retries. Only a terminal predecessor can yield to another turn.
func (b *batchTransfer) freeze(ctx context.Context, db *gorm.DB) error {
	b.sign()
	row := &b.row
	return db.WithContext(ctx).Session(&gorm.Session{Logger: logger.Discard}).Transaction(func(tx *gorm.DB) error {
		scope := func() *gorm.DB { return tx.Where("tenant_id=? AND channel_id=?", row.TenantID, row.ChannelID) }
		if row.SourceMessageID == row.RootMessageID {
			insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(row)
			if insert.Error != nil {
				return insert.Error
			}
		}
		var root batchRow
		if err := scope().Clauses(clause.Locking{Strength: "UPDATE"}).Where("source_message_id=?", row.RootMessageID).Take(&root).Error; err != nil {
			return errBatchUnavailable
		}
		var original batchManifest
		if root.SourceMessageID != root.RootMessageID || json.Unmarshal([]byte(root.Manifest), &original) != nil || batchDigest(original) != root.ManifestHash {
			return errBatchUnavailable
		}
		if row.SourceMessageID != row.RootMessageID {
			if err := b.intersect(original); err != nil {
				return err
			}
			b.sign()
		}
		if root.ActiveMessageID == row.SourceMessageID {
			var existing batchRow
			if scope().Where("source_message_id=? AND root_message_id=?", row.SourceMessageID, row.RootMessageID).Take(&existing).Error != nil || existing.ManifestHash != row.ManifestHash || existing.Manifest != row.Manifest {
				return errBatchUnavailable
			}
		} else {
			if row.SourceMessageID == row.RootMessageID {
				return errBatchUnavailable
			}
			var inbox Inbox
			if scope().Where("message_id=? AND state IN ?", root.ActiveMessageID, []string{"delivered", "failed"}).Take(&inbox).Error != nil {
				return errBatchUnavailable
			}
			if err := tx.Create(row).Error; err != nil {
				return errBatchUnavailable
			}
			moved := scope().Model(&batchRow{}).Where("source_message_id=? AND active_message_id=?", row.RootMessageID, root.ActiveMessageID).Update("active_message_id", row.SourceMessageID)
			if moved.Error != nil || moved.RowsAffected != 1 {
				return errBatchUnavailable
			}
		}
		// File delivery remains the sole authority for actual side effects.
		var receipts []fileDeliveryEntry
		err := scope().Where("source_message_id IN (?) AND file_key <> ?", scope().Model(&batchRow{}).Select("source_message_id").Where("root_message_id=?", row.RootMessageID), fileDeliveryTurnKey).Find(&receipts).Error
		if err != nil {
			return err
		}
		known := map[string]string{}
		if original.Partial {
			for _, item := range original.Items {
				known[b.key(item.SHA256)] = item.SHA256
			}
		} else {
			known[b.key("archive")] = "archive"
		}
		for _, receipt := range receipts {
			if known[receipt.FileKey] == "" {
				return errBatchUncertain
			}
			switch receipt.State {
			case "sent":
				if receipt.PlatformMessageID == "" || receipt.ContentHash == "" || receipt.ClientMsgNo == "" {
					return errBatchUncertain
				}
				if b.sent[receipt.FileKey] || (original.Partial && receipt.ContentHash != known[receipt.FileKey]) {
					return errBatchUncertain
				}
				b.sent[receipt.FileKey] = true
			case "failed":
			default:
				return errBatchUncertain
			}
		}
		return nil
	})
}

func (b *batchTransfer) active(ctx context.Context, db *gorm.DB) bool {
	var count int64
	return db.WithContext(ctx).Model(&batchRow{}).Where("tenant_id=? AND channel_id=? AND source_message_id=? AND active_message_id=?", b.row.TenantID, b.row.ChannelID, b.row.RootMessageID, b.row.SourceMessageID).Count(&count).Error == nil && count == 1
}
