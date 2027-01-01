package octo

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/utils"
	"gorm.io/gorm"
)

// NewFactory reuses the workspace's encrypted Octo connection. IM credentials
// contain references (account_id, bot_uid), not a second copy of its Bot Token.
func NewFactory(db *gorm.DB, services ...*octobusiness.Service) im.AdapterFactory {
	return NewFactoryWithProductExecutor(db, nil, services...)
}

// NewFactoryWithProductExecutor gives admitted questions access to the shared
// scheduler. An unregistered adapter cannot claim a durable product member.
func NewFactoryWithProductExecutor(db *gorm.DB, executor *ProductBotExecutor, services ...*octobusiness.Service) im.AdapterFactory {
	return NewFactoryWithProductExecutorAndProject(db, executor, nil, services...)
}

// ProjectCapabilityFunc is evaluated on every native admission and recheck.
// It is server-owned and runs only after the adapter has verified the channel,
// connection and sender membership.
type ProjectCapabilityFunc func(context.Context, uint64, string, string, bool) bool

// NewFactoryWithProductExecutorAndProject adds server-issued controlled
// project capability to the Octo policy. Passing nil preserves the legacy
// behavior with AllowProject=false.
func NewFactoryWithProductExecutorAndProject(
	db *gorm.DB,
	executor *ProductBotExecutor,
	project ProjectCapabilityFunc,
	services ...*octobusiness.Service,
) im.AdapterFactory {
	return func(ctx context.Context, channel *im.IMChannel, handler func(context.Context, *im.IncomingMessage) error) (im.Adapter, context.CancelFunc, error) {
		if db == nil || channel.SessionMode == string(im.SessionModeThread) || im.ResolveMode(channel, "websocket") != "websocket" {
			return nil, nil, errors.New("Octo requires database, websocket and per-user sessions")
		}
		config, err := im.ParseCredentials(channel.Credentials)
		if err != nil {
			return nil, nil, err
		}
		account, uid := im.GetString(config, "account_id"), im.GetString(config, "bot_uid")
		if account == "" || uid == "" {
			return nil, nil, errors.New("Octo connection and Bot UID required")
		}
		var connection octointegration.Connection
		if err = db.WithContext(ctx).Where("tenant_id = ? AND account_id = ?", channel.TenantID, account).First(&connection).Error; err != nil {
			return nil, nil, errors.New("Octo connection not found in this workspace")
		}
		if !strings.HasPrefix(connection.Token, utils.EncPrefix) {
			return nil, nil, errors.New("Octo connection must be encrypted")
		}
		token, err := utils.DecryptStoredSecret(connection.Token)
		if err != nil {
			return nil, nil, errors.New("Octo connection cannot be decrypted")
		}
		adapter, err := NewAdapter(token, uid)
		if err != nil {
			return nil, nil, err
		}
		if len(services) > 0 {
			adapter.business = services[0]
		}
		reg, err := adapter.api.register(ctx)
		if err != nil {
			return nil, nil, err
		}
		if reg.UID != uid {
			return nil, nil, errors.New("Octo connection Bot UID mismatch")
		}
		// Registration is a receiver lifecycle operation, never a page read.
		// Persist its trusted result only for the credential we just verified.
		if err = octointegration.NewStore(db).RecordVerifiedIdentity(ctx, channel.TenantID, account, connection.Token, octointegration.ConnectionIdentity{BotUID: reg.UID, Name: reg.Name, OwnerUID: reg.OwnerUID}); err != nil {
			return nil, nil, err
		}
		adapter.policy = runtimePolicyWithProject(db, adapter, channel.ID, channel.TenantID, account, connection.Token, project)
		adapter.receiptPolicy = scopedRuntimePolicyWithProject(db, adapter, channel.ID, channel.TenantID, account, connection.Token, true, project)
		adapter.recoveryPolicy = loadRecoveryPolicy(db, channel.ID, channel.TenantID)
		adapter.db, adapter.channelID, adapter.tenantID = db, channel.ID, channel.TenantID
		adapter.verifiedOwner = reg.OwnerUID
		adapter.productExecutor = executor
		runCtx, cancel := context.WithCancel(context.Background())
		inboundCtx, cancelInbound := context.WithCancel(runCtx)
		adapter.setStopInbound(cancelInbound)
		runDone := make(chan struct{})
		stopFn := func() {
			cancelInbound()
			cancel()
			select {
			case <-runDone:
			case <-time.After(3 * time.Second):
			}
		}
		routedHandler := adapter.confirmationHandler(handler)
		go func() {
			defer func() {
				// Give already-persisted in-flight handlers a bounded drain window on
				// channel stop so rapid reload does not race recoverInbox into a second
				// concurrent execution while an old turn unwinds.
				adapter.waitAsyncDispatch(1500 * time.Millisecond)
				close(runDone)
			}()
			select {
			case <-inboundCtx.Done():
				return
			case <-time.After(time.Second):
			}
			adapter.startAsyncInboxRecovery(runCtx, routedHandler)
			go adapter.publishCommandMenu(inboundCtx)
			go adapter.runConfirmationEvents(inboundCtx, routedHandler)
			go adapter.runConfirmationCardReconciliation(inboundCtx)
			go func() {
				adapter.recoverProgressCards(inboundCtx)
				ticker := time.NewTicker(5 * time.Minute)
				defer ticker.Stop()
				for {
					select {
					case <-inboundCtx.Done():
						return
					case <-ticker.C:
						adapter.recoverProgressCards(inboundCtx)
					}
				}
			}()
			go adapter.retryDeliveries(runCtx)
			go adapter.runGroupQuestionSync(inboundCtx, account, routedHandler)
			err := adapter.Run(inboundCtx, func(connCtx context.Context, msg *im.IncomingMessage) error {
				// Use connCtx for bounded auth + durable inbox persistence so a dead
				// or closing socket cancels stalled intake immediately, while already
				// persisted turns run under runCtx across transient WS reconnects.
				err := adapter.acceptDurableAsync(connCtx, runCtx, msg, routedHandler)
				if errors.Is(err, im.ErrScopeDenied) {
					adapter.recordInboundDrop(connCtx, "scope_denied", msg.ChatType)
					return nil
				} // intentional silent rejection
				return err
			})
			if err != nil && inboundCtx.Err() == nil && runCtx.Err() == nil {
				logger.Errorf(context.Background(), "[IM] Octo channel %s stopped: %v", channel.ID, err)
			}
		}()
		return adapter, stopFn, nil
	}
}

