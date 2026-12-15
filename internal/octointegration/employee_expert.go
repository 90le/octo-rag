package octointegration

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
)

type employeeExpertServices struct {
	sessions interfaces.SessionService
	models   interfaces.ModelService
}

// WithEmployeeExperts connects the restricted employee endpoints to session retrieval and models.
func (h *Handler) WithEmployeeExperts(sessions interfaces.SessionService, models interfaces.ModelService) *Handler {
	h.employee = employeeExpertServices{sessions, models}
	return h
}

type employeeExpertTask struct {
	ID                                     string
	TenantID, Application                  uint64
	Actor, Idem, Fingerprint, Kind, Target string
	Revision                               int64
	Day                                    string
	Slot                                   int
	Started                                int64
	Status, Sealed                         string
}

func (employeeExpertTask) TableName() string { return "octo_employee_expert_tasks" }

type employeeExpertRequest struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Question string `json:"question"`
	Key      string `json:"idempotency_key"`
}

type employeeCall struct {
	*Handler
	identity types.EmployeeExpertIdentity
	caller   types.Caller
	scope    types.TenantAPIKeyScope
	action   string
	task     employeeExpertTask
}

func (e *employeeCall) owner(db *gorm.DB) *gorm.DB {
	return db.Model(&employeeExpertTask{}).Where("tenant_id=? AND application=? AND actor=?", e.caller.TenantID, e.scope.KeyID, e.task.Actor)
}

// Reload the key, signed identity, directory and target permissions at every
// boundary. Never use a workspace representative or infer grants from chat.
func (e *employeeCall) grant(ctx context.Context) (types.EmployeeExpertGrant, bool) {
	db := e.store.db.WithContext(ctx)
	var app types.TenantAPIKey
	var tenant types.Tenant
	var none types.EmployeeExpertGrant
	if e.caller != types.CallerFromContext(ctx) || e.caller.Role != types.TenantRoleViewer ||
		db.Where("id=? AND tenant_id=? AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>?)", e.scope.KeyID, e.caller.TenantID, time.Now()).Take(&app).Error != nil ||
		app.FullAccess || app.IsPlatform() || !slices.Contains(app.Capabilities, string(types.APIKeyCapabilityRetrieve)) ||
		db.Select("id", "api_principal_config").Where("id=? AND status=?", e.caller.TenantID, "active").Take(&tenant).Error != nil ||
		tenant.APIPrincipalConfig == nil || tenant.APIPrincipalConfig.Mode != types.APIPrincipalModeSignedToken || !e.identity.Validate(&tenant, &app) {
		return none, false
	}
	var binding *types.EmployeeRetrievalBinding
	for _, b := range tenant.APIPrincipalConfig.EmployeeAccess[app.ID] {
		if b.Subject == e.identity.Subject {
			if binding != nil {
				return none, false
			}
			binding = &b
		}
	}
	if binding == nil || binding.UserID != e.caller.UserID || !binding.ValidExpertGrants() ||
		!teamSubset(app.KnowledgeBaseIDs, e.scope.KnowledgeBaseIDs) || !teamSubset(binding.KnowledgeBaseIDs, e.scope.KnowledgeBaseIDs) {
		return none, false
	}
	for _, g := range binding.ExpertGrants {
		if g.Kind == e.task.Kind && g.ID == e.task.Target && g.Revision == e.task.Revision {
			return g, (e.action == "query" && g.Query) || (e.action == "download" && g.Download) || (e.action == g.Kind && g.Invoke)
		}
	}
	return none, false
}

// A unique per-day slot and a second unique idempotency constraint arbitrate
// concurrent processes. Charges include failed attempts. Replays never rerun.
func (e *employeeCall) claim(ctx context.Context, limit int) (bool, int) {
	db := e.store.db.WithContext(ctx)
	for attempt := 0; attempt <= limit; attempt++ {
		var rows []employeeExpertTask
		if e.owner(db).Select("id", "idem", "slot").Where("idem=? OR (kind=? AND target=? AND day=?)",
			e.task.Idem, e.task.Kind, e.task.Target, e.task.Day).Find(&rows).Error != nil {
			return false, 503
		}
		for _, row := range rows {
			if row.Idem != e.task.Idem {
				continue
			}
			var prev employeeExpertTask
			if e.owner(db).Where("id=?", row.ID).Take(&prev).Error != nil {
				return false, 503
			}
			if prev.Fingerprint != e.task.Fingerprint {
				return false, 409
			}
			e.task = prev
			return false, 200
		}
		if len(rows) >= limit {
			return false, 429
		}
		e.task.Slot = len(rows) + 1
		result := db.Clauses(clause.OnConflict{DoNothing: true}).Create(&e.task)
		if result.Error != nil {
			return false, 503
		}
		if result.RowsAffected == 1 {
			return true, 200
		}
	}
	return false, 429
}

