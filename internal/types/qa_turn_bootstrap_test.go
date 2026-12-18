package types

import "testing"

func TestBootstrapAgentTurn_EntryEligibilityAndDelegatedChild(t *testing.T) {
	disabledEntry := &CustomAgent{
		ID: "sub-only",
		Config: CustomAgentConfig{
			AgentMode:       AgentModeSmartReasoning,
			AllowAsEntry:    boolPtr(false),
			AllowAsSubagent: boolPtr(true),
		},
	}

	direct := BootstrapAgentTurn(TurnBootstrapInput{
		Agent:            disabledEntry,
		Channel:          CapabilityChannelWeb,
		IsDelegatedChild: false,
	})
	if direct.EntryAllowed {
		t.Fatal("subagent-only profile must not be allowed as direct entry")
	}

	delegated := BootstrapAgentTurn(TurnBootstrapInput{
		Agent:            disabledEntry,
		Channel:          CapabilityChannelWeb,
		IsDelegatedChild: true,
	})
	if !delegated.EntryAllowed {
		t.Fatal("delegated child run should bypass direct-entry restriction")
	}
	if !delegated.Capabilities.CanActAsSubagent {
		t.Fatal("expected subagent capability to remain enabled")
	}
}
