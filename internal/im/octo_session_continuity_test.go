package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	filesvc "github.com/Tencent/WeKnora/internal/application/service/file"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

type projectResolutionConfig struct{}

func (projectResolutionConfig) SessionExists(context.Context, sandbox.SessionSandboxKey) (bool, error) {
	return false, fmt.Errorf("text-only turns must not provision a container")
}

func (projectResolutionConfig) Load(_ context.Context, tenant uint64, id string) (sandbox.ResolvedTenantSandboxConfig, error) {
	return sandbox.ResolvedTenantSandboxConfig{
		Found:  tenant == 7 && id == "cfg",
		Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}},
	}, nil
}

func TestOctoSessionProjectOriginAcrossIdentityResolution(t *testing.T) {
	svc := newResolutionService(t)
	db := svc.db
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, db.Exec(`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		VALUES('channel',7,'agent','octo',true,'websocket','user',?)`, []byte(credentials)).Error)
	var generation string
	require.NoError(t, db.Table("im_channels").Select("owner_identity_generation").Where("id = ?", "channel").Scan(&generation).Error)
	require.NoError(t, db.Create(&types.TenantSandboxConfigEntity{
		ID: "cfg", TenantID: 7, Name: "office", SandboxType: "docker",
		Config: &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "test"}},
	}).Error)
	require.NoError(t, db.Create(&types.CustomAgent{
		ID: "agent", TenantID: 7, Name: "assistant",
		Config: types.CustomAgentConfig{AgentMode: "smart-reasoning", SandboxConfigID: "cfg"},
	}).Error)
	policy := appservice.NewTenantSandboxConfigService(repository.NewTenantSandboxConfigRepository(db), nil, nil, nil, nil)
	base := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(7))
	admin := context.WithValue(context.WithValue(base, types.UserIDContextKey, "operator"), types.TenantRoleContextKey, types.TenantRoleAdmin)
	rev := int64(0)
	_, err := policy.WorkspacePolicySettings(admin, 7, "", &appservice.WorkspacePolicyEdit{
		Revision: &rev, Patch: json.RawMessage(`{"enabled":true,"im":true}`), Reason: "test update",
	})
	require.NoError(t, err)
	files := filesvc.NewLocalFileService(t.TempDir(), "")
	admit := func(context.Context, *gorm.DB, appservice.WorkspaceScope, string, *appservice.WorkspaceManifest) (appservice.WorkspacePolicyInput, error) {
		return appservice.WorkspacePolicyInput{
			Pin:       appservice.SandboxPin{TenantID: 7, ConfigID: "cfg"},
			Supported: true, Isolated: true, Authorized: true, Writable: true, Project: true, StorageRemaining: 10 << 20,
		}, nil
	}
	t.Setenv(sandbox.DockerBackendEnabledEnv, "true")
	t.Setenv(sandbox.IMTrustedImageEnv, "sha256:"+strings.Repeat("a", 64))
	resolver, err := sandbox.NewTenantSandboxResolver(sandbox.TenantSandboxResolverDeps{
		GlobalConfig: sandbox.DefaultConfig(), Store: sandbox.NewMemorySessionSandboxBindingStore(),
		Checker: projectResolutionConfig{}, Loader: projectResolutionConfig{},
	})
	require.NoError(t, err)
	pinner := appservice.NewSessionSandboxPinner(db)
	manager := appservice.NewIMProjectTurnManager(db, files, nil, pinner, resolver, nil, policy, nil)
	preparer := appservice.NewSessionService(nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil, nil,
		nil, resolver, pinner, policy, appservice.HostSandboxManager{}, nil, nil, nil, nil, nil).(interface {
		PrepareIMSandboxContext(context.Context, bool) (context.Context, error)
	})
	for _, user := range []string{"legacy", "prior-upgrade", "native"} {
		scope := &ExecutionScope{AccountID: "account", ScopeID: "dm:" + user, AllowProject: true, Revision: "membership"}
		msg := &IncomingMessage{
			Platform: "octo", UserID: user, ChatType: ChatTypeDirect, octoIdentity: []byte(credentials),
			octoIdentityGeneration: generation, executionScope: scope,
		}
		if user != "native" {
			session := &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM}
			require.NoError(t, db.Create(session).Error)
			metadata := sessionScopeMetadata(scope)
			if user == "prior-upgrade" {
				expected, err := validOctoOwnerIdentity(msg.octoIdentity)
				require.NoError(t, err)
				stable, err := octoStableMappingIdentity(msg, 7, "agent", "channel", expected)
				require.NoError(t, err)
				raw, err := json.Marshal(map[string]string{
					"version": "2", "stable_identity": stable, "execution_scope": scopeFingerprint(scope),
					"legacy_checkpoint_scope": scopeFingerprint(scope),
				})
				require.NoError(t, err)
				metadata = types.JSON(raw)
			}
			require.NoError(t, db.Create(&ChannelSession{
				Platform: "octo", UserID: user, SessionID: session.ID, TenantID: 7,
				AgentID: "agent", IMChannelID: "channel", Metadata: metadata,
			}).Error)
		}
		var project string
		for round := 0; round < 2; round++ {
			row, err := svc.resolveOctoIdentitySession(base, msg, 7, "agent", "channel")
			require.NoError(t, err)
			var meta map[string]string
			require.NoError(t, json.Unmarshal(row.Metadata, &meta))
			require.Equal(t, "2", meta["version"])
			require.NoError(t, db.Model(&types.Session{}).Where("id=?", row.SessionID).Updates(map[string]any{
				"owner_auth_source": types.AuthSourceIM, "sandbox_config_id": "cfg", "sandbox_config_tenant_id": 7,
			}).Error)
			ctx := context.WithValue(context.WithValue(base, types.UserIDContextKey, "system-7"), types.TenantRoleContextKey, types.TenantRoleViewer)
			ctx = types.WithSessionID(ctx, row.SessionID)
			ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: "7:channel:octo:" + user})
			ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
			ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
			ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
				TenantID: 7, SessionID: row.SessionID,
				AgentID: "agent", ConfigID: "cfg", AgentSandboxDigest: goalDigest([]byte("agent")), AllowProject: true, Revalidate: func(context.Context) error { return nil },
			})
			ctx = types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{
				TenantID: 7, SessionID: row.SessionID,
				AgentID: "agent", Subject: user, ConnectionID: "channel", MappingID: row.ID, AccountID: "account", BotGeneration: generation,
				ConversationKind: "private", ConversationID: user, ScopeID: scope.ScopeID, Project: true,
				StableIdentity: meta["stable_identity"], Revision: meta["stable_identity"],
			})
			unsupported := filesvc.NewBackendScopedFileService("named-s3", filesvc.NewDummyFileService())
			if user == "native" && round == 0 {
				input := appservice.IMProjectCapabilityInput{
					TenantID: 7, ChannelID: "channel", AgentID: "agent", FileDelivery: true, Files: unsupported,
				}
				grant, _ := types.IMSandboxGrantFromContext(ctx)
				grant.AllowProject = appservice.ResolveIMProjectCapability(ctx, db, policy, input)
				require.False(t, grant.AllowProject)
				ordinary := types.WithIMSandboxGrant(ctx, grant)
				_, skipped, replay, err := svc.startIMProjectTurn(ordinary, "ordinary")
				require.NoError(t, err)
				require.False(t, replay)
				require.Nil(t, skipped)
				_, err = appservice.ResolveIMWorkspaceProject(ctx, db)
				require.ErrorIs(t, err, appservice.ErrWorkspaceNoProject)
			}
			ctx, err = preparer.PrepareIMSandboxContext(ctx, false)
			require.NoError(t, err)
			turn, err := manager.Begin(ctx, appservice.IMProjectTurnStart{TurnID: fmt.Sprintf("assistant-%d", round), Fence: imProjectFence})
			if user != "native" {
				require.NotContains(t, meta, "mapping_origin")
				require.NotContains(t, meta, "octo_workspace_projects_v1")
				if user == "legacy" {
					require.Equal(t, "1", meta["legacy_mapping_origin"])
				} else {
					require.NotContains(t, meta, "legacy_mapping_origin")
				}
				require.ErrorIs(t, err, appservice.ErrWorkspaceNoProject)
				_, _, err = appservice.EnsureIMWorkspaceProject(ctx, db, files, nil, admit)
				require.ErrorIs(t, err, appservice.ErrWorkspaceNoProject)
				_, err = appservice.ResolveIMWorkspaceProject(ctx, db)
				require.ErrorIs(t, err, appservice.ErrWorkspaceNoProject)
			} else {
				require.NotContains(t, meta, "legacy_mapping_origin")
				require.Equal(t, "v2_native", meta["mapping_origin"])
				require.NoError(t, err)
				_, changed, finishErr := turn.Finish(turn.Apply(ctx))
				require.NoError(t, finishErr)
				require.False(t, changed)
				_, bound, err := appservice.OpenIMWorkspaceProject(ctx, db, files, nil, admit)
				require.NoError(t, err)
				if round == 0 {
					project = bound.ProjectID
				}
				require.NotEmpty(t, project)
				require.Equal(t, project, bound.ProjectID)
				lost := appservice.NewIMProjectTurnManager(db, unsupported, nil, pinner, resolver, nil, policy, nil)
				_, err = lost.Begin(ctx, appservice.IMProjectTurnStart{TurnID: "lost", Fence: imProjectFence})
				require.ErrorIs(t, err, appservice.ErrWorkspaceUnavailable)
			}
		}
	}
}

