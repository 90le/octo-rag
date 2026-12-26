package im

import (
	"context"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

func accessBlockerReasonCode(blocker string) string {
	switch blocker {
	case oi.AccessBlockerDMNotSupported:
		return tools.ReasonDMNotSupported
	case oi.AccessBlockerAttachmentTurn:
		return tools.ReasonAttachmentTurnUnsupported
	case oi.AccessBlockerAttachmentRequest:
		return tools.ReasonAttachmentRequestBlocked
	case oi.AccessBlockerChannelOff:
		return tools.ReasonChannelDisabled
	case oi.AccessBlockerAgentOffUnapproved:
		return tools.ReasonExternalChoiceDisabled
	case oi.AccessBlockerAgentPolicyDisabled, oi.AccessBlockerScopePolicyDisabled:
		return tools.ReasonPolicyDisabled
	case oi.AccessBlockerLocalOnly:
		return tools.ReasonLocalOnly
	case oi.AccessBlockerTargetCooldown:
		return tools.ReasonTargetCooldown
	case oi.AccessBlockerPreflightFailed:
		return tools.ReasonPreflightUnavailable
	default:
		return tools.ReasonNoAuthorizedTargets
	}
}

func octoRelayAccessDecision(req *qaRequest, allowDM, skipTargetScan bool) (oi.ExternalAccessDecision, error) {
	if req == nil || req.octoBinding == nil {
		return oi.ExternalAccessDecision{}, nil
	}
	b := req.octoBinding
	hasDB := b.service != nil && b.service.db != nil
	checkCtx := context.Background()
	channelOff := false
	var channelPolicyCheck func(map[string]any) bool
	var store *oi.Store
	if hasDB {
		store = oi.NewStore(b.service.db)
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
	return store.ResolveExternalAccess(checkCtx, oi.ExternalAccessRequest{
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

// octoRelayUnavailableReason delegates to octointegration.ResolveExternalAccess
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
		if decision.PrimaryBlocker != oi.AccessBlockerNone && decision.PrimaryBlocker != oi.AccessBlockerPreflightFailed {
			return accessBlockerReasonCode(decision.PrimaryBlocker), decision.FixPath, true
		}
		if req.agent != nil && req.agent.Config.Collaboration != nil && req.agent.Config.Collaboration.Mode == types.CollaborationModeOff {
			return tools.ReasonPolicyDisabled, oi.ExternalAccessFixPath(oi.AccessBlockerAgentPolicyDisabled), true
		}
		return "", "", false
	}
	if decision.PrimaryBlocker != oi.AccessBlockerNone {
		return accessBlockerReasonCode(decision.PrimaryBlocker), decision.FixPath, true
	}
	if req.scope == nil || len(req.scope.KnowledgeBaseIDs) == 0 {
		return tools.ReasonNoAuthorizedTargets, oi.ExternalAccessFixPath(oi.AccessBlockerNoTargets), true
	}
	if err != nil {
		return tools.ReasonPreflightUnavailable, oi.ExternalAccessFixPath(oi.AccessBlockerPreflightFailed), true
	}
	return "", "", false
}
