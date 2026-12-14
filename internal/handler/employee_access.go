package handler

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// Updates are per key. Clients unaware of employee_access must leave it
// untouched. Empty lists keep the key in employee mode with no grants.
func employeeRetrievalBindings(old *types.APIPrincipalConfig, req apiPrincipalConfigRequest) (map[uint64][]types.EmployeeRetrievalBinding, error) {
	bindings := make(map[uint64][]types.EmployeeRetrievalBinding)
	if old != nil {
		for key, entries := range old.EmployeeAccess {
			bindings[key] = entries
		}
	}
	for key, entries := range req.EmployeeAccess {
		if key == 0 {
			return nil, errors.New("expected a workspace key ID")
		}
		seen := make(map[string]bool)
		for _, g := range entries {
			if validateAPIPrincipalExternalUserID(g.Subject) != nil || strings.TrimSpace(g.Subject) != g.Subject || seen[g.Subject] {
				return nil, errors.New("expected a unique signed subject per application")
			}
			seen[g.Subject] = true
			if !g.ValidExpertGrants() {
				return nil, errors.New("invalid employee expert grants")
			}
			if g.UserID == "" || strings.TrimSpace(g.UserID) != g.UserID || len(g.KnowledgeBaseIDs) == 0 {
				return nil, errors.New("employee and explicit knowledge bases are required")
			}
			for _, id := range g.KnowledgeBaseIDs {
				if id == "" || strings.TrimSpace(id) != id {
					return nil, errors.New("invalid knowledge base ID")
				}
			}
		}
		bindings[key] = entries
	}
	if len(bindings) == 0 {
		return nil, nil
	}
	if req.Mode != types.APIPrincipalModeSignedToken {
		return nil, errors.New("employee bindings require signed_token")
	}
	return bindings, nil
}

// Principal settings may run with tenant role checks in logging-only mode.
// An employee directory still requires a live workspace owner membership.
func (h *TenantHandler) canManageEmployeeBindings(ctx context.Context, tenant *types.Tenant, changing bool) bool {
	if !changing && (tenant.APIPrincipalConfig == nil || len(tenant.APIPrincipalConfig.EmployeeAccess) == 0) {
		return true
	}
	p, ok := types.PrincipalFromContext(ctx)
	caller := types.CallerFromContext(ctx)
	if !ok || p.Type != types.PrincipalWebUser || p.ID == "" || p.ID != caller.UserID || caller.TenantID != tenant.ID || h.memberService == nil {
		return false
	}
	member, err := h.memberService.GetMembership(ctx, p.ID, tenant.ID)
	return err == nil && member != nil && member.TenantID == tenant.ID && member.UserID == p.ID && member.Status == types.TenantMemberStatusActive && !member.DeletedAt.Valid && member.Role == types.TenantRoleOwner
}
