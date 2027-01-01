package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

// WorkspaceAdmission checks the current lease, reservations, permitted input
// set and isolation on the owner's backend. It can only restrict server rights.
// For writes it must reject any unowned staging object and inherited source loss.
type WorkspaceAdmission func(context.Context, *gorm.DB, WorkspaceScope, string, *WorkspaceManifest) (WorkspacePolicyInput, error)

type workspaceAccess struct {
	shares access.SharedAgentFileLookup
	admit  WorkspaceAdmission
}

// webTurnIdentity is captured from the resolved server-side agent and
// sandbox. The session's last request is persisted asynchronously.
type webTurnIdentity struct {
	SessionID, AgentID string
	Pin                SandboxPin
}
type webTurnKey struct{}

func withWebWorkspaceTurn(ctx context.Context, turn webTurnIdentity) context.Context {
	// The synchronous delegation capture also consumes the original private key.
	ctx = context.WithValue(ctx, webTurnKey{}, turn)
	return types.WithWebWorkspaceTurn(ctx, types.WebWorkspaceTurn{SessionID: turn.SessionID, AgentID: turn.AgentID, ConfigID: turn.Pin.ConfigID, ConfigTenantID: turn.Pin.TenantID})
}

func webWorkspaceTurnFromContext(ctx context.Context) (webTurnIdentity, bool) {
	turn, ok := types.WebWorkspaceTurnFromContext(ctx)
	return webTurnIdentity{SessionID: turn.SessionID, AgentID: turn.AgentID, Pin: SandboxPin{ConfigID: turn.ConfigID, TenantID: turn.ConfigTenantID}}, ok
}

func webOwner(ctx context.Context) uint64 {
	owner, _ := types.SandboxTenantIDFromContext(ctx)
	if owner == 0 {
		owner, _ = types.SessionTenantIDFromContext(ctx)
	}
	return owner
}

func webOwnerContext(ctx context.Context) context.Context {
	if p, ok := types.PrincipalFromContext(ctx); !ok || p.Type != types.PrincipalWebUser || types.IsIMSandboxTurn(ctx) {
		return ctx
	}
	owner := webOwner(ctx)
	return context.WithValue(types.WithSandboxTenantID(ctx, owner), types.SessionTenantIDContextKey, owner)
}

type workspaceActor struct {
	scope                       WorkspaceScope
	pin                         SandboxPin
	agent                       *types.CustomAgent
	writable, delivery, project bool
}

