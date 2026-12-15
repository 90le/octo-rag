package im

import "github.com/Tencent/WeKnora/internal/types"

type octoTurnLimits struct{ noInternal, noExternal bool }

func turnRestrictions(question string) octoTurnLimits {
	internal, external := types.OctoTurnRestrictions(question)
	return octoTurnLimits{noInternal: internal, noExternal: external}
}

// AllowsProductInquiry is a veto only. The adapter must still authorize
// the exact user, source, product and audience on each operation.
func (in ProductRelayInput) AllowsProductInquiry() bool {
	return in.Message != nil && !turnRestrictions(imQuestionText(in.Message)).noExternal
}

// ProductOnlyAllowed distinguishes an explicit internal opt-out from
// an unavailable expert directory, invalid policy or a channel-wide veto.
func (in ProductRelayInput) ProductOnlyAllowed() bool {
	if !in.AllowsProductInquiry() || OctoTeamPolicyFor(in.Channel).Mode == types.CollaborationModeOff {
		return false
	}
	if in.AgentPolicy != nil && in.AgentPolicy.Validate() != nil {
		return false
	}
	return turnRestrictions(imQuestionText(in.Message)).noInternal || (in.AgentPolicy != nil && in.AgentPolicy.Mode == types.CollaborationModeOff)
}
