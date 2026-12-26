package tools

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// ToolConsultProduct identifies the receipt-scoped product consultation tool.
const ToolConsultProduct = "consult_product"

// Sanitized reason codes describing why external product consultation is
// unavailable for a given turn. Only allowlisted codes cross into prompts or UI.
const (
	ReasonNotIMChannel              = "not_im_channel"
	ReasonDMNotSupported            = "dm_not_supported"
	ReasonAttachmentTurnUnsupported = "attachment_turn_unsupported"
	ReasonAttachmentRequestBlocked  = "attachment_request_blocked"
	ReasonPolicyDisabled            = "policy_disabled"
	ReasonChannelDisabled           = "channel_disabled"
	ReasonExternalChoiceDisabled    = "external_choice_disabled"
	ReasonLocalOnly                 = "local_only"
	ReasonTargetCooldown            = "target_cooldown"
	ReasonNoAuthorizedTargets       = "no_authorized_targets"
	ReasonPreflightUnavailable      = "preflight_unavailable"
	ReasonFixedTeamLocked           = "fixed_team_locked"
	ReasonTeamFollowupUnsupported   = "team_followup_unsupported"
)

var allowedConsultationReasons = map[string]bool{
	ReasonNotIMChannel:              true,
	ReasonDMNotSupported:            true,
	ReasonAttachmentTurnUnsupported: true,
	ReasonAttachmentRequestBlocked:  true,
	ReasonPolicyDisabled:            true,
	ReasonChannelDisabled:           true,
	ReasonExternalChoiceDisabled:    true,
	ReasonLocalOnly:                 true,
	ReasonTargetCooldown:            true,
	ReasonNoAuthorizedTargets:       true,
	ReasonPreflightUnavailable:      true,
	ReasonFixedTeamLocked:           true,
	ReasonTeamFollowupUnsupported:   true,
}

type (
	productConsultationKey       struct{}
	productConsultationReasonKey struct{}
)

type productConsultation struct {
	tenant    uint64
	principal types.Principal
	session   string
	tool      types.Tool
}

type productConsultationReason struct {
	tenant    uint64
	principal types.Principal
	session   string
	code      string
	hint      string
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

// WithProductConsultationReason attaches a sanitized unavailability code and
// optional public hint for one session, principal, and tenant.
func WithProductConsultationReason(ctx context.Context, session, code, hint string) context.Context {
	code = strings.TrimSpace(code)
	if !allowedConsultationReasons[code] {
		return ctx
	}
	principal, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	return context.WithValue(ctx, productConsultationReasonKey{}, productConsultationReason{
		tenant:    tenant,
		principal: principal,
		session:   session,
		code:      code,
		hint:      strings.TrimSpace(hint),
	})
}

// ProductConsultationReasonFromContext returns the sanitized unavailability
// code and hint only to the matching tenant, principal, and session.
func ProductConsultationReasonFromContext(ctx context.Context, session string) (code, hint string) {
	c, ok := ctx.Value(productConsultationReasonKey{}).(productConsultationReason)
	if !ok || session == "" || c.session != session || !allowedConsultationReasons[c.code] {
		return "", ""
	}
	principal, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	if c.tenant != tenant || c.principal != principal {
		return "", ""
	}
	return c.code, c.hint
}
