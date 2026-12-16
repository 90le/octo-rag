package service

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type skillCollectionRow struct {
	TenantID    uint64    `gorm:"primaryKey;autoIncrement:false"`
	ID          string    `gorm:"primaryKey"`
	Name        string    `gorm:"column:name"`
	Description string    `gorm:"column:description"`
	ItemsJSON   string    `gorm:"column:items_json"`
	Revision    int64     `gorm:"column:revision"`
	UpdatedAt   time.Time `gorm:"column:updated_at"`
}

func (skillCollectionRow) TableName() string { return "octo_skill_collections" }

// SkillCollection represents a named set of reviewed skill package pins that
// expands into explicit per-agent grants when applied.
type SkillCollection struct {
	ID          string           `json:"id"`
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Items       []SkillGrantItem `json:"items"`
	Revision    int64            `json:"revision"`
	UpdatedAt   time.Time        `json:"updated_at"`
}

// SkillCollectionInput creates or updates a reviewed skill collection without
// silently modifying any existing agent grants.
type SkillCollectionInput struct {
	ID               string           `json:"id,omitempty"`
	Name             string           `json:"name"`
	Description      string           `json:"description,omitempty"`
	Items            []SkillGrantItem `json:"items"`
	ExpectedRevision int64            `json:"expected_revision,omitempty"`
}

// SkillCollectionApplyInput expands one reviewed collection revision onto a
// finite set of reasoning agents.
type SkillCollectionApplyInput struct {
	AgentIDs         []string `json:"agent_ids"`
	ExpectedRevision int64    `json:"expected_revision"`
}

func validCollectionItems(items []SkillGrantItem) ([]SkillGrantItem, bool) {
	if len(items) == 0 || len(items) > 50 {
		return nil, false
	}
	seen := map[string]bool{}
	out := make([]SkillGrantItem, 0, len(items))
	for _, item := range items {
		_, err := hex.DecodeString(item.BundleSHA256)
		if item.ID == "" || len(item.ID) > 36 || strings.TrimSpace(item.ID) != item.ID ||
			seen[item.ID] || err != nil || len(item.BundleSHA256) != 64 {
			return nil, false
		}
		seen[item.ID] = true
		out = append(out, SkillGrantItem{
			ID:           item.ID,
			BundleSHA256: strings.ToLower(item.BundleSHA256),
		})
	}
	slices.SortFunc(out, func(a, b SkillGrantItem) int { return strings.Compare(a.ID, b.ID) })
	return out, true
}

func decodeCollectionRow(row skillCollectionRow) (SkillCollection, error) {
	var items []SkillGrantItem
	if err := json.Unmarshal([]byte(row.ItemsJSON), &items); err != nil {
		return SkillCollection{}, err
	}
	if items == nil {
		items = []SkillGrantItem{}
	}
	return SkillCollection{
		ID:          row.ID,
		Name:        row.Name,
		Description: row.Description,
		Items:       items,
		Revision:    row.Revision,
		UpdatedAt:   row.UpdatedAt,
	}, nil
}

