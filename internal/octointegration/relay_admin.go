package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// RelayRule is a routing draft, never proof of membership or permission.
// Roles are native human group roles, not workspace administration roles.
type RelayRule struct {
	Purpose          string   `json:"purpose,omitempty"`
	Name             string   `json:"name"`
	ShortName        string   `json:"short_name,omitempty"`
	Aliases          []string `json:"aliases"`
	Responsibility   string   `json:"responsibility"`
	Exclusions       []string `json:"exclusions"`
	PositiveExamples []string `json:"positive_examples"`
	NegativeExamples []string `json:"negative_examples"`
	ScopeIDs         []string `json:"scope_ids"`
	Roles            []string `json:"roles"`
	Strategy         string   `json:"strategy"`
	BusinessContext  string   `json:"business_context,omitempty"`
	AnswerExclusions []string `json:"answer_exclusions,omitempty"`
	ReusePolicy      string   `json:"reuse_policy,omitempty"`
	ConsultExpired   bool     `json:"consult_expired,omitempty"`
	AudiencePolicy   string   `json:"audience_policy,omitempty"`
}

type relayDestination struct {
	AccountID string `json:"account_id"`
	GroupID   string `json:"group_id"`
	BotUID    string `json:"bot_uid"`
}

type relaySummary struct {
	relayDestination
	ID             string `json:"id"`
	Revision       int64  `json:"revision"`
	Enabled        bool   `json:"enabled"`
	ActiveRevision int64  `json:"active_revision,omitempty"`
	Pending        bool   `json:"pending,omitempty"`
}

type relayRuleView struct {
	relaySummary
	Rule       *RelayRule `json:"rule"`
	ActiveRule *RelayRule `json:"active_rule,omitempty"`
	History    []int64    `json:"history,omitempty"`
}

func targetSummary(t RelayTarget) relaySummary {
	out := relaySummary{
		relayDestination: relayDestination{AccountID: t.AccountID, GroupID: t.GroupID, BotUID: t.BotUID},
		ID:               t.ID, Revision: t.Revision, Enabled: t.Enabled,
	}
	if t.Enabled {
		out.ActiveRevision = t.Revision
	}
	return out
}

func relayText(s string, limit int) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= limit &&
		strings.IndexFunc(s, unicode.IsControl) < 0
}

// Model-backed preview and dispatch preserve line breaks for the planner.
// Only validation uses a space in place of each permitted layout character.
func validRelayQuestion(question string, planned bool) bool {
	if planned {
		question = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(question)
	}
	return relayText(question, 2000)
}

func validRelayList(list []string, maxCount, maxLength int) bool {
	return invalidRelayListLine(list, maxCount, maxLength) == 0
}

func invalidRelayListLine(list []string, maxCount, maxLength int) int {
	if len(list) > maxCount {
		return maxCount + 1
	}
	seen := map[string]bool{}
	for i, s := range list {
		key := strings.ToLower(s)
		if !relayText(s, maxLength) || seen[key] {
			return i + 1
		}
		seen[key] = true
	}
	return 0
}

func relayRole(role string) bool {
	return role == "owner" || role == "admin" || role == "member"
}

func (rule RelayRule) valid() bool {
	if !rule.validExpert() || !slices.Contains([]string{"", "consult", "request"}, rule.Purpose) ||
		!slices.Contains([]string{"", "strict", "group"}, rule.AudiencePolicy) {
		return false
	}
	switch rule.Strategy {
	case "auto", "local_first", "product_first", "joint", "local_only":
	default:
		return false
	}
	if rule.ShortName != "" && (!relayText(rule.ShortName, 24) || !safeSourceName(rule.ShortName)) {
		return false
	}
	if !relayText(rule.Name, 80) || !relayText(rule.Responsibility, 1000) ||
		!validRelayList(rule.Aliases, 20, 80) || !validRelayList(rule.Exclusions, 20, 300) ||
		!validRelayList(rule.PositiveExamples, 20, 500) || !validRelayList(rule.NegativeExamples, 20, 500) ||
		len(rule.ScopeIDs) == 0 || !validRelayList(rule.ScopeIDs, 100, 128) ||
		len(rule.Roles) == 0 || !validRelayList(rule.Roles, 3, 16) {
		return false
	}
	for _, role := range rule.Roles {
		if !relayRole(role) {
			return false
		}
	}
	for _, positive := range rule.PositiveExamples {
		for _, negative := range rule.NegativeExamples {
			if strings.EqualFold(positive, negative) {
				return false
			}
		}
	}
	return true
}

