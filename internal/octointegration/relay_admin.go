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
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// RelayRule is a routing draft, never proof of membership or permission.
// Roles are native human group roles, not workspace administration roles.
type RelayRule struct {
	KnowledgeDate    string   `json:"knowledge_date,omitempty"`
	ReviewDate       string   `json:"review_date,omitempty"`
	ExpiresOn        string   `json:"expires_on,omitempty"`
	Name             string   `json:"name"`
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
}

type relayDestination struct {
	AccountID string `json:"account_id"`
	GroupID   string `json:"group_id"`
	BotUID    string `json:"bot_uid"`
}

type relaySummary struct {
	relayDestination
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
	Enabled  bool   `json:"enabled"`
}

type relayRuleView struct {
	HistoryRevisions []int64    `json:"history_revisions,omitempty"`
	HistoricalRule   *RelayRule `json:"historical_rule,omitempty"`
	relaySummary
	Rule *RelayRule `json:"rule"`
}

func targetSummary(t RelayTarget) relaySummary {
	return relaySummary{
		relayDestination: relayDestination{AccountID: t.AccountID, GroupID: t.GroupID, BotUID: t.BotUID},
		ID:               t.ID, Revision: t.Revision, Enabled: t.Enabled,
	}
}

func relayText(s string, limit int) bool {
	return s != "" && strings.TrimSpace(s) == s && utf8.RuneCountInString(s) <= limit &&
		strings.IndexFunc(s, unicode.IsControl) < 0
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
	if !rule.validExpert() {
		return false
	}
	switch rule.Strategy {
	case "auto", "local_first", "product_first", "joint", "local_only":
	default:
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

func (s *RelayStore) saveRule(ctx context.Context, tenant uint64, id string, revision int64, rule RelayRule) (relayRuleView, error) {
	if tenant == 0 || !validID(id) || revision < 1 || !rule.valid() {
		return relayRuleView{}, ErrInvalid
	}
	var saved relayRuleView
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var t RelayTarget
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id = ? AND id = ?", tenant, id).Take(&t).Error; err != nil {
			return err
		}
		if t.Revision != revision {
			return errStalePreview
		}
		if err := validateRelayScopes(tx, t, rule.ScopeIDs); err != nil {
			return err
		}
		encoded, err := encodeRelayRule(tx, t, &rule, false)
		if err != nil {
			return err
		}
		// Invalidate old turns on every edit. Only the separate verified grant
		// path can enable a target again; there is no enable flag in this DTO.
		updated := tx.Model(&RelayTarget{}).Where("tenant_id = ? AND id = ? AND revision = ?", tenant, id, revision).
			UpdateColumns(map[string]any{"rule_json": encoded, "revision": revision + 1, "enabled": false})
		if updated.Error != nil {
			return updated.Error
		}
		if updated.RowsAffected != 1 {
			return errStalePreview
		}
		t.Revision++
		t.Enabled = false
		saved = relayRuleView{relaySummary: targetSummary(t), Rule: &rule}
		return audit(tx, ctx, tenant, "", "octo.relay.rule.saved", map[string]any{"target_id": id, "revision": t.Revision})
	})
	return saved, err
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
func (h *Handler) RelayTargets(c *gin.Context) {
	offset, err := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil || offset < 0 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	var rows []struct {
		RelayTarget
		RuleJSON *string
	}
	err = h.store.db.WithContext(c.Request.Context()).Model(&RelayTarget{}).Select("*").Where("tenant_id = ?", tenant(c)).Order("id").Limit(100).Offset(offset).Find(&rows).Error
	catalog := c.Query("catalog") == "1"
	counts := map[string]int{}
	if err == nil && catalog {
		var policies []string
		err = h.store.db.WithContext(c.Request.Context()).Table("octo_expert_policies").Where("tenant_id = ? AND kind = ? AND mode = ? AND strategy <> ?", tenant(c), "agent", "selected", "local_only").Pluck("target_ids", &policies).Error
		for _, raw := range policies {
			var ids []string
			if json.Unmarshal([]byte(raw), &ids) != nil {
				err = ErrInvalid
				break
			}
			for _, id := range ids {
				counts[id]++
			}
		}
	}
	type item struct {
		relaySummary
		ScopeIDs       []string `json:"scope_ids,omitempty"`
		Responsibility string   `json:"responsibility,omitempty"`
		ReviewDue      bool     `json:"review_due,omitempty"`
		Expired        bool     `json:"expired,omitempty"`
		AgentCount     *int     `json:"agent_count,omitempty"`
		Name           string   `json:"name,omitempty"`
	}
	data := make([]item, 0, len(rows))
	for _, row := range rows {
		entry := item{relaySummary: targetSummary(row.RelayTarget)}
		var label RelayRule
		if row.RuleJSON != nil && json.Unmarshal([]byte(*row.RuleJSON), &label) == nil && relayText(label.Name, 80) {
			entry.Name = label.Name
			if catalog && label.valid() {
				entry.ScopeIDs = label.ScopeIDs
				entry.ReviewDue = label.ReviewDate != "" && label.ReviewDate <= time.Now().UTC().Format(time.DateOnly)
				entry.Expired = label.expired(time.Now())
				entry.Responsibility = label.Responsibility
			}
		}
		if catalog {
			count := counts[row.ID]
			entry.AgentCount = &count
		}
		data = append(data, entry)
	}
	respond(c, http.StatusOK, data, err)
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
		target, err = NewStore(tx).Relay(nil).RegisterTarget(ctx, workspace, body.AccountID, body.GroupID, body.BotUID)
		if errors.Is(err, ErrRelayRevoked) {
			return ErrIdentityUnverified
		}
		if err != nil {
			return err
		}
		return audit(tx, ctx, workspace, "", "octo.relay.target.created", map[string]any{"target_id": target.ID})
	})
	respond(c, http.StatusCreated, targetSummary(target), err)
}

