package types

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func TestIMScopeRestrictsRuntimeWithoutMutatingAgent(t *testing.T) {
	config := &AgentConfig{KnowledgeBases: []string{"private"}, KnowledgeIDs: []string{"doc"}, MCPSelectionMode: "all", SandboxConfigID: "host", PinnedMCPServiceIDs: []string{"external"}, WebSearchEnabled: true}
	if RestrictIMAgentConfig(context.Background(), config) != config {
		t.Fatal("unrelated Agent changed")
	}
	ids := []string{"allowed"}
	ctx := WithIMKnowledgeScope(context.Background(), ids)
	ids[0] = "forged"
	out := RestrictIMAgentConfig(ctx, config)
	if out.KnowledgeBases[0] != "allowed" || len(out.KnowledgeIDs) != 0 || out.WebSearchEnabled || out.SandboxConfigID != "" || out.MCPSelectionMode != "none" || len(out.PinnedMCPServiceIDs) != 0 {
		t.Fatal("scope bypass")
	}
	if out.MemoryEnabled == nil || *out.MemoryEnabled {
		t.Fatal("unscoped memory enabled")
	}
	if config.KnowledgeBases[0] != "private" {
		t.Fatal("shared config changed")
	}
}

func TestIMPublicWebNeedsTrustedAuthorizerAndSavedAgentSwitch(t *testing.T) {
	base := WithIMKnowledgeScope(context.Background(), []string{"kb"})
	authorized := WithIMPublicWebAuthorizer(base, func(context.Context) error { return nil })
	if got := RestrictIMAgentConfig(authorized, &AgentConfig{WebSearchEnabled: true}); !got.WebSearchEnabled {
		t.Fatal("explicit native public-web permission was discarded")
	}
	if got := RestrictIMAgentConfig(authorized, &AgentConfig{WebSearchEnabled: false}); got.WebSearchEnabled {
		t.Fatal("scope permission overrode the saved Agent switch")
	}
	if IMPublicWebAuthorizer(base) != nil {
		t.Fatal("unconfigured scope has a public-web authorizer")
	}
}

func TestIMScopeDisablesAgentSkillsEvenWhenRuntimeWasPreconfigured(t *testing.T) {
	in := &AgentConfig{
		SkillsEnabled:    true,
		AllowedSkills:    []string{"allowed"},
		SandboxConfigID:  "remote",
		PinnedSkillNames: []string{"allowed"},
	}
	out := RestrictIMAgentConfig(WithIMKnowledgeScope(context.Background(), []string{"kb"}), in)
	if out.SkillsEnabled || len(out.AllowedSkills) > 0 || len(out.PinnedSkillNames) > 0 || out.SandboxConfigID != "" {
		t.Fatalf("skills or sandbox remained enabled: %+v", out)
	}
	if !in.SkillsEnabled || in.SandboxConfigID != "remote" {
		t.Fatal("original mutated")
	}
}

func TestIMSandboxAndSkillSwitchesIntersectAgent(t *testing.T) {
	ctx := WithIMKnowledgeScope(context.Background(), []string{"kb"})
	in := &AgentConfig{
		SandboxConfigID: "cfg",
		SkillsEnabled:   true,
		AllowedSkills:   []string{"chosen"},
		SkillDirs:       []string{"host"},
	}
	grant := IMSandboxGrant{
		SessionID:  "s",
		TenantID:   7,
		ConfigID:   "cfg",
		Revalidate: func(context.Context) error { return nil },
	}
	for _, tc := range []struct{ shell, skills bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		grant.AllowShell, grant.AllowSkills = tc.shell, tc.skills
		out := RestrictIMAgentConfig(WithIMSandboxGrant(ctx, grant), in)
		if (out.SandboxConfigID != "") != (tc.shell || tc.skills) || out.SkillsEnabled != tc.skills ||
			len(out.SkillDirs) != 0 {
			t.Fatalf("switch intersection failed: %+v", out)
		}
	}
	grant.ConfigID = "other"
	grant.AllowShell, grant.AllowSkills = true, true
	out := RestrictIMAgentConfig(WithIMSandboxGrant(ctx, grant), in)
	if out.SandboxConfigID != "" || out.SkillsEnabled {
		t.Fatal("mismatched config admitted")
	}
	if RestrictIMAgentConfig(context.Background(), in) != in {
		t.Fatal("unscoped channels changed")
	}
}

