package im

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

func accessBlockerReasonCode(blocker string) string {
	switch blocker {
	case OctoAccessBlockerDMNotSupported:
		return tools.ReasonDMNotSupported
	case OctoAccessBlockerAttachmentTurn:
		return tools.ReasonAttachmentTurnUnsupported
	case OctoAccessBlockerAttachmentRequest:
		return tools.ReasonAttachmentRequestBlocked
	case OctoAccessBlockerChannelOff:
		return tools.ReasonChannelDisabled
	case OctoAccessBlockerAgentPolicyDisabled, OctoAccessBlockerScopePolicyDisabled:
		return tools.ReasonPolicyDisabled
	case OctoAccessBlockerLocalOnly:
		return tools.ReasonLocalOnly
	case OctoAccessBlockerTargetCooldown:
		return tools.ReasonTargetCooldown
	case OctoAccessBlockerPreflightFailed:
		return tools.ReasonPreflightUnavailable
	default:
		return tools.ReasonNoAuthorizedTargets
	}
}

func octoRelayAccessDecision(req *qaRequest, allowDM, skipTargetScan bool) (OctoExternalAccessDecision, error) {
	if req == nil || req.octoBinding == nil {
		return OctoExternalAccessDecision{}, nil
	}
	b := req.octoBinding
	hasDB := b.service != nil && b.service.db != nil
	checkCtx := context.Background()
	channelOff := false
	var channelPolicyCheck func(map[string]any) bool
	if hasDB {
		var ch IMChannel
		if err := b.service.db.WithContext(checkCtx).
			Where("id = ? AND tenant_id = ? AND platform = ? AND enabled = ?", b.channelID, b.tenantID, string(platformOcto), true).
			Take(&ch).Error; err == nil {
			channelOff = OctoTeamPolicyFor(&ch).Mode == types.CollaborationModeOff
			allowed := !channelOff
			channelPolicyCheck = func(map[string]any) bool { return allowed }
		}
	}
	hasAttachment := OctoMessageHasAttachment(&b.msg)
	hasExplicitText := OctoMessageHasExplicitText(&b.msg)
	question := imQuestionText(&b.msg)
	if hasAttachment && !hasExplicitText {
		question = ""
	}
	port := b.service.integrationPort()
	if b.service == nil || b.service.octoIntegration == nil {
		if ctxPort := octoIntegrationPortFromContext(req.ctx); ctxPort != nil {
			port = ctxPort
		}
	}
	return port.ResolveExternalAccess(checkCtx, OctoExternalAccessRequest{
		TenantID:            b.tenantID,
		ChannelID:           b.channelID,
		AgentID:             b.agentID,
		ScopeID:             b.scopeID,
		Question:            question,
		LocalOnly:           turnRestrictions(question).noExternal,
		DM:                  b.msg.ChatType != ChatTypeGroup,
		AllowDM:             allowDM,
		HasAttachment:       hasAttachment,
		HasExplicitText:     hasExplicitText,
		ChannelOff:          channelOff,
		ChannelPolicyCheck:  channelPolicyCheck,
		Agent:               req.agent,
		IncludeAdminTargets: false,
		SkipTargetScan:      skipTargetScan,
	})
}

// octoRelayUnavailableReason delegates to OctoIntegrationPort.ResolveExternalAccess
// so IM explanations share the exact same blocker verdict and fix path as UI
// availability and simulation previews without leaking restricted target names.
func octoRelayUnavailableReason(req *qaRequest) (code, hint string, resolved bool) {
	if req == nil || req.octoBinding == nil {
		return "", "", false
	}
	b := req.octoBinding
	hasDB := b.service != nil && b.service.db != nil
	decision, err := octoRelayAccessDecision(req, false, false)
	if !hasDB {
		if decision.PrimaryBlocker != OctoAccessBlockerNone && decision.PrimaryBlocker != OctoAccessBlockerPreflightFailed {
			return accessBlockerReasonCode(decision.PrimaryBlocker), decision.FixPath, true
		}
		if err != nil {
			return tools.ReasonPreflightUnavailable, OctoExternalAccessFixPath(OctoAccessBlockerPreflightFailed), true
		}
		return "", "", false
	}
	if decision.PrimaryBlocker != OctoAccessBlockerNone {
		return accessBlockerReasonCode(decision.PrimaryBlocker), decision.FixPath, true
	}
	if req.scope == nil || len(req.scope.KnowledgeBaseIDs) == 0 {
		return tools.ReasonNoAuthorizedTargets, OctoExternalAccessFixPath(OctoAccessBlockerNoTargets), true
	}
	if err != nil {
		return tools.ReasonPreflightUnavailable, OctoExternalAccessFixPath(OctoAccessBlockerPreflightFailed), true
	}
	return "", "", false
}
