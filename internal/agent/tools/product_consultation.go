package tools

import (
	"context"
	"strings"
	"unicode"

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

// UnavailableSlot is the unified sanitized payload for unavailable or blocked
// members and external capabilities. Only allowlisted reason codes and
// redacted, bounded fix_path text are ever exposed.
type UnavailableSlot struct {
	UnavailableReason string `json:"unavailable_reason,omitempty"`
	FixPath           string `json:"fix_path,omitempty"`
}

// IsAllowedConsultationReason reports whether code is in the sanitized
// unavailability reason allowlist.
func IsAllowedConsultationReason(code string) bool {
	return allowedConsultationReasons[strings.TrimSpace(code)]
}

// SanitizeConsultationFixPath removes control characters and redacts any
// credential/PII-like tokens from a fix_path string before it enters prompts,
// tool payloads, or UI metadata.
func SanitizeConsultationFixPath(fixPath string) string {
	fixPath = strings.TrimSpace(fixPath)
	if fixPath == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(fixPath))
	for _, r := range fixPath {
		if unicode.IsControl(r) {
			b.WriteByte(' ')
		} else {
			b.WriteRune(r)
		}
	}
	cleaned := strings.TrimSpace(b.String())
	if redacted, changed := types.RedactRelayDisclosure(cleaned); changed {
		cleaned = redacted
	}
	runes := []rune(cleaned)
	if len(runes) > 300 {
		cleaned = strings.TrimSpace(string(runes[:300])) + "..."
	}
	return cleaned
}

// SanitizedUnavailableSlot normalizes a reason code and fix_path against
// allowedConsultationReasons and strips unsafe characters/secrets.
func SanitizedUnavailableSlot(reason, fixPath string) (UnavailableSlot, bool) {
	code := strings.TrimSpace(reason)
	if !allowedConsultationReasons[code] {
		return UnavailableSlot{}, false
	}
	return UnavailableSlot{
		UnavailableReason: code,
		FixPath:           SanitizeConsultationFixPath(fixPath),
	}, true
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
	slot, ok := SanitizedUnavailableSlot(code, hint)
	if !ok {
		return ctx
	}
	principal, _ := types.PrincipalFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	return context.WithValue(ctx, productConsultationReasonKey{}, productConsultationReason{
		tenant:    tenant,
		principal: principal,
		session:   session,
		code:      slot.UnavailableReason,
		hint:      slot.FixPath,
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
