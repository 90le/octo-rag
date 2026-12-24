package repository

import (
	"context"
	"errors"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ErrCustomAgentNotFound is returned when a custom agent is not found
var ErrCustomAgentNotFound = errors.New("custom agent not found")

// ErrCustomAgentConflict reports that the row changed since the revision the
// editor loaded. Callers must reload instead of overwriting a concurrent edit.
var ErrCustomAgentConflict = errors.New("custom agent changed")

// customAgentRepository implements the CustomAgentRepository interface
type customAgentRepository struct {
	db *gorm.DB
}

// NewCustomAgentRepository creates a new custom agent repository
func NewCustomAgentRepository(db *gorm.DB) interfaces.CustomAgentRepository {
	return &customAgentRepository{db: db}
}

// CreateAgent creates a new custom agent
func (r *customAgentRepository) CreateAgent(ctx context.Context, agent *types.CustomAgent) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(agent).Error; err != nil {
			return err
		}
		if !agent.IsBuiltin {
			return restrictAgentConsultation(tx, agent.TenantID, agent.ID, true)
		}
		if collaborationOff(agent) {
			return restrictAgentConsultation(tx, agent.TenantID, agent.ID, false)
		}
		return nil
	})
}

// GetAgentByID gets an agent by id and tenant
func (r *customAgentRepository) GetAgentByID(ctx context.Context, id string, tenantID uint64) (*types.CustomAgent, error) {
	var agent types.CustomAgent
	if err := r.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).First(&agent).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrCustomAgentNotFound
		}
		return nil, err
	}
	return &agent, nil
}

// ListAgentsByTenantID lists all agents for a specific tenant
func (r *customAgentRepository) ListAgentsByTenantID(ctx context.Context, tenantID uint64) ([]*types.CustomAgent, error) {
	var agents []*types.CustomAgent
	if err := r.db.WithContext(ctx).
		Where("tenant_id = ?", tenantID).
		Order("created_at DESC").
		Find(&agents).Error; err != nil {
		return nil, err
	}
	return agents, nil
}

// UpdateAgent updates an agent. expectedUpdatedAt is compared inside the
// transaction under a row lock; the conditional UPDATE also protects SQLite,
// where FOR UPDATE is ignored, from two transactions reading the same old row.
// The persisted updated_at is read back so callers never return a revision
// finer than the database actually stored (PostgreSQL keeps microseconds).
func (r *customAgentRepository) UpdateAgent(
	ctx context.Context, agent *types.CustomAgent, expectedUpdatedAt time.Time,
) error {
	if agent == nil || agent.ID == "" || agent.TenantID == 0 {
		return errors.New("invalid custom agent update")
	}
	var persistedUpdatedAt time.Time
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var previous types.CustomAgent
		err := tx.Model(&types.CustomAgent{}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("config", "updated_at").
			Where("tenant_id = ? AND id = ?", agent.TenantID, agent.ID).
			Take(&previous).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrCustomAgentNotFound
		}
		if err != nil {
			return err
		}
		if !expectedUpdatedAt.IsZero() && !previous.UpdatedAt.Equal(expectedUpdatedAt) {
			return ErrCustomAgentConflict
		}
		// PostgreSQL stores timestamps at microsecond precision. Advance by at
		// least one microsecond so two writes cannot share a revision token.
		updatedAt := agent.UpdatedAt.UTC().Truncate(time.Microsecond)
		if updatedAt.IsZero() || !updatedAt.After(previous.UpdatedAt.UTC()) {
			updatedAt = previous.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		}
		if collaborationOff(&previous) || collaborationOff(agent) {
			if err := restrictAgentConsultation(tx, agent.TenantID, agent.ID, false); err != nil {
				return err
			}
		}
		write := tx.Model(&types.CustomAgent{}).
			Where("tenant_id = ? AND id = ? AND deleted_at IS NULL", agent.TenantID, agent.ID)
		if !previous.UpdatedAt.IsZero() {
			// Legacy rows may have a NULL updated_at; equality with NULL would
			// never match. All rows written by this repository have a timestamp.
			write = write.Where("updated_at = ?", previous.UpdatedAt)
		}
		result := write.Updates(map[string]any{
			"name":        agent.Name,
			"description": agent.Description,
			"avatar":      agent.Avatar,
			"config":      agent.Config,
			"updated_at":  updatedAt,
		})
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return ErrCustomAgentConflict
		}
		var stored struct {
			UpdatedAt time.Time
		}
		if err := tx.Model(&types.CustomAgent{}).Select("updated_at").
			Where("tenant_id = ? AND id = ?", agent.TenantID, agent.ID).
			Take(&stored).Error; err != nil {
			return err
		}
		persistedUpdatedAt = stored.UpdatedAt
		return nil
	})
	if err == nil {
		agent.UpdatedAt = persistedUpdatedAt
	}
	return err
}