func TestOctoIdentitySessionKeepsMappingAcrossMutableAuthorization(t *testing.T) {
	svc := newResolutionService(t)
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, svc.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		 VALUES('channel',7,'agent','octo',true,'websocket','user',?)`,
		[]byte(credentials),
	).Error)
	var generation string
	require.NoError(t, svc.db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	require.NotEmpty(t, generation)

	message := func(scope *ExecutionScope) *IncomingMessage {
		return &IncomingMessage{
			Platform: "octo", UserID: "employee", ChatID: "group____thread", ChatType: ChatTypeGroup,
			Extra:        map[string]string{"octo_group_id": "group", "octo_subarea_id": "thread", "octo_channel_id": "group____thread"},
			octoIdentity: []byte(credentials), octoIdentityGeneration: generation,
			executionScope: scope,
		}
	}
	firstScope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb-a"},
		AllowFileDelivery: true, AllowSandboxShell: true, Revision: "stable-membership",
	}
	first, err := svc.resolveSession(t.Context(), message(firstScope), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)

	// Open-library releases, selected KBs and capability switches are current
	// authorization inputs. They do not change who owns the native conversation.
	nextScope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb-a", "kb-b"},
		AllowFileDelivery: true, AllowSandboxShell: true, AllowSandboxSkills: true,
		AllowPublicWeb: true, OpenOriginals: "release-2",
		Revision: "stable-membership:open:release-2",
	}
	next, err := svc.resolveSession(t.Context(), message(nextScope), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, first.ID, next.ID)
	require.Equal(t, first.SessionID, next.SessionID)
	require.Equal(t, "group____thread", next.ChatID)
	require.Equal(t, "thread", next.ThreadID)
	threadOnly := message(nextScope)
	delete(threadOnly.Extra, "octo_subarea_id")
	threadOnly.ThreadID = "thread"
	fromThreadTrack, err := svc.resolveSession(t.Context(), threadOnly, 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, first.ID, fromThreadTrack.ID)
	require.Equal(t, first.SessionID, fromThreadTrack.SessionID)

	// A different bot generation is a different native identity and may not
	// inherit the earlier mapping or workspace generation.
	rotated := message(nextScope)
	rotated.octoIdentityGeneration = "rotated"
	other, err := svc.resolveSession(t.Context(), rotated, 7, "agent", "channel", string(SessionModeUser))
	require.Error(t, err)
	require.Nil(t, other)
}

func TestOctoStableIdentityCanonicalizesSubareaTracks(t *testing.T) {
	owner := octoOwnerIdentity{AccountID: "account", BotUID: "bot"}
	scope := &ExecutionScope{AccountID: "account", ScopeID: "scope"}
	base := func() *IncomingMessage {
		return &IncomingMessage{
			Platform: "octo", UserID: "employee", ChatID: "group____thread", ChatType: ChatTypeGroup,
			Extra: map[string]string{
				"octo_group_id": "group", "octo_subarea_id": "thread", "octo_channel_id": "group____thread",
			},
			octoIdentityGeneration: "v1", executionScope: scope,
		}
	}
	extraOnly, err := octoStableMappingIdentity(base(), 7, "agent", "channel", owner)
	require.NoError(t, err)
	legacy := octoStableSessionIdentity{
		Version: 1, TenantID: 7, ConnectionID: "channel", AgentID: "agent",
		AccountID: "account", BotUID: "bot", BotGeneration: "v1",
		UserID: "employee", ChatID: "group____thread", Conversation: "subchannel",
		ConversationID: "group", SubchannelID: "thread", ScopeID: "scope",
	}
	legacyRaw, err := json.Marshal(legacy)
	require.NoError(t, err)
	legacySum := sha256.Sum256(legacyRaw)
	require.Equal(t, hex.EncodeToString(legacySum[:]), extraOnly,
		"v2 mappings written before dual-track normalization keep their stable identity")
	threadOnlyMsg := base()
	delete(threadOnlyMsg.Extra, "octo_subarea_id")
	threadOnlyMsg.ThreadID = "thread"
	threadOnly, err := octoStableMappingIdentity(threadOnlyMsg, 7, "agent", "channel", owner)
	require.NoError(t, err)
	require.Equal(t, extraOnly, threadOnly)
	bothMsg := base()
	bothMsg.ThreadID = "thread"
	both, err := octoStableMappingIdentity(bothMsg, 7, "agent", "channel", owner)
	require.NoError(t, err)
	require.Equal(t, extraOnly, both)

	conflict := base()
	conflict.ThreadID = "sibling"
	_, err = octoStableMappingIdentity(conflict, 7, "agent", "channel", owner)
	require.ErrorIs(t, err, ErrScopeDenied)
	direct := &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatType: ChatTypeDirect,
		ThreadID: "thread", octoIdentityGeneration: "v1", executionScope: scope,
	}
	_, err = octoStableMappingIdentity(direct, 7, "agent", "channel", owner)
	require.ErrorIs(t, err, ErrScopeDenied)
}

func TestOctoIdentitySessionDoesNotReuseAcrossRealConversationChange(t *testing.T) {
	svc := newResolutionService(t)
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, svc.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		 VALUES('channel',7,'agent','octo',true,'websocket','user',?)`,
		[]byte(credentials),
	).Error)
	var generation string
	require.NoError(t, svc.db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb-a"},
		AllowFileDelivery: true, Revision: "stable-membership",
	}
	message := func(thread, chat string) *IncomingMessage {
		return &IncomingMessage{
			Platform: "octo", UserID: "employee", ChatID: chat, ChatType: ChatTypeGroup,
			Extra:        map[string]string{"octo_group_id": "group", "octo_subarea_id": thread, "octo_channel_id": chat},
			octoIdentity: []byte(credentials), octoIdentityGeneration: generation,
			executionScope: scope,
		}
	}
	first, err := svc.resolveSession(t.Context(), message("thread-a", "group____thread-a"), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	second, err := svc.resolveSession(t.Context(), message("thread-b", "group____thread-b"), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.NotEqual(t, first.ID, second.ID)
	require.NotEqual(t, first.SessionID, second.SessionID)
	firstAgain, err := svc.resolveSession(t.Context(), message("thread-a", "group____thread-a"), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	secondAgain, err := svc.resolveSession(t.Context(), message("thread-b", "group____thread-b"), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, first.ID, firstAgain.ID)
	require.Equal(t, first.SessionID, firstAgain.SessionID)
	require.Equal(t, second.ID, secondAgain.ID)
	require.Equal(t, second.SessionID, secondAgain.SessionID)
	main, err := svc.resolveSession(t.Context(), message("", "group"), 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.NotEqual(t, first.ID, main.ID)
	require.NotEqual(t, second.ID, main.ID)
	direct, err := svc.resolveSession(t.Context(), &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatType: ChatTypeDirect,
		octoIdentity: []byte(credentials), octoIdentityGeneration: generation, executionScope: scope,
	}, 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.NotEqual(t, direct.ID, main.ID)
	require.NotEqual(t, direct.SessionID, first.SessionID)
	require.NotEqual(t, direct.SessionID, second.SessionID)
	var live int64
	require.NoError(t, svc.db.Model(&ChannelSession{}).
		Where("id IN ?", []string{first.ID, second.ID, main.ID, direct.ID}).Count(&live).Error)
	require.Equal(t, int64(4), live)

	recoveredA, err := findOctoRecoveryMapping(svc.db, "channel", 7, "agent", "employee", "group____thread-a", "thread-a")
	require.NoError(t, err)
	recoveredB, err := findOctoRecoveryMapping(svc.db, "channel", 7, "agent", "employee", "group____thread-b", "thread-b")
	require.NoError(t, err)
	require.Equal(t, first.ID, recoveredA.ID)
	require.Equal(t, second.ID, recoveredB.ID)
	require.NotEqual(t, recoveredA.ID, recoveredB.ID)
	_, err = findOctoRecoveryMapping(svc.db, "channel", 7, "agent", "employee", "group____thread-a", "thread-b")
	require.ErrorIs(t, err, gorm.ErrRecordNotFound, "a sibling subarea must never be selected as recovery fallback")
}

func TestOctoRecoveryMappingAllowsOnlyEmptyThreadLegacyFallback(t *testing.T) {
	svc := newResolutionService(t)
	session := &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM}
	require.NoError(t, svc.db.Create(session).Error)
	legacy := ChannelSession{
		Platform: "octo", UserID: "employee", ChatID: "group____legacy",
		SessionID: session.ID, TenantID: 7, AgentID: "agent", IMChannelID: "channel",
	}
	require.NoError(t, svc.db.Create(&legacy).Error)
	got, err := findOctoRecoveryMapping(svc.db, "channel", 7, "agent", "employee", "group____legacy", "legacy")
	require.NoError(t, err)
	require.Equal(t, legacy.ID, got.ID)
	require.Equal(t, session.ID, got.SessionID)
}

func TestOctoIdentitySessionUpgradesMatchingLegacyMapping(t *testing.T) {
	svc := newResolutionService(t)
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, svc.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		 VALUES('channel',7,'agent','octo',true,'websocket','user',?)`,
		[]byte(credentials),
	).Error)
	var generation string
	require.NoError(t, svc.db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	session := &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM}
	require.NoError(t, svc.db.Create(session).Error)
	mapping := ChannelSession{
		Platform: "octo", UserID: "employee", SessionID: session.ID,
		TenantID: 7, AgentID: "agent", IMChannelID: "channel",
	}
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "dm:employee", KnowledgeBaseIDs: []string{"kb-a"},
		AllowFileDelivery: true, Revision: "legacy-membership",
	}
	mapping.Metadata = sessionScopeMetadata(scope)
	require.NoError(t, svc.db.Create(&mapping).Error)
	msg := &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatType: ChatTypeDirect,
		octoIdentity: []byte(credentials), octoIdentityGeneration: generation, executionScope: scope,
	}
	got, err := svc.resolveSession(t.Context(), msg, 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, mapping.ID, got.ID)
	require.Equal(t, session.ID, got.SessionID)
	var metadata map[string]any
	require.NoError(t, json.Unmarshal(got.Metadata, &metadata))
	require.Equal(t, "2", metadata["version"])
	require.NotEmpty(t, metadata["stable_identity"])
}

func TestOctoIdentitySessionUpgradesLegacyGroupMapping(t *testing.T) {
	svc := newResolutionService(t)
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, svc.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		 VALUES('channel',7,'agent','octo',true,'websocket','user',?)`,
		[]byte(credentials),
	).Error)
	var generation string
	require.NoError(t, svc.db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	session := &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM}
	require.NoError(t, svc.db.Create(session).Error)
	scope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope-id", KnowledgeBaseIDs: []string{"kb"},
		AllowFileDelivery: true, Revision: "legacy-group-scope",
	}
	mapping := ChannelSession{
		Platform: "octo", UserID: "employee", ChatID: "group____thread",
		SessionID: session.ID, TenantID: 7, AgentID: "agent", IMChannelID: "channel",
		Metadata: sessionScopeMetadata(scope),
	}
	require.NoError(t, svc.db.Create(&mapping).Error)
	msg := &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatID: "group____thread", ChatType: ChatTypeGroup,
		Extra: map[string]string{
			"octo_group_id": "group", "octo_subarea_id": "thread", "octo_channel_id": "group____thread",
		},
		octoIdentity: []byte(credentials), octoIdentityGeneration: generation, executionScope: scope,
	}
	got, err := svc.resolveSession(t.Context(), msg, 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, mapping.ID, got.ID)
	require.Equal(t, session.ID, got.SessionID)
	require.Equal(t, "thread", got.ThreadID)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(got.Metadata, &metadata))
	require.Equal(t, "2", metadata["version"])
	require.NotEmpty(t, metadata["stable_identity"])
}

