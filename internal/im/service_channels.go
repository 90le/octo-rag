package im

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

// GetChannelAdapter returns the adapter and channel config for a given channel ID.
func (s *Service) GetChannelAdapter(channelID string) (Adapter, *IMChannel, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cs, ok := s.channels[channelID]
	if !ok {
		return nil, nil, false
	}
	return cs.Adapter, cs.Channel, true
}

// EnsureChannelAdapter loads the durable channel row before serving a webhook
// callback. This prevents a replica that missed an invalidation event from
// verifying or processing the callback with stale credentials/configuration.
func (s *Service) EnsureChannelAdapter(channelID string) (Adapter, *IMChannel, error) {
	fresh, err := s.GetChannelByID(channelID)
	if err != nil {
		// A deleted channel may still exist in this replica's runtime map. Do
		// not tear down a healthy runtime on a transient database failure.
		if errors.Is(err, gorm.ErrRecordNotFound) {
			s.StopChannel(channelID)
		}
		return nil, nil, err
	}
	if !fresh.Enabled {
		s.StopChannel(channelID)
		return nil, fresh, ErrChannelDisabled
	}

	adapter, cached, ok := s.GetChannelAdapter(channelID)
	if !ok || !sameChannelRuntimeConfig(cached, fresh) {
		if err := s.StartChannel(fresh); err != nil {
			return nil, fresh, err
		}
		adapter, cached, ok = s.GetChannelAdapter(channelID)
		if !ok {
			return nil, fresh, fmt.Errorf("channel adapter is not active on this instance")
		}
	}
	return adapter, cached, nil
}

// sameChannelRuntimeConfig compares every field that affects adapter creation
// or message routing. It intentionally does not compare UpdatedAt: PostgreSQL
// timestamp precision can differ from the in-memory value assigned by GORM,
// which would otherwise rebuild webhook adapters on every callback.
func sameChannelRuntimeConfig(cached, fresh *IMChannel) bool {
	if cached == nil || fresh == nil {
		return false
	}
	return cached.ID == fresh.ID &&
		cached.TenantID == fresh.TenantID &&
		cached.AgentID == fresh.AgentID &&
		cached.Platform == fresh.Platform &&
		cached.Enabled == fresh.Enabled &&
		cached.Mode == fresh.Mode &&
		cached.OutputMode == fresh.OutputMode &&
		cached.Locale == fresh.Locale &&
		cached.KnowledgeBaseID == fresh.KnowledgeBaseID &&
		cached.SessionMode == fresh.SessionMode &&
		cached.sameRuntimeIdentity(fresh)
}