func TestIMProjectOnlyGrantPreservesNamedSandboxWithoutSkills(t *testing.T) {
	ctx := WithIMKnowledgeScope(context.Background(), []string{"kb"})
	in := &AgentConfig{
		SandboxConfigID: "cfg",
		SkillsEnabled:   true,
		AllowedSkills:   []string{"chosen"},
		SkillDirs:       []string{"host"},
	}
	grant := IMSandboxGrant{
		SessionID:    "s",
		TenantID:     7,
		ConfigID:     "cfg",
		AllowProject: true,
		Revalidate:   func(context.Context) error { return nil },
	}
	out := RestrictIMAgentConfig(WithIMSandboxGrant(ctx, grant), in)
	if out.SandboxConfigID != "cfg" || out.SkillsEnabled || len(out.AllowedSkills) != 0 || len(out.SkillDirs) != 0 {
		t.Fatalf("project-only grant must keep only the named sandbox: %+v", out)
	}
	if in.SandboxConfigID != "cfg" || !in.SkillsEnabled {
		t.Fatal("original mutated")
	}
	grant.AllowProject = false
	out = RestrictIMAgentConfig(WithIMSandboxGrant(ctx, grant), in)
	if out.SandboxConfigID != "" || out.SkillsEnabled {
		t.Fatalf("project capability revocation left sandbox enabled: %+v", out)
	}
}

func TestScopedIMRemovesUngatedToolsWithoutDefaultFallback(t *testing.T) {
	ctx := WithIMKnowledgeScope(context.Background(), []string{"kb"})
	in := &AgentConfig{AllowedTools: []string{"web_search", "web_fetch", "data_analysis", "data_schema", "database_query"}}
	out := RestrictIMAgentConfig(ctx, in)
	if out.AllowedTools == nil || len(out.AllowedTools) != 0 || len(in.AllowedTools) != 5 || in.AllowedTools[0] != "web_search" {
		t.Fatal("IM filter expanded defaults or changed shared config")
	}
	in.AllowedTools = append(in.AllowedTools, "search_knowledge")
	out = RestrictIMAgentConfig(ctx, in)
	if len(out.AllowedTools) != 1 || out.AllowedTools[0] != "search_knowledge" {
		t.Fatal("authorized knowledge tool dropped")
	}
	if RestrictIMAgentConfig(WithPrincipalAuthSource(context.Background(), AuthSourceIM), in) != in {
		t.Fatal("non-scoped IM policy changed")
	}
}