// The target group is dedicated to relay traffic. Do not allow a parent or
// child of that group as an ordinary source, even via a different account.
func validateRelayScopes(db *gorm.DB, t RelayTarget, ids []string) error {
	var count int64
	err := verifiedRelayScopes(db, t.TenantID).Where("id IN ? AND group_id <> ?", ids, t.GroupID).Count(&count).Error
	if err != nil {
		return err
	}
	if count != int64(len(ids)) {
		return ErrInvalid
	}
	return nil
}

func verifiedRelayScopes(db *gorm.DB, tenant uint64) *gorm.DB {
	return db.Model(&Scope{}).Where("tenant_id = ?", tenant).
		Where("name_source = ? AND sync_status = ? AND verified_at IS NOT NULL AND member_questions_enabled = ?", "octo", "verified", true)
}

type relayRuleRow struct {
	RelayTarget
	RuleJSON *string
}

func (s *RelayStore) readRule(ctx context.Context, tenant uint64, id string) (relayRuleView, error) {
	var row relayRuleRow
	err := s.db.WithContext(ctx).Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND id = ?", tenant, id).Take(&row).Error
	if err != nil {
		return relayRuleView{}, err
	}
	return row.view()
}

func (row relayRuleRow) view() (relayRuleView, error) {
	view := relayRuleView{relaySummary: targetSummary(row.RelayTarget)}
	if row.RuleJSON != nil {
		if json.Unmarshal([]byte(*row.RuleJSON), &view.Rule) != nil || view.Rule == nil || !view.Rule.valid() {
			return relayRuleView{}, ErrInvalid
		}
	}
	return view, nil
}

func relayBody(c *gin.Context, dst any) bool {
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 128<<10))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil || decoder.Decode(new(any)) != io.EOF {
		respond(c, 0, nil, ErrInvalid)
		return false
	}
	return true
}

