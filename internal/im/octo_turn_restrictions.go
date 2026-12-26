package im

import "github.com/Tencent/WeKnora/internal/types"

type octoTurnLimits struct{ noInternal, noExternal bool }

func turnRestrictions(question string, overrides ...types.TurnRestrictions) octoTurnLimits {
	parsed := types.ParseTurnRestrictions(question)
	for _, override := range overrides {
		parsed = parsed.Apply(false, override.NoInternal, override.NoExternal)
	}
	return octoTurnLimits{noInternal: parsed.NoInternal, noExternal: parsed.NoExternal}
}

func turnRestrictionsWithFlags(question string, localOnly, noInternal, noExternal bool) octoTurnLimits {
	applied := types.ParseTurnRestrictions(question).Apply(localOnly, noInternal, noExternal)
	return octoTurnLimits{noInternal: applied.NoInternal, noExternal: applied.NoExternal}
}

// AllowsProductInquiry is a veto only. The adapter must still authorize
// the exact user, source, product and audience on each operation.
func (in ProductRelayInput) AllowsProductInquiry() bool {
	if in.Message == nil {
		return false
	}
	return !turnRestrictions(imQuestionText(in.Message), in.TurnRestrictions).noExternal
}