func TestIMEffectiveScopeGrants(t *testing.T) {
	ctx := t.Context()
	ids, err := TenantPublicIMKnowledgeBaseIDs(ctx, nil, 1)
	require.NoError(t, err)
	require.Equal(t, []string{}, ids)
	require.Equal(t, []string{"", "a", "b"}, MergeSortedUniqueIDs([]string{"b", ""}, []string{"a", "b"}))
	empty := ResolveIMEffectiveScope(IMEffectiveScopeInput{})
	require.Equal(t, IMEffectiveScope{QueryKnowledgeBaseIDs: []string{}, OriginalKnowledgeBaseIDs: []string{}, PublicKnowledgeBaseIDs: []string{}, ManageKnowledgeBaseIDs: []string{}}, empty)
	db, err := gorm.Open(sqlite.Open(":memory:"))
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases(id TEXT,tenant_id INT,im_visibility TEXT,is_temporary BOOLEAN,deleted_at DATETIME);
 INSERT INTO knowledge_bases VALUES ('z',1,'tenant_public',0,NULL),('a',1,'tenant_public',0,NULL),
 ('restricted',1,'restricted',0,NULL),('tmp',1,'tenant_public',1,NULL),
 ('gone',1,'tenant_public',0,CURRENT_TIMESTAMP),('foreign',2,'tenant_public',0,NULL)`).Error)
	ids, err = TenantPublicIMKnowledgeBaseIDs(ctx, db, 1)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "z"}, ids)
	in := IMEffectiveScopeInput{
		BoundQueryIDs: []string{"z", "bound", "bound"}, PublicQueryIDs: []string{"stale"},
		OpenQueryIDs: []string{"y", "open", "y"}, ManageIDs: []string{"n", "manage", "n"},
	}
	bound, err := ResolveIMEffectiveScopeFromDB(ctx, db, 1, in)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "bound", "z"}, bound.QueryKnowledgeBaseIDs)
	require.Nil(t, bound.OpenKnowledgeBaseIDs)
	require.Equal(t, bound.QueryKnowledgeBaseIDs, bound.OriginalKnowledgeBaseIDs)
	in.HasOpenScope = true
	got, err := ResolveIMEffectiveScopeFromDB(ctx, db, 1, in)
	require.NoError(t, err)
	require.Equal(t, []string{"a", "bound", "open", "y", "z"}, got.QueryKnowledgeBaseIDs)
	require.Equal(t, []string{"a", "z"}, got.PublicKnowledgeBaseIDs)
	require.Equal(t, []string{"manage", "n"}, got.ManageKnowledgeBaseIDs)
	require.Equal(t, []string{"open", "y"}, got.OpenKnowledgeBaseIDs)
	got.QueryKnowledgeBaseIDs[0] = "bad"
	got.OpenKnowledgeBaseIDs[0] = "bad"
	got.ManageKnowledgeBaseIDs[0] = "bad"
	require.Equal(t, []string{"a", "bound", "open", "y", "z"}, got.OriginalKnowledgeBaseIDs)
	require.Equal(t, "a", got.PublicKnowledgeBaseIDs[0])
	require.Equal(t, []string{"z", "bound", "bound"}, in.BoundQueryIDs)
	require.Equal(t, []string{"n", "manage", "n"}, in.ManageIDs)
	require.Equal(t, []string{"y", "open", "y"}, in.OpenQueryIDs)
	in.OpenQueryIDs = nil
	require.Equal(t, []string{"bound", "stale", "z"}, ResolveIMEffectiveScope(in).QueryKnowledgeBaseIDs)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	_, err = ResolveIMEffectiveScopeFromDB(cancelled, db, 1, in)
	require.ErrorIs(t, err, context.Canceled)
}

func TestIMAuthoritySnapshotIsolation(t *testing.T) {
	ctx := WithIMPublicWebAuthorizer(t.Context(), func(context.Context) error { return nil })
	_, ok := IMAuthoritySnapshotFromContext(ctx)
	require.False(t, ok)
	snap := IMAuthoritySnapshot{
		QueryKnowledgeBaseIDs: []string{"open", "public"}, OriginalKnowledgeBaseIDs: []string{"open"}, ManageKnowledgeBaseIDs: []string{"manage"},
		OpenOriginalsRevision: "r", HasSandboxRequests: true, SandboxRequests: IMSandboxRequests{Skills: true},
	}
	parent := WithIMAuthoritySnapshot(ctx, snap)
	require.Nil(t, IMPublicWebAuthorizer(parent))
	require.NotNil(t, IMPublicWebAuthorizer(ctx))
	require.Same(t, ctx, WithIMPublicWebAuthorizer(ctx, nil))
	require.Nil(t, IMPublicWebAuthorizer(WithIMKnowledgeScope(ctx, nil)))
	require.True(t, IMOriginalScopeAllows(parent, "open"))
	require.False(t, IMOriginalScopeAllows(parent, "public"))
	require.False(t, IMKnowledgeScopeAllows(parent, "manage"))
	parent = WithIMSandboxPolicy(parent, "pin")
	parent = WithIMSandboxGrant(parent, IMSandboxGrant{SessionID: "s", TenantID: 1, ConfigID: "cfg", SelectedSkillNames: []string{"trusted"}, Revalidate: func(context.Context) error { return nil }})
	copySnap, ok := IMAuthoritySnapshotFromContext(parent)
	require.True(t, ok)
	snap.HasOpenOriginals = true
	require.Equal(t, snap, copySnap)
	for _, s := range []IMAuthoritySnapshot{snap, copySnap} {
		s.QueryKnowledgeBaseIDs[0] = "bad"
		s.OriginalKnowledgeBaseIDs[0] = "bad"
		s.ManageKnowledgeBaseIDs[0] = "bad"
	}
	child := withIMTurnAuthority(parent, func(a *imTurnAuthority) {
		a.knowledgeBaseIDs[0] = "child"
		a.originalScopeIDs[0] = "child"
		a.manageKnowledgeBaseIDs[0] = "child"
		a.sandboxGrant.SelectedSkillNames[0] = "child"
	})
	require.True(t, IMOriginalScopeAllows(child, "child"))
	require.True(t, IMOriginalScopeAllows(parent, "open"))
	kept, _ := IMAuthoritySnapshotFromContext(parent)
	require.Equal(t, []string{"manage"}, kept.ManageKnowledgeBaseIDs)
	masked := WithoutIMSandboxExecution(parent)
	_, ok = IMSandboxGrantFromContext(masked)
	require.False(t, ok)
	require.True(t, IsIMSandboxTurn(masked))
	require.True(t, IMOriginalScopeAllows(masked, "open"))
	require.Empty(t, IMSandboxPolicyFromContext(masked))
	require.Zero(t, IMSandboxRequestsFromContext(masked))
	grant, ok := IMSandboxGrantFromContext(parent)
	require.True(t, ok)
	require.Equal(t, []string{"trusted"}, grant.SelectedSkillNames)
	require.Equal(t, "pin", IMSandboxPolicyFromContext(parent))
	require.True(t, IMSandboxRequestsFromContext(parent).Skills)
	caller, cancel := context.WithCancel(WithIMKnowledgeScope(parent, []string{"public"}))
	shared := WithSharedSandboxCaller(ctx, caller)
	cancel()
	require.ErrorIs(t, CheckSharedSandboxCaller(shared), context.Canceled)
	require.False(t, IMKnowledgeScopeAllows(shared, "open"))
	require.True(t, IMKnowledgeScopeAllows(shared, "public"))
	require.Nil(t, IMPublicWebAuthorizer(shared))
	parent = WithIMOriginalCheck(parent, func(context.Context, string, string, string) (string, error) { return "digest", nil })
	empty := WithIMAuthoritySnapshot(parent, IMAuthoritySnapshot{HasOpenOriginals: true})
	require.True(t, HasIMKnowledgeScope(empty))
	require.False(t, IMKnowledgeScopeAllows(empty, "open"))
	require.False(t, IMOriginalScopeAllows(WithIMKnowledgeScope(empty, []string{"open"}), "open"))
	_, err := RecheckIMOriginal(WithIMKnowledgeScope(empty, []string{"open"}), "open", "doc", "res")
	require.Error(t, err)
	_, hasGrant := IMSandboxGrantFromContext(empty)
	require.False(t, hasGrant)
	require.Empty(t, IMSandboxPolicyFromContext(empty))
	_, hasIdentity := IMWorkspaceIdentityFromContext(empty)
	require.False(t, hasIdentity)
}

func TestIMOriginalsLiveMode(t *testing.T) {
	require.True(t, IsIMOriginalsLiveMode("live"))
	for _, revision := range []string{"", "LIVE", "live ", "release-1"} {
		require.False(t, IsIMOriginalsLiveMode(revision))
	}
}