// RelayTargets lists only safe fields of this workspace's registrations.
// @Summary      分页读取工作区转询目标
// @Description  限工作区管理员。按 ID 顺序返回。catalog=1 时返回目录信息，若计数跳过无效策略，warning 为 invalid_expert_policies，skipped_policies 表示跳过的策略数。
// @Tags         知识运营
// @Produce      json
// @Param        catalog query string false "设为 1 时附带目录与关联智能体计数"
// @Param        limit query int false "页大小" minimum(1) maximum(100) default(100)
// @Param        offset query int false "起始偏移量" minimum(0) maximum(1000000) default(0)
// @Success      200 {object} object{success=boolean,data=[]relaySummary{scope_ids=[]string,responsibility=string,agent_count=integer,name=string},offset=integer,limit=integer,total=integer,warning=string,skipped_policies=integer} "不返回原始规则"
// @Failure      400 {object} object{error=string} "分页参数无效"
// @Failure      403 {object} object{error=string} "需要工作区管理权限"
// @Failure      500 {object} object{error=string} "读取失败"
// @Security     Bearer
// @Router       /octo/relay/targets [get]
func (h *Handler) RelayTargets(c *gin.Context) {
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 || offset > 1000000 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	limit, err := strconv.Atoi(c.DefaultQuery("limit", "100"))
	if err != nil || limit < 1 || limit > 100 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	q := h.store.db.WithContext(c.Request.Context()).Model(&RelayTarget{}).Where("tenant_id = ?", tenant(c))
	var total int64
	if err := q.Count(&total).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	var rows []relayRuleRow
	err = q.Select("id,account_id,group_id,bot_uid,enabled,revision,rule_json").Order("id").Limit(limit).Offset(offset).Find(&rows).Error
	catalog := c.Query("catalog") == "1"
	counts := map[string]int{}
	pending := map[string]bool{}
	if err == nil && catalog && len(rows) > 0 {
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.ID)
		}
		var candidates []string
		err = h.store.db.WithContext(c.Request.Context()).Table("octo_relay_target_revisions r").
			Joins("JOIN octo_relay_targets t ON t.tenant_id=r.tenant_id AND t.id=r.target_id AND t.revision=r.base_revision").
			Where("r.tenant_id=? AND r.state=? AND r.target_id IN ?", tenant(c), "candidate", ids).Pluck("r.target_id", &candidates).Error
		for _, id := range candidates {
			pending[id] = true
		}
	}
	skipped := 0
	if err == nil && catalog && len(rows) > 0 {
		// Scan policies in bounded pages. Only retain counts for visible targets.
		for _, row := range rows {
			counts[row.ID] = 0
		}
		query := h.store.db.WithContext(c.Request.Context()).Table("octo_expert_policies").
			Where("tenant_id = ? AND kind = ? AND mode = ? AND strategy <> ?", tenant(c), "agent", "selected", "local_only").
			Select("owner_id,target_ids").Order("owner_id").Limit(200)
		var after string
		for {
			var policies []ExpertPolicy
			page := query.Session(&gorm.Session{})
			if after != "" {
				page = page.Where("owner_id > ?", after)
			}
			if err = page.Find(&policies).Error; err != nil {
				break
			}
			for _, policy := range policies {
				var ids []string
				if json.Unmarshal([]byte(policy.TargetIDs), &ids) != nil || ids == nil {
					skipped++
					continue
				}
				seen := map[string]bool{}
				for _, id := range ids {
					if _, ok := counts[id]; ok && !seen[id] {
						counts[id]++
						seen[id] = true
					}
				}
			}
			if len(policies) < 200 {
				break
			}
			after = policies[len(policies)-1].OwnerID
		}
	}
	type item struct {
		relaySummary
		ScopeIDs       []string `json:"scope_ids,omitempty"`
		Responsibility string   `json:"responsibility,omitempty"`
		AgentCount     *int     `json:"agent_count,omitempty"`
		Name           string   `json:"name,omitempty"`
	}
	data := make([]item, 0, len(rows))
	for _, row := range rows {
		entry := item{relaySummary: targetSummary(row.RelayTarget)}
		entry.Pending = pending[row.ID]
		var label RelayRule
		if row.RuleJSON != nil && json.Unmarshal([]byte(*row.RuleJSON), &label) == nil && relayText(label.Name, 80) {
			entry.Name = label.Name
			if catalog && label.valid() {
				entry.ScopeIDs = label.ScopeIDs
				entry.Responsibility = label.Responsibility
			}
		}
		if catalog {
			count := counts[row.ID]
			entry.AgentCount = &count
		}
		data = append(data, entry)
	}
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	result := gin.H{"success": true, "data": data, "offset": offset, "limit": limit, "total": total}
	if skipped > 0 {
		logger.Warnf(c.Request.Context(), "[Octo] ignored %d invalid expert policies in catalog counts", skipped)
		result["warning"] = "invalid_expert_policies"
		result["skipped_policies"] = skipped
	}
	c.JSON(http.StatusOK, result)
}

// CreateRelayTarget registers an inactive destination. No platform operation
// or membership verification takes place while creating a draft.
func (h *Handler) CreateRelayTarget(c *gin.Context) {
	var body relayDestination
	if !relayBody(c, &body) {
		return
	}
	ctx, workspace := c.Request.Context(), tenant(c)
	var target RelayTarget
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var err error
		var created bool
		target, created, err = NewStore(tx).Relay(nil).registerTarget(ctx, workspace, body.AccountID, body.GroupID, body.BotUID)
		if errors.Is(err, ErrRelayRevoked) {
			return ErrIdentityUnverified
		}
		if err != nil {
			return err
		}
		if !created {
			return nil
		}
		return audit(tx, ctx, workspace, "", "octo.relay.target.created", map[string]any{"target_id": target.ID})
	})
	respond(c, http.StatusCreated, targetSummary(target), err)
}

// RelayRule returns a routing draft without credential or connection metadata.
func (h *Handler) RelayRule(c *gin.Context) {
	store := h.store.Relay(nil)
	if raw, ok := c.GetQuery("revision"); ok {
		revision, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || revision < 1 {
			respond(c, 0, nil, ErrInvalid)
			return
		}
		view, err := store.historicalRule(c.Request.Context(), tenant(c), c.Param("target_id"), revision)
		respond(c, http.StatusOK, view, err)
		return
	}
	view, err := store.editableRule(c.Request.Context(), tenant(c), c.Param("target_id"))
	respond(c, http.StatusOK, view, err)
}