func TestOctoIdentitySessionUpgradesLegacyMappingAcrossScopeChange(t *testing.T) {
	svc := newResolutionService(t)
	credentials := Credentials(`{"account_id":"account","bot_uid":"bot"}`)
	require.NoError(t, svc.db.Exec(
		`INSERT INTO im_channels(id,tenant_id,agent_id,platform,enabled,mode,session_mode,credentials)
		 VALUES('channel',7,'agent','octo',true,'websocket','user',?)`,
		[]byte(credentials),
	).Error)
	var generation string
	require.NoError(t, svc.db.Table("im_channels").Select("owner_identity_generation").
		Where("id = ?", "channel").Scan(&generation).Error)
	session := &types.Session{TenantID: 7, OwnerAuthSource: types.AuthSourceIM}
	require.NoError(t, svc.db.Create(session).Error)
	oldScope := &ExecutionScope{
		AccountID: "account", ScopeID: "dm:employee", KnowledgeBaseIDs: []string{"kb-old"},
		AllowFileDelivery: true, Revision: "legacy-membership",
	}
	currentScope := &ExecutionScope{
		AccountID: "account", ScopeID: "dm:employee", KnowledgeBaseIDs: []string{"kb-old", "kb-new"},
		AllowFileDelivery: true, AllowSandboxShell: true, OpenOriginals: "release-2", Revision: "legacy-membership:open:release-2",
	}
	mapping := ChannelSession{
		Platform: "octo", UserID: "employee", SessionID: session.ID,
		TenantID: 7, AgentID: "agent", IMChannelID: "channel",
	}
	mapping.Metadata = sessionScopeMetadata(oldScope)
	require.NoError(t, svc.db.Create(&mapping).Error)
	msg := &IncomingMessage{
		Platform: "octo", UserID: "employee", ChatType: ChatTypeDirect,
		octoIdentity: []byte(credentials), octoIdentityGeneration: generation, executionScope: currentScope,
	}
	got, err := svc.resolveSession(t.Context(), msg, 7, "agent", "channel", string(SessionModeUser))
	require.NoError(t, err)
	require.Equal(t, mapping.ID, got.ID, "a v1 mapping is upgraded in place after live native ownership is verified")
	require.Equal(t, session.ID, got.SessionID)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(got.Metadata, &metadata))
	require.Equal(t, "2", metadata["version"])
	require.Equal(t, scopeFingerprint(currentScope), metadata["execution_scope"])
	require.Equal(t, scopeFingerprint(oldScope), metadata["legacy_checkpoint_scope"])
}

