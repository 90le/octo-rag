package types

import "testing"

func TestResolveEffectiveCapabilities_WebVsIMIntersection(t *testing.T) {
	agent := &CustomAgent{
		ID: "agent-1",
		Config: CustomAgentConfig{
			AgentMode:           AgentModeSmartReasoning,
			KBSelectionMode:     "selected",
			WebSearchEnabled:    true,
			MCPSelectionMode:    "all",
			SandboxConfigID:     "sb-1",
			SkillsSelectionMode: "all",
			Collaboration:       &CollaborationConfig{Mode: "auto"},
		},
	}

	web := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		Agent:   agent,
		Channel: CapabilityChannelWeb,
	})
	if !web.WebSearchEnabled || !web.MCPEnabled || !web.SandboxEnabled || !web.SkillsEnabled || !web.FileDeliveryEnabled || !web.CollaborationEnabled {
		t.Fatalf("expected all configured capabilities enabled on web, got %+v", web)
	}
	if len(web.Restrictions) != 0 {
		t.Fatalf("expected zero restrictions on web, got %+v", web.Restrictions)
	}

	// On IM with all independent booleans off, sandbox/skills/mcp/web/delivery must all stay off.
	imRestricted := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		Agent:   agent,
		Channel: CapabilityChannelIM,
	})
	if imRestricted.WebSearchEnabled || imRestricted.MCPEnabled || imRestricted.SandboxEnabled || imRestricted.SkillsEnabled || imRestricted.FileDeliveryEnabled {
		t.Fatalf("expected IM policy to block ungranted capabilities, got %+v", imRestricted)
	}

	// Granting only sandbox skills must not auto-grant file delivery or MCP.
	// Passing SharedAgentReadOnly=true (mirroring
	// RestrictIMAgentConfig) must keep MCP disabled by channel policy while
	// preserving granted IM sandbox skills.
	imSkillsOnly := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		Agent:                agent,
		Channel:              CapabilityChannelIM,
		SharedAgentReadOnly:  true,
		IMAllowSandboxSkills: true,
	})
	if !imSkillsOnly.SandboxEnabled || !imSkillsOnly.SkillsEnabled {
		t.Fatalf("expected sandbox skills enabled when granted even with IM SharedAgentReadOnly: %+v", imSkillsOnly)
	}
	if imSkillsOnly.FileDeliveryEnabled || imSkillsOnly.MCPEnabled || imSkillsOnly.WebSearchEnabled {
		t.Fatalf("independent IM grants must not leak into other capabilities: %+v", imSkillsOnly)
	}
	var sawMCPChannelPolicy bool
	for _, r := range imSkillsOnly.Restrictions {
		if r.Capability == "mcp" && r.ReasonCode == "disabled_by_channel_policy" {
			sawMCPChannelPolicy = true
		}
	}
	if !sawMCPChannelPolicy {
		t.Fatalf("expected IM MCP to report disabled_by_channel_policy, got %+v", imSkillsOnly.Restrictions)
	}

	// Non-IM SharedAgentReadOnly must still block sandbox.
	webReadOnly := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		Agent:               agent,
		Channel:             CapabilityChannelWeb,
		SharedAgentReadOnly: true,
	})
	if webReadOnly.SandboxEnabled || webReadOnly.SkillsEnabled {
		t.Fatalf("shared read-only agent must block sandbox/skills on web, got %+v", webReadOnly)
	}
}