func collaborationOff(agent *types.CustomAgent) bool {
	return agent.Config.Collaboration != nil && agent.Config.Collaboration.Mode == types.CollaborationModeOff
}

// DeleteAgent deletes an agent (soft delete)
func (r *customAgentRepository) DeleteAgent(ctx context.Context, id string, tenantID uint64) error {
	return r.db.WithContext(ctx).Where("id = ? AND tenant_id = ?", id, tenantID).Delete(&types.CustomAgent{}).Error
}

// CountByModelID counts active agents whose config references modelID.
func (r *customAgentRepository) CountByModelID(
	ctx context.Context, tenantID uint64, modelID string,
) (int64, error) {
	var count int64
	query := r.db.WithContext(ctx).
		Model(&types.CustomAgent{}).
		Where("tenant_id = ?", tenantID)
	query = scopeCustomAgentsByModelID(query, modelID)
	err := query.Count(&count).Error
	return count, err
}

// ListModelUsages returns active agents that reference modelID. Only id, name,
// and config are loaded; the config is decoded locally and never returned.
func (r *customAgentRepository) ListModelUsages(
	ctx context.Context, tenantID uint64, modelID string,
) ([]types.ModelUsageResource, error) {
	rows := make([]*types.CustomAgent, 0)
	query := r.db.WithContext(ctx).
		Model(&types.CustomAgent{}).
		Select("id", "name", "config").
		Where("tenant_id = ?", tenantID)
	query = scopeCustomAgentsByModelID(query, modelID)
	if err := query.Order("name ASC, id ASC").Limit(types.ModelUsageListLimit).Find(&rows).Error; err != nil {
		return nil, err
	}

	usages := make([]types.ModelUsageResource, 0, len(rows))
	for _, row := range rows {
		bindings := customAgentModelUsageBindings(row, modelID)
		if len(bindings) == 0 {
			continue
		}
		usages = append(usages, types.ModelUsageResource{
			ID:       row.ID,
			Name:     row.Name,
			Bindings: bindings,
		})
	}
	return usages, nil
}

// CountBySandboxConfigID counts agents pointing at a sandbox config.
//
// Used only to warn the admin which agents reference a config; never use it to
// refuse operations. Agent references are permanent state, so blocking on them
// would make credential rotation impossible.
func (r *customAgentRepository) CountBySandboxConfigID(
	ctx context.Context, tenantID uint64, configID string,
) (int64, error) {
	var count int64
	query := r.db.WithContext(ctx).
		Model(&types.CustomAgent{}).
		Where("tenant_id = ?", tenantID)
	query = scopeCustomAgentsBySandboxConfigID(query, configID)
	err := query.Count(&count).Error
	return count, err
}

// ListNamesBySandboxConfigID returns agent names pointing at a sandbox config.
//
// Used only to warn the admin which agents reference a config; never use it to
// refuse operations. Agent references are permanent state, so blocking on them
// would make credential rotation impossible.
func (r *customAgentRepository) ListNamesBySandboxConfigID(
	ctx context.Context, tenantID uint64, configID string,
) ([]string, error) {
	var names []string
	query := r.db.WithContext(ctx).
		Model(&types.CustomAgent{}).
		Where("tenant_id = ?", tenantID)
	query = scopeCustomAgentsBySandboxConfigID(query, configID)
	err := query.Order("name ASC").Pluck("name", &names).Error
	return names, err
}

// restrictAgentConsultation must run in the same transaction that creates a
// custom agent or edits an old total-off config. Preserve the selected list,
// the old revision fence and any independently approved consultation policy.
func restrictAgentConsultation(tx *gorm.DB, tenant uint64, owner string, created bool) error {
	disabled := types.ExpertPolicy{TenantID: tenant, Kind: "agent", OwnerID: owner, Mode: "disabled", Strategy: "inherit", TargetIDs: "[]", Revision: 1}
	if created {
		return tx.Create(&disabled).Error
	}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&disabled).Error; err != nil {
		return err
	}
	return tx.Model(&types.ExpertPolicy{}).Where("tenant_id=? AND kind=? AND owner_id=?", tenant, "agent", owner).
		Where("mode <> ? AND strategy <> ? AND (external_revision IS NULL OR external_revision <> revision)", "disabled", "local_only").
		UpdateColumns(map[string]any{"strategy": "local_only", "revision": gorm.Expr("revision+1"), "external_revision": nil}).Error
}