func TestOctoSessionMetadataPreservesOutputsAcrossAuthorizationChange(t *testing.T) {
	stableIdentity := strings.Repeat("a", 64)
	mapping := &ChannelSession{ID: "mapping", SessionID: "session"}
	firstScope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb-a"},
		AllowFileDelivery: true, Revision: "v1",
	}
	secondScope := &ExecutionScope{
		AccountID: "account", ScopeID: "scope", KnowledgeBaseIDs: []string{"kb-a", "kb-new"},
		AllowFileDelivery: true, AllowSandboxShell: true, OpenOriginals: "release-2", Revision: "v1:open:release-2",
	}
	raw, err := json.Marshal(map[string]string{
		"execution_scope":         scopeFingerprint(firstScope),
		"octo_output_pointers_v1": `[{"Owner":"authorization-bound-old-owner","Input":"input-1","Message":"answer-1","Expires":9999999999}]`,
		"octo_recent_teams":       `[{"ID":"team-1","Owner":"authorization-bound-old-owner","InputID":"input-1","FinishedAt":9999999999}]`,
		"unrelated_plugin_data":   "preserve-me",
	})
	require.NoError(t, err)
	mapping.Metadata = raw
	_, legacyPointers, err := outputPointers(*mapping, stableIdentity, scopeFingerprint(firstScope))
	require.NoError(t, err, "an exact pre-upgrade authorization may still read its old pointers")
	require.Len(t, legacyPointers, 1)
	_, _, err = outputPointers(*mapping, stableIdentity, scopeFingerprint(secondScope))
	require.ErrorIs(t, err, ErrScopeDenied)

	first, ok := matchOctoSessionMetadata(mapping, stableIdentity, firstScope, false)
	require.True(t, ok)
	mapping.Metadata = first
	second, ok := matchOctoSessionMetadata(mapping, stableIdentity, secondScope, false)
	require.True(t, ok)
	mapping.Metadata = second

	var metadata map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(second, &metadata))
	require.JSONEq(t, `"preserve-me"`, string(metadata["unrelated_plugin_data"]))
	require.JSONEq(t, `"`+scopeFingerprint(secondScope)+`"`, string(metadata["execution_scope"]))
	_, hasLegacy := metadata["legacy_scope"]
	require.False(t, hasLegacy, "a changed authorization must drop the legacy-history allowance")
	_, pointers, err := outputPointers(*mapping, stableIdentity, "")
	require.NoError(t, err)
	_, _, err = outputPointers(*mapping, strings.Repeat("d", 64), "")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.Len(t, pointers, 1)
	require.Equal(t, octoStableOwnerDigest(stableIdentity, mapping.ID, mapping.SessionID), pointers[0].Owner)
	require.Equal(t, "input-1", pointers[0].Input)
	require.Equal(t, "answer-1", pointers[0].Message)
	var receipts []octoTeamReceipt
	require.NoError(t, json.Unmarshal([]byte(stringMetadata(metadata["octo_recent_teams"])), &receipts))
	require.Len(t, receipts, 1)
	require.Equal(t, octoStableOwnerDigest(stableIdentity, mapping.ID, mapping.SessionID), receipts[0].Owner)
	require.Equal(t, "team-1", receipts[0].ID)
}

