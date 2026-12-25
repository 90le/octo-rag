package octointegration

import (
	"context"
	"net/http"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent/relayplanner"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// WithRelayChannelPolicy shares the IM decoder without importing its service.
// Preview has no transport, sender, thread resolver or task queue.
func (h *Handler) WithRelayChannelPolicy(check func(map[string]any) bool) *Handler {
	h.relayChannelPolicy = check
	return h
}

// ExternalChoiceAllowed preserves a legacy all-off setting, even if a
// product policy existed before the independent external switch. Its
// presence alone cannot prove that an administrator opted in.
func (s *Store) ExternalChoiceAllowed(ctx context.Context, tenant uint64, agentID string, policy *types.CollaborationConfig) bool {
	if tenant == 0 || !validID(agentID) || ctx.Err() != nil {
		return false
	}
	if policy == nil || policy.Mode != types.CollaborationModeOff {
		return true
	}
	var p ExpertPolicy
	err := s.db.WithContext(ctx).Where("tenant_id=? AND kind=? AND owner_id=?", tenant, "agent", agentID).Take(&p).Error
	if err != nil || !p.approvedExternally() {
		return false
	}
	view, err := p.view()
	return err == nil && view.enabled()
}

type previewAuthority struct {
	h                        *Handler
	agent                    types.CustomAgent
	origin                   RelayOrigin
	role, strategy, question string
}

func (a *previewAuthority) RelayStrategy() string { return a.strategy }

// A simulated role never validates an actual send, even if a future caller
// tries to reuse the discovery adapter outside this handler.
func (*previewAuthority) CheckRelay(context.Context, RelayTarget, *RelayOrigin, string) error {
	return ErrRelayDenied
}

func (a *previewAuthority) AllowedRelayTargets(ctx context.Context, tenant uint64, o RelayOrigin, agent string) (string, []string, error) {
	if tenant != a.agent.TenantID || o != a.origin || agent != a.agent.ID {
		return "", nil, ErrRelayDenied
	}
	s := a.h.store
	db := s.db.WithContext(ctx)
	var scope Scope
	if err := verifiedRelayScopes(db, tenant).Where("id = ?", o.ScopeID).Take(&scope).Error; err != nil {
		return "", nil, ErrRelayDenied
	}
	if _, err := relaySourceAgentBindings(db, tenant, []Scope{scope}, false, agent, a.h.relayChannelPolicy); err != nil {
		return "", nil, ErrRelayDenied
	}
	var current types.CustomAgent
	if err := db.Where("tenant_id = ? AND id = ?", tenant, agent).Take(&current).Error; err != nil ||
		!current.UpdatedAt.Equal(a.agent.UpdatedAt) || !current.Config.EntryEnabled() ||
		!s.ExternalChoiceAllowed(ctx, tenant, agent, current.Config.Collaboration) {
		return "", nil, ErrRelayDenied
	}
	permit, strategy, err := s.ExpertRestrictions(ctx, tenant, agent, o.ScopeID)
	if err != nil || (a.strategy != "" && a.strategy != strategy) {
		return "", nil, ErrRelayDenied
	}
	a.strategy = strategy
	targets, err := s.ExpertBindings(ctx, tenant, o.ScopeID, a.role, permit, a.question)
	if err != nil {
		return "", nil, err
	}
	ids := make([]string, 0, len(targets))
	for id, target := range targets {
		// Preview the same authorized card. No probing of live destinations.
		if _, e := s.RelayCapabilitySummary(ctx, target, strategy, a.question); e == nil {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return a.role, ids, nil
}

// Simulate only an enabled local grant. Deliberately do not request a roster
// from Octo, probe connectivity, create a child, or mutate any receipt.
func (a *previewAuthority) CheckRelayOrigin(ctx context.Context, t RelayTarget, o RelayOrigin) error {
	if o != a.origin || t.TenantID != a.agent.TenantID || !t.Enabled {
		return ErrRelayDenied
	}
	if !a.h.store.hasRelayGrant(ctx, t) {
		return ErrRelayDenied
	}
	return nil
}

func (s *Store) hasRelayGrant(ctx context.Context, t RelayTarget) bool {
	var grant relayGrant
	return t.Enabled && s.db.WithContext(ctx).Where("tenant_id=? AND target_id=? AND revision=?", t.TenantID, t.ID, t.Revision).Take(&grant).Error == nil && grant.GrantDigest != ""
}

// ConsultExpired is only a rule flag on an already authorized revision.
// The caller must still verify live audience, exact source, grant digest,
// and a complete local result before disclosing the question.
func (s *Store) ConsultExpired(ctx context.Context, target RelayTarget) bool {
	if !target.Enabled || target.TenantID == 0 || !validID(target.ID) || target.Revision < 1 {
		return false
	}
	var row relayRuleRow
	if err := s.db.WithContext(ctx).Model(&RelayTarget{}).Select("*").Where("tenant_id=? AND id=?", target.TenantID, target.ID).Take(&row).Error; err != nil || row.RelayTarget != target {
		return false
	}
	v, err := row.view()
	return err == nil && v.Rule != nil && v.Rule.ConsultExpired && v.Rule.Strategy != "local_only" && s.hasRelayGrant(ctx, target)
}

func (h *Handler) previewAgentRelay(c *gin.Context, view relayRuleView, agentID, scope, role, question string, local bool) {
	c.Header("Cache-Control", "no-store")
	ctx, cancel := relayplanner.WithPreviewTimeout(c.Request.Context())
	defer cancel()
	workspace := tenant(c)
	result := gin.H{"candidate": false, "reason": "unavailable", "strategy": view.Rule.Strategy, "revision": view.Revision, "dry_run": true, "sent": false, "action": "local"}
	if !validID(agentID) || workspace == 0 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	if !view.Enabled {
		respond(c, http.StatusOK, result, nil)
		return
	}
	attachAccess := func(a *types.CustomAgent) {
		access, _ := h.store.ResolveExternalAccess(ctx, ExternalAccessRequest{
			TenantID:           workspace,
			AgentID:            agentID,
			ScopeID:            scope,
			Role:               role,
			Question:           question,
			LocalOnly:          local,
			Agent:              a,
			ChannelPolicyCheck: h.relayChannelPolicy,
		})
		if !access.Enabled && access.PrimaryBlocker != AccessBlockerNone {
			result["primary_blocker"] = access.PrimaryBlocker
			result["fix_path"] = access.FixPath
		}
	}
	var agent types.CustomAgent
	if err := h.store.db.WithContext(ctx).Where("tenant_id=? AND id=?", workspace, agentID).Take(&agent).Error; err != nil || !agent.Config.EntryEnabled() {
		attachAccess(nil)
		respond(c, http.StatusOK, result, nil)
		return
	}
	o := RelayOrigin{ChannelID: "preview", ScopeID: scope, SessionID: "preview", UserID: "simulated", Generation: 1}
	auth := &previewAuthority{h: h, agent: agent, origin: o, role: role, question: question}
	planner := NewRelayPlanner(func(ctx context.Context) (chat.Chat, error) {
		return relayplanner.AgentModel(ctx, h.employee.models, &agent)
	})
	routes := h.store.Relay(auth)
	in := RelayRouteInput{Origin: o, AgentID: agentID, Question: question, LocalOnly: local, Planner: planner}
	d, err := routes.Route(ctx, workspace, in)
	if err != nil {
		attachAccess(&agent)
		respond(c, http.StatusOK, result, nil)
		return
	}
	result["reason"] = d.Reason
	if d.Reason == "unavailable" {
		attachAccess(&agent)
	}
	if auth.strategy != "" && auth.strategy != "inherit" {
		result["strategy"] = auth.strategy
	}
	switch {
	case d.Reason == "refused":
		result["action"] = "refuse"
	case d.Action == "local_first" || auth.strategy == "local_first" && d.allowsProductPart():
		result["action"] = "local_first"
	case d.Reason == "compare":
		result["action"] = "compare"
		// A comparison recommends members, not an exact outgoing prompt.
		// Never present the entire multi-member question as one recipient's text.
		if slices.Contains(d.comparison[:], relaySelectionPin{view.ID, view.Revision}) {
			result["reason"], result["candidate"] = "model_choice", true
		} else {
			result["reason"] = "no_match"
		}
	case d.Action == "clarify":
		result["action"] = "clarify"
	case d.allowsProductPart() && d.TargetID == view.ID && d.Revision == view.Revision:
		result["action"] = "delegate"
		previewRelayQuestion(result, RelayTarget{TenantID: workspace, ID: view.ID, Revision: view.Revision, Enabled: view.Enabled}, question)
	case d.allowsProductPart():
		result["reason"] = "no_match"
	}
	respond(c, http.StatusOK, result, nil)
}

func previewRelayQuestion(result gin.H, target RelayTarget, question string) {
	expert := productExpert{}
	approved, err := expert.PrepareQuestion(question)
	if err != nil {
		result["reason"], result["action"] = "unsafe_question", "refuse"
		return
	}
	// A preview never mints a usable reference or invokes the delivery adapter.
	task := LeadToolAssignment{Ref: "preview", Question: approved, Intent: RelayConsult}
	prepared, ok := task.Prepare(question, "")
	input := RelayRouteInput{Question: question}
	if !ok || input.BindLeadTasks([]RelayTarget{target}, []string{prepared}, []string{task.Intent}, []string{""}) != nil {
		result["reason"], result["action"] = "unsafe_question", "refuse"
		return
	}
	result["assignment_valid"] = true
	result["reason"], result["candidate"], result["proposed_question"] = "model_choice", true, prepared
}