// OpenWorkspaceProject is the service entry for channel adapters. projectID
// must already be server-resolved. IM adapters must use OpenIMWorkspaceProject
// so a caller cannot submit an arbitrary project ID.
func OpenWorkspaceProject(ctx context.Context, db *gorm.DB, files interfaces.FileService, projectID string,
	shares access.SharedAgentFileLookup, admit WorkspaceAdmission,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if db == nil || files == nil || admit == nil || !workspaceID(projectID) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	ctx = webOwnerContext(ctx)
	a := workspaceAccess{shares: shares, admit: admit}
	actor, err := a.actor(ctx, db.WithContext(ctx), projectID)
	if err != nil || actor.scope.Channel == "im" {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return a.openActor(ctx, db, files, projectID, actor)
}

func (a workspaceAccess) openActor(ctx context.Context, db *gorm.DB, files interfaces.FileService,
	projectID string, actor workspaceActor,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if db == nil || files == nil || a.admit == nil || !workspaceID(projectID) || actor.scope.ProjectID != projectID {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	authorize := func(call context.Context, tx *gorm.DB, scope WorkspaceScope, action string, m *WorkspaceManifest) (WorkspaceDecision, error) {
		if scope != actor.scope {
			return WorkspaceDecision{}, ErrWorkspaceUnavailable
		}
		return a.check(call, tx, scope, action, m)
	}
	store := newWorkspaceManifestStore(db, files, authorize)
	store.audit = true
	if _, err := store.permit(ctx, db.WithContext(ctx), actor.scope, "read", nil); err != nil {
		store.recordAccess(ctx, actor.scope, "open", err)
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return store, actor.scope, nil
}

// A missing grant is definitive. A failed lookup denies access too, but
// must not authorize destroying the only copy of unsaved terminal work.
var errWorkspaceActorDenied = fmt.Errorf("%w: actor no longer authorized", ErrWorkspaceUnavailable)

func workspaceActorLookupError(err error) error {
	if errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, ErrAgentSharePermission) || errors.Is(err, ErrAgentShareNotFound) {
		return errWorkspaceActorDenied
	}
	return ErrWorkspaceUnavailable
}

func (a workspaceAccess) actor(ctx context.Context, tx *gorm.DB, project string) (workspaceActor, error) {
	var none workspaceActor
	p, ok := ctx.Value(types.PrincipalContextKey).(types.Principal)
	sessionID, _ := types.SessionIDFromContext(ctx)
	owner, _ := types.SessionTenantIDFromContext(ctx)
	if p.Type == types.PrincipalWebUser {
		owner = webOwner(ctx)
	}
	_, api := types.TenantAPIKeyScopeFromContext(ctx)
	delegated := collaboration.FromContext(ctx)
	if !ok || !p.Valid() || p.ActingVia != "" || api || owner == 0 || !workspaceID(sessionID) ||
		(delegated != nil && (delegated.Child != nil || delegated.Closing)) || agentSandboxBlocked(ctx) || ctx.Err() != nil {
		return none, ErrWorkspaceUnavailable
	}
	var session types.Session
	if err := tx.Where("id = ? AND tenant_id = ?", sessionID, owner).Take(&session).Error; err != nil {
		return none, workspaceActorLookupError(err)
	}
	if session.Kind == types.SessionKindAgentDelegated || session.CreatedAt.IsZero() {
		return none, errWorkspaceActorDenied
	}
	pin := SandboxPin{ConfigID: session.SandboxConfigID, TenantID: session.SandboxConfigOwner()}
	scope := WorkspaceScope{TenantID: owner, SessionID: sessionID, ProjectID: project}
	var membership any
	var writable, delivery, projectCapability bool
	var agent *types.CustomAgent
	turn, bound := webWorkspaceTurnFromContext(ctx)
	switch p.Type {
	case types.PrincipalWebUser:
		caller := types.CallerFromContext(ctx)
		user, _ := types.UserIDFromContext(ctx)
		if types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceWeb || caller.TenantID != owner ||
			user != p.ID || caller.UserID != user || session.UserID != user || session.OwnerAuthSource != types.AuthSourceWeb ||
			!types.SessionAllowsWebSandbox(&session) {
			return none, errWorkspaceActorDenied
		}
		allowed, err := NewSessionSandboxPinner(tx).webSandboxAllowed(ctx, sessionID)
		if err != nil {
			return none, workspaceActorLookupError(err)
		}
		if !allowed {
			return none, errWorkspaceActorDenied
		}
		member, err := repository.NewTenantMemberRepository(tx).Get(ctx, user, owner)
		if err != nil {
			return none, workspaceActorLookupError(err)
		}
		if member == nil || member.Status != types.TenantMemberStatusActive || !member.Role.IsValid() {
			return none, errWorkspaceActorDenied
		}
		membership = []any{member.ID, member.JoinedAt.UTC()}
		writable = caller.Role.HasPermission(types.TenantRoleContributor) && member.Role.HasPermission(types.TenantRoleContributor)
		scope.Channel, scope.Subject = "web", user
		if bound {
			if turn.SessionID != sessionID || !workspaceID(turn.AgentID) || turn.Pin.TenantID == 0 || !hasNamedSandboxConfig(turn.Pin.ConfigID) ||
				(!pin.IsZero() && pin != turn.Pin) {
				return none, errWorkspaceActorDenied
			}
			scope.AgentID, pin = turn.AgentID, turn.Pin
		} else {
			if session.LastRequestState == nil || !session.LastRequestState.AgentEnabled || !hasNamedSandboxConfig(pin.ConfigID) {
				return none, errWorkspaceActorDenied
			}
			scope.AgentID = session.LastRequestState.AgentID
		}
		if pin.TenantID != owner {
			if a.shares == nil {
				return none, ErrWorkspaceUnavailable
			}
			role := member.Role
			if caller.Role.Level() < role.Level() {
				role = caller.Role
			}
			agent, err = a.shares.GetSharedAgentForTenant(ctx, owner, role, scope.AgentID, pin.TenantID)
			if err != nil {
				return none, workspaceActorLookupError(err)
			}
			if agent == nil {
				return none, errWorkspaceActorDenied
			}
		}
	case types.PrincipalIMUser:
		if !hasNamedSandboxConfig(pin.ConfigID) {
			return none, ErrWorkspaceUnavailable
		}
		native, ok := types.IMWorkspaceIdentityFromContext(ctx)
		if !ok || types.PrincipalAuthSourceFromContext(ctx) != types.AuthSourceIM || strings.TrimSpace(native.Revision) == "" || session.OwnerAuthSource != types.AuthSourceIM || (!native.Delivery && !native.Project) || native.SessionID != sessionID ||
			!workspaceID(native.MappingID) || native.TenantID != owner || pin.TenantID != owner ||
			p.ID != fmt.Sprintf("%d:%s:octo:%s", owner, native.ConnectionID, native.Subject) {
			return none, ErrWorkspaceUnavailable
		}
		grant, err := ValidateIMSandboxPin(ctx, NewSessionSandboxPinner(tx), sessionID, false)
		if err != nil || grant.ConfigID != pin.ConfigID || grant.AgentID != native.AgentID ||
			(!grant.AllowSkills && !grant.AllowShell && !grant.AllowProject) {
			return none, ErrWorkspaceUnavailable
		}
		scope.Channel, scope.Subject, scope.AgentID = "im", native.Subject, native.AgentID
		scope.ConnectionID, scope.BotID, scope.BotGeneration = native.ConnectionID, native.AccountID, native.BotGeneration
		scope.ConversationID, scope.ConversationKind, scope.SubchannelID = native.ConversationID, native.ConversationKind, native.SubchannelID
		stableIdentity := native.StableIdentity
		if stableIdentity == "" {
			stableIdentity = native.Revision
		}
		membership = []any{native.MappingID, native.ScopeID, stableIdentity}
		writable, delivery, projectCapability = true, native.Delivery, native.Project && grant.AllowProject
	default:
		return none, ErrWorkspaceUnavailable
	}
	if agent == nil {
		agent = &types.CustomAgent{}
		if err := tx.Where("tenant_id = ? AND id = ?", pin.TenantID, scope.AgentID).Take(agent).Error; err != nil {
			return none, workspaceActorLookupError(err)
		}
	}
	if agent.ID != scope.AgentID || agent.TenantID != pin.TenantID || !agent.Config.EntryEnabled() ||
		agent.Config.AgentMode != "smart-reasoning" {
		return none, errWorkspaceActorDenied
	}
	if agent.Config.SandboxConfigID != pin.ConfigID {
		if scope.Channel == "im" {
			grant, _ := types.IMSandboxGrantFromContext(ctx)
			if !grant.ManagedSelected {
				return none, ErrWorkspaceUnavailable
			}
		} else if agent.Config.ManagedSandbox == nil || !slices.Contains(agent.Config.ManagedSandbox.CandidateIDs, pin.ConfigID) {
			return none, errWorkspaceActorDenied
		}
	}
	identity, err := json.Marshal([]any{session.CreatedAt.UTC(), membership, agent.CreatedAt.UTC(), agent.TenantID, pin.TenantID, pin.ConfigID})
	if err != nil {
		return none, ErrWorkspaceUnavailable
	}
	scope.Generation = workspaceDigest(identity)
	if !scope.valid() {
		return none, ErrWorkspaceUnavailable
	}
	writable = writable && types.AccessLevelFromContext(ctx) != types.AssistantAccessReadOnly && agent.Config.AccessLevel != types.AssistantAccessReadOnly
	return workspaceActor{scope: scope, pin: pin, agent: agent, writable: writable, delivery: delivery, project: projectCapability}, nil
}

func (a workspaceAccess) check(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, m *WorkspaceManifest) (WorkspaceDecision, error) {
	var deny WorkspaceDecision
	// Revalidation may involve an external membership source or another
	// connection. Limit lock duration and fail closed if that service stalls.
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	current, err := a.actor(ctx, tx, scope.ProjectID)
	if err != nil || current.scope != scope {
		return deny, ErrWorkspaceUnavailable
	}
	in, err := a.admit(ctx, tx, scope, action, m)
	if err != nil || in.Pin != current.pin || !in.Authorized || !in.Isolated || !in.Supported {
		return deny, ErrWorkspaceUnavailable
	}
	// Free storage is measured after the staged writes. Credit only this
	// turn's synced bytes, never a client's estimate or another user's hold.
	if credit, ok := workspaceLandedFromContext(ctx); ok && in.StorageRemaining >= 0 {
		in.StorageRemaining += min(credit, math.MaxInt64-in.StorageRemaining)
	}
	in.Channel, in.SessionTenant = scope.Channel, scope.TenantID
	in.Writable = in.Writable && current.writable
	if scope.Channel == "im" {
		in.FileDelivery = in.FileDelivery && current.delivery
		in.Project = current.project
		user, _ := types.UserIDFromContext(ctx)
		if action == "bind" && (!current.delivery || !in.FileDelivery) {
			return deny, ErrWorkspaceUnavailable
		}
		in.nativeWriter = current.writable && user == fmt.Sprintf("system-%d", scope.TenantID) && (in.FileDelivery || in.Project)
	}
	policy := &TenantSandboxConfigService{repo: repository.NewTenantSandboxConfigRepository(tx), now: time.Now}
	decision, err := policy.ResolveWorkspacePolicy(ctx, in)
	if err != nil || !decision.CanRead {
		return deny, ErrWorkspaceUnavailable
	}
	if m == nil || action == "retire" {
		return decision, nil
	}
	if runtime := m.Runtime; runtime != nil {
		image, err := policy.workspaceBackend(ctx, current.pin.TenantID, current.pin.ConfigID)
		if err != nil || !sandbox.SkillImageActive(image.Config) {
			return deny, ErrWorkspaceUnavailable
		}
		repo := repository.NewTenantSkillRepository(tx)
		rows, err := repo.ListSkillsByConfig(ctx, current.pin.TenantID, current.pin.ConfigID)
		if err != nil {
			return deny, ErrWorkspaceUnavailable
		}
		var matched *types.TenantSkillEntity
		for _, row := range rows {
			skill := row.ServedView()
			if skill != nil && skill.Enabled && skill.ID == runtime.SkillID && skill.BundleSHA256 == runtime.BundleSHA256 &&
				selectedSkill(current.agent.Config, skill.Name) {
				matched = skill
				break
			}
		}
		if matched == nil {
			return deny, ErrWorkspaceUnavailable
		}
		active, err := filterSkillGrants(ctx, repo, current.pin.TenantID, scope.AgentID, []*types.TenantSkillEntity{matched})
		if err != nil || len(active) != 1 {
			return deny, ErrWorkspaceUnavailable
		}
		if scope.Channel == "im" {
			grant, _ := types.IMSandboxGrantFromContext(ctx)
			if !grant.AllowSkills || grant.SkillsSelectionMode != "all" && (grant.SkillsSelectionMode != "selected" || !slices.Contains(grant.SelectedSkillNames, matched.Name)) {
				return deny, ErrWorkspaceUnavailable
			}
		}
	}
	seen := map[types.KnowledgeOriginalRef]bool{}
	seenRefs := map[types.WorkspaceSourceRef]bool{}
	for _, file := range m.Files {
		for _, src := range file.Sources {
			if seen[src] {
				continue
			}
			seen[src] = true
			if !current.allowsSource(ctx, tx, src) {
				logger.Warnf(ctx, "[WorkspaceAccess] manifest denied stage=allows_source channel=%s kb=%s doc=%s", scope.Channel, src.KnowledgeBaseID, src.KnowledgeID)
				return deny, ErrWorkspaceUnavailable
			}
		}
		for _, src := range file.SourceRefs {
			if seenRefs[src] {
				continue
			}
			seenRefs[src] = true
			if !current.allowsSourceKB(ctx, src.KnowledgeBaseID) || VerifyWorkspaceSource(ctx, tx, scope, src) != nil {
				logger.Warnf(ctx, "[WorkspaceAccess] manifest denied stage=source_ref channel=%s kind=%s kb=%s", scope.Channel, src.Kind, src.KnowledgeBaseID)
				return deny, ErrWorkspaceUnavailable
			}
		}
	}
	return decision, nil
}

func (a workspaceActor) allowsSourceKB(ctx context.Context, knowledgeBaseID string) bool {
	if a.scope.Channel == "im" {
		return types.HasIMKnowledgeScope(ctx) && types.IMKnowledgeScopeAllows(ctx, knowledgeBaseID)
	}
	return a.pin.TenantID == a.scope.TenantID &&
		(a.agent.Config.KBSelectionMode == "all" ||
			a.agent.Config.KBSelectionMode == "selected" && slices.Contains(a.agent.Config.KnowledgeBases, knowledgeBaseID))
}

func (a workspaceActor) allowsSource(ctx context.Context, tx *gorm.DB, ref types.KnowledgeOriginalRef) bool {
	if ref.TenantID != a.scope.TenantID {
		return false
	}
	if a.scope.Channel == "im" {
		revision, ok := types.IMOriginalsFromContext(ctx)
		if !ok || revision == "" || !types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
			return false
		}
		if types.IsIMOriginalsLiveMode(revision) {
			// In live IM mode, verify at the original-KB scope + published-document
			// visibility boundary so routine background datasource syncs refreshing
			// a document's bytes or revision never poison existing workspaces,
			// while KB/original-scope revocation, soft deletion, disabling, or
			// draft revert still fail closed immediately.
			if !types.IMOriginalScopeAllows(ctx, ref.KnowledgeBaseID) {
				return false
			}
			_, live := currentWorkspaceKnowledge(tx.WithContext(ctx), a.scope, types.WorkspaceSourceRef{
				KnowledgeBaseID: ref.KnowledgeBaseID,
				KnowledgeID:     ref.KnowledgeID,
			})
			return live
		}
		sha, err := types.RecheckIMOriginal(ctx, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
		if err != nil || sha != ref.SourceSHA256 {
			return false
		}
		// Legacy pinned-policy mode keeps exact source version and byte checks.
		return checkCurrentIMWorkspaceSource(ctx, tx, ref, revision)
	} else if a.pin.TenantID != a.scope.TenantID || a.agent.Config.KBSelectionMode != "all" && (a.agent.Config.KBSelectionMode != "selected" || !slices.Contains(a.agent.Config.KnowledgeBases, ref.KnowledgeBaseID)) {
		return false
	}
	return checkPublishedWorkspaceSource(ctx, tx, ref)
}
