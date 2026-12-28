package octointegration

import (
	"net/http"
	"slices"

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
	case !validRelayRole(scope, role):
		return "role"
	case role != relayRoleDM && !slices.Contains(r.ScopeIDs, scope):
		return "scope"
	case role != relayRoleDM && !slices.Contains(r.Roles, role):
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
	decision, err := h.store.ResolveExternalAccess(ctx, ExternalAccessRequest{
		TenantID:            workspace,
		AgentID:             agentID,
		ScopeID:             scopeID,
		Role:                role,
		ChannelPolicyCheck:  h.relayChannelPolicy,
		IncludeAdminTargets: true,
	})
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	items := decision.allTargets
	if items == nil {
		items = []relayAvailability{}
	}
	respond(c, http.StatusOK, items, nil)
}
