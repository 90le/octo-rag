package im

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Lock the channel row while selecting or inserting a mapping. The identity
// change trigger holds the same row lock while retiring existing mappings.
// Thus a message accepted by an old adapter cannot create a mapping for the
// new identity after that trigger has run.
func (s *Service) resolveOctoIdentitySession(
	ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID, channelID string,
) (*ChannelSession, error) {
	expected, err := validOctoOwnerIdentity(msg.octoIdentity)
	if err != nil {
		return nil, ErrScopeDenied
	}
	stableIdentity, err := octoStableMappingIdentity(msg, tenantID, agentID, channelID, expected)
	if err != nil {
		return nil, ErrScopeDenied
	}
	initialMetadata, err := newOctoSessionMetadata(stableIdentity, msg.executionScope)
	if err != nil {
		return nil, ErrScopeDenied
	}
	threadID := ""
	if msg.ChatType == ChatTypeGroup {
		threadID = msg.Extra["octo_subarea_id"]
	}
	var result *ChannelSession
	selectOrCreate := func(created *types.Session) error {
		return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var channel struct {
				Credentials             Credentials
				OwnerIdentityGeneration string
			}
			err := tx.Table("im_channels").Select("credentials, owner_identity_generation").
				Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND tenant_id = ? AND platform = ? AND deleted_at IS NULL", channelID, tenantID, "octo").
				Take(&channel).Error
			if err != nil {
				return err
			}
			var current octoOwnerIdentity
			if !validWebOwnerIdentity([]byte(channel.Credentials)) ||
				json.Unmarshal([]byte(channel.Credentials), &current) != nil ||
				current != expected || channel.OwnerIdentityGeneration != msg.octoIdentityGeneration {
				return ErrScopeDenied
			}
			lookup := func(thread string) (*ChannelSession, error) {
				var mapping ChannelSession
				err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(
					"platform = ? AND user_id = ? AND chat_id = ? AND tenant_id = ? AND agent_id = ? "+
						"AND im_channel_id = ? AND thread_id = ? AND deleted_at IS NULL",
					"octo", msg.UserID, msg.ChatID, tenantID, agentID, channelID, thread,
				).First(&mapping).Error
				return &mapping, err
			}
			var mapping *ChannelSession
			mapping, err = lookup(threadID)
			if errors.Is(err, gorm.ErrRecordNotFound) && threadID != "" {
				// Mappings written before stable identity recorded subareas in
				// metadata instead of thread_id. The native ChatID still
				// distinguishes them, so only upgrade that exact legacy row.
				mapping, err = lookup("")
			}
			if err == nil {
				upgradingLegacy := octoMetadataStableIdentity(mapping.Metadata) == ""
				if metadata, matched := matchOctoSessionMetadata(mapping, stableIdentity, msg.executionScope); matched {
					if !jsonEqual(mapping.Metadata, metadata) || mapping.ThreadID != threadID {
						update := tx.Model(&ChannelSession{}).Where(
							"id = ? AND tenant_id = ? AND im_channel_id = ? AND deleted_at IS NULL",
							mapping.ID, tenantID, channelID,
						).Updates(map[string]any{"metadata": metadata, "thread_id": threadID})
						if update.Error != nil && !upgradingLegacy {
							return update.Error
						}
						if update.Error == nil && update.RowsAffected != 1 && !upgradingLegacy {
							return ErrScopeDenied
						}
						// Explicit tests may make the optional metadata upgrade
						// unwritable. The exact legacy scope was already
						// verified, so keep it usable for this turn with the
						// normalized copy without claiming it was persisted.
						if update.Error != nil || update.RowsAffected != 1 {
							logger.Warnf(ctx, "[IM] Octo mapping metadata upgrade was not persisted")
						}
						mapping.Metadata = metadata
						mapping.ThreadID = threadID
					}
					result = mapping
					return nil
				}
			}
			if err == nil {
				if err = tx.Delete(mapping).Error; err != nil {
					return err
				}
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
			if created == nil {
				return nil
			}
			mapping = &ChannelSession{
				Platform: "octo", UserID: msg.UserID, ChatID: msg.ChatID, SessionID: created.ID,
				TenantID: tenantID, AgentID: agentID, IMChannelID: channelID,
				ThreadID: threadID, Metadata: initialMetadata,
			}
			if err := tx.Create(mapping).Error; err != nil {
				return err
			}
			result = mapping
			return nil
		})
	}
	if err := selectOrCreate(nil); err != nil {
		return nil, err
	}
	if result != nil {
		return result, nil
	}
	created, err := s.sessionService.CreateSession(types.WithOctoSessionCreation(ctx), &types.Session{
		TenantID: tenantID, Title: imInitialSessionTitle(msg, buildUserSessionTitle),
		Description: "Auto-created from octo IM integration",
	})
	if err != nil {
		return nil, err
	}
	err = selectOrCreate(created)
	if err != nil || result == nil || result.SessionID != created.ID {
		if cleanupErr := s.db.WithContext(ctx).Where("id = ?", created.ID).Delete(created).Error; cleanupErr != nil {
			return nil, fmt.Errorf("cleanup unused session: %w", cleanupErr)
		}
	}
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, ErrScopeDenied
	}
	return result, nil
}

func jsonEqual(left, right []byte) bool {
	return bytes.Equal(left, right)
}