func loadRecoveryPolicy(db *gorm.DB, channelID string, tenant uint64) func(context.Context) im.OctoRecoveryPolicy {
	return func(ctx context.Context) im.OctoRecoveryPolicy {
		if db == nil || channelID == "" || tenant == 0 {
			return im.DefaultOctoRecoveryPolicy()
		}
		var channel im.IMChannel
		if err := db.WithContext(ctx).Select("credentials").
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenant).
			First(&channel).Error; err != nil {
			return im.DefaultOctoRecoveryPolicy()
		}
		cfg, err := im.ParseCredentials(channel.Credentials)
		if err != nil {
			return im.DefaultOctoRecoveryPolicy()
		}
		policy, err := im.ReadOctoRecoveryPolicy(cfg)
		if err != nil {
			return im.DefaultOctoRecoveryPolicy()
		}
		return policy
	}
}

func runtimePolicy(db *gorm.DB, a *Adapter, channelID string, tenant uint64, account, ciphertext string) func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
	return scopedRuntimePolicy(db, a, channelID, tenant, account, ciphertext, false)
}

func runtimePolicyWithProject(db *gorm.DB, a *Adapter, channelID string, tenant uint64, account, ciphertext string, project ProjectCapabilityFunc) func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
	return scopedRuntimePolicyWithProject(db, a, channelID, tenant, account, ciphertext, false, project)
}

// allowEmptyKnowledge is only used after proof of a completed deletion, never for Agent admission.
func scopedRuntimePolicy(db *gorm.DB, a *Adapter, channelID string, tenant uint64, account, ciphertext string, allowEmptyKnowledge bool) func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
	return scopedRuntimePolicyWithProject(db, a, channelID, tenant, account, ciphertext, allowEmptyKnowledge, nil)
}

