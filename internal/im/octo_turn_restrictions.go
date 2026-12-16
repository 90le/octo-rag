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
