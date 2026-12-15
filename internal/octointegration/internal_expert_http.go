package octointegration

import (
	"crypto/hmac"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type internalExpertView struct {
	internalExpertDraft
	ID          string   `json:"id"`
	OwnerID     string   `json:"owner_id"`
	Revision    int64    `json:"revision"`
	Status      string   `json:"status"`
	Permissions []string `json:"permissions"`
}

func (r internalExpertRecord) view(db *gorm.DB, d internalExpertDraft, caller types.Caller) internalExpertView {
	v := internalExpertView{internalExpertDraft: d, ID: r.ID, OwnerID: r.OwnerID, Revision: r.Revision, Status: r.Status, Permissions: r.permissions(db, d, caller)}
	if v.PositiveExamples == nil {
		v.PositiveExamples = []string{}
	}
	if v.NegativeExamples == nil {
		v.NegativeExamples = []string{}
	}
	if v.Grants == nil {
		v.Grants = []expertGrant{}
	}
	if !caller.Role.HasPermission(types.TenantRoleAdmin) {
		v.Grants = []expertGrant{}
		v.IMGrants = nil
	}
	if !slices.Contains(v.Permissions, "edit") && !slices.Contains(v.Permissions, "publish") {
		v.OwnerID = ""
		v.PositiveExamples = []string{}
		v.NegativeExamples = []string{}
		v.KnowledgeBaseIDs = []string{}
	}
	return v
}

func expertActor(c *gin.Context, db *gorm.DB) (types.Caller, error) {
	ctx := c.Request.Context()
	caller := types.CallerFromContext(ctx)
	user, ok := types.UserIDFromContext(ctx)
	_, key := types.TenantAPIKeyScopeFromContext(ctx)
	if key || !ok || types.ActingViaFromContext(ctx) != "" || user != caller.UserID || tenant(c) != caller.TenantID || !expertMember(db, caller.TenantID, user, caller.Role) {
		return types.Caller{}, access.ErrForbidden
	}
	return caller, nil
}

// ListInternalExperts lists the directory filtered by the caller’s discoverability grants.
func (h *Handler) ListInternalExperts(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	db := h.store.db.WithContext(c.Request.Context())
	caller, err := expertActor(c, db)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	var rows []internalExpertRecord
	if err = db.Where("tenant_id=?", caller.TenantID).Order("id").Find(&rows).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	out := []internalExpertView{}
	for _, r := range rows {
		var d internalExpertDraft
		if json.Unmarshal([]byte(r.Definition), &d) != nil {
			continue
		}
		v := r.view(db, d, caller)
		manage := slices.Contains(v.Permissions, "edit") || slices.Contains(v.Permissions, "publish")
		if !manage && (!slices.Contains(v.Permissions, "discover") || r.Status != "published") {
			continue
		}
		if r.Status == "published" {
			current, e := r.resolve(db, d)
			if e != nil || current.AgentVersion != r.AgentVersion {
				if !manage {
					continue
				}
				v.Status = "stale"
			}
		}
		out = append(out, v)
	}
	respond(c, http.StatusOK, out, nil)
}

// CreateInternalExpert creates a draft bound to an existing agent.
func (h *Handler) CreateInternalExpert(c *gin.Context) { h.saveInternalExpert(c, true) }

// UpdateInternalExpert updates a draft with optimistic revision checks.
func (h *Handler) UpdateInternalExpert(c *gin.Context) { h.saveInternalExpert(c, false) }

func (h *Handler) saveInternalExpert(c *gin.Context, create bool) {
	var req struct {
		Revision int64               `json:"revision"`
		Draft    internalExpertDraft `json:"draft"`
	}
	if !relayBody(c, &req) {
		return
	}
	ctx := c.Request.Context()
	var view internalExpertView
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		actor, err := expertActor(c, tx)
		if err != nil || !actor.Role.HasPermission(types.TenantRoleContributor) {
			return access.ErrForbidden
		}
		d := req.Draft
		admin := actor.Role.HasPermission(types.TenantRoleAdmin)
		if !admin && (d.AllowLeadership || len(d.Grants) > 0 || len(d.IMGrants) > 0) {
			return access.ErrForbidden
		}
		r := internalExpertRecord{TenantID: actor.TenantID, ID: uuid.NewString(), OwnerID: actor.UserID, AgentID: d.AgentID}
		if create {
			if req.Revision != 0 {
				return ErrInvalid
			}
			if !admin {
				var n int64
				if tx.Model(&types.CustomAgent{}).Where("tenant_id=? AND id=? AND created_by=?", actor.TenantID, d.AgentID, actor.UserID).Count(&n).Error != nil || n != 1 {
					return access.ErrForbidden
				}
			}
		} else {
			if req.Revision <= 0 {
				return ErrInvalid
			}
			var old internalExpertDraft
			r, old, err = loadInternalExpert(tx, actor, c.Param("id"), req.Revision, "edit")
			if err != nil {
				return err
			}
			if r.AgentID != d.AgentID {
				return ErrInvalid
			}
			if !admin {
				// An editor cannot replace or implicitly revoke an administrator's
				// coordinator grant by omitting the new field in an older client.
				if old.AllowLeadership {
					return access.ErrForbidden
				}
				d.Grants, d.IMGrants = old.Grants, old.IMGrants
			}
		}
		if !d.valid(false) || !d.checkGrants(tx, r.TenantID) {
			return ErrInvalid
		}
		if _, err = r.resolve(tx, d); err != nil {
			return err
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		r.Definition, r.AgentVersion = string(raw), ""
		if err = r.save(tx, "draft"); err != nil {
			return err
		}
		view = r.view(tx, d, actor)
		return nil
	})
	respond(c, http.StatusOK, view, err)
}

