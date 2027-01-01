package im

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
	msg.octoSessionIdleRotatedTTL = 0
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
	threadID, ok := octoCanonicalSubarea(msg)
	if !ok {
		return nil, ErrScopeDenied
	}
	var result *ChannelSession
	var rotatedIdleTTL time.Duration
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
				current != expected || !octoOwnerGenerationMatches(channel.OwnerIdentityGeneration, msg.octoIdentityGeneration) {
				return ErrScopeDenied
			}
			idleTTL := octoSessionIdleTTLFromCredentials(channel.Credentials)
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
			idleExpired := false
			if err == nil {
				upgradingLegacy := octoMetadataStableIdentity(mapping.Metadata) == ""
				legacyProven := octoLegacyNativeOwnershipProven(
					tx, mapping, msg, tenantID, agentID, channelID, expected, threadID,
				)
				if metadata, matched := matchOctoSessionMetadata(mapping, stableIdentity, msg.executionScope, legacyProven); matched {
					if idleTTL > 0 && s.isOctoMappingIdleExpired(ctx, tx, msg, tenantID, channelID, mapping, idleTTL) {
						idleExpired = true
					} else {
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
			}
			if err == nil {
				if idleExpired && created == nil {
					// Defer soft-deleting the expired mapping until the replacement
					// session has been created so the rotation commits atomically
					// and CreateSession failures never strand the old mapping.
					return nil
				}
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
			if idleExpired {
				rotatedIdleTTL = idleTTL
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
	if rotatedIdleTTL > 0 && result.SessionID == created.ID {
		msg.octoSessionIdleRotatedTTL = rotatedIdleTTL
	}
	return result, nil
}

func jsonEqual(left, right []byte) bool {
	return bytes.Equal(left, right)
}

// Octo v1 mappings did not carry a stable identity. They may still be upgraded
// after an unrelated authorization change only when the active channel lock,
// mapping tuple and current native Scope describe the same original owner.
func octoLegacyNativeOwnershipProven(
	tx *gorm.DB, mapping *ChannelSession, msg *IncomingMessage, tenantID uint64,
	agentID, channelID string, owner octoOwnerIdentity, threadID string,
) bool {
	if tx == nil || mapping == nil || msg == nil || mapping.TenantID != tenantID ||
		mapping.Platform != string(platformOcto) || mapping.UserID != msg.UserID ||
		mapping.AgentID != agentID || mapping.IMChannelID != channelID || mapping.Status != "active" ||
		msg.executionScope == nil || msg.executionScope.AccountID != owner.AccountID {
		return false
	}
	if msg.ChatType == ChatTypeDirect {
		return msg.ChatID == "" && mapping.ChatID == "" && mapping.ThreadID == "" &&
			msg.ThreadID == "" && msg.Extra["octo_group_id"] == "" && msg.Extra["octo_subarea_id"] == "" &&
			msg.executionScope.ScopeID == "dm:"+msg.UserID
	}
	if msg.ChatType != ChatTypeGroup {
		return false
	}
	group := msg.Extra["octo_group_id"]
	subarea, ok := octoCanonicalSubarea(msg)
	if !ok {
		return false
	}
	if group == "" || msg.ChatID == "" || mapping.ChatID != msg.ChatID ||
		threadID != subarea || (mapping.ThreadID != "" && mapping.ThreadID != subarea) ||
		msg.executionScope.ScopeID == "" || mapping.CreatedAt.IsZero() {
		return false
	}
	var count int64
	err := tx.Table("octo_scopes").
		Where("tenant_id = ? AND id = ? AND account_id = ? AND group_id = ? AND subarea_id = ? AND created_at IS NOT NULL AND created_at <= ?",
			tenantID, msg.executionScope.ScopeID, owner.AccountID, group, subarea, mapping.CreatedAt).
		Count(&count).Error
	return err == nil && count == 1
}