func TestResolveEffectiveCapabilities_QuickAnswerAndBuiltinAndRoleLimits(t *testing.T) {
	quick := &CustomAgent{
		ID: "quick-1",
		Config: CustomAgentConfig{
			AgentMode:           AgentModeQuickAnswer,
			MCPSelectionMode:    "all",
			SandboxConfigID:     "sb-1",
			SkillsSelectionMode: "all",
		},
	}
	qRes := ResolveEffectiveCapabilities(EffectiveCapabilityInput{Agent: quick, Channel: CapabilityChannelWeb})
	if qRes.MCPEnabled || qRes.SandboxEnabled || qRes.SkillsEnabled {
		t.Fatalf("quick-answer must not enable ReAct capabilities: %+v", qRes)
	}

	assistant := &CustomAgent{
		ID:        BuiltinWeKnoraAssistantID,
		IsBuiltin: true,
		Config:    CustomAgentConfig{AgentMode: AgentModeSmartReasoning},
	}
	webAssist := ResolveEffectiveCapabilities(EffectiveCapabilityInput{Agent: assistant, Channel: CapabilityChannelWeb})
	if !webAssist.OperationCatalogEnabled || !webAssist.ProductDocsEnabled {
		t.Fatalf("built-in assistant should have operation catalog on web: %+v", webAssist)
	}
	imAssist := ResolveEffectiveCapabilities(EffectiveCapabilityInput{Agent: assistant, Channel: CapabilityChannelIM})
	if imAssist.OperationCatalogEnabled {
		t.Fatalf("operation catalog must never be enabled on IM: %+v", imAssist)
	}

	narrowed := &CustomAgent{
		ID: "narrow-1",
		Config: CustomAgentConfig{
			AgentMode:       AgentModeSmartReasoning,
			AllowAsTeamLead: boolPtr(false),
			Collaboration:   &CollaborationConfig{Mode: "auto"},
		},
	}
	nRes := ResolveEffectiveCapabilities(EffectiveCapabilityInput{Agent: narrowed, Channel: CapabilityChannelWeb})
	if nRes.CollaborationEnabled {
		t.Fatalf("disabled team lead role switch must block collaboration: %+v", nRes)
	}
}

func TestEffectiveCapabilitiesHonorSurfaceAndSelection(t *testing.T) {
	a := &CustomAgent{ID: "entry", Config: CustomAgentConfig{
		AgentMode: AgentModeSmartReasoning, WebSearchEnabled: true,
		MCPSelectionMode: "all", SkillsSelectionMode: "selected", SelectedSkills: []string{"prompt"},
	}}
	preview := func(in EffectiveCapabilityInput) EffectiveCapabilities {
		in.Agent = a
		return ResolveEffectiveCapabilities(in)
	}
	web := preview(EffectiveCapabilityInput{ActivePromptSkill: true})
	if !web.CollaborationEnabled || !web.SkillsEnabled || web.SandboxEnabled || web.FileDeliveryEnabled {
		t.Fatalf("prompt-only Web: %+v", web)
	}
	if preview(EffectiveCapabilityInput{WebCollaborationDenied: true}).CollaborationEnabled {
		t.Fatal("identity denial must dominate automatic collaboration")
	}
	a.Config.ManagedSandbox = &ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"primary"}}
	if preview(EffectiveCapabilityInput{}).SandboxEnabled {
		t.Fatal("managed list is not a primary backend")
	}
	a.Config.SandboxConfigID = "primary"
	if !preview(EffectiveCapabilityInput{}).SandboxEnabled || preview(EffectiveCapabilityInput{ManagedSandboxUnavailable: true}).SandboxEnabled {
		t.Fatal("managed availability ignored")
	}
	embed := preview(EffectiveCapabilityInput{Channel: CapabilityChannelEmbed, ActivePromptSkill: true})
	if embed.SandboxEnabled || embed.FileDeliveryEnabled || embed.SkillsEnabled || embed.CollaborationEnabled || embed.WebSearchEnabled || !embed.MCPEnabled {
		t.Fatalf("embed: %+v", embed)
	}
	im := preview(EffectiveCapabilityInput{Channel: CapabilityChannelIM, UnscopedIM: true, IMAllowSandboxShell: true, IMAllowFileDelivery: true})
	if !im.MCPEnabled || !im.WebSearchEnabled || !im.SandboxEnabled || !im.SkillsEnabled || im.FileDeliveryEnabled || im.CollaborationEnabled {
		t.Fatalf("unscoped IM: %+v", im)
	}
	a.Config.MCPSelectionMode = ""
	if preview(EffectiveCapabilityInput{}).MCPEnabled {
		t.Fatal("empty MCP mode must not imply all")
	}
	a.Config.Collaboration = &CollaborationConfig{Mode: CollaborationModeOff}
	if preview(EffectiveCapabilityInput{}).CollaborationEnabled {
		t.Fatal("explicit off ignored")
	}
}