func scopedRuntimePolicyWithProject(db *gorm.DB, a *Adapter, channelID string, tenant uint64, account, ciphertext string, allowEmptyKnowledge bool, project ProjectCapabilityFunc) func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error) {
	return func(ctx context.Context, supplied *im.IMChannel, msg *im.IncomingMessage) (*im.ExecutionScope, error) {
		if msg == nil || msg.Platform != Platform {
			return nil, im.ErrScopeDenied
		}
		var channel im.IMChannel
		recheck := im.IsLiveOctoRecheck(ctx, supplied)
		if recheck {
			if supplied.ID != channelID || supplied.TenantID != tenant || !supplied.Enabled {
				return nil, im.ErrScopeDenied
			}
			channel = *supplied
		} else if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ? AND enabled = ?", channelID, tenant, true).First(&channel).Error; err != nil {
			return nil, policyLookupError(err)
		}
		config, err := im.ParseCredentials(channel.Credentials)
		if err != nil || im.GetString(config, "account_id") != account || im.GetString(config, "bot_uid") != a.uid {
			return nil, im.ErrScopeDenied
		}
		// Invalid settings disable collaboration only. Refresh them from the
		// same tenant-scoped row used for this admission or deferred delivery.
		team, _ := im.ReadOctoTeamPolicy(config)
		maxAttachMB, err := im.ReadOctoMaxAttachmentMB(config)
		if err != nil {
			maxAttachMB = types.DefaultIMAttachmentMB
		}
		maxAttachBytes := int64(maxAttachMB) << 20
		var connection octointegration.Connection
		if err := db.WithContext(ctx).Where("tenant_id = ? AND account_id = ?", tenant, account).First(&connection).Error; err != nil {
			return nil, policyLookupError(err)
		}
		if connection.Token != ciphertext {
			return nil, im.ErrScopeDenied
		}
		if msg.ChatType == im.ChatTypeDirect {
			p, err := im.ReadOctoPrivatePolicy(&channel, config)
			if err != nil {
				return nil, im.ErrScopeDenied
			}
			// Verify the native audience before looking up public query grants.
			// At turn admission, probe remote friend membership with backoff.
			// Mid-turn rechecks validate only local DB policy (disabled, blocked,
			// owner-only, allowlist) without repeating remote HTTP calls.
			var probeErr error
			var decision string
			if recheck {
				decision = p.AudienceDecision(msg.UserID, connection.VerifiedOwnerUID(a.uid), func() (bool, error) {
					return true, nil
				})
			} else {
				retryErr := im.RetryOctoMembership(ctx, func(attempt context.Context) error {
					probeErr = nil
					decision = p.AudienceDecision(msg.UserID, connection.VerifiedOwnerUID(a.uid), func() (bool, error) {
						friend, err := a.checkDMFriend(attempt, msg.UserID)
						probeErr = err
						return friend, err
					})
					if decision != "allowed" && errors.Is(probeErr, octointegration.ErrDMFriendUnavailable) {
						return im.ErrOctoMembershipUnavailable
					}
					return nil
				})
				if retryErr != nil {
					if errors.Is(retryErr, im.ErrOctoMembershipUnavailable) {
						logger.Warnf(ctx, "[IM] Octo DM membership check failed sub_reason=remote_membership_unavailable: %v", probeErr)
						return nil, im.ErrOctoMembershipUnavailable
					}
					return nil, policyLookupError(retryErr)
				}
			}
			if decision != "allowed" {
				if errors.Is(probeErr, octointegration.ErrDMFriendUnavailable) {
					logger.Warnf(ctx, "[IM] Octo DM membership check failed sub_reason=remote_membership_unavailable: %v", probeErr)
					return nil, im.ErrOctoMembershipUnavailable
				}
				return nil, policyLookupError(probeErr)
			}
			resolved, err := types.ResolveIMEffectiveScopeFromDB(ctx, db, tenant, types.IMEffectiveScopeInput{BoundQueryIDs: p.KnowledgeIDs})
			if err != nil {
				return nil, policyLookupError(err)
			}
			ids := resolved.QueryKnowledgeBaseIDs
			if len(ids) == 0 {
				return nil, im.ErrScopeDenied
			}
			var count int64
			if err := db.WithContext(ctx).Table("knowledge_bases").Where("tenant_id = ? AND id IN ? AND deleted_at IS NULL", tenant, ids).Count(&count).Error; err != nil {
				return nil, policyLookupError(err)
			}
			if count != int64(len(ids)) {
				return nil, im.ErrScopeDenied
			}
			result := &im.ExecutionScope{
				TeamPolicy: &team, MaxAttachmentBytes: maxAttachBytes,
				AccountID: account, ScopeID: "dm:" + msg.UserID, ScopeName: "私聊",
				AllowGeneratedFiles:     p.Tools.Legacy,
				AllowFileDelivery:       p.Tools.Files,
				AllowSandboxShell:       p.Tools.Shell,
				AllowSandboxSkills:      p.Tools.Skills,
				AllowVoiceTranscription: im.GetExplicitBool(config, "allow_voice_transcription"),
				Revision:                fmt.Sprint(channel.ID, channel.AgentID, connection.UpdatedAt),
			}
			if project != nil && result.AllowFileDelivery {
				result.AllowProject = project(ctx, channel.TenantID, channel.ID, channel.AgentID, result.AllowFileDelivery)
			}
			applyResolvedScope(result, resolved, config, true)
			result.ManageKnowledgeBaseIDs = nil // Match the canonical scope fingerprint for DMs.
			if !recheck {
				result.SenderName = a.profileDisplayName(ctx, msg.UserID)
			}
			return result, nil
		}
		kind := byte(2)
		if msg.Extra["octo_subarea_id"] != "" {
			kind = 5
		}
		scope, err := wire.ParseScope(msg.Extra["octo_channel_id"], kind)
		if err != nil {
			return nil, im.ErrScopeDenied
		}
		if msg.ChatID != scope.Channel || msg.Extra["octo_group_id"] != scope.Group || msg.Extra["octo_subarea_id"] != scope.Subarea {
			return nil, im.ErrScopeDenied
		}
		var stored octointegration.Scope
		if err := db.WithContext(ctx).Where("tenant_id = ? AND account_id = ? AND group_id = ? AND subarea_id = ?", tenant, account, scope.Group, scope.Subarea).First(&stored).Error; err != nil {
			return nil, policyLookupError(err)
		}
		if stored.VerifiedAt == nil || stored.NameSource != "octo" || stored.SyncStatus != "verified" ||
			!stored.MemberQuestionsEnabled {
			return nil, im.ErrScopeDenied
		}
		var members []groupMember
		var audience []groupMember
		canManage := false
		senderName := ""
		if recheck {
			// Mid-turn rechecks validate only fast local DB state (channel,
			// connection, scope, KB bindings, agent). Remote Octo membership
			// HTTP APIs are verified at turn admission, not polled mid-turn.
			if admitted := im.AdmittedOctoScope(ctx); admitted != nil {
				canManage = admitted.CanManageScope
				senderName = admitted.SenderName
			}
		} else {
			path := "/v1/bot/groups/" + scope.Group
			if err := im.RetryOctoMembership(ctx, func(attempt context.Context) error {
				members = nil
				if reqErr := a.api.request(attempt, http.MethodGet, path+"/members", nil, &members); reqErr != nil {
					return membershipFailure(reqErr, false)
				}
				return nil
			}); err != nil {
				if errors.Is(err, im.ErrOctoMembershipUnavailable) {
					logger.Warnf(ctx, "[IM] Octo group membership check failed sub_reason=remote_membership_unavailable")
				}
				return nil, err
			}
			admitted := false
			for _, member := range members {
				if member.UID != msg.UserID {
					continue
				}
				senderName = safeDisplayName(member.Name)
				switch {
				case string(member.Robot) == "0" || string(member.Robot) == "false":
					admitted = true
					canManage = string(member.Role) == "1" || string(member.Role) == "2"
				case flag(member.Robot) && configuredUID(config, "allowed_bot_uids", member.UID):
					admitted = true
					canManage = flag(member.BotAdmin) || configuredUID(config, "management_bot_uids", member.UID)
				}
				break
			}
			if !admitted {
				logger.Warnf(ctx, "[IM] Octo group membership denied sub_reason=real_scope_revoked")
				return nil, im.ErrScopeDenied
			}
			audience = members
			if scope.Subarea != "" {
				var childMembers []groupMember
				if err := im.RetryOctoMembership(ctx, func(attempt context.Context) error {
					childMembers = nil
					if reqErr := a.api.request(attempt, http.MethodGet, path+"/threads/"+scope.Subarea+"/members", nil, &childMembers); reqErr != nil {
						return membershipFailure(reqErr, false)
					}
					return nil
				}); err != nil {
					if errors.Is(err, im.ErrOctoMembershipUnavailable) {
						logger.Warnf(ctx, "[IM] Octo subarea membership check failed sub_reason=remote_membership_unavailable")
					}
					return nil, err
				}
				found := false
				audience = childMembers
				for _, member := range childMembers {
					if member.UID == msg.UserID {
						found = true
					}
				}
				if !found {
					logger.Warnf(ctx, "[IM] Octo subarea membership denied sub_reason=real_scope_revoked")
					return nil, im.ErrScopeDenied
				}
			}
		}
		managed := []string{}
		if canManage {
			managed, err = octointegration.NewStore(db).ManagedKnowledgeBases(ctx, tenant, stored.ID)
			if err != nil {
				return nil, policyLookupError(err)
			}
		}
		bindings, err := octointegration.NewStore(db).Effective(ctx, tenant, stored.ID)
		if err != nil {
			return nil, policyLookupError(err)
		}
		bound := make([]string, 0, len(bindings))
		for _, binding := range bindings {
			bound = append(bound, binding.KnowledgeBaseID)
		}
		resolved, err := types.ResolveIMEffectiveScopeFromDB(ctx, db, tenant, types.IMEffectiveScopeInput{BoundQueryIDs: bound, ManageIDs: managed})
		if err != nil {
			return nil, policyLookupError(err)
		}
		if len(resolved.QueryKnowledgeBaseIDs) == 0 && len(resolved.ManageKnowledgeBaseIDs) == 0 && !allowEmptyKnowledge {
			return nil, im.ErrScopeDenied
		}
		// Names and metadata refresh timestamps are not permission changes.
		// KB IDs participate in the native scope fingerprint separately.
		out := &im.ExecutionScope{
			TeamPolicy: &team, MaxAttachmentBytes: maxAttachBytes,
			AccountID: account, ScopeID: stored.ID, ScopeName: stored.DisplayName,
			CanManageScope: canManage, AllowKnowledgeCreation: canManage && stored.AllowKnowledgeCreation,
			AllowPublicWeb: stored.AllowPublicWeb, AllowGeneratedFiles: im.GetBool(config, "allow_generated_files"),
			AllowFileDelivery: im.GetExplicitBool(config, "allow_file_delivery"),
			AllowSandboxShell: im.GetExplicitBool(
				config,
				"allow_sandbox_shell",
			), AllowSandboxSkills: im.GetExplicitBool(config, "allow_sandbox_skills"),
			AllowVoiceTranscription: im.GetExplicitBool(config, "allow_voice_transcription"),
			Revision:                fmt.Sprint(channel.ID, channel.AgentID, connection.UpdatedAt, stored.ID), SenderName: senderName,
		}
		if project != nil && out.AllowFileDelivery {
			out.AllowProject = project(ctx, channel.TenantID, channel.ID, channel.AgentID, out.AllowFileDelivery)
		}
		applyResolvedScope(out, resolved, config, false)
		if len(out.OriginalKnowledgeBaseIDs) > 0 {
			if recheck {
				if admitted := im.AdmittedOctoScope(ctx); admitted != nil {
					out.OriginalAudience = append([]string(nil), admitted.OriginalAudience...)
				}
			} else {
				out.OriginalAudience = originalAudience(a.uid, members, audience, scope.Subarea != "")
			}
		}
		if canManage {
			out.CompletedUnbindKB = completedUnbindKB(ctx, db, tenant, channel.ID, msg, out)
		}
		out.ReadIssueScopeIDs = []string{stored.ID}
		if stored.SubareaID == "" && stored.AggregateChildIssues {
			if err := appendChildIssueScopes(ctx, db, tenant, account, &stored, out); err != nil {
				return nil, policyLookupError(err)
			}
		}
		return out, nil
	}
}

