package types

import "testing"

func TestLookupBuiltinProfile_RequiresVerifiedBuiltinFlag(t *testing.T) {
	spoofed := &CustomAgent{ID: BuiltinWeKnoraAssistantID, IsBuiltin: false}
	if _, ok := LookupBuiltinProfile(spoofed); ok {
		t.Fatal("non-builtin record must never match a built-in profile")
	}
	if GrantsOperationCatalog(spoofed) || GrantsProductDocs(spoofed) || UsesWorkspaceModelFallback(spoofed) || RunsInSharedKBWorkspace(spoofed) {
		t.Fatal("spoofed non-builtin agent must receive zero built-in privileges")
	}

	assistant := &CustomAgent{ID: BuiltinWeKnoraAssistantID, IsBuiltin: true}
	profile, ok := LookupBuiltinProfile(assistant)
	if !ok {
		t.Fatal("expected built-in assistant profile")
	}
	if !profile.GrantsOperationCatalog || !profile.GrantsProductDocs || !profile.UsesWorkspaceModelFallback || !profile.RunsInSharedKBWorkspace {
		t.Fatalf("unexpected assistant profile: %+v", profile)
	}
	if profile.AllowsSkillInstallMode {
		t.Fatal("assistant must not allow skill install mode")
	}

	installer := &CustomAgent{ID: BuiltinSkillInstallerID, IsBuiltin: true}
	if !AllowsSkillInstallMode(installer.ID) {
		t.Fatal("expected skill installer to allow install mode")
	}
	if GrantsOperationCatalog(installer) {
		t.Fatal("skill installer must not grant operation catalog")
	}
}

func TestTurnRuntimeContext_RoundTripAndModeViews(t *testing.T) {
	cfg := &AgentConfig{MaxIterations: 12}
	rt := TurnRuntimeContext{
		WritableKBIDs:       []string{"kb-1"},
		PinnedSkillNames:    []string{"pptx"},
		SharedAgentReadOnly: true,
		SandboxConfigID:     "sb-1",
		ContextTokenScale:   1.25,
	}
	cfg.ApplyRuntimeContext(rt)
	got := cfg.RuntimeContext()
	if !got.SharedAgentReadOnly || got.SandboxConfigID != "sb-1" || got.ContextTokenScale != 1.25 {
		t.Fatalf("unexpected runtime context round-trip: %+v", got)
	}
	if len(got.WritableKBIDs) != 1 || got.WritableKBIDs[0] != "kb-1" {
		t.Fatalf("unexpected writable KBs: %+v", got.WritableKBIDs)
	}

	custom := CustomAgentConfig{
		HistoryTurns:        15,
		EnableRewrite:       true,
		MaxIterations:       20,
		AllowedTools:        []string{"search_knowledge"},
		SandboxConfigID:     "sb-2",
		SkillsSelectionMode: "selected",
	}
	rag := custom.RAGConfigView()
	if rag.HistoryTurns != 15 || !rag.EnableRewrite {
		t.Fatalf("unexpected RAG view: %+v", rag)
	}
	react := custom.ReActConfigView()
	if react.MaxIterations != 20 || react.SkillsSelectionMode != "selected" {
		t.Fatalf("unexpected ReAct view: %+v", react)
	}
	if custom.SandboxConfigView().SandboxConfigID != "sb-2" {
		t.Fatalf("unexpected Sandbox view: %+v", custom.SandboxConfigView())
	}
}