func equalChannelCredentials(left, right Credentials) bool {
	var leftValue, rightValue any
	if err := json.Unmarshal(left, &leftValue); err != nil {
		return string(left) == string(right)
	}
	if err := json.Unmarshal(right, &rightValue); err != nil {
		return false
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

// GetChannelByID loads a channel from the database.
func (s *Service) GetChannelByID(channelID string) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND deleted_at IS NULL", channelID).First(&ch).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// GetChannelByIDAndTenant loads a channel from the database, scoped to a specific tenant.
func (s *Service) GetChannelByIDAndTenant(channelID string, tenantID uint64) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).First(&ch).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// ── CRUD operations for IM channels ──

// ListChannelsByAgent returns all channels for a given agent within a tenant.
func (s *Service) ListChannelsByAgent(agentID string, tenantID uint64) ([]IMChannel, error) {
	var channels []IMChannel
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Order("created_at DESC").Find(&channels).Error; err != nil {
		return nil, err
	}
	statuses := make(map[string]*ChannelRuntimeStatus, len(channels))
	for i := range channels {
		channels[i].RuntimeStatus = s.channelRuntimeStatus(channels[i].ID, channels[i].Enabled)
		statuses[channels[i].ID] = channels[i].RuntimeStatus
	}
	s.attachRuntimeEventCounts(context.Background(), tenantID, statuses)
	return channels, nil
}

// ChannelWithAgent augments an IMChannel summary with its owning agent's display name.
// Credentials are intentionally omitted so this type is safe to return from the
// tenant-scoped list endpoint.
type ChannelWithAgent struct {
	RuntimeStatus *ChannelRuntimeStatus `json:"runtime_status,omitempty" gorm:"-"`
	PrivateAccess *OctoPrivateSummary   `json:"private_access,omitempty" gorm:"-"`
	Credentials   Credentials           `json:"-"`
	KnowledgeID   string                `json:"-" gorm:"column:knowledge_base_id"`
	ID            string                `json:"id"`
	TenantID      uint64                `json:"tenant_id"`
	AgentID       string                `json:"agent_id"`
	AgentName     string                `json:"agent_name"`
	Platform      string                `json:"platform"`
	Name          string                `json:"name"`
	Enabled       bool                  `json:"enabled"`
	Mode          string                `json:"mode"`
	OutputMode    string                `json:"output_mode"`
	Locale        string                `json:"locale"`
	SessionMode   string                `json:"session_mode"`
	BotIdentity   string                `json:"bot_identity"`
	CreatedAt     time.Time             `json:"created_at"`
	UpdatedAt     time.Time             `json:"updated_at"`
}

// ListChannelsByTenant returns all non-deleted IM channels in the given tenant,
// joined with custom_agents.name. Built-in agent names are re-localized from
// YAML i18n using ctx (the DB column may be empty or frozen in the writer's
// language). Channels whose custom agent was soft-deleted are excluded so
// overview lists stay consistent after agent removal.
func (s *Service) ListChannelsByTenant(ctx context.Context, tenantID uint64) ([]ChannelWithAgent, error) {
	builtinIDs := types.GetBuiltinAgentIDs()
	var rows []ChannelWithAgent
	columns := `c.id, c.tenant_id, c.agent_id,
                COALESCE(a.name, '') AS agent_name,
                c.platform, c.name, c.enabled, c.mode, c.output_mode, c.locale,
                c.session_mode, c.bot_identity, c.created_at, c.updated_at`
	role, _ := ctx.Value(types.TenantRoleContextKey).(types.TenantRole)
	if role.HasPermission(types.TenantRoleAdmin) {
		columns += ", c.credentials, c.knowledge_base_id"
	}
	q := s.db.Table("im_channels AS c").Select(columns).
		Joins(`LEFT JOIN custom_agents AS a
               ON a.id = c.agent_id AND a.tenant_id = c.tenant_id AND a.deleted_at IS NULL`).
		Where("c.tenant_id = ? AND c.deleted_at IS NULL", tenantID)
	if len(builtinIDs) > 0 {
		q = q.Where("a.id IS NOT NULL OR c.agent_id IN ?", builtinIDs)
	} else {
		q = q.Where("a.id IS NOT NULL")
	}
	err := q.Order("c.created_at DESC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	relocalizeBuiltinChannelAgentNames(ctx, rows)
	isAdmin := role.HasPermission(types.TenantRoleAdmin)
	statuses := make(map[string]*ChannelRuntimeStatus, len(rows))
	for i := range rows {
		rows[i].Locale = types.NormalizeSupportedLocale(rows[i].Locale)
		status := s.channelRuntimeStatus(rows[i].ID, rows[i].Enabled)
		if !isAdmin {
			status = cloneRuntimeStatusWithoutDiagnostics(status)
		}
		rows[i].RuntimeStatus = status
		statuses[rows[i].ID] = rows[i].RuntimeStatus
		rows[i].attachPrivateSummary(role)
		rows[i].Credentials = nil
		rows[i].BotIdentity = sanitizeBotIdentityForResponse(rows[i].BotIdentity)
	}
	s.attachRuntimeEventCounts(ctx, tenantID, statuses)
	return rows, nil
}

// relocalizeBuiltinChannelAgentNames overlays YAML i18n names onto overview
// rows for built-in agents. Custom agents are left unchanged.
func relocalizeBuiltinChannelAgentNames(ctx context.Context, rows []ChannelWithAgent) {
	for i := range rows {
		if a := types.GetBuiltinAgentWithContext(ctx, rows[i].AgentID, rows[i].TenantID); a != nil && a.Name != "" {
			rows[i].AgentName = a.Name
		}
	}
}

// CreateChannel creates a new IM channel and optionally starts it.
// Returns a duplicate_bot error if the bot identity is already used by another channel.
func (s *Service) CreateChannel(channel *IMChannel) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if err := s.checkDuplicateBot(channel, ""); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if channel.CreatedAt.IsZero() {
		channel.CreatedAt = now
	}
	if channel.UpdatedAt.IsZero() {
		channel.UpdatedAt = now
	}
	if err := s.db.Create(channel).Error; err != nil {
		return err
	}
	if channel.isOcto() {
		if err := s.db.First(channel, "id = ?", channel.ID).Error; err != nil {
			return err
		}
	}
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Created channel %s but failed to start: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// SetChannelAgentID validates and assigns a new agent for an existing channel.
func (s *Service) SetChannelAgentID(ctx context.Context, channel *IMChannel, agentID string) error {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return fmt.Errorf("agent_id is required")
	}
	agent, err := s.agentService.GetAgentByID(ctx, agentID)
	if err != nil {
		return err
	}
	if agent == nil || agent.TenantID != channel.TenantID {
		return fmt.Errorf("agent not found")
	}
	channel.AgentID = agentID
	return nil
}

// SetChannelKnowledgeBaseID binds the KB that IM files are saved into. It must
// belong to the channel's workspace, which writes into it, and to a KB-restricted
// API key's allow-list; a foreign ID would create records in (and read the
// configuration of) another workspace's KB. An empty ID clears the binding.
func (s *Service) SetChannelKnowledgeBaseID(ctx context.Context, channel *IMChannel, kbID string) error {
	kbID = strings.TrimSpace(kbID)
	if kbID == "" {
		channel.KnowledgeBaseID = ""
		return nil
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbID); err != nil {
		return fmt.Errorf("knowledge base not found")
	}
	if s.kbService == nil {
		return fmt.Errorf("knowledge base not found")
	}
	kb, err := s.kbService.GetKnowledgeBaseByIDOnly(ctx, kbID)
	if err != nil || kb == nil || kb.TenantID != channel.TenantID {
		return fmt.Errorf("knowledge base not found")
	}
	channel.KnowledgeBaseID = kbID
	return nil
}

// UpdateChannel updates a channel and restarts it if needed.
// Returns a duplicate_bot error if the bot identity is already used by another channel.
func (s *Service) UpdateChannel(channel *IMChannel) error {
	return s.updateChannel(channel, time.Time{})
}

// UpdateChannelIfUnchanged updates a channel only when its stored updated_at
// still matches expectedRevision. An empty revision falls back to the
// revision loaded with channel. Stale writes return ErrChannelConflict.
func (s *Service) UpdateChannelIfUnchanged(channel *IMChannel, expectedRevision string) error {
	expected, err := parseChannelRevision(expectedRevision)
	if err != nil {
		return err
	}
	return s.updateChannel(channel, expected)
}

func (s *Service) updateChannel(channel *IMChannel, expected time.Time) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if err := s.checkDuplicateBot(channel, channel.ID); err != nil {
		return err
	}
	if err := channel.BeforeSave(s.db); err != nil {
		return err
	}
	if channel.isOcto() {
		restart, err := s.updateOctoChannel(channel, expected)
		if err != nil || !restart {
			return err
		}
	} else {
		if err := s.updateNonOctoChannel(channel, expected, map[string]any{
			"name":              channel.Name,
			"mode":              channel.Mode,
			"output_mode":       channel.OutputMode,
			"locale":            channel.Locale,
			"session_mode":      channel.SessionMode,
			"knowledge_base_id": channel.KnowledgeBaseID,
			"enabled":           channel.Enabled,
			"agent_id":          channel.AgentID,
			"bot_identity":      channel.BotIdentity,
			"credentials":       channel.Credentials,
		}); err != nil {
			return err
		}
	}
	// Restart channel: stop old, start new if enabled
	s.StopChannel(channel.ID)
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Updated channel %s but failed to restart: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// updateNonOctoChannel applies a tenant/deleted-scoped conditional UPDATE.
// The transaction reads the row under a lock and the UPDATE repeats
// updated_at = previous so SQLite (which ignores FOR UPDATE) cannot let two
// deferred transactions overwrite each other. The stored timestamp is read
// back so the caller returns the database-normalized revision.
func (s *Service) updateNonOctoChannel(channel *IMChannel, expected time.Time, columns map[string]any) error {
	return s.db.WithContext(context.Background()).Transaction(func(tx *gorm.DB) error {
		var current struct {
			UpdatedAt time.Time
		}
		err := tx.Model(&IMChannel{}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("updated_at").
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channel.ID, channel.TenantID).
			Take(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return gorm.ErrRecordNotFound
		}
		if err != nil {
			return err
		}
		guard := expected
		if guard.IsZero() {
			guard = channel.UpdatedAt
		}
		if !guard.IsZero() && !current.UpdatedAt.Equal(guard) {
			return ErrChannelConflict
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.After(current.UpdatedAt.UTC()) {
			now = current.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		}
		columns["updated_at"] = now
		write := tx.Model(&IMChannel{}).
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channel.ID, channel.TenantID)
		if !current.UpdatedAt.IsZero() {
			// Legacy rows may have a NULL updated_at; equality with NULL would
			// never match. All rows written by this service have a timestamp.
			write = write.Where("updated_at = ?", current.UpdatedAt)
		}
		res := write.UpdateColumns(columns)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrChannelConflict
		}
		var persisted struct {
			UpdatedAt time.Time
		}
		if err := tx.Model(&IMChannel{}).Select("updated_at").
			Where("id = ? AND tenant_id = ?", channel.ID, channel.TenantID).
			Take(&persisted).Error; err != nil {
			return err
		}
		channel.UpdatedAt = persisted.UpdatedAt
		return nil
	})
}