func TestResolveEffectiveCapabilities_RuntimeTurnState(t *testing.T) {
	runtimeCfg := &AgentConfig{
		WebSearchEnabled:    true,
		MCPSelectionMode:    "all",
		SandboxConfigID:     "sb-1",
		SkillsEnabled:       true,
		OperationsAgentID:   BuiltinWeKnoraAssistantID,
		ProductDocs:         true,
		Collaboration:       &CollaborationConfig{Mode: CollaborationModeAuto},
		SharedAgentReadOnly: false,
	}

	web := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		RuntimeConfig:       runtimeCfg,
		Channel:             CapabilityChannelWeb,
		HasRuntimeTurnState: true,
		RequestWebSearch:    true,
		MemoryAvailable:     true,
		HasKnowledgeScope:   true,
		HasVectorKB:         true,
		HasGraphKB:          true,
		HasWikiKB:           true,
		HasWritableWikiKB:   true,
		HasUserAsker:        true,
	})
	if !web.WebSearchEnabled || !web.MCPEnabled || !web.SandboxEnabled || !web.SkillsEnabled ||
		!web.OperationCatalogEnabled || !web.ProductDocsEnabled || !web.MemorySearchEnabled ||
		!web.VectorSearchEnabled || !web.GraphSearchEnabled || !web.WikiReadEnabled ||
		!web.WikiWriteEnabled || !web.DocumentReadEnabled || !web.TodoWriteEnabled ||
		!web.AskUserEnabled || !web.LocalBrowserEnabled {
		t.Fatalf("expected full runtime capabilities on web, got %+v", web)
	}

	mcpEndpoint := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		RuntimeConfig:       runtimeCfg,
		Channel:             CapabilityChannelAPI,
		HasRuntimeTurnState: true,
		RequestWebSearch:    true,
		IsMCPEndpoint:       true,
		MemoryAvailable:     true,
		HasKnowledgeScope:   true,
		HasVectorKB:         true,
		HasGraphKB:          true,
		HasWikiKB:           true,
		HasWritableWikiKB:   true,
		HasUserAsker:        true,
	})
	if !mcpEndpoint.ReadOnlyRetrievalOnly || mcpEndpoint.WebSearchEnabled || mcpEndpoint.MCPEnabled ||
		mcpEndpoint.SandboxEnabled || mcpEndpoint.SkillsEnabled || mcpEndpoint.WikiWriteEnabled ||
		mcpEndpoint.MemorySearchEnabled || mcpEndpoint.TodoWriteEnabled || mcpEndpoint.AskUserEnabled ||
		mcpEndpoint.LocalBrowserEnabled || mcpEndpoint.OperationCatalogEnabled || mcpEndpoint.CollaborationEnabled {
		t.Fatalf("MCP endpoint must restrict to read-only retrieval, got %+v", mcpEndpoint)
	}
	if !mcpEndpoint.VectorSearchEnabled || !mcpEndpoint.GraphSearchEnabled || !mcpEndpoint.WikiReadEnabled || !mcpEndpoint.DocumentReadEnabled {
		t.Fatalf("MCP endpoint must retain read-only KB capabilities, got %+v", mcpEndpoint)
	}

	embedRuntime := ResolveEffectiveCapabilities(EffectiveCapabilityInput{
		RuntimeConfig:       runtimeCfg,
		Channel:             CapabilityChannelEmbed,
		HasRuntimeTurnState: true,
		RequestWebSearch:    true,
		HasKnowledgeScope:   true,
		HasOriginalCatalog:  true,
	})
	if !embedRuntime.WebSearchEnabled || embedRuntime.SandboxEnabled || embedRuntime.SkillsEnabled ||
		embedRuntime.LocalBrowserEnabled || !embedRuntime.DocumentReadEnabled {
		t.Fatalf("embed runtime should honor channel web opt-in and original catalog while blocking sandbox, got %+v", embedRuntime)
	}
}