// RelayRule returns a routing draft without credential or connection metadata.
func (h *Handler) RelayRule(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	var row relayRuleRow
	if err := h.store.db.WithContext(c.Request.Context()).Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND id = ?", tenant(c), c.Param("target_id")).Take(&row).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	view, err := row.adminView(c)
	respond(c, http.StatusOK, view, err)
}

// SaveRelayRule saves an admin-reviewed draft and leaves the target disabled.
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
	if rule.expired(time.Now()) {
		return false, "expired"
	}
	_, noExternal := types.OctoTurnRestrictions(question)
	if localOnly || noExternal || rule.Strategy == "local_only" || relayLocalOnly(question) {
		return false, "local_only"
	}
	if !slices.Contains(rule.ScopeIDs, scope) || !slices.Contains(rule.Roles, role) {
		return false, "outside_rule"
	}
	return rule.capability().match(question)
}

// PreviewRelayRule is a local dry run over simulated input. A match never
// authorizes a caller or returns the question, any credentials or message body.
func (h *Handler) PreviewRelayRule(c *gin.Context) {
	var req struct {
		ScopeID   string `json:"scope_id"`
		Role      string `json:"role"`
		Question  string `json:"question"`
		LocalOnly bool   `json:"local_only"`
	}
	if !relayBody(c, &req) {
		return
	}
	if !validID(req.ScopeID) || !relayRole(req.Role) || !relayText(req.Question, 2000) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	ctx, workspace := c.Request.Context(), tenant(c)
	view, err := h.store.Relay(nil).readRule(ctx, workspace, c.Param("target_id"))
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	if view.Rule == nil {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	match, reason := view.Rule.preview(req.Question, req.ScopeID, req.Role, req.LocalOnly)
	if match {
		// Exercise the same disclosure and final length checks as delivery,
		// without resolving credentials or opening a transport.
		expert := productExpert{background: view.Rule.BusinessContext}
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
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	comparison := h.store.compareRelayRules(ctx, workspace, view, req.ScopeID, req.Role, req.Question, req.LocalOnly)
	respond(c, http.StatusOK, gin.H{"candidate": match, "reason": reason, "strategy": view.Rule.Strategy, "revision": view.Revision, "dry_run": true, "sent": false, "comparison": comparison}, nil)
}
