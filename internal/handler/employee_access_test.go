package handler

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

func TestEmployeeBindingsPreserveRestrictions(t *testing.T) {
	grant := types.EmployeeRetrievalBinding{Subject: "external", UserID: "local", KnowledgeBaseIDs: []string{"docs"}}
	old := &types.APIPrincipalConfig{EmployeeAccess: map[uint64][]types.EmployeeRetrievalBinding{1: {grant}, 2: {grant}}}
	req := apiPrincipalConfigRequest{Mode: types.APIPrincipalModeSignedToken}
	got, err := employeeRetrievalBindings(old, req)
	if err != nil || len(got[1]) != 1 {
		t.Fatal("legacy save must preserve mappings")
	}
	req.EmployeeAccess = map[uint64][]types.EmployeeRetrievalBinding{1: {}}
	got, err = employeeRetrievalBindings(old, req)
	if entries, ok := got[1]; err != nil || !ok || len(entries) != 0 || len(got[2]) != 1 || len(old.EmployeeAccess[1]) != 1 {
		t.Fatal("revocation must retain an explicit denied key and preserve other keys")
	}
	req.EmployeeAccess[1] = []types.EmployeeRetrievalBinding{grant, grant}
	if _, err = employeeRetrievalBindings(old, req); err == nil {
		t.Fatal("ambiguous grant")
	}
	req.EmployeeAccess = nil
	req.Mode = types.APIPrincipalModeDirect
	if _, err = employeeRetrievalBindings(old, req); err == nil {
		t.Fatal("must not downgrade the employee identity")
	}
}

type employeeOwners struct {
	interfaces.TenantMemberService
	member *types.TenantMember
}

func (o *employeeOwners) GetMembership(context.Context, string, uint64) (*types.TenantMember, error) {
	return o.member, nil
}

func TestEmployeeBindingAdministration(t *testing.T) {
	m := &types.TenantMember{TenantID: 7, UserID: "owner", Status: types.TenantMemberStatusActive, Role: types.TenantRoleOwner}
	h := &TenantHandler{memberService: &employeeOwners{member: m}}
	ctx := types.WithCaller(context.Background(), types.Caller{TenantID: 7, UserID: "owner", Role: types.TenantRoleOwner})
	ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalWebUser, ID: "owner"})
	tenant := &types.Tenant{ID: 7}
	if !h.canManageEmployeeBindings(ctx, tenant, true) {
		t.Fatal("workspace owner denied")
	}
	m.Role = types.TenantRoleViewer
	if h.canManageEmployeeBindings(ctx, tenant, true) {
		t.Fatal("demoted member may not grant")
	}
	tenant.APIPrincipalConfig = &types.APIPrincipalConfig{EmployeeAccess: map[uint64][]types.EmployeeRetrievalBinding{1: {}}}
	if h.canManageEmployeeBindings(ctx, tenant, false) {
		t.Fatal("demoted member may not access existing mappings")
	}
}
