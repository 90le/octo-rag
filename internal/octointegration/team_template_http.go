package octointegration

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type teamDraft struct {
	ID           string                     `json:"id"`
	Revision     int64                      `json:"revision"`
	Name         string                     `json:"name"`
	LeadAgentID  string                     `json:"lead_agent_id"`
	Shared       bool                       `json:"shared"`
	Config       *types.CollaborationConfig `json:"config"`
	IMGrants     []TeamIMGrant              `json:"im_grants"`
	FromRevision int64                      `json:"from_revision"`
	FixedTeam    *FixedTeam                 `json:"fixed_team,omitempty"`
}

type teamHeader struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Revision  int64  `json:"revision"`
	Shared    bool   `json:"shared"`
	Owned     bool   `json:"owned"`
	Available bool   `json:"available"`
	Bound     bool   `json:"bound"`
}

func teamActor(c *gin.Context, db *gorm.DB) (types.Caller, error) {
	c.Header("Cache-Control", "no-store")
	caller, err := expertActor(c, db.WithContext(c.Request.Context()))
	if err != nil || !caller.Role.HasPermission(types.TenantRoleContributor) || types.ActingViaFromContext(c.Request.Context()) != "" {
		return types.Caller{}, access.ErrForbidden
	}
	return caller, nil
}

// TeamTemplates lists current versions for the editor's Lead. Only the owner
// sees disabled entries so they can revoke a share even after resource loss.
func (h *Handler) TeamTemplates(c *gin.Context) {
	ctx := c.Request.Context()
	caller, err := teamActor(c, h.store.db)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	lead := c.Query("lead_agent_id")
	if !validID(lead) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	var records []TeamTemplateRecord
	err = h.store.db.WithContext(ctx).Where("tenant_id=? AND is_current=? AND lead_agent_id=? AND (owner_id=? OR shared=?)", caller.TenantID, true, lead, caller.UserID, true).Order("name,id").Find(&records).Error
	rows := make([]teamHeader, 0, len(records))
	for _, r := range records {
		owned := r.OwnerID == caller.UserID
		_, check := h.store.projectTeam(ctx, caller, r, nil)
		if !owned && check != nil {
			continue
		}
		d, _ := r.decode()
		rows = append(rows, teamHeader{ID: r.ID, Name: r.Name, Revision: r.Revision, Shared: r.Shared, Owned: owned, Available: check == nil, Bound: owned && len(d.IMGrants) > 0})
	}
	respond(c, http.StatusOK, gin.H{"items": rows, "can_share": caller.Role.HasPermission(types.TenantRoleAdmin)}, err)
}

// TeamTemplate rechecks the selected revision at import time.
func (h *Handler) TeamTemplate(c *gin.Context) {
	caller, err := teamActor(c, h.store.db)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	revision, e := strconv.ParseInt(c.Query("revision"), 10, 64)
	if e != nil || revision < 1 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	t, err := h.store.ResolveTeamTemplate(c.Request.Context(), caller, c.Param("id"), revision)
	respond(c, http.StatusOK, t, err)
}

// SaveTeamTemplate copies only an explicitly submitted configuration.
func (h *Handler) SaveTeamTemplate(c *gin.Context) { h.changeTeam(c, "save") }

// RollbackTeamTemplate creates a new private version without restoring grants.
func (h *Handler) RollbackTeamTemplate(c *gin.Context) { h.changeTeam(c, "rollback") }

// UnshareTeamTemplate immediately fences prior versions, including IM bindings.
func (h *Handler) UnshareTeamTemplate(c *gin.Context) { h.changeTeam(c, "unshare") }

func (h *Handler) changeTeam(c *gin.Context, op string) {
	caller, err := teamActor(c, h.store.db)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	var draft teamDraft
	if !relayBody(c, &draft) {
		return
	}
	if op != "save" {
		if draft.ID != "" || draft.Config != nil || draft.Name != "" || draft.LeadAgentID != "" || draft.Shared || draft.IMGrants != nil || draft.FixedTeam != nil || !validID(c.Param("id")) {
			respond(c, 0, nil, ErrInvalid)
			return
		}
		draft.ID = c.Param("id")
	}
	if (draft.ID == "" && draft.Revision != 0) || (draft.ID != "" && (!validID(draft.ID) || draft.Revision < 1 || draft.Revision == math.MaxInt64)) ||
		op != "rollback" && draft.FromRevision != 0 || op == "rollback" && (draft.FromRevision < 1 || draft.FromRevision >= draft.Revision) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	ctx := c.Request.Context()
	var out teamHeader
	err = h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var e error
		out, e = NewStore(tx).writeTeam(ctx, caller, draft, op)
		return e
	})
	respond(c, http.StatusOK, out, err)
}