func policyLookupError(err error) error {
	if err == nil {
		return im.ErrScopeDenied
	}
	if errors.Is(err, im.ErrOctoMembershipUnavailable) ||
		errors.Is(err, context.DeadlineExceeded) ||
		errors.Is(err, context.Canceled) {
		return err
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) {
		return err
	}
	return im.ErrScopeDenied
}

func membershipFailure(err error, _ bool) error {
	var status *apiStatusError
	if errors.Is(err, errAPIUnavailable) ||
		(errors.As(err, &status) && status.Status >= 500 && status.Status < 600) {
		return im.ErrOctoMembershipUnavailable
	}
	return im.ErrScopeDenied
}

// Aggregate only read bindings. Exact maintenance grants never flow into
// this projection. Keep children without live bindings in the scope list.
func appendChildIssueScopes(ctx context.Context, db *gorm.DB, tenant uint64, account string, parent *octointegration.Scope, out *im.ExecutionScope) error {
	var rows []struct {
		ScopeID         string
		KnowledgeBaseID sql.NullString
	}
	err := db.WithContext(ctx).Table("octo_scopes AS c").
		Select("DISTINCT c.id AS scope_id, k.id AS knowledge_base_id").
		Joins("LEFT JOIN octo_scope_bindings AS b ON b.tenant_id = c.tenant_id AND (b.scope_id = c.id OR (c.inherit_parent = TRUE AND b.scope_id = ?))", parent.ID).
		Joins("LEFT JOIN knowledge_bases AS k ON k.tenant_id = b.tenant_id AND k.id = b.knowledge_base_id AND k.deleted_at IS NULL").
		Where("c.tenant_id = ? AND c.account_id = ? AND c.group_id = ? AND c.subarea_id <> ''", tenant, account, parent.GroupID).
		Order("c.id, k.id").Scan(&rows).Error
	if err != nil {
		return err
	}
	for i, row := range rows {
		if i == 0 || rows[i-1].ScopeID != row.ScopeID {
			out.ReadIssueScopeIDs = append(out.ReadIssueScopeIDs, row.ScopeID)
		}
		if row.KnowledgeBaseID.Valid {
			out.ReadIssueKnowledgeBaseIDs = append(out.ReadIssueKnowledgeBaseIDs, row.KnowledgeBaseID.String)
		}
	}
	return nil
}

