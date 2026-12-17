package tools

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// ToolConsultProduct identifies the receipt-scoped product consultation tool.
const ToolConsultProduct = "consult_product"

type productConsultationKey struct{}

type productConsultation struct {
	tenant    uint64
	principal types.Principal
	session   string
	tool      types.Tool
}

// WithProductConsultation carries a non-serializable capability for one live
// IM receipt. There is intentionally no general product transport in the tool registry.
func WithProductConsultation(ctx context.Context, session string, tool types.Tool) context.Context {
	principal, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	return context.WithValue(ctx, productConsultationKey{}, productConsultation{tenant, principal, session, tool})
}

// ProductConsultationFromContext returns the capability only to its original IM principal and session.
func ProductConsultationFromContext(ctx context.Context, session string) types.Tool {
	c, ok := ctx.Value(productConsultationKey{}).(productConsultation)
	principal, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	if !ok || ctx.Err() != nil || session == "" || c.session != session || tenant == 0 || c.tenant != tenant ||
		!principal.Valid() || principal.Type != types.PrincipalIMUser || c.principal != principal || principal.ActingVia != "" ||
		types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM || !types.HasIMKnowledgeScope(ctx) ||
		c.tool == nil || c.tool.Name() != ToolConsultProduct {
		return nil
	}
	return c.tool
}