func stringMetadata(raw json.RawMessage) string {
	var value string
	_ = json.Unmarshal(raw, &value)
	return value
}

func TestOctoStableOwnerIgnoresMutableAuthorizationAndAgentConfig(t *testing.T) {
	ownerIdentity := strings.Repeat("b", 64)
	first := &octoExecutionBinding{
		tenantID: 7, channelID: "channel", agentID: "agent", mappingID: "mapping", sessionID: "session",
		accountID: "account", scopeID: "scope", stableIdentity: ownerIdentity,
		scopeDigest: strings.Repeat("1", 64), agentDigest: [32]byte{1},
		msg: IncomingMessage{
			UserID: "employee", ChatType: ChatTypeGroup, ChatID: "group____thread",
			MessageID: "octo:bot:1", octoIdentityGeneration: "generation",
		},
	}
	next := *first
	next.scopeDigest = strings.Repeat("2", 64)
	next.agentDigest = [32]byte{2}
	require.Equal(t, first.ownerDigest(), next.ownerDigest())
	require.Equal(t, first.teamID(), next.teamID())
	require.True(t, first.ownerMatches(first.ownerDigest()))
	require.True(t, first.ownerMatches(first.legacyOwnerDigest()))

	foreign := *first
	foreign.msg.UserID = "another-employee"
	foreign.stableIdentity = strings.Repeat("c", 64)
	require.NotEqual(t, first.ownerDigest(), foreign.ownerDigest())
	require.False(t, first.ownerMatches(foreign.ownerDigest()))
}