// UpdateChannelMetadata updates non-credential fields on an existing channel
// without touching credentials in the database. This prevents metadata-only
// edits from clobbering encrypted credentials (or concurrent credential
// rotations) when SYSTEM_AES_KEY is temporarily unavailable or rotated.
// When modeChanged is true and credentials are readable, bot_identity is also
// recomputed and checked for duplicates.
func (s *Service) UpdateChannelMetadata(channel *IMChannel, modeChanged bool) error {
	return s.updateChannelMetadata(channel, modeChanged, time.Time{})
}

// UpdateChannelMetadataIfUnchanged is UpdateChannelMetadata guarded by the
// loaded updated_at revision. It accepts the same RFC3339Nano token as the
// channel read endpoints and returns ErrChannelConflict on stale writes.
func (s *Service) UpdateChannelMetadataIfUnchanged(
	channel *IMChannel, modeChanged bool, expectedRevision string,
) error {
	expected, err := parseChannelRevision(expectedRevision)
	if err != nil {
		return err
	}
	return s.updateChannelMetadata(channel, modeChanged, expected)
}

func (s *Service) updateChannelMetadata(channel *IMChannel, modeChanged bool, expected time.Time) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if channel.SessionMode == "" {
		channel.SessionMode = string(SessionModeUser)
	}
	if err := channel.validateSessionMode(); err != nil {
		return err
	}
	if err := channel.normalizeAndValidateLocale(); err != nil {
		return err
	}

	cols := map[string]any{
		"name":              channel.Name,
		"mode":              channel.Mode,
		"output_mode":       channel.OutputMode,
		"locale":            channel.Locale,
		"session_mode":      channel.SessionMode,
		"knowledge_base_id": channel.KnowledgeBaseID,
		"enabled":           channel.Enabled,
		"agent_id":          channel.AgentID,
	}
	if modeChanged && imCredentialsConfigured(channel.Credentials) {
		if err := s.checkDuplicateBot(channel, channel.ID); err != nil {
			return err
		}
		channel.BotIdentity = channel.computeBotIdentity()
		cols["bot_identity"] = channel.BotIdentity
	}

	if err := s.updateNonOctoChannel(channel, expected, cols); err != nil {
		return err
	}

	s.StopChannel(channel.ID)
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Updated channel %s but failed to restart: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// DeleteChannelsByAgent stops and soft-deletes every IM channel bound to the
// given agent within the tenant. Used when a custom agent is removed so
// overview lists and running adapters do not outlive the agent.
func (s *Service) DeleteChannelsByAgent(agentID string, tenantID uint64) error {
	var channels []IMChannel
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Find(&channels).Error; err != nil {
		return err
	}
	if len(channels) == 0 {
		return nil
	}
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Delete(&IMChannel{}).Error; err != nil {
		return err
	}
	for i := range channels {
		s.StopChannel(channels[i].ID)
		s.publishChannelConfigChange(channels[i].ID)
	}
	return nil
}

