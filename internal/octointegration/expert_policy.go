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

// ExpertPolicy shares the storage contract with custom agent writes.
type ExpertPolicy types.ExpertPolicy

// TableName uses the same restriction table as transactional agent writes.
func (ExpertPolicy) TableName() string { return types.ExpertPolicy{}.TableName() }

type expertPolicyView struct {
	Mode            string   `json:"mode"`
	TargetIDs       []string `json:"target_ids"`
	Strategy        string   `json:"strategy"`
	Revision        int64    `json:"revision"`
	ExternalEnabled *bool    `json:"external_enabled,omitempty"`
}

// NormalizeExpertStrategy maps retired legacy strategies (such as "explicit")
// to canonical active routing modes while preserving "local_only" and "inherit".
func NormalizeExpertStrategy(strategy string) string {
	switch strings.TrimSpace(strategy) {
	case "explicit":
		return "auto"
	default:
		return strings.TrimSpace(strategy)
	}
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
	case "auto", "local_first", "joint", "local_only":
		return kind == "agent"
	default:
		return false
	}
}

func (p ExpertPolicy) view() (expertPolicyView, error) {
	v := expertPolicyView{Mode: p.Mode, Strategy: NormalizeExpertStrategy(p.Strategy), Revision: p.Revision}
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

func (p ExpertPolicy) approvedExternally() bool {
	return p.Kind == "agent" && p.Revision > 0 && p.ExternalRevision != nil && *p.ExternalRevision == p.Revision
}

func (p expertPolicyView) enabled() bool { return p.Mode != "disabled" && p.Strategy != "local_only" }

// An old total-off configuration has no independent opt-in. Only a matching,
// explicitly reviewed policy revision can keep consultation on in this mode.
func agentTotalOff(db *gorm.DB, tenant uint64, agentID string, lock bool) (bool, error) {
	if lock {
		db = db.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var agent types.CustomAgent
	err := db.Select("config").Where("tenant_id=? AND id=?", tenant, agentID).Take(&agent).Error
	if errors.Is(err, gorm.ErrRecordNotFound) && slices.Contains(types.GetBuiltinAgentIDs(), agentID) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if err := agent.Config.Collaboration.Validate(); err != nil {
		return true, ErrRelayDenied
	}
	return agent.Config.Collaboration != nil && agent.Config.Collaboration.Mode == types.CollaborationModeOff, nil
}

func policyView(db *gorm.DB, tenant uint64, kind, owner string, lock bool) (expertPolicyView, error) {
	off := false
	var err error
	if kind == "agent" {
		off, err = agentTotalOff(db, tenant, owner, lock)
		if err != nil {
			return expertPolicyView{}, err
		}
	}
	if lock {
		db = db.Clauses(clause.Locking{Strength: "UPDATE"})
	}
	var p ExpertPolicy
	err = db.Where("tenant_id=? AND kind=? AND owner_id=?", tenant, kind, owner).Take(&p).Error
	var view expertPolicyView
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound):
		view, err = expertPolicyView{Mode: "inherit", TargetIDs: []string{}, Strategy: "inherit"}, nil
	case err == nil:
		view, err = p.view()
	}
	if err == nil && kind == "agent" {
		if off && !p.approvedExternally() && view.enabled() {
			view.Strategy = "local_only"
		}
		enabled := view.enabled()
		view.ExternalEnabled = &enabled
	}
	return view, err
}

// GetExpertPolicy returns only this workspace's restrictions, not an effective grant.
func (h *Handler) GetExpertPolicy(c *gin.Context) {
	workspace, kind, owner := tenant(c), c.Param("kind"), c.Param("owner_id")
	db := h.store.db.WithContext(c.Request.Context())
	if err := checkExpertOwner(db, workspace, kind, owner); err != nil {
		respond(c, 0, nil, err)
		return
	}
	view, err := policyView(db, workspace, kind, owner, false)
	respond(c, http.StatusOK, view, err)
}

// PutExpertPolicy atomically replaces a restriction at an exact revision.
// Even resetting to inherit retains a revision so stale forms cannot undo it.
func (h *Handler) PutExpertPolicy(c *gin.Context) {
	var body struct {
		Mode            string   `json:"mode"`
		TargetIDs       []string `json:"target_ids"`
		Strategy        string   `json:"strategy"`
		ExternalEnabled *bool    `json:"external_enabled"`
		Revision        *int64   `json:"revision"`
	}
	if !relayBody(c, &body) {
		return
	}
	workspace, kind, owner := tenant(c), c.Param("kind"), c.Param("owner_id")
	view := expertPolicyView{Mode: body.Mode, TargetIDs: body.TargetIDs, Strategy: NormalizeExpertStrategy(body.Strategy)}
	if body.Revision == nil || *body.Revision < 0 || *body.Revision == math.MaxInt64 || !view.valid(kind) ||
		(body.ExternalEnabled != nil && (kind != "agent" || *body.ExternalEnabled != view.enabled())) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	view.Revision = *body.Revision + 1
	ctx := c.Request.Context()
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := checkExpertOwner(tx, workspace, kind, owner); err != nil {
			return err
		}
		if kind == "agent" {
			previous, err := policyView(tx, workspace, kind, owner, true)
			if err != nil {
				return err
			}
			if previous.Revision != *body.Revision {
				return errStalePreview
			}
			if view.enabled() && body.ExternalEnabled == nil && !previous.enabled() {
				return ErrInvalid
			}
			enabled := view.enabled()
			view.ExternalEnabled = &enabled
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
		if body.ExternalEnabled != nil && *body.ExternalEnabled {
			p.ExternalRevision = &view.Revision
		}
		var result *gorm.DB
		if *body.Revision == 0 {
			result = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&p)
		} else {
			result = tx.Model(&p).Where("revision = ?", *body.Revision).Select("mode", "target_ids", "strategy", "revision", "external_revision").Updates(&p)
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

// ExpertRestrictions intersects live agent and exact source restrictions.
// Missing rows preserve legacy source grants. Missing schema, invalid JSON or
// query failures must never fall back to that compatibility behavior.
func (s *Store) ExpertRestrictions(ctx context.Context, tenant uint64, agentID, scopeID string) (func(string) bool, string, error) {
	deny := func(string) bool { return false }
	if tenant == 0 || !validID(agentID) || !validID(scopeID) {
		return deny, "local_only", ErrRelayDenied
	}
	off, err := agentTotalOff(s.db.WithContext(ctx), tenant, agentID, false)
	if err != nil {
		return deny, "local_only", err
	}
	var policies []ExpertPolicy
	err = s.db.WithContext(ctx).Where("tenant_id = ?", tenant).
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
			strategy = NormalizeExpertStrategy(v.Strategy)
			if p.approvedExternally() {
				off = false
			}
		}
		if v.Mode == "selected" {
			selected = append(selected, v.TargetIDs)
		}
	}
	if off {
		return deny, "local_only", nil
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
