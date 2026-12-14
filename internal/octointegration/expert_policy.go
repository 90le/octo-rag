package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// ExpertPolicy restricts an agent or an exact Octo scope. A policy can never
// grant a target that the source, role or live membership did not authorize.
type ExpertPolicy struct {
	TenantID  uint64 `gorm:"primaryKey;autoIncrement:false"`
	Kind      string `gorm:"primaryKey"`
	OwnerID   string `gorm:"primaryKey"`
	Mode      string
	TargetIDs string `gorm:"column:target_ids"`
	Strategy  string
	Revision  int64
}

// TableName binds both policy kinds to the versioned Octo restriction table.
func (ExpertPolicy) TableName() string { return "octo_expert_policies" }

type expertPolicyView struct {
	Mode      string   `json:"mode"`
	TargetIDs []string `json:"target_ids"`
	Strategy  string   `json:"strategy"`
	Revision  int64    `json:"revision"`
}

func (p expertPolicyView) valid(kind string) bool {
	if p.TargetIDs == nil || !validRelayList(p.TargetIDs, 500, 128) {
		return false
	}
	switch p.Mode {
	case "selected":
		if len(p.TargetIDs) == 0 {
			return false
		}
	case "disabled", "inherit":
		if len(p.TargetIDs) != 0 {
			return false
		}
	default:
		return false
	}
	switch p.Strategy {
	case "inherit":
		return kind == "agent" || kind == "scope"
	case "auto", "local_first", "joint", "explicit", "local_only":
		return kind == "agent"
	default:
		return false
	}
}

func (p ExpertPolicy) view() (expertPolicyView, error) {
	v := expertPolicyView{Mode: p.Mode, Strategy: p.Strategy, Revision: p.Revision}
	if p.Revision < 1 || json.Unmarshal([]byte(p.TargetIDs), &v.TargetIDs) != nil || !v.valid(p.Kind) {
		return expertPolicyView{}, ErrRelayDenied
	}
	return v, nil
}

func checkExpertOwner(db *gorm.DB, tenantID uint64, kind, owner string) error {
	if tenantID == 0 || !validID(owner) {
		return ErrInvalid
	}
	var model any
	switch kind {
	case "agent":
		// Match the IM channel agent picker, excluding internal-only assistants.
		if slices.Contains(types.GetBuiltinAgentIDs(), owner) {
			return nil
		}
		if strings.HasPrefix(owner, "builtin-") {
			return ErrInvalid
		}
		model = &types.CustomAgent{}
	case "scope":
		model = &Scope{}
	default:
		return ErrInvalid
	}
	return db.Select("id").Where("tenant_id = ? AND id = ?", tenantID, owner).Take(model).Error
}

// GetExpertPolicy returns only this workspace's restrictions, not an effective grant.
func (h *Handler) GetExpertPolicy(c *gin.Context) {
	workspace, kind, owner := tenant(c), c.Param("kind"), c.Param("owner_id")
	db := h.store.db.WithContext(c.Request.Context())
	if err := checkExpertOwner(db, workspace, kind, owner); err != nil {
		respond(c, 0, nil, err)
		return
	}
	var p ExpertPolicy
	err := db.Where("tenant_id = ? AND kind = ? AND owner_id = ?", workspace, kind, owner).Take(&p).Error
	var view expertPolicyView
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		view, err = expertPolicyView{Mode: "inherit", TargetIDs: []string{}, Strategy: "inherit"}, nil
	case err == nil:
		view, err = p.view()
	}
	respond(c, http.StatusOK, view, err)
}

// PutExpertPolicy atomically replaces a restriction at an exact revision.
// Even resetting to inherit retains a revision so stale forms cannot undo it.
func (h *Handler) PutExpertPolicy(c *gin.Context) {
	var body struct {
		Mode      string   `json:"mode"`
		TargetIDs []string `json:"target_ids"`
		Strategy  string   `json:"strategy"`
		Revision  *int64   `json:"revision"`
	}
	if !relayBody(c, &body) {
		return
	}
	workspace, kind, owner := tenant(c), c.Param("kind"), c.Param("owner_id")
	view := expertPolicyView{Mode: body.Mode, TargetIDs: body.TargetIDs, Strategy: body.Strategy}
	if body.Revision == nil || *body.Revision < 0 || *body.Revision == math.MaxInt64 || !view.valid(kind) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	view.Revision = *body.Revision + 1
	ctx := c.Request.Context()
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkExpertOwner(tx, workspace, kind, owner); err != nil {
			return err
		}
		if len(view.TargetIDs) > 0 {
			var n int64
			if err := tx.Model(&RelayTarget{}).Where("tenant_id = ? AND id IN ?", workspace, view.TargetIDs).Count(&n).Error; err != nil {
				return err
			}
			if n != int64(len(view.TargetIDs)) {
				return ErrInvalid
			}
		}
		ids, err := json.Marshal(view.TargetIDs)
		if err != nil {
			return err
		}
		p := ExpertPolicy{
			TenantID: workspace, Kind: kind, OwnerID: owner, Mode: view.Mode,
			Strategy: view.Strategy, TargetIDs: string(ids), Revision: view.Revision,
		}
		var result *gorm.DB
		if *body.Revision == 0 {
			result = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&p)
		} else {
			result = tx.Model(&p).Where("revision = ?", *body.Revision).Select("mode", "target_ids", "strategy", "revision").Updates(&p)
		}
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errStalePreview
		}
		scope := ""
		if kind == "scope" {
			scope = owner
		}
		return audit(tx, ctx, workspace, scope, "octo.relay.policy.saved", gin.H{
			"kind": kind, "owner_id": owner, "mode": p.Mode, "strategy": p.Strategy, "revision": p.Revision, "target_ids": view.TargetIDs,
		})
	})
	respond(c, http.StatusOK, view, err)
}

// ExpertRestrictions intersects live agent and source restrictions in one read.
// Missing rows preserve legacy source grants. Missing schema, invalid JSON or
// query failures must never fall back to that compatibility behavior.
func (s *Store) ExpertRestrictions(ctx context.Context, tenant uint64, agentID, scopeID string) (func(string) bool, string, error) {
	deny := func(string) bool { return false }
	if tenant == 0 || !validID(agentID) || !validID(scopeID) {
		return deny, "local_only", ErrRelayDenied
	}
	var policies []ExpertPolicy
	err := s.db.WithContext(ctx).Where("tenant_id = ?", tenant).
		Where("(kind = 'agent' AND owner_id = ?) OR (kind = 'scope' AND owner_id = ?)", agentID, scopeID).
		Find(&policies).Error
	if err != nil {
		return deny, "local_only", err
	}
	strategy := "inherit"
	var selected [][]string
	for _, p := range policies {
		v, err := p.view()
		if err != nil {
			return deny, "local_only", err
		}
		if v.Mode == "disabled" || v.Strategy == "local_only" {
			return deny, "local_only", nil
		}
		if p.Kind == "agent" {
			strategy = v.Strategy
		}
		if v.Mode == "selected" {
			selected = append(selected, v.TargetIDs)
		}
	}
	return func(id string) bool {
		for _, list := range selected {
			if !slices.Contains(list, id) {
				return false
			}
		}
		return validID(id)
	}, strategy, nil
}