// DeleteChannel soft-deletes a channel and stops it. Only deletes if the channel belongs to the given tenant.
func (s *Service) DeleteChannel(channelID string, tenantID uint64) error {
	result := s.db.Where("id = ? AND tenant_id = ?", channelID, tenantID).Delete(&IMChannel{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("channel not found")
	}
	s.StopChannel(channelID)
	s.publishChannelConfigChange(channelID)
	return nil
}

// ToggleChannel enables or disables a channel. Only toggles if the channel belongs to the given tenant.
func (s *Service) ToggleChannel(channelID string, tenantID uint64) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).First(&ch).Error; err != nil {
		return nil, err
	}
	ch.Enabled = !ch.Enabled
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !now.After(ch.UpdatedAt.UTC()) {
		now = ch.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	// Update only enabled/updated_at so toggling never rewrites or blanks
	// encrypted credentials (even if SYSTEM_AES_KEY was temporarily rotated).
	// The old updated_at guard keeps a concurrent edit from being overwritten.
	toggle := s.db.Model(&IMChannel{}).
		Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID)
	if !ch.UpdatedAt.IsZero() {
		toggle = toggle.Where("updated_at = ?", ch.UpdatedAt)
	}
	res := toggle.UpdateColumns(map[string]any{
		"enabled":    ch.Enabled,
		"updated_at": now,
	})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var current struct {
			UpdatedAt time.Time
		}
		err := s.db.Model(&IMChannel{}).Select("updated_at").
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).
			Take(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, gorm.ErrRecordNotFound
		}
		if err != nil {
			return nil, err
		}
		return nil, ErrChannelConflict
	}
	var persisted struct {
		UpdatedAt time.Time
	}
	if err := s.db.Model(&IMChannel{}).Select("updated_at").
		Where("id = ? AND tenant_id = ?", channelID, tenantID).Take(&persisted).Error; err != nil {
		return nil, err
	}
	ch.UpdatedAt = persisted.UpdatedAt
	if ch.Enabled {
		if err := s.StartChannel(&ch); err != nil {
			logger.Warnf(context.Background(), "[IM] Failed to start channel %s after enable: %v", ch.ID, err)
		}
	} else {
		s.StopChannel(channelID)
	}
	s.publishChannelConfigChange(channelID)
	return &ch, nil
}

