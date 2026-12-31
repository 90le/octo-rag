// Package octointegration owns Octo usage scopes, not knowledge assets or RBAC.
package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octocontract"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var ErrInvalid = errors.New("invalid Octo scope")

type Scope struct {
	ID          string `json:"id" gorm:"primaryKey"`
	TenantID    uint64 `json:"-"`
	AccountID   string `json:"account_id"`
	GroupID     string `json:"group_id"`
	SubareaID   string `json:"subarea_id"`
	DisplayName string `json:"display_name"`
	// Names entered by an administrator are not claimed to be platform-verified.
	NameSource             string     `json:"name_source"`
	SyncStatus             string     `json:"sync_status"`
	SyncError              string     `json:"sync_error"`
	CheckedAt              *time.Time `json:"checked_at"`
	VerifiedAt             *time.Time `json:"verified_at"`
	InheritParent          bool       `json:"inherit_parent"`
	MemberQuestionsEnabled bool       `json:"member_questions_enabled"`
	AllowKnowledgeCreation bool       `json:"allow_knowledge_creation"`
	AggregateChildIssues   bool       `json:"aggregate_child_issues"`
	// Public web access is an explicit capability of this exact group or
	// subarea. Knowledge inheritance never carries it to a child scope.
	AllowPublicWeb bool      `json:"allow_public_web"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (Scope) TableName() string { return "octo_scopes" }

// Binding grants query selection only. It cannot confer KB maintenance rights.
type Binding struct {
	CanManage       bool      `json:"can_manage" gorm:"-"`
	TenantID        uint64    `json:"-" gorm:"primaryKey"`
	ScopeID         string    `json:"scope_id" gorm:"primaryKey"`
	KnowledgeBaseID string    `json:"knowledge_base_id" gorm:"primaryKey"`
	CreatedAt       time.Time `json:"created_at"`
}

func (Binding) TableName() string { return "octo_scope_bindings" }

// KnowledgeManagementGrant is independent of the query binding. Removing a
// binding stops retrieval; revoking this explicit grant stops maintenance.
type KnowledgeManagementGrant struct {
	TenantID        uint64    `json:"-" gorm:"primaryKey"`
	ScopeID         string    `json:"scope_id" gorm:"primaryKey"`
	KnowledgeBaseID string    `json:"knowledge_base_id" gorm:"primaryKey"`
	CreatedAt       time.Time `json:"created_at"`
}

func (KnowledgeManagementGrant) TableName() string { return "octo_scope_knowledge_grants" }

// EffectiveBinding aliases octocontract.OctoEffectiveBinding.
type EffectiveBinding = octocontract.OctoEffectiveBinding

// EffectiveUse is the reverse view of one KB's Octo usage. QueryMode is
// direct, inherited or none; a none row has an exact-scope maintenance grant
// but no read binding. Management never follows a parent read binding.
type EffectiveUse struct {
	ScopeID       string     `json:"scope_id"`
	DisplayName   string     `json:"display_name"`
	AccountID     string     `json:"account_id"`
	GroupID       string     `json:"group_id"`
	SubareaID     string     `json:"subarea_id"`
	InheritParent bool       `json:"inherit_parent"`
	QueryMode     string     `json:"query_mode"`
	FromScopeID   string     `json:"from_scope_id"`
	CanManage     bool       `json:"can_manage"`
	NameSource    string     `json:"name_source"`
	SyncStatus    string     `json:"sync_status"`
	VerifiedAt    *time.Time `json:"verified_at"`
}

// Store persists Octo integration scopes, bindings, connections, and open knowledge files.
type Store struct {
	db        *gorm.DB
	openFiles OpenFileSource
}

func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// WithOpenFileSource wires a tenant-scoped knowledge file reader so original
// lookups and proofs can compute and backfill missing resources.content_hash.
func (s *Store) WithOpenFileSource(source OpenFileSource) *Store {
	if s == nil {
		return nil
	}
	s.openFiles = source
	return s
}

func (s *Store) fileSource(ctx context.Context) OpenFileSource {
	if s != nil && s.openFiles != nil {
		return s.openFiles
	}
	return OpenFileSourceFromContext(ctx)
}

func validID(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\r\n\t")
}

func validateScope(s Scope) error {
	if s.TenantID == 0 || !validID(s.AccountID) || !validID(s.GroupID) ||
		(s.SubareaID != "" && !validID(s.SubareaID)) ||
		len(strings.TrimSpace(s.DisplayName)) == 0 || len(s.DisplayName) > 256 ||
		(s.SubareaID == "" && s.InheritParent) {
		return ErrInvalid
	}
	return nil
}

func (s *Store) Create(ctx context.Context, scope Scope) (*Scope, error) {
	if err := validateScope(scope); err != nil {
		return nil, err
	}
	scope.ID = uuid.NewString()
	scope.NameSource = "configured"
	scope.SyncStatus = "unverified"
	scope.MemberQuestionsEnabled = false
	// Scope creation cannot authorize external retrieval, including when an
	// internal caller supplies a populated Scope rather than the HTTP DTO.
	scope.AllowPublicWeb = false
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if scope.SubareaID != "" {
			var parent Scope
			if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("tenant_id = ? AND account_id = ?", scope.TenantID, scope.AccountID).
				Where("group_id = ?", scope.GroupID).
				Where("subarea_id = ''").First(&parent).Error; err != nil {
				return err
			}
		}
		if err := tx.Create(&scope).Error; err != nil {
			return err
		}
		return audit(tx, ctx, scope.TenantID, scope.ID, "octo.scope.created", map[string]interface{}{"account_id": scope.AccountID, "group_id": scope.GroupID, "subarea_id": scope.SubareaID})
	})
	return &scope, err
}

func (s *Store) Get(ctx context.Context, tenant uint64, id string) (*Scope, error) {
	if tenant == 0 {
		return nil, ErrInvalid
	}
	var scope Scope
	err := s.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, id).First(&scope).Error
	return &scope, err
}

func (s *Store) List(ctx context.Context, tenant uint64, offset int) ([]Scope, error) {
	if tenant == 0 || offset < 0 {
		return nil, ErrInvalid
	}
	rows := []Scope{}
	err := s.db.WithContext(ctx).Where("tenant_id = ?", tenant).Order("account_id, group_id, subarea_id, id").Limit(100).Offset(offset).Find(&rows).Error
	return rows, err
}

type ScopeSettings struct {
	DisplayName            string
	InheritParent          bool
	AllowKnowledgeCreation *bool
	AggregateChildIssues   *bool
	AllowPublicWeb         *bool
}

func (s *Store) Update(ctx context.Context, tenant uint64, id, name string, inherit bool) error {
	_, err := s.UpdateSettings(ctx, tenant, id, ScopeSettings{DisplayName: name, InheritParent: inherit})
	return err
}

// UpdateSettings commits the scope policy and its audit record together. A
// missing optional flag preserves its current value; explicit false revokes it.
func (s *Store) UpdateSettings(ctx context.Context, tenant uint64, id string, settings ScopeSettings) (*Scope, error) {
	var updated *Scope
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scope, _, err := lockScopeFamily(tx, tenant, id)
		if err != nil {
			return err
		}
		if scope.NameSource == "octo" && settings.DisplayName != scope.DisplayName {
			return ErrInvalid
		}
		scope.DisplayName, scope.InheritParent = settings.DisplayName, settings.InheritParent
		if err := validateScope(*scope); err != nil {
			return err
		}
		values := map[string]interface{}{"display_name": settings.DisplayName, "inherit_parent": settings.InheritParent}
		if settings.AllowKnowledgeCreation != nil {
			values["allow_knowledge_creation"] = *settings.AllowKnowledgeCreation
		}
		if settings.AggregateChildIssues != nil {
			values["aggregate_child_issues"] = *settings.AggregateChildIssues
		}
		if settings.AllowPublicWeb != nil {
			values["allow_public_web"] = *settings.AllowPublicWeb
		}
		if err := tx.Model(&Scope{}).Where("tenant_id = ? AND id = ?", tenant, id).Updates(values).Error; err != nil {
			return err
		}
		if err := audit(tx, ctx, tenant, id, "octo.scope.updated", values); err != nil {
			return err
		}
		updated, err = NewStore(tx).Get(ctx, tenant, id)
		return err
	})
	return updated, err
}

// SetBinding never deletes a KB. The caller must already pass native KB write
// authorization. The database query additionally disallows cross-tenant assets.
func (s *Store) SetBinding(ctx context.Context, tenant uint64, scopeID, kbID string, enabled bool, management ...bool) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, _, err := lockScopeFamily(tx, tenant, scopeID); err != nil {
			return err
		}
		if !enabled {
			if err := tx.Where("tenant_id = ? AND scope_id = ? AND knowledge_base_id = ?", tenant, scopeID, kbID).Delete(&Binding{}).Error; err != nil {
				return err
			}
			return audit(tx, ctx, tenant, scopeID, "octo.binding.removed", map[string]interface{}{"knowledge_base_id": kbID})
		}
		// The KB repository uses the same row lock before its dependency
		// check and soft-delete. Recheck active state only after acquiring it.
		var kb struct{ ID string }
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Table("knowledge_bases").
			Select("id").Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", kbID, tenant).
			Take(&kb).Error; err != nil {
			return err
		}
		b := Binding{TenantID: tenant, ScopeID: scopeID, KnowledgeBaseID: kbID}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&b).Error; err != nil {
			return err
		}
		if len(management) > 0 {
			grant := KnowledgeManagementGrant{TenantID: tenant, ScopeID: scopeID, KnowledgeBaseID: kbID}
			if management[0] {
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&grant).Error; err != nil {
					return err
				}
			} else if err := tx.Where("tenant_id = ? AND scope_id = ? AND knowledge_base_id = ?", tenant, scopeID, kbID).Delete(&KnowledgeManagementGrant{}).Error; err != nil {
				return err
			}
		}
		return audit(tx, ctx, tenant, scopeID, "octo.binding.added", map[string]interface{}{"knowledge_base_id": kbID})
	})
}

// Audit and mutation commit together in the existing native audit table.
func audit(tx *gorm.DB, ctx context.Context, tenant uint64, scope string, action types.AuditAction, details map[string]interface{}) error {
	actor, _ := types.UserIDFromContext(ctx)
	data, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return tx.Create(&types.AuditLog{TenantID: tenant, ActorUserID: actor, ActorRole: string(types.CallerFromContext(ctx).Role), Action: action, ScopeType: "octo_scope", ScopeID: scope, Details: types.JSON(data), CreatedAt: time.Now()}).Error
}

func tenantPublicIMKnowledgeBases(ctx context.Context, db *gorm.DB, tenantID uint64) *gorm.DB {
	return types.TenantPublicIMKnowledgeBasesQuery(ctx, db, tenantID)
}

// TenantPublicIMKnowledgeBaseIDs lists live query grants only. Native callers
// must separately verify the audience on admission and each recheck.
func TenantPublicIMKnowledgeBaseIDs(ctx context.Context, db *gorm.DB, tenantID uint64) ([]string, error) {
	return types.TenantPublicIMKnowledgeBaseIDs(ctx, db, tenantID)
}

// QueryKnowledgeBaseIDs resolves current read access for group operations.
// Keep public libraries out of editable bindings and maintenance grants.
func (s *Store) QueryKnowledgeBaseIDs(ctx context.Context, tenant uint64, scopeID string) ([]string, error) {
	bindings, err := s.Effective(ctx, tenant, scopeID)
	if err != nil {
		return nil, err
	}
	bound := make([]string, 0, len(bindings))
	for _, b := range bindings {
		bound = append(bound, b.KnowledgeBaseID)
	}
	resolved, err := types.ResolveIMEffectiveScopeFromDB(ctx, s.db, tenant, types.IMEffectiveScopeInput{BoundQueryIDs: bound})
	return resolved.QueryKnowledgeBaseIDs, err
}

// FirstPublicIMGrant returns the oldest live public KB timestamp, or zero
// when none exists. Read the timestamp column directly for SQLite time decoding.
func (s *Store) FirstPublicIMGrant(ctx context.Context, tenant uint64) (time.Time, error) {
	var first struct {
		IMVisibilityUpdatedAt *time.Time
		CreatedAt             time.Time
	}
	err := tenantPublicIMKnowledgeBases(ctx, s.db, tenant).Select("im_visibility_updated_at, created_at").
		Where("im_visibility_updated_at IS NOT NULL OR created_at IS NOT NULL").
		Order("COALESCE(im_visibility_updated_at, created_at) ASC").Limit(1).Scan(&first).Error
	if err != nil {
		return time.Time{}, err
	}
	if first.IMVisibilityUpdatedAt != nil {
		return *first.IMVisibilityUpdatedAt, nil
	}
	return first.CreatedAt, nil
}

// liveQueryBindings keeps both grants when the same KB is bound directly
// and inherited. The older one still matters for missed-message recovery.
func liveQueryBindings(tx *gorm.DB, scope *Scope) ([]Binding, error) {
	ids := []string{scope.ID}
	if scope.InheritParent && scope.SubareaID != "" {
		var parent Scope
		if err := tx.Where("tenant_id = ? AND account_id = ? AND group_id = ? AND subarea_id = ''", scope.TenantID, scope.AccountID, scope.GroupID).First(&parent).Error; err != nil {
			return nil, err
		}
		ids = append(ids, parent.ID)
	}
	var bindings []Binding
	err := tx.Table("octo_scope_bindings AS b").Select("b.*").
		Joins("JOIN knowledge_bases AS k ON k.id = b.knowledge_base_id AND k.tenant_id = b.tenant_id AND k.deleted_at IS NULL").
		Where("b.tenant_id = ? AND b.scope_id IN ?", scope.TenantID, ids).Order("b.knowledge_base_id, b.scope_id").Scan(&bindings).Error
	return bindings, err
}

// FirstScopeQueryGrant returns the earliest active read grant for a stored
// scope, including the tenant-wide timestamp fetched once per recovery poll.
func (s *Store) FirstScopeQueryGrant(ctx context.Context, scope *Scope, publicSince time.Time) (time.Time, error) {
	bindings, err := liveQueryBindings(s.db.WithContext(ctx), scope)
	if err != nil {
		return time.Time{}, err
	}
	first := publicSince
	for _, binding := range bindings {
		if !binding.CreatedAt.IsZero() && (first.IsZero() || binding.CreatedAt.Before(first)) {
			first = binding.CreatedAt
		}
	}
	return first, nil
}

// Effective is an administrative preview, not a public retrieval authorization.
// Runtime access must separately authenticate the Octo caller and its scope.
func (s *Store) Effective(ctx context.Context, tenant uint64, id string) ([]EffectiveBinding, error) {
	result := []EffectiveBinding{}
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		scope, err := NewStore(tx).Get(ctx, tenant, id)
		if err != nil {
			return err
		}
		bindings, err := liveQueryBindings(tx, scope)
		if err != nil {
			return err
		}
		positions := make(map[string]int)
		managed, err := NewStore(tx).ManagedKnowledgeBases(ctx, tenant, id)
		if err != nil {
			return err
		}
		management := map[string]bool{}
		for _, kb := range managed {
			management[kb] = true
		}
		for _, b := range bindings {
			entry := EffectiveBinding{KnowledgeBaseID: b.KnowledgeBaseID, FromScopeID: b.ScopeID, Inherited: b.ScopeID != id, CanManage: management[b.KnowledgeBaseID]}
			if pos, exists := positions[b.KnowledgeBaseID]; exists {
				if !entry.Inherited {
					result[pos] = entry
				}
				continue
			}
			positions[b.KnowledgeBaseID] = len(result)
			result = append(result, entry)
		}
		return nil
	})
	return result, err
}

func (s *Store) ManagedKnowledgeBases(ctx context.Context, tenant uint64, scopeID string) ([]string, error) {
	if _, err := s.Get(ctx, tenant, scopeID); err != nil {
		return nil, err
	}
	ids := []string{}
	err := s.db.WithContext(ctx).Table("octo_scope_knowledge_grants AS g").Joins("JOIN knowledge_bases AS k ON k.id = g.knowledge_base_id AND k.tenant_id = g.tenant_id AND k.deleted_at IS NULL").Where("g.tenant_id = ? AND g.scope_id = ?", tenant, scopeID).Order("g.knowledge_base_id").Pluck("g.knowledge_base_id", &ids).Error
	return ids, err
}

// RevokeKnowledgeManagement leaves the ordinary read binding unchanged.
func (s *Store) RevokeKnowledgeManagement(ctx context.Context, tenant uint64, scopeID, kbID string) error {
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if _, _, err := lockScopeFamily(tx, tenant, scopeID); err != nil {
			return err
		}
		if err := tx.Where("tenant_id = ? AND scope_id = ? AND knowledge_base_id = ?", tenant, scopeID, kbID).Delete(&KnowledgeManagementGrant{}).Error; err != nil {
			return err
		}
		return audit(tx, ctx, tenant, scopeID, "octo.management.revoked", map[string]any{"knowledge_base_id": kbID})
	})
}

type ScopeUse struct {
	ScopeID     string `json:"scope_id"`
	DisplayName string `json:"display_name"`
	AccountID   string `json:"account_id"`
	GroupID     string `json:"group_id"`
	SubareaID   string `json:"subarea_id"`
}

func (s *Store) Uses(ctx context.Context, tenant uint64, kb string) ([]ScopeUse, error) {
	if tenant == 0 {
		return nil, ErrInvalid
	}
	rows := []ScopeUse{}
	err := s.db.WithContext(ctx).Table("octo_scope_bindings AS b").Select("b.scope_id, s.display_name, s.account_id, s.group_id, s.subarea_id").Joins("JOIN octo_scopes AS s ON s.id = b.scope_id AND s.tenant_id = b.tenant_id").Where("b.tenant_id = ? AND b.knowledge_base_id = ?", tenant, kb).Order("s.account_id, s.group_id, s.subarea_id").Scan(&rows).Error
	return rows, err
}

// EffectiveUses is an administrative impact projection, not retrieval
// authorization. It includes direct readers, children inheriting a parent
// read binding, and scopes holding only an exact maintenance grant. A single
// joined query avoids per-scope lookups as the number of groups grows.
func (s *Store) EffectiveUses(ctx context.Context, tenant uint64, kb string) ([]EffectiveUse, error) {
	rows, _, err := s.effectiveUses(ctx, tenant, kb)
	return rows, err
}

// Keep the public read grant separate from the list of editable scope uses.
func (s *Store) effectiveUses(ctx context.Context, tenant uint64, kb string) ([]EffectiveUse, bool, error) {
	if tenant == 0 || !validID(kb) {
		return nil, false, ErrInvalid
	}
	rows := []EffectiveUse{}
	var public bool
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var metadata struct {
			IMVisibility string
			IsTemporary  bool
		}
		if err := tx.Table("knowledge_bases").Select("im_visibility, is_temporary").Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", kb, tenant).Take(&metadata).Error; err != nil {
			return err
		}
		public = metadata.IMVisibility == types.KBIMVisibilityTenantPublic && !metadata.IsTemporary
		return tx.Raw(`
SELECT s.id AS scope_id, s.display_name, s.account_id, s.group_id,
       s.subarea_id, s.inherit_parent, s.name_source, s.sync_status, s.verified_at,
       CASE WHEN direct.scope_id IS NOT NULL THEN 'direct'
            WHEN inherited.scope_id IS NOT NULL THEN 'inherited'
            ELSE 'none' END AS query_mode,
       CASE WHEN direct.scope_id IS NOT NULL THEN s.id
            WHEN inherited.scope_id IS NOT NULL THEN parent.id
            ELSE '' END AS from_scope_id,
       CASE WHEN management.scope_id IS NOT NULL THEN TRUE ELSE FALSE END AS can_manage
FROM octo_scopes AS s
JOIN knowledge_bases AS kb
  ON kb.id = ? AND kb.tenant_id = s.tenant_id AND kb.deleted_at IS NULL
LEFT JOIN octo_scope_bindings AS direct
  ON direct.tenant_id = s.tenant_id AND direct.scope_id = s.id
 AND direct.knowledge_base_id = ?
LEFT JOIN octo_scopes AS parent
  ON s.subarea_id <> '' AND s.inherit_parent = TRUE
 AND parent.tenant_id = s.tenant_id AND parent.account_id = s.account_id
 AND parent.group_id = s.group_id AND parent.subarea_id = ''
LEFT JOIN octo_scope_bindings AS inherited
  ON inherited.tenant_id = s.tenant_id AND inherited.scope_id = parent.id
 AND inherited.knowledge_base_id = ?
LEFT JOIN octo_scope_knowledge_grants AS management
  ON management.tenant_id = s.tenant_id AND management.scope_id = s.id
 AND management.knowledge_base_id = ?
WHERE s.tenant_id = ?
  AND (direct.scope_id IS NOT NULL OR inherited.scope_id IS NOT NULL
       OR management.scope_id IS NOT NULL)
ORDER BY s.account_id, s.group_id, s.subarea_id, s.id`, kb, kb, kb, kb, tenant).Scan(&rows).Error
	})
	return rows, public, err
}