func (s *Store) writeTeam(ctx context.Context, c types.Caller, d teamDraft, op string) (teamHeader, error) {
	var empty teamHeader
	db := s.db.WithContext(ctx)
	if !teamAccess(db, c) {
		return empty, access.ErrForbidden
	}
	var r TeamTemplateRecord
	if d.ID == "" {
		r = TeamTemplateRecord{ID: uuid.NewString(), OwnerID: c.UserID, TenantID: c.TenantID, LeadAgentID: d.LeadAgentID, IsCurrent: true}
	} else {
		// A pre-filled primary key also becomes a GORM lookup constraint.
		if err := db.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND id=? AND owner_id=? AND is_current=?", c.TenantID, d.ID, c.UserID, true).Take(&r).Error; err != nil {
			return empty, err
		}
		if r.Revision != d.Revision {
			return empty, errStalePreview
		}
	}
	var def teamDefinition
	switch op {
	case "unshare":
		if !r.Shared {
			return empty, errStalePreview
		}
		old, err := r.decode()
		if err != nil {
			return empty, err
		}
		def = old
		def.IMGrants = nil
		r.Shared = false
	case "rollback":
		var old TeamTemplateRecord
		if err := db.Where("tenant_id=? AND id=? AND owner_id=? AND revision=? AND lead_agent_id=?", c.TenantID, r.ID, c.UserID, d.FromRevision, r.LeadAgentID).Take(&old).Error; err != nil {
			return empty, err
		}
		detail, err := old.decode()
		if err != nil {
			return empty, err
		}
		def = detail
		def.IMGrants = nil
		r.Name, r.Shared = old.Name, false
		if err = s.validateTeam(ctx, c, r, &def, false, nil); err != nil {
			return empty, err
		}
	case "save":
		if d.Config == nil || r.LeadAgentID != d.LeadAgentID || d.Config.Mode == "" {
			return empty, ErrInvalid
		}
		if d.Shared && !c.Role.HasPermission(types.TenantRoleAdmin) {
			return empty, access.ErrForbidden
		}
		if !c.Role.HasPermission(types.TenantRoleAdmin) {
			for _, m := range d.Config.Members {
				if m.Pricing != nil {
					return empty, access.ErrForbidden
				}
			}
		}
		r.Name, r.Shared = d.Name, d.Shared
		def.Config, def.IMGrants = *d.Config.Clone(), d.IMGrants
		if d.FixedTeam != nil {
			fixed := *d.FixedTeam
			fixed.Seats = slices.Clone(fixed.Seats)
			def.FixedTeam = &fixed
			if len(def.Config.Members) == 0 {
				for _, seat := range fixed.Seats {
					if seat.Kind == TeamLocal {
						def.Config.Members = append(def.Config.Members, types.CollaborationMember{
							Name: seat.Name, Role: seat.Role, AgentID: seat.Ref, SkillNames: []string{},
						})
					}
				}
			}
		}
		if d.ID != "" {
			prior, err := r.decode()
			if err != nil || prior.FixedTeam != nil && d.FixedTeam == nil {
				return empty, ErrInvalid
			}
		}
		if len(def.Config.Members) == 0 && (r.Shared || len(def.IMGrants) != 0) && def.FixedTeam == nil {
			return empty, ErrInvalid
		}
		if err := s.validateTeam(ctx, c, r, &def, true, nil); err != nil {
			return empty, err
		}
	default:
		return empty, ErrInvalid
	}
	if def.FixedTeam != nil {
		def.FixedVersions, def.Versions = def.Versions, nil
	}
	encoded, err := json.Marshal(def)
	if err != nil {
		return empty, err
	}
	if d.ID != "" {
		result := db.Model(&TeamTemplateRecord{}).Where("tenant_id=? AND id=? AND revision=? AND is_current=?", c.TenantID, r.ID, d.Revision, true).UpdateColumn("is_current", false)
		if err = relayChanged(result); err != nil {
			return empty, errStalePreview
		}
	}
	r.Revision++
	r.Definition = string(encoded)
	added := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&r)
	if added.Error != nil {
		return empty, added.Error
	}
	if added.RowsAffected != 1 {
		return empty, errStalePreview
	}
	err = audit(db, ctx, c.TenantID, "", "octo.team."+types.AuditAction(op), map[string]any{"team_id": r.ID, "revision": r.Revision, "from_revision": d.FromRevision, "shared": r.Shared})
	return teamHeader{ID: r.ID, Name: r.Name, Revision: r.Revision, Owned: true, Shared: r.Shared, Bound: len(def.IMGrants) > 0, Available: op != "unshare"}, err
}
