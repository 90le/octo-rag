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
