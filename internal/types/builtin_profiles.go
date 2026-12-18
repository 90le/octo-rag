package types

// BuiltinAgentProfile declaratively describes server-granted capabilities for
// built-in agents. Privileges are never read from persisted agent JSON; callers
// must always pass an agent whose IsBuiltin flag is verified true.
type BuiltinAgentProfile struct {
	ID                         string
	GrantsOperationCatalog     bool
	GrantsProductDocs          bool
	UsesWorkspaceModelFallback bool
	RunsInSharedKBWorkspace    bool
	AllowsSkillInstallMode     bool
}

var builtinAgentProfiles = map[string]BuiltinAgentProfile{
	BuiltinWeKnoraAssistantID: {
		ID:                         BuiltinWeKnoraAssistantID,
		GrantsOperationCatalog:     true,
		GrantsProductDocs:          true,
		UsesWorkspaceModelFallback: true,
		RunsInSharedKBWorkspace:    true,
	},
	BuiltinWikiFixerID: {
		ID:                         BuiltinWikiFixerID,
		UsesWorkspaceModelFallback: true,
		RunsInSharedKBWorkspace:    true,
	},
	BuiltinSkillInstallerID: {
		ID:                     BuiltinSkillInstallerID,
		AllowsSkillInstallMode: true,
	},
}

// LookupBuiltinProfile returns the declarative capability profile for a
// verified built-in agent. Non-builtin records always return ok=false even if
// they share a built-in ID.
func LookupBuiltinProfile(agent *CustomAgent) (BuiltinAgentProfile, bool) {
	if agent == nil || !agent.IsBuiltin {
		return BuiltinAgentProfile{}, false
	}
	profile, ok := builtinAgentProfiles[agent.ID]
	return profile, ok
}

// AllowsSkillInstallMode reports whether the given built-in agent ID is
// eligible for privileged skill installation mode.
func AllowsSkillInstallMode(agentID string) bool {
	profile, ok := builtinAgentProfiles[agentID]
	return ok && profile.AllowsSkillInstallMode
}