func loadInternalExpert(tx *gorm.DB, caller types.Caller, id string, revision int64, permission string) (internalExpertRecord, internalExpertDraft, error) {
	var r internalExpertRecord
	var d internalExpertDraft
	if tx.Where("tenant_id=? AND id=?", caller.TenantID, id).Take(&r).Error != nil || json.Unmarshal([]byte(r.Definition), &d) != nil {
		return r, d, access.ErrForbidden
	}
	allowed := r.permissions(tx, d, caller)
	if !slices.Contains(allowed, permission) && (permission != "preview" || (!slices.Contains(allowed, "edit") && !slices.Contains(allowed, "publish"))) {
		return r, d, access.ErrForbidden
	}
	if revision != r.Revision && revision != -1 {
		return r, d, errStalePreview
	}
	return r, d, nil
}

func (r *internalExpertRecord) save(tx *gorm.DB, status string) error {
	if r.Revision == math.MaxInt64 {
		return errStalePreview
	}
	r.Revision++
	r.Status = status
	var result *gorm.DB
	if r.Revision == 1 {
		result = tx.Clauses(clause.OnConflict{DoNothing: true}).Create(r)
	} else {
		result = tx.Model(&internalExpertRecord{}).Where("tenant_id=? AND id=? AND revision=?", r.TenantID, r.ID, r.Revision-1).
			Select("status", "definition", "agent_version", "revision").Updates(r)
	}
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != 1 {
		return errStalePreview
	}
	return audit(tx, tx.Statement.Context, r.TenantID, "", "octo.expert."+types.AuditAction(status), gin.H{"id": r.ID, "revision": r.Revision})
}

type expertDependencies struct {
	Teams    int64 `json:"teams"`
	Channels int64 `json:"channels"`
	Revision int64 `json:"revision"`
}