// SkillCollections lists reviewed skill collections configured in this workspace.
func (s *TenantSkillService) SkillCollections(ctx context.Context, tenant uint64) ([]SkillCollection, error) {
	if tenant == 0 {
		return nil, apperrors.NewBadRequestError("invalid workspace")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, apperrors.NewInternalServerError("skill collections unavailable")
	}
	var rows []skillCollectionRow
	if err := db.Where("tenant_id = ?", tenant).Order("name,id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]SkillCollection, 0, len(rows))
	for _, row := range rows {
		col, err := decodeCollectionRow(row)
		if err != nil {
			return nil, err
		}
		out = append(out, col)
	}
	return out, nil
}

// SaveSkillCollection creates or updates a named reviewed skill collection.
// Updating a collection never alters existing agent grants.
func (s *TenantSkillService) SaveSkillCollection(
	ctx context.Context, tenant uint64, in SkillCollectionInput,
) (*SkillCollection, error) {
	name := strings.TrimSpace(in.Name)
	desc := strings.TrimSpace(in.Description)
	items, ok := validCollectionItems(in.Items)
	if tenant == 0 || name == "" || utf8.RuneCountInString(name) > 120 ||
		utf8.RuneCountInString(desc) > 500 || !ok {
		return nil, apperrors.NewBadRequestError("invalid skill collection")
	}
	if in.ID != "" && (len(in.ID) > 36 || strings.TrimSpace(in.ID) != in.ID || in.ExpectedRevision < 1) {
		return nil, apperrors.NewBadRequestError("invalid skill collection revision")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return nil, apperrors.NewInternalServerError("skill collections unavailable")
	}
	for _, item := range items {
		c, err := s.skills.GetCatalog(ctx, tenant, item.ID)
		if err != nil {
			return nil, err
		}
		if c == nil || c.BundleSHA256 != item.BundleSHA256 {
			return nil, apperrors.NewConflictError("review the current skill version")
		}
		if _, err = s.checkedSkillArchive(ctx, c.Name, skillSnapshot(c)); err != nil {
			return nil, err
		}
	}
	raw, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	now := s.now()
	var saved skillCollectionRow
	err = db.Transaction(func(tx *gorm.DB) error {
		var existing skillCollectionRow
		dupErr := tx.Where("tenant_id = ? AND name = ?", tenant, name).Take(&existing).Error
		if dupErr == nil && existing.ID != in.ID {
			return apperrors.NewConflictError("skill collection name already exists")
		}
		if dupErr != nil && !errors.Is(dupErr, gorm.ErrRecordNotFound) {
			return dupErr
		}
		if in.ID == "" {
			saved = skillCollectionRow{
				TenantID:    tenant,
				ID:          uuid.NewString(),
				Name:        name,
				Description: desc,
				ItemsJSON:   string(raw),
				Revision:    1,
				UpdatedAt:   now,
			}
			return tx.Create(&saved).Error
		}
		var current skillCollectionRow
		takeErr := tx.Where("tenant_id = ? AND id = ?", tenant, in.ID).Take(&current).Error
		if errors.Is(takeErr, gorm.ErrRecordNotFound) {
			return apperrors.NewNotFoundError("skill collection not found")
		}
		if takeErr != nil {
			return takeErr
		}
		if current.Revision != in.ExpectedRevision {
			return apperrors.NewConflictError("skill collection changed; refresh before saving")
		}
		res := tx.Model(&skillCollectionRow{}).
			Where("tenant_id = ? AND id = ? AND revision = ?", tenant, in.ID, in.ExpectedRevision).
			Updates(map[string]any{
				"name":        name,
				"description": desc,
				"items_json":  string(raw),
				"revision":    in.ExpectedRevision + 1,
				"updated_at":  now,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return apperrors.NewConflictError("skill collection changed; refresh before saving")
		}
		saved = skillCollectionRow{
			TenantID:    tenant,
			ID:          in.ID,
			Name:        name,
			Description: desc,
			ItemsJSON:   string(raw),
			Revision:    in.ExpectedRevision + 1,
			UpdatedAt:   now,
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	col, err := decodeCollectionRow(saved)
	if err != nil {
		return nil, err
	}
	return &col, nil
}

// DeleteSkillCollection removes the named collection definition while keeping
// any previously expanded agent grants untouched.
func (s *TenantSkillService) DeleteSkillCollection(ctx context.Context, tenant uint64, id string) error {
	if tenant == 0 || id == "" || len(id) > 36 || strings.TrimSpace(id) != id {
		return apperrors.NewBadRequestError("invalid skill collection")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return apperrors.NewInternalServerError("skill collections unavailable")
	}
	res := db.Where("tenant_id = ? AND id = ?", tenant, id).Delete(&skillCollectionRow{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return apperrors.NewNotFoundError("skill collection not found")
	}
	return nil
}

// ApplySkillCollection expands the reviewed revision of one collection into
// explicit per-agent grants via ChangeSkillGrants.
func (s *TenantSkillService) ApplySkillCollection(
	ctx context.Context, tenant uint64, id string, in SkillCollectionApplyInput,
) error {
	if tenant == 0 || id == "" || len(id) > 36 || strings.TrimSpace(id) != id || in.ExpectedRevision < 1 {
		return apperrors.NewBadRequestError("invalid skill collection apply request")
	}
	db := skillCenterDB(ctx, s.skills)
	if db == nil {
		return apperrors.NewInternalServerError("skill collections unavailable")
	}
	var row skillCollectionRow
	err := db.Where("tenant_id = ? AND id = ?", tenant, id).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return apperrors.NewNotFoundError("skill collection not found")
	}
	if err != nil {
		return err
	}
	if row.Revision != in.ExpectedRevision {
		return apperrors.NewConflictError("skill collection changed; review before applying")
	}
	col, err := decodeCollectionRow(row)
	if err != nil {
		return err
	}
	return s.ChangeSkillGrants(ctx, tenant, SkillGrantBatch{
		fromCollection: true,
		Action:         "grant",
		AgentIDs:       in.AgentIDs,
		Skills:         col.Items,
	})
}
