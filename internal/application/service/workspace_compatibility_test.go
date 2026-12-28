package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/application/repository"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

// Use the real admission, skill catalog, grants, resource store, project and
// revision transactions. The synthetic channel grant and clocked inventory
// replace an external identity server and a running execution environment.
func TestWorkspaceRuntimeHistory(t *testing.T) {
	for _, channel := range []string{"im", "im-managed", "web"} {
		t.Run(channel, func(t *testing.T) { exerciseWorkspaceRuntime(t, channel) })
	}
}

func exerciseWorkspaceRuntime(t *testing.T, channel string) {
	db, ctx, _, admit := workspaceAccessFixture(t)
	require.NoError(t, db.AutoMigrate(&types.TenantSkillCatalogEntity{}, &types.TenantSkillEntity{}))
	for _, name := range []string{"000089_octo_skill_center", "000094_octo_skill_collections", "000100_octo_skill_suite_sources"} {
		sql, err := os.ReadFile("../../../migrations/sqlite/" + name + ".up.sql")
		require.NoError(t, err)
		require.NoError(t, db.Exec(string(sql)).Error)
	}
	skills := newInstallFixture(t).svc
	skills.skills = repository.NewTenantSkillRepository(db)
	skills.configs = repository.NewTenantSandboxConfigRepository(db)
	config := usableSkillImageConfig("cfg", 7)
	config.Name = "office"
	config.Config.ManagedProfile = "office"
	config.SandboxType = "docker"
	config.Config.SandboxType = "docker"

	config.Config.Docker = &types.DockerSandboxConfig{Image: "example:base", Host: "unix:///var/run/docker.sock", NetworkMode: "none"}
	config.Config.SkillImage.OwnerFingerprint = sandbox.SkillOwnerFingerprint(config.Config)
	require.NoError(t, skills.configs.Update(ctx, config))
	template := workspaceDigest([]byte("office-v1"))
	archive := zipBundle(t, map[string]string{
		"SKILL.md": validSkillMD, "scripts/run.py": "pass", "assets/layout.txt": "office-v1",
		skillruntime.Manifest: fmt.Sprintf(`{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"command","name":"python3","min":"v3.11","max":"v4.0"}],"templates":{"assets/layout.txt":"%s"},"inputs":["md"],"outputs":["html"],"check_id":"render-v1"}`, template),
	})
	catalog, err := skills.RegisterCatalogFromArchive(ctx, 7, archive)
	require.NoError(t, err)
	installed := &types.TenantSkillEntity{ID: "installed", TenantID: 7, SandboxConfigID: "cfg", CatalogID: catalog.ID, Name: catalog.Name, BundleSHA256: catalog.BundleSHA256, Status: types.SkillStatusReady, Enabled: true}
	require.NoError(t, db.Create(installed).Error)
	editor := skillActivationAdmin(ctx)
	grant := SkillGrantBatch{Action: "enable", AgentIDs: []string{"agent"}, Skills: []SkillGrantItem{{catalog.ID, catalog.BundleSHA256}}}
	require.NoError(t, skills.ChangeSkillGrants(editor, 7, grant))
	env := skillruntime.Environment{Tenant: 7, ConfigID: "cfg", Channel: "web", Image: "snap-3", Platform: "linux-amd64", Verifier: "runtime-v1", StagingPolicy: "web-snapshot-v1", Capabilities: map[string]string{"command/python3": "v3.11.0"}}
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(config.Config)
	live := true
	if channel != "web" {
		env.Channel, env.NetworkFingerprint, env.StagingPolicy, env.Offline = "octo-im", "im-none", "im-staging-v1", true
		env.Image = "sha256:" + strings.Repeat("d", 64)
		t.Setenv(sandbox.IMTrustedImageEnv, env.Image)
		require.NoError(t, db.Model(&types.Session{}).Create(map[string]any{"id": "im-session", "tenant_id": 7, "created_at": time.Now().UTC(), "sandbox_config_id": "cfg", "owner_auth_source": types.AuthSourceIM}).Error)
		ctx = types.WithSessionID(types.WithPrincipalAuthSource(types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:octo:employee"}), types.AuthSourceIM), "im-session")
		ctx = context.WithValue(ctx, types.UserIDContextKey, "system-7")
		ctx = context.WithValue(ctx, types.TenantRoleContextKey, types.TenantRoleViewer)
		ctx = types.WithIMSandboxGrant(types.WithIMKnowledgeScope(ctx, nil), types.IMSandboxGrant{
			TenantID: 7, SessionID: "im-session", AgentID: "agent", ConfigID: "cfg", AllowSkills: true, SkillsSelectionMode: "selected", SelectedSkillNames: []string{catalog.Name}, Revalidate: func(context.Context) error { return nil },
		})
		if channel == "im-managed" {
			t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
			skills.sandboxPolicy = stubWorkspaceSandboxPolicy{}
			skills.sandboxes = &officeProbeStub{result: sandbox.OfficeProbeResult{Image: env.Image, Platform: env.Platform, Capabilities: map[string]string{"command/python3": "v3.11.0"}, Checks: map[string]bool{"office-v1": true, "render-v1": true}}}
			base := *config
			base.ID, base.Name = "base", "first"
			require.NoError(t, db.Create(&base).Error)
			agent := activationAgent(t, db, "agent")
			agent.Config.SandboxConfigID = "base"
			agent.Config.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"base", "cfg"}}
			require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id=7 AND id=?", "agent").Update("config", agent.Config).Error)
			_, err = skills.CheckOfficeEnvironment(editor, 7, "cfg")
			require.NoError(t, err)
			agent = activationAgent(t, db, "agent")
			agent.EnsureDefaults()
			digest, digestErr := types.IMSandboxAgentDigest(agent.Config)
			require.NoError(t, digestErr)
			g, _ := types.IMSandboxGrantFromContext(ctx)
			g.ConfigID, g.ManagedRequired, g.SkillsRequested, g.AgentSandboxDigest = "base", true, true, digest
			g.Revalidate = func(context.Context) error {
				if !live {
					return types.ErrIMSandboxDenied
				}
				return nil
			}
			pending := types.WithIMSandboxGrant(ctx, g)
			pinner := NewSessionSandboxPinner(db)
			_, err = skills.SelectIMEnvironment(pending, pinner, []string{"base"})
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			ctx, err = skills.SelectIMEnvironment(pending, pinner, []string{"base", "cfg"})
			require.NoError(t, err)
			chosen, _ := types.IMSandboxGrantFromContext(ctx)
			require.True(t, chosen.ManagedSelected)
			require.Equal(t, "cfg", chosen.ConfigID)
		}
		stable := workspaceDigest([]byte("compatibility-owner"))
		require.NoError(t, db.AutoMigrate(&imWorkspaceMapping{}))
		metadata, metadataErr := json.Marshal(map[string]string{"version": "2", "stable_identity": stable, "mapping_origin": "v2_native"})
		require.NoError(t, metadataErr)
		require.NoError(t, db.Create(&imWorkspaceMapping{
			ID: "mapping", Platform: "octo", UserID: "employee", ChatID: "group____thread", ThreadID: "thread",
			SessionID: "im-session", TenantID: 7, AgentID: "agent", IMChannelID: "channel", Status: "active", Metadata: types.JSON(metadata),
		}).Error)
		ctx = types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{TenantID: 7, Subject: "employee", ConnectionID: "channel", SessionID: "im-session", AgentID: "agent", MappingID: "mapping", AccountID: "account", BotGeneration: "v1", ConversationKind: "subchannel", ConversationID: "group", SubchannelID: "thread", ScopeID: "scope", Revision: stable, StableIdentity: stable, Delivery: true})
	}
	age := time.Duration(0)
	skills.WithSkillRuntimeObservation(func(context.Context, skillruntime.Environment, string, string) (string, map[string]string, *skillruntime.Evidence) {
		return env.Platform, env.Capabilities, &skillruntime.Evidence{Fingerprint: env.Fingerprint(), BundleSHA256: catalog.BundleSHA256, CheckID: "render-v1", Passed: true, CheckedAt: skills.clock()().Add(-age)}
	})
	root := t.TempDir()
	fs := filesvc.NewLocalFileService(root, "")
	resources := NewResourceCatalog(repository.NewResourceRepository(db))
	files := filesvc.NewResourceCatalogFileService(fs, resources)
	var store *WorkspaceManifestStore
	var scope WorkspaceScope
	if channel == "web" {
		store, scope, err = OpenWorkspaceProject(ctx, db, files, "project", nil, admit)
	} else {
		store, scope, err = EnsureIMWorkspaceProject(ctx, db, files, nil, admit)
	}
	require.NoError(t, err)
	runtime := NewWorkspaceRuntime(installed.ID, catalog.BundleSHA256, template, env)
	req := workspaceRequest("", 16)
	req.OperationID, req.TurnID, req.Runtime = "v1", "turn1", &runtime
	turn, err := store.BeginTurn(ctx, scope, req, workingFence, skills.GuardWorkspaceRuntime)
	require.NoError(t, err)
	facts := workspaceEdit("facts.csv", "count\n12")
	report := workspaceEdit("office.md", "Total 12", facts.FileID)
	facts.Path, report.Path = facts.FileID, report.FileID
	first, err := turn.Save(ctx, []WorkspaceDelta{facts, report})
	require.NoError(t, err)
	require.Len(t, first.Files, 2)
	data, doc := first.Files[0], first.Files[1]
	require.Equal(t, data.VersionID, doc.Dependencies[data.FileID])
	assess := func(id string) WorkspaceCompatibility {
		result, err := store.AssessRuntime(ctx, scope, id, skills)
		require.NoError(t, err)
		return result
	}
	require.True(t, assess(first.RevisionID).Editable)
	require.NoError(t, skills.GuardWorkspaceRuntime(ctx, scope, first))
	if channel == "im-managed" {
		selected, _ := types.IMSandboxGrantFromContext(ctx)
		for _, mutate := range []func(*types.IMSandboxGrant){
			func(g *types.IMSandboxGrant) { g.ManagedRequired = false },
			func(g *types.IMSandboxGrant) { g.ManagedSelected = false },
			func(g *types.IMSandboxGrant) { g.ConfigID = "base" },
			func(g *types.IMSandboxGrant) { g.SelectedSkillNames = []string{"wrong"} },
		} {
			changed := selected
			mutate(&changed)
			require.ErrorIs(t, skills.GuardWorkspaceRuntime(types.WithIMSandboxGrant(ctx, changed), scope, first), ErrWorkspaceUnavailable)
		}
		agent := activationAgent(t, db, "agent")
		prior := agent.Config
		agent.Config.IMManagedSandbox = &types.ManagedSandboxSelection{Profile: "office", CandidateIDs: []string{"base"}}
		require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id=7 AND id=?", "agent").Update("config", agent.Config).Error)
		require.ErrorIs(t, skills.GuardWorkspaceRuntime(ctx, scope, first), ErrWorkspaceUnavailable)
		require.NoError(t, db.Model(&types.CustomAgent{}).Where("tenant_id=7 AND id=?", "agent").Update("config", prior).Error)
		require.NoError(t, skills.GuardWorkspaceRuntime(ctx, scope, first))
	}
	readonly, err := store.AssessRuntime(types.WithAccessLevel(ctx, types.AssistantAccessReadOnly), scope, first.RevisionID, skills)
	require.NoError(t, err)
	require.False(t, readonly.Editable)
	require.Equal(t, "read_only", readonly.Reason)
	missing := *first
	missing.Runtime = nil
	require.Equal(t, "runtime_unknown", skills.workspaceCompatibility(ctx, scope, &missing).Reason)
	require.ErrorIs(t, skills.GuardWorkspaceRuntime(ctx, scope, &missing), ErrWorkspaceUnavailable)
	changed := runtime
	changed.TemplateSHA256 = workspaceDigest([]byte("another"))
	missing.Runtime = &changed
	require.Equal(t, "template_missing", skills.workspaceCompatibility(ctx, scope, &missing).Reason)
	age = time.Hour
	require.Equal(t, "stale", assess("").Reason)
	age = 0
	delete(env.Capabilities, "command/python3")
	require.Equal(t, "missing_dependency", assess("").Reason)
	env.Capabilities["command/python3"] = "v4.0.0"
	require.Equal(t, "incompatible_version", assess("").Reason)
	env.Capabilities["command/python3"] = "v3.12.0"
	upgrade := assess("")
	require.Equal(t, "replay_required", upgrade.Reason)
	require.Equal(t, env.Fingerprint(), upgrade.Candidate)
	require.ErrorIs(t, skills.GuardWorkspaceRuntime(ctx, scope, first), ErrWorkspaceUnavailable)
	// An ordinary metadata commit cannot bypass the confirmed migration.
	forged := first.WorkspaceCommit
	forged.OperationID, forged.BaseRevision, forged.ExpectedRevision = "forged", first.RevisionID, first.RevisionID
	rewritten := runtime
	rewritten.EnvironmentFingerprint = upgrade.Candidate
	forged.Runtime = &rewritten
	_, err = store.Commit(ctx, scope, forged)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = store.BeginTurn(ctx, scope, workspaceRequest(first.RevisionID, 8, doc.FileID), workingFence, skills.GuardWorkspaceRuntime)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	verify := func(ctx context.Context, scope WorkspaceScope, id, fp string) (map[string]string, error) {
		require.Equal(t, upgrade.Candidate, fp)
		result := map[string]string{}
		for _, f := range first.Files {
			var out bytes.Buffer
			if err := store.StageFile(ctx, scope, id, f.FileID, &out); err != nil {
				return nil, err
			}
			result[f.FileID] = workspaceDigest(out.Bytes())
		}
		return result, nil
	}
	migrate := func(confirmed bool, replay WorkspaceRuntimeReplay) (*WorkspaceManifest, error) {
		return store.RebindRuntime(ctx, scope, skills, first.RevisionID, upgrade.Candidate, "v2", "turn2", confirmed, replay)
	}
	_, err = migrate(false, verify)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	_, err = migrate(true, func(context.Context, WorkspaceScope, string, string) (map[string]string, error) {
		return map[string]string{doc.FileID: doc.SHA256}, nil
	})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	head, err := store.Read(ctx, scope, "")
	require.NoError(t, err)
	require.Equal(t, first.RevisionID, head.RevisionID)
	_, err = migrate(true, func(c context.Context, sc WorkspaceScope, id, fp string) (map[string]string, error) {
		result, e := verify(c, sc, id, fp)
		env.Capabilities["command/python3"] = "v3.13.0"
		return result, e
	})
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	env.Capabilities["command/python3"] = "v3.12.0"
	if channel == "im-managed" {
		_, err = migrate(true, func(c context.Context, sc WorkspaceScope, id, fp string) (map[string]string, error) {
			result, e := verify(c, sc, id, fp)
			live = false
			return result, e
		})
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		_, err = store.AssessRuntime(ctx, scope, first.RevisionID, skills)
		require.ErrorIs(t, err, ErrWorkspaceUnavailable)
		live = true
	}
	second, err := migrate(true, verify)
	require.NoError(t, err)
	require.NotEqual(t, first.RevisionID, second.RevisionID)
	require.Equal(t, first.Files, second.Files)
	noReplay := func(context.Context, WorkspaceScope, string, string) (map[string]string, error) {
		t.Fatal("replayed an acknowledged migration")
		return nil, nil
	}
	same, err := migrate(true, noReplay)
	require.NoError(t, err)
	require.Equal(t, second.RevisionID, same.RevisionID)
	_, err = store.RebindRuntime(ctx, scope, skills, first.RevisionID, runtime.EnvironmentFingerprint, "v2", "turn2", true, noReplay)
	require.ErrorIs(t, err, ErrWorkspaceConflict)
	require.True(t, assess("").Editable)
	// Rebind reuses the exact files. A subsequent edit uses the confirmed
	// environment, restores the dependency and charges only the new document.
	used, err := store.Usage(ctx, scope)
	require.NoError(t, err)
	require.EqualValues(t, 16, used)
	editing, err := store.BeginTurn(ctx, scope, workspaceRequest(second.RevisionID, 8, doc.FileID), workingFence, skills.GuardWorkspaceRuntime)
	require.NoError(t, err)
	copies := map[string]*workspaceOutput{}
	require.NoError(t, editing.Restore(ctx, func(f WorkspaceFile) (io.WriteCloser, error) {
		copies[f.FileID] = &workspaceOutput{}
		return copies[f.FileID], nil
	}))
	require.Len(t, copies, 2)
	require.Equal(t, "count\n12", copies[data.FileID].String())
	require.Equal(t, "Total 12", copies[doc.FileID].String())
	revised := workspaceEdit(doc.FileID, "Total:12", data.FileID)
	revised.Path = doc.Path
	third, err := editing.Save(ctx, []WorkspaceDelta{revised})
	require.NoError(t, err)
	require.Equal(t, second.Runtime, third.Runtime)
	require.Equal(t, second.Files[0], third.Files[0])
	require.NotEqual(t, second.Files[1].VersionID, third.Files[1].VersionID)
	used, err = store.Usage(ctx, scope)
	require.NoError(t, err)
	require.EqualValues(t, 24, used)
	env.Capabilities["command/python3"] = "v3.11.0"
	require.True(t, assess(first.RevisionID).Editable)
	require.False(t, assess(second.RevisionID).Editable)
	original, err := resources.Resolve(ctx, data.Resource)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(original.PhysicalPath, "local://7/workspace/"))
	file := filepath.Join(root, "7", "workspace", filepath.Base(original.PhysicalPath))
	require.NoError(t, os.Remove(file))
	_, err = store.AssessRuntime(ctx, scope, first.RevisionID, skills)
	require.Error(t, err)
	require.NoError(t, os.WriteFile(file, []byte("count\n12"), 0o600))
	require.True(t, assess(first.RevisionID).Editable)
	// A replacement installation cannot continue the original skill lineage.
	replace := func(hash string) {
		require.NoError(t, db.Model(&types.TenantSkillEntity{}).Where("id = ? AND tenant_id = ?", installed.ID, 7).Update("bundle_sha256", hash).Error)
	}
	replace(workspaceDigest([]byte("replacement")))
	_, err = store.AssessRuntime(ctx, scope, first.RevisionID, skills)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
	replace(runtime.BundleSHA256)
	require.True(t, assess(first.RevisionID).Editable)
	grant.Action = "revoke"
	require.NoError(t, skills.ChangeSkillGrants(editor, 7, grant))
	_, err = store.AssessRuntime(ctx, scope, first.RevisionID, skills)
	require.ErrorIs(t, err, ErrWorkspaceUnavailable)
}
