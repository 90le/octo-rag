package im

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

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