func (r internalExpertRecord) dependencies(tx *gorm.DB) (expertDependencies, error) {
	deps := expertDependencies{Revision: r.Revision}
	var err error
	deps.Teams, err = NewStore(tx).CountExpertTeams(tx.Statement.Context, r.TenantID, r.ID)
	if err == nil {
		err = tx.Table("im_channels").Where("tenant_id=? AND agent_id=? AND deleted_at IS NULL", r.TenantID, r.AgentID).Count(&deps.Channels).Error
	}
	return deps, err
}

// InternalExpertDependencies reports dependencies before a maintainer pauses an expert.
func (h *Handler) InternalExpertDependencies(c *gin.Context) {
	db := h.store.db.WithContext(c.Request.Context())
	caller, err := expertActor(c, db)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	r, _, err := loadInternalExpert(db, caller, c.Param("id"), -1, "preview")
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	deps, err := r.dependencies(db)
	respond(c, http.StatusOK, deps, err)
}

// SimulateInternalExpert checks routing examples without invoking the agent.
func (h *Handler) SimulateInternalExpert(c *gin.Context) { h.expertTransition(c, "preview") }

// PublishInternalExpert publishes the reviewed revision after the simulation checks.
func (h *Handler) PublishInternalExpert(c *gin.Context) { h.expertTransition(c, "published") }

// PauseInternalExpert disables new selections of an expert.
func (h *Handler) PauseInternalExpert(c *gin.Context) { h.expertTransition(c, "paused") }

func (h *Handler) expertTransition(c *gin.Context, next string) {
	c.Header("Cache-Control", "no-store")
	var req struct {
		Revision int64  `json:"revision"`
		Question string `json:"question"`
		Token    string `json:"simulation_token"`
	}
	if !relayBody(c, &req) {
		return
	}
	if req.Revision <= 0 || next == "preview" && !relayText(req.Question, 2000) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	var data any
	err := h.store.db.WithContext(c.Request.Context()).Transaction(func(tx *gorm.DB) error {
		actor, err := expertActor(c, tx)
		if err != nil {
			return err
		}
		permission := "publish"
		if next == "preview" {
			permission = "preview"
		}
		r, d, err := loadInternalExpert(tx, actor, c.Param("id"), req.Revision, permission)
		if err != nil {
			return err
		}
		if next == "published" && d.AllowLeadership && !actor.Role.HasPermission(types.TenantRoleAdmin) {
			return access.ErrForbidden
		}
		if next == "paused" {
			// Revocation must remain possible after a dependency disappears.
			if r.Status != "published" {
				return errStalePreview
			}
		} else {
			if !d.valid(true) || !d.checkGrants(tx, r.TenantID) {
				return ErrInvalid
			}
			current, err := r.resolve(tx, d)
			if err != nil {
				return err
			}
			deps, err := r.dependencies(tx)
			if err != nil {
				return err
			}
			digest := relayDigest("internal-expert", strconv.FormatUint(r.TenantID, 10), r.ID, r.Definition, current.AgentVersion, strconv.FormatInt(deps.Teams, 10), strconv.FormatInt(deps.Channels, 10))
			if next == "preview" {
				match := current.Matches(req.Question)
				token := ""
				if match {
					token = relayConfirmation(actor.UserID, digest, r.Revision, time.Now().Add(relayConfirmationTTL).Unix())
					if token == "" {
						return ErrEncryption
					}
				}
				data = gin.H{"teams": deps.Teams, "channels": deps.Channels, "revision": deps.Revision, "matched": match, "sent": false, "simulation_token": token}
				return nil
			}
			expiry := relayConfirmationExpiry(req.Token)
			if expiry == 0 || !hmac.Equal([]byte(req.Token), []byte(relayConfirmation(actor.UserID, digest, r.Revision, expiry))) {
				return errStalePreview
			}
			r.AgentVersion = current.AgentVersion
		}
		if err = r.save(tx, next); err != nil {
			return err
		}
		data = r.view(tx, d, actor)
		return nil
	})
	respond(c, http.StatusOK, data, err)
}