// SaveRelayRule never publishes a draft. A local-only restriction takes effect immediately.
func (h *Handler) SaveRelayRule(c *gin.Context) {
	var req struct {
		Revision int64     `json:"revision"`
		Rule     RelayRule `json:"rule"`
	}
	if !relayBody(c, &req) {
		return
	}
	view, err := h.store.Relay(nil).saveRule(c.Request.Context(), tenant(c), c.Param("target_id"), req.Revision, req.Rule)
	if errors.Is(err, ErrInvalid) {
		if field, line := req.Rule.invalidExpertField(); field != "" {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "invalid scope configuration", "code": "octo_relay_invalid_field", "field": field, "line": line,
			})
			return
		}
	}
	respond(c, http.StatusOK, view, err)
}

func (rule RelayRule) preview(question, scope, role string, localOnly bool) (bool, string) {
	return rule.screenQuestion(question, scope, role, localOnly, false)
}

func (rule RelayRule) screenQuestion(question, scope, role string, localOnly, planned bool) (bool, string) {
	if localOnly || rule.Strategy == "local_only" || relayLocalOnly(question) {
		return false, "local_only"
	}
	if !slices.Contains(rule.ScopeIDs, scope) || !slices.Contains(rule.Roles, role) {
		return false, "outside_rule"
	}
	if planned {
		return rule.capability().matchTopic(question)
	}
	return rule.capability().match(question)
}

// PreviewRelayRule checks a draft locally or simulates an active entry
// through its decision model. Neither path has a delivery adapter.
func (h *Handler) PreviewRelayRule(c *gin.Context) {
	var req struct {
		ScopeID      string `json:"scope_id"`
		Role         string `json:"role"`
		Question     string `json:"question"`
		LocalOnly    bool   `json:"local_only"`
		AgentID      string `json:"agent_id"`
		NoDelegation bool   `json:"no_delegation"`
	}
	if !relayBody(c, &req) {
		return
	}
	if !validID(req.ScopeID) || !relayRole(req.Role) || !validRelayQuestion(req.Question, req.AgentID != "") {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	ctx, workspace := c.Request.Context(), tenant(c)
	store := h.store.Relay(nil)
	load := store.editableRule
	if req.AgentID != "" {
		load = store.readRule
	}
	view, err := load(ctx, workspace, c.Param("target_id"))
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	if view.Rule == nil {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	if req.AgentID != "" {
		h.previewAgentRelay(c, view, req.AgentID, req.ScopeID, req.Role, req.Question, req.LocalOnly || req.NoDelegation)
		return
	}
	match, reason := view.Rule.preview(req.Question, req.ScopeID, req.Role, req.LocalOnly || req.NoDelegation)
	if match {
		// Exercise the same disclosure and final length checks as delivery,
		// without resolving credentials or opening a transport.
		expert := productExpert{}
		if _, prepareErr := expert.PrepareQuestion(req.Question); prepareErr != nil {
			match, reason = false, "unsafe_question"
		}
	}
	if match {
		err = validateRelayScopes(h.store.db.WithContext(ctx), RelayTarget{TenantID: workspace, GroupID: view.GroupID}, []string{req.ScopeID})
		if errors.Is(err, ErrInvalid) {
			match, reason, err = false, "scope_unavailable", nil
		}
	}
	respond(c, http.StatusOK, gin.H{"candidate": match, "reason": reason, "strategy": view.Rule.Strategy, "revision": view.Revision, "dry_run": true, "sent": false}, err)
}

// ResetRelayTargetCooldown clears health cooldown claims for a single target in
// this workspace and records an audit event.
func (h *Handler) ResetRelayTargetCooldown(c *gin.Context) {
	ctx, workspace, targetID := c.Request.Context(), tenant(c), c.Param("target_id")
	if _, apiKey := types.TenantAPIKeyScopeFromContext(ctx); apiKey {
		respond(c, 0, nil, access.ErrForbidden)
		return
	}
	if workspace == 0 || !validID(targetID) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	var cleared int64
	err := h.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var target RelayTarget
		if err := tx.Where("tenant_id = ? AND id = ?", workspace, targetID).Take(&target).Error; err != nil {
			return err
		}
		res := tx.Exec("DELETE FROM octo_relay_claims WHERE tenant_id = ? AND kind = ? AND target_id = ?", workspace, "health", targetID)
		if res.Error != nil {
			return res.Error
		}
		cleared = res.RowsAffected
		return audit(tx, ctx, workspace, "", "octo.relay.cooldown.reset", map[string]any{"target_id": targetID, "cleared": cleared})
	})
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "target_id": targetID, "cleared": cleared})
}
