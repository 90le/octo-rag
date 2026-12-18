package types

// TurnBootstrapInput carries the caller surface, agent record, and explicit
// channel grants needed to compute an agent turn's entry eligibility and
// effective capability snapshot.
type TurnBootstrapInput struct {
	Agent                *CustomAgent
	Channel              CapabilityChannel
	SharedAgentReadOnly  bool
	IsDelegatedChild     bool
	IMAllowSandboxShell  bool
	IMAllowSandboxSkills bool
	IMAllowFileDelivery  bool
	IMAllowWebSearch     bool
	IMAllowMCP           bool
}

// TurnBootstrapResult is the shared pre-execution decision consumed by Web,
// IM, Embed, and API turn entrypoints.
type TurnBootstrapResult struct {
	Capabilities EffectiveCapabilities
	EntryAllowed bool
}

// BootstrapAgentTurn resolves an agent's effective capabilities and entry
// eligibility using ResolveEffectiveCapabilities as the single source of truth.
func BootstrapAgentTurn(in TurnBootstrapInput) TurnBootstrapResult {
	caps := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		Agent:                in.Agent,
		Channel:              in.Channel,
		SharedAgentReadOnly:  in.SharedAgentReadOnly,
		IMAllowSandboxShell:  in.IMAllowSandboxShell,
		IMAllowSandboxSkills: in.IMAllowSandboxSkills,
		IMAllowFileDelivery:  in.IMAllowFileDelivery,
		IMAllowWebSearch:     in.IMAllowWebSearch,
		IMAllowMCP:           in.IMAllowMCP,
	})
	entryAllowed := in.IsDelegatedChild || in.Agent == nil || caps.CanActAsEntry
	return TurnBootstrapResult{
		Capabilities: caps,
		EntryAllowed: entryAllowed,
	}
}
