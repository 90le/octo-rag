package octointegration

import (
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

type relayAvailability struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	ShortName string `json:"short_name,omitempty"`
	Reason    string `json:"reason"`
	Responded bool   `json:"responded"`
}

func relayBindingReason(t RelayTarget, r *RelayRule, scope, role string, permit func(string) bool) string {
	switch {
	case !t.Enabled:
		return "paused"
	case r == nil:
		return "invalid"
	case !slices.Contains(r.ScopeIDs, scope):
		return "scope"
	case !slices.Contains(r.Roles, role):
		return "role"
	case r.Strategy == "local_only":
		return "local"
	case permit != nil && !permit(t.ID):
		return "policy"
	}
	return ""
}

// RelayAvailability describes saved configuration for workspace admins only.
// It neither probes a remote group nor grants authority for a real question.
func (h *Handler) RelayAvailability(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	ctx, workspace := c.Request.Context(), tenant(c)
	agentID, scopeID, role := c.Query("agent_id"), c.Query("scope_id"), c.Query("role")
	if workspace == 0 || !validID(agentID) || !validID(scopeID) || !relayRole(role) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	db := h.store.db.WithContext(ctx)
	var agent types.CustomAgent
	var scope Scope
	if err := db.Where("tenant_id=? AND id=?", workspace, agentID).Take(&agent).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	if err := db.Where("tenant_id=? AND id=?", workspace, scopeID).Take(&scope).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	var reason string
	var permit func(string) bool
	var strategy string
	switch {
	case !agent.Config.EntryEnabled() || !agent.IsAgentMode():
		reason = "entry"
	case scope.NameSource != "octo" || scope.SyncStatus != "verified" || scope.VerifiedAt == nil || !scope.MemberQuestionsEnabled:
		reason = "unverified"
	default:
		_, err := relaySourceAgentBindings(db, workspace, []Scope{scope}, false, agentID, h.relayChannelPolicy)
		switch {
		case errors.Is(err, errRelayChannelOff):
			reason = "channel"
		case err != nil:
			reason = "binding"
		case !h.store.ExternalChoiceAllowed(ctx, workspace, agentID, agent.Config.Collaboration):
			reason = "policy"
		default:
			permit, strategy, err = h.store.ExpertRestrictions(ctx, workspace, agentID, scopeID)
			if err != nil {
				respond(c, 0, nil, err)
				return
			}
		}
	}
	var rows []relayRuleRow
	if err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id=?", workspace).Order("id").Find(&rows).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	var grants []relayGrant
	if err := db.Table("octo_relay_grants AS g").Select("g.target_id, g.revision").
		Joins("JOIN octo_relay_targets AS t ON g.tenant_id=t.tenant_id AND g.target_id=t.id AND g.revision=t.revision").
		Where("g.tenant_id=? AND g.grant_digest<>''", workspace).Find(&grants).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	authorized := map[relaySelectionPin]bool{}
	for _, g := range grants {
		authorized[relaySelectionPin{g.TargetID, g.Revision}] = true
	}
	// A past answer is evidence of a response on this revision only, never a heartbeat.
	var replies []struct {
		TargetID       string
		TargetRevision int64
	}
	if err := db.Table("octo_relay_threads AS t").Distinct("t.target_id", "t.target_revision").
		Joins("JOIN octo_relay_turns AS r ON r.tenant_id=t.tenant_id AND r.thread_id=t.id").
		Where("t.tenant_id=? AND t.scope_id=? AND r.answer_ref<>''", workspace, scopeID).Find(&replies).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	responded := map[relaySelectionPin]bool{}
	for _, r := range replies {
		responded[relaySelectionPin{r.TargetID, r.TargetRevision}] = true
	}
	var connections []Connection
	if err := db.Select("account_id", "verified_identity", "updated_at").Where("tenant_id=?", workspace).Find(&connections).Error; err != nil {
		respond(c, 0, nil, err)
		return
	}
	revisions := map[string]string{}
	for i := range connections {
		conn := &connections[i]
		if id := conn.trustedIdentity(); id != nil {
			revisions[conn.AccountID] = relayDigest(id.BotUID, id.OwnerUID, conn.UpdatedAt.UTC().Format(time.RFC3339Nano))
		}
	}
	items := make([]relayAvailability, 0, len(rows))
	for _, row := range rows {
		t := row.RelayTarget
		item := relayAvailability{ID: t.ID, Name: t.BotUID, Responded: responded[relaySelectionPin{t.ID, t.Revision}]}
		v, err := row.view()
		if err == nil && v.Rule != nil {
			item.Name, item.ShortName = v.Rule.Name, v.Rule.ShortName
		}
		item.Reason = relayBindingReason(t, v.Rule, scopeID, role, permit)
		switch {
		case err != nil || v.Rule == nil:
			item.Reason = "invalid"
		case item.Reason != "":
		case reason != "":
			item.Reason = reason
		case t.GroupID == scope.GroupID:
			item.Reason = "sameGroup"
		case !authorized[relaySelectionPin{t.ID, t.Revision}] || t.ConnectionRevision == "" || revisions[t.AccountID] != t.ConnectionRevision:
			item.Reason = "grant"
		case !relayCardSafe(discoveryCapability(v.Rule)):
			item.Reason = "invalid"
		case strategy == "explicit":
			item.Reason = "explicit"
		default:
			item.Reason = "ready"
		}
		items = append(items, item)
	}
	respond(c, http.StatusOK, items, nil)
}