func (e *employeeCall) begin(ctx context.Context, c *gin.Context) (string, int) {
	if e.action == "query" || e.action == "download" {
		if !types.ValidEmployeeExpertID(c.Param("id")) || (e.action == "download" && c.Param("artifact_id") != "report") ||
			e.owner(e.store.db.WithContext(ctx)).Where("id=?", c.Param("id")).Take(&e.task).Error != nil {
			return "", 403
		}
		return "", 200
	}
	var req employeeExpertRequest
	reader := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10))
	reader.DisallowUnknownFields()
	if reader.Decode(&req) != nil || reader.Decode(new(any)) != io.EOF || !types.ValidEmployeeExpertID(req.ID) ||
		!types.ValidEmployeeExpertID(req.Key) || req.Revision < 1 || strings.TrimSpace(req.Question) == "" ||
		utf8.RuneCountInString(req.Question) > 2000 || strings.ContainsRune(req.Question, 0) {
		return "", 400
	}
	now := time.Now().UTC()
	e.task.ID, e.task.Kind, e.task.Target, e.task.Revision = uuid.NewString(), e.action, req.ID, req.Revision
	e.task.Idem = relayDigest(req.Key)
	e.task.Fingerprint = relayDigest(req.ID, e.action, strconv.FormatInt(req.Revision, 10), req.Question)
	e.task.Day, e.task.Started, e.task.Status = now.Format(time.DateOnly), now.Unix(), "running"
	grant, ok := e.grant(ctx)
	if !ok {
		return "", 403
	}
	if _, ok := e.plan(ctx); !ok {
		return "", 403
	}
	if len(utils.GetAESKey()) != 32 || e.employee.models == nil || e.employee.sessions == nil {
		return "", 503
	}
	fresh, code := e.claim(ctx, grant.DailyLimit)
	if !fresh {
		return "", code
	}
	return req.Question, 200
}

// EmployeeExpert dispatches only the requested signed employee operation.
func (h *Handler) EmployeeExpert(action string) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		reject := func(status int) {
			c.AbortWithStatusJSON(status, gin.H{"success": false, "error": "employee request unavailable"})
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 90*time.Second)
		defer cancel()
		marker, _ := c.Get(types.EmployeeExpertIdentityKey)
		identity, valid := marker.(types.EmployeeExpertIdentity)
		scope, ok := types.TenantAPIKeyScopeFromContext(ctx)
		caller := types.CallerFromContext(ctx)
		if !ok || !valid || identity.Validate == nil || identity.Subject == "" || scope.KeyID == 0 || scope.FullAccess || scope.IsPlatform() ||
			!scope.IsKnowledgeBaseRestricted() || !scope.HasCapability(types.APIKeyCapabilityRetrieve) || caller.TenantID == 0 || caller.UserID == "" ||
			c.Request.URL.RawQuery != "" {
			reject(403)
			return
		}
		e := &employeeCall{Handler: h, identity: identity, caller: caller, scope: scope, action: action, task: employeeExpertTask{
			TenantID: caller.TenantID, Application: scope.KeyID, Actor: relayDigest(identity.Subject, caller.UserID),
		}}
		defer func() {
			statusCode := c.Writer.Status()
			targetDigest := ""
			if e.task.Target != "" {
				targetDigest = relayDigest(e.task.Target)[:16]
			}
			actorDigest := e.task.Actor
			if len(actorDigest) > 16 {
				actorDigest = actorDigest[:16]
			}
			logger.Infof(ctx, "[employee-expert] tenant=%d app=%d actor=%.16s action=%s target=%.16s task=%.16s status=%d",
				caller.TenantID, scope.KeyID, e.task.Actor, action, targetDigest, relayDigest(e.task.ID), statusCode)
			auditCtx, auditCancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer auditCancel()
			rawDetails, _ := json.Marshal(map[string]any{
				"application_id": scope.KeyID,
				"actor_digest":   actorDigest,
				"action":         action,
				"target_kind":    e.task.Kind,
				"target_digest":  targetDigest,
				"task_id":        e.task.ID,
				"task_status":    e.task.Status,
				"http_status":    statusCode,
			})
			if err := h.store.db.WithContext(auditCtx).Create(&types.AuditLog{
				TenantID:    caller.TenantID,
				ActorUserID: caller.UserID,
				ActorRole:   string(caller.Role),
				Action:      "octo.employee." + types.AuditAction(action),
				ScopeType:   "employee_expert",
				ScopeID:     e.task.ID,
				Details:     types.JSON(rawDetails),
				CreatedAt:   time.Now().UTC(),
			}).Error; err != nil {
				logger.Warnf(auditCtx, "[employee-expert] audit write failed: %v", err)
			}
		}()
		question, status := e.begin(ctx, c)
		if status != 200 {
			reject(status)
			return
		}
		if question != "" {
			if status = e.execute(ctx, question); status != 200 {
				reject(status)
				return
			}
		}
		if _, ok = e.plan(ctx); !ok {
			reject(403)
			return
		}
		if e.task.Status == "running" && time.Now().Unix()-e.task.Started > 100 {
			e.task.Status = "failed"
			e.owner(h.store.db.WithContext(ctx)).Where("id=? AND status=?", e.task.ID, "running").Update("status", "failed")
		}
		data := gin.H{"id": e.task.ID, "status": e.task.Status}
		// An invoke grant admits a new answer, never an implicit read of past
		// answers. A replay can recover the receipt without repeating work.
		if question == "" && (action == "expert" || action == "team") {
			grant, allowed := e.grant(ctx)
			if !allowed {
				reject(403)
				return
			}
			if !grant.Query {
				c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
				return
			}
			e.action = "query"
		}
		if e.task.Status == "succeeded" {
			plain, err := utils.DecryptAESGCM(e.task.Sealed, utils.GetAESKey())
			var result employeeExpertResult
			if err != nil || json.Unmarshal([]byte(plain), &result) != nil || result.Task != e.task.ID || !e.current(ctx, result.Sources) {
				reject(403)
				return
			}
			if action == "download" {
				c.Header("Content-Disposition", `attachment; filename="report.md"`)
				c.Header("X-Content-Type-Options", "nosniff")
				c.Data(http.StatusOK, "text/markdown; charset=utf-8", []byte(result.Answer))
				return
			}
			data["answer"] = result.Answer
			if grant, allowed := e.grant(ctx); !allowed {
				reject(403)
				return
			} else if grant.Download {
				data["artifacts"] = []gin.H{{"id": "report", "name": "report.md"}}
			}
		} else if action == "download" {
			reject(409)
			return
		}
		c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
	}
}