func TestOctoConcurrentMetadataWritersPreserveBothFields(t *testing.T) {
	f := newResendFixture(t)
	req := f.admit(t, "owner", "group", "生成并发送报告文件", "")
	file := makeTestArtifact("report.pdf", f.data)
	file.CreatedAt = time.Now()
	msg := &types.Message{
		ID: "answer-concurrent", SessionID: req.session.ID, Role: "assistant",
		IsCompleted: true, CreatedAt: time.Now(), Artifacts: types.MessageArtifacts{file},
	}
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	outputErr := make(chan error, 1)
	go func() {
		defer wg.Done()
		<-start
		outputErr <- req.octoBinding.rememberOutputs(req.ctx, msg, msg.Artifacts, false)
	}()
	go func() {
		defer wg.Done()
		<-start
		req.octoBinding.rememberTeam(req.ctx, octoTeamReceipt{
			ID: "abcdef123456", Owner: req.octoBinding.ownerDigest(), InputID: req.msg.MessageID,
			Result: ProcessingCompleted, FinishedAt: time.Now().Unix(),
		}, DefaultOctoTeamPolicy())
	}()
	close(start)
	wg.Wait()
	require.NoError(t, <-outputErr)

	var row ChannelSession
	require.NoError(t, f.service.db.Where("id = ?", req.octoBinding.mappingID).First(&row).Error)
	var metadata map[string]string
	require.NoError(t, json.Unmarshal(row.Metadata, &metadata))
	require.Equal(t, req.octoBinding.stableOwnerIdentity(), metadata["stable_identity"])
	require.NotEmpty(t, metadata[outputPointersKey])
	require.NotEmpty(t, metadata[teamReceiptKey])
}