// checkDuplicateBot queries the bot_identity index to see if another active channel
// already uses the same bot. This is an O(1) index lookup, not a full table scan.
// The DB unique index on bot_identity serves as an additional safety net.
// excludeID is the channel's own ID (for updates); pass "" for new channels.
func (s *Service) checkDuplicateBot(channel *IMChannel, excludeID string) error {
	// Match both canonical and any legacy bot_identity representations.
	botKeys := channel.candidateBotIdentities()
	if len(botKeys) == 0 {
		return nil
	}

	var existing IMChannel
	query := s.db.Where("bot_identity IN ? AND deleted_at IS NULL", botKeys)
	if excludeID != "" {
		query = query.Where("id != ?", excludeID)
	}
	if err := query.First(&existing).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil // no conflict
		}
		return fmt.Errorf("check duplicate bot: %w", err)
	}
	if existing.TenantID != channel.TenantID {
		return fmt.Errorf(
			"duplicate_bot: this bot is already bound to another channel; " +
				"each bot can only be connected to one channel",
		)
	}
	return fmt.Errorf(
		"duplicate_bot: this bot is already bound to channel %q (%s); "+
			"each bot can only be connected to one channel",
		existing.Name, existing.ID,
	)
}

// ── File message handling ──────────────────────────────────────────────
// These methods handle file messages received via IM platforms.
// Files are downloaded from the IM platform, validated, and saved to the
// configured knowledge base asynchronously. The user receives a notification
// at the start and end of processing.
// ────────────────────────────────────────────────────────────────────────