func (a *Adapter) checkDMFriend(ctx context.Context, uid string) (bool, error) {
	cache, fresh, boundaryID := turnAuthCacheFromContextWithBoundary(ctx)
	if cache == nil {
		return octointegration.CheckDMFriendForRevalidation(ctx, a.api.token, uid, a.api.http)
	}
	botKey := a.api.cacheIdentity()
	if !fresh && boundaryID == 0 {
		if allowed, ok := cache.getDMFriend(botKey, uid); ok {
			return allowed, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		res, err, _ := cache.sf.Do("dm_friend:"+dmFriendCacheKey(botKey, uid), func() (any, error) {
			if allowed, ok := cache.getDMFriend(botKey, uid); ok {
				return allowed, nil
			}
			friend, probeErr := octointegration.CheckDMFriendForRevalidation(ctx, a.api.token, uid, a.api.http)
			if probeErr != nil || !friend {
				cache.evictDMFriend(botKey, uid)
				return friend, probeErr
			}
			cache.setDMFriend(botKey, uid, true, 0)
			return true, nil
		})
		if err != nil {
			return false, err
		}
		return res.(bool), nil
	}
	if !fresh && boundaryID != 0 {
		if allowed, ok := cache.getDMFriendForBoundary(botKey, uid, boundaryID); ok {
			return allowed, nil
		}
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		sfKey := fmt.Sprintf("dm_friend_b:%d:%s", boundaryID, dmFriendCacheKey(botKey, uid))
		res, err, _ := cache.sf.Do(sfKey, func() (any, error) {
			if allowed, ok := cache.getDMFriendForBoundary(botKey, uid, boundaryID); ok {
				return allowed, nil
			}
			friend, probeErr := octointegration.CheckDMFriendForRevalidation(ctx, a.api.token, uid, a.api.http)
			if probeErr != nil || !friend {
				cache.evictDMFriend(botKey, uid)
				return friend, probeErr
			}
			cache.setDMFriend(botKey, uid, true, boundaryID)
			return true, nil
		})
		if err != nil {
			return false, err
		}
		return res.(bool), nil
	}
	friend, err := octointegration.CheckDMFriendForRevalidation(ctx, a.api.token, uid, a.api.http)
	if err != nil || !friend {
		cache.evictDMFriend(botKey, uid)
		return friend, err
	}
	cache.setDMFriend(botKey, uid, true, boundaryID)
	return true, nil
}

func (a *Adapter) profileDisplayName(ctx context.Context, uid string) string {
	if name, ok := a.getCachedProfile(uid); ok {
		return name
	}
	var profile struct {
		UID  string `json:"uid"`
		Name string `json:"name"`
	}
	path := "/v1/bot/user/info?uid=" + url.QueryEscape(uid)
	if a.api.request(ctx, http.MethodGet, path, nil, &profile) != nil || profile.UID != uid {
		return ""
	}
	name := safeDisplayName(profile.Name)
	a.setCachedProfile(uid, name)
	return name
}

func flag(value json.RawMessage) bool { return string(value) == "1" || string(value) == "true" }
func safeDisplayName(name string) string {
	name = strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(name))
	runes := []rune(name)
	if len(runes) > 128 {
		return string(runes[:128])
	}
	return name
}

func configuredUID(config map[string]interface{}, key, uid string) bool {
	values, ok := config[key].([]interface{})
	if !ok {
		return false
	}
	for _, value := range values {
		if s, ok := value.(string); ok && s == uid {
			return true
		}
	}
	return false
}
