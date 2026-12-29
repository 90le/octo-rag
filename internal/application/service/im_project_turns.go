package service

import (
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// IMProjectTurnStart contains server-owned turn identity. TurnID is the
// persisted assistant message ID and OperationID is derived from it so a lost
// commit reply can be reconciled without creating a second revision.
type IMProjectTurnStart struct {
	TurnID  string
	LeaseID string
	// ReservationTTL is only the cleanup lease for an abandoned in-progress
	// reservation. The active turn renews it continuously; it never limits
	// how long the main task may run.
	ReservationTTL time.Duration
	Fence          func(context.Context) error
}

// IMProjectTurnSession is the narrow production contract consumed by the IM
// main-turn orchestrator.
type IMProjectTurnSession interface {
	Apply(context.Context) context.Context
	Finish(context.Context) (*WorkspaceManifest, bool, error)
	Abort(context.Context) error
	// AlreadyExecuted reports that the server-owned turn identity already
	// committed a revision. A re-entering caller must stop before running the
	// model or attempting another project commit.
	AlreadyExecuted() bool
	// BindDelivery associates one persisted message artifact with its exact
	// committed project revision member. It never sends anything and rejects
	// derived or foreign artifacts.
	BindDelivery(context.Context, string, string, int, string) error
	// VerifyDelivery rechecks live source provenance and lease authority for a
	// committed revision before a delivery boundary discloses its outputs.
	VerifyDelivery(context.Context, string) error
	// HeadRevision returns the current committed project revision after a
	// no-change finish. Empty means the project has no committed revision yet.
	HeadRevision() string
	UnchangedProvenance() IMProjectOutputProof
}

// IMProjectTurnRuntime starts a server-bound project reservation for one
// persisted assistant turn.
type IMProjectTurnRuntime interface {
	Begin(context.Context, IMProjectTurnStart) (IMProjectTurnSession, error)
}

// IMProjectTurnManager opens the project already bound to an admitted native
// IM mapping, restores its prior revision into the controlled project area,
// and commits only a sealed, validated final snapshot.
type IMProjectTurnManager struct {
	db              *gorm.DB
	files           interfaces.FileService
	storageResolver interfaces.StorageBackendResolver
	pinner          *SessionSandboxPinner
	resolver        sandbox.TenantSandboxResolver
	fallback        sandbox.Manager
	policy          WorkspaceSandboxPolicy
	skills          *TenantSkillService
}

// NewIMProjectTurnManager wires the production project turn runtime to the
// existing pin, guarded Docker sandbox, workspace storage and Skill services.
func NewIMProjectTurnManager(
	db *gorm.DB,
	files interfaces.FileService,
	storageResolver interfaces.StorageBackendResolver,
	pinner *SessionSandboxPinner,
	resolver sandbox.TenantSandboxResolver,
	fallback sandbox.Manager,
	policy WorkspaceSandboxPolicy,
	skills *TenantSkillService,
) *IMProjectTurnManager {
	return &IMProjectTurnManager{
		db: db, files: files, storageResolver: storageResolver, pinner: pinner,
		resolver: resolver, fallback: fallback, policy: policy, skills: skills,
	}
}

// IMProjectTurn is one active server reservation. It never exposes a host
// path or accepts a client supplied project ID.
type IMProjectTurn struct {
	manager         *IMProjectTurnManager
	store           *WorkspaceManifestStore
	scope           WorkspaceScope
	base            *WorkspaceManifest
	turn            *WorkspaceTurn
	guard           *imGuardedSandbox
	grant           types.IMSandboxGrant
	source          func(context.Context) error
	replayed        *WorkspaceManifest
	reservationTTL  time.Duration
	renewCtx        context.Context
	renewParentDone <-chan struct{}
	renewStop       chan struct{}
	renewOnce       sync.Once
	finishMu        sync.Mutex
	// committed is the durable receipt returned by turn.Save. Once set, a
	// retry may only retry stopping the container and must never run the
	// commit callback or abort the saved revision.
	committed      *WorkspaceManifest
	unchangedProof IMProjectOutputProof
}

type imWorkspaceFreeBytes interface {
	WorkspaceFreeBytes(context.Context) (int64, error)
}

func (m *IMProjectTurnManager) resolveFiles(ctx context.Context, tenant uint64) (interfaces.FileService, error) {
	if m == nil {
		return nil, ErrWorkspaceUnavailable
	}
	if m.storageResolver != nil {
		files, _, err := m.storageResolver.ResolveFileService(ctx, &types.Tenant{ID: tenant}, "", "", "")
		if err != nil || files == nil {
			return nil, ErrWorkspaceUnavailable
		}
		return files, nil
	}
	if m.files == nil {
		return nil, ErrWorkspaceUnavailable
	}
	return m.files, nil
}

func (m *IMProjectTurnManager) storageRemaining(ctx context.Context, files interfaces.FileService) (int64, error) {
	if reporter, ok := files.(imWorkspaceFreeBytes); ok {
		free, err := reporter.WorkspaceFreeBytes(ctx)
		if err != nil || free < 0 {
			return 0, ErrWorkspaceUnavailable
		}
		return free, nil
	}
	return 0, ErrWorkspaceUnavailable
}

// guard resolves the same guarded Docker backend used by ordinary IM tools.
// The method does not create or start a container until a project operation
// actually enters the turn barrier.
func (m *IMProjectTurnManager) guard(ctx context.Context) (*imGuardedSandbox, types.IMSandboxGrant, SandboxPin, error) {
	if m == nil || m.pinner == nil || m.resolver == nil {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject || grant.SessionID == "" || grant.TenantID == 0 || grant.ConfigID == "" {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	manager, pin, err := resolveIMSandboxForExecution(
		ctx, m.resolver, m.fallback, m.pinner,
		grant.TenantID, grant.SessionID, grant.ConfigID, m.policy,
	)
	if err != nil {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	guard, ok := manager.(*imGuardedSandbox)
	if !ok || guard.backend == nil || guard.GetType() != sandbox.SandboxTypeDocker {
		return nil, types.IMSandboxGrant{}, SandboxPin{}, ErrWorkspaceUnavailable
	}
	return guard, grant, pin, nil
}

// VerifyRevision reopens the already bound project under a fresh,
// server-authorized IM context and rechecks every recorded source identity on
// the exact committed revision. It is used by zero-model old-version resend
// and deliberately does not require a running container, a current sandbox
// pin or a configured sandbox backend. Current channel/membership authority,
// the persisted project scope and every durable source still fail closed.
func (m *IMProjectTurnManager) VerifyRevision(ctx context.Context, revisionID string) error {
	if m == nil || m.db == nil || ctx == nil || ctx.Err() != nil || !workspaceID(revisionID) {
		return ErrWorkspaceUnavailable
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil || !identity.Project {
		return ErrWorkspaceUnavailable
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != identity.TenantID {
		return ErrWorkspaceUnavailable
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return err
	}
	var runtimeGuard WorkspaceTurnRuntime
	if m.skills != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	store, scope, err := m.openRevisionVerification(ctx, identity, files, runtimeGuard)
	if err != nil {
		return err
	}
	return store.VerifyRevision(ctx, scope, revisionID)
}

func (m *IMProjectTurnManager) verifyRevisionForTurn(
	ctx context.Context, revisionID, messageID string, allowHeadRevision bool, proofs ...IMProjectOutputProof,
) error {
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil || !identity.Project {
		return ErrWorkspaceUnavailable
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != identity.TenantID {
		return ErrWorkspaceUnavailable
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return err
	}
	var runtimeGuard WorkspaceTurnRuntime
	if m.skills != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	store, scope, err := m.openRevisionVerification(ctx, identity, files, runtimeGuard)
	if err != nil {
		return err
	}
	manifest, err := store.Read(ctx, scope, revisionID)
	if err != nil || manifest == nil || manifest.RevisionID != revisionID {
		return ErrWorkspaceUnavailable
	}
	if messageID != "" && manifest.TurnID == messageID {
		if allowHeadRevision || len(proofs) != 0 {
			return ErrWorkspaceUnavailable
		}
		return nil
	}
	if !workspaceID(messageID) {
		return ErrWorkspaceUnavailable
	}
	if len(proofs) != 0 {
		return verifyUnchangedProjectProof(ctx, store, scope, messageID, manifest, proofs[0])
	}
	// Compatibility is limited to pre-reservation receipts. A missing
	// proof on a recorded turn must never fall back to the old head.
	if err := store.within(ctx, scope, "prepare", func(tx *gorm.DB, h workspaceHead) error {
		var count int64
		w := workspaceWrite{TenantID: scope.TenantID, ScopeKey: h.ScopeKey, OperationID: imProjectOperationID(scope, messageID)}
		if w.query(tx).Count(&count).Error != nil || count != 0 {
			return ErrWorkspaceUnavailable
		}
		return nil
	}); err != nil {
		return err
	}
	// A derived output from a no-change turn references the previously
	// committed head, whose TurnID belongs to the earlier assistant message.
	// New pointers carry ProjectHeadOnly explicitly. Legacy pointers saved
	// before that marker are accepted only while the referenced revision is
	// still the project's current head.
	if !allowHeadRevision {
		head, err := store.Head(ctx, scope)
		if err != nil || head == nil || head.RevisionID != revisionID {
			return ErrWorkspaceUnavailable
		}
	}
	return nil
}

// VerifyOutputRevision verifies a persisted output pointer against the
// project. New pointers carry a bound revision. For legacy pointers without a
// ProjectRevision, a current project mapping must yield an exact committed
// receipt for the original assistant message; inability to prove that relation
// blocks disclosure. Non-project legacy outputs without a project mapping keep
// their existing behavior.
func (m *IMProjectTurnManager) VerifyOutputRevision(
	ctx context.Context, revisionID, messageID string, projectBound, headOnly bool, proofs ...IMProjectOutputProof,
) error {
	standalone := len(proofs) == 1 && !headOnly
	if len(proofs) > 1 || (standalone && (projectBound || revisionID != "")) ||
		(len(proofs) == 1 && !workspaceID(messageID)) {
		return ErrWorkspaceUnavailable
	}
	if m == nil || m.db == nil || ctx == nil || ctx.Err() != nil {
		return ErrWorkspaceUnavailable
	}
	if headOnly && (!projectBound || revisionID == "") {
		return ErrWorkspaceUnavailable
	}
	if projectBound && (revisionID == "" || messageID == "") {
		return ErrWorkspaceUnavailable
	}
	if revisionID != "" {
		return m.verifyRevisionForTurn(ctx, revisionID, messageID, headOnly, proofs...)
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil {
		if _, native := types.IMWorkspaceIdentityFromContext(ctx); standalone || native {
			return ErrWorkspaceUnavailable
		}
		// Legacy non-project outputs may predate workspace identity. They have
		// no project source proof to disclose through this path.
		return nil
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != identity.TenantID {
		return ErrWorkspaceUnavailable
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return err
	}
	a := workspaceAccess{}
	binding, err := a.resolveIMWorkspaceBinding(ctx, m.db, identity, false)
	if errors.Is(err, ErrWorkspaceNoProject) && !standalone {
		return nil
	}
	if err != nil || !identity.Project || !workspaceID(messageID) {
		return ErrWorkspaceUnavailable
	}
	var runtimeGuard WorkspaceTurnRuntime
	if m.skills != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	store, scope, err := m.openRevisionVerificationForBinding(ctx, identity, files, binding, runtimeGuard)
	if err != nil {
		return err
	}
	if standalone {
		return verifyUnchangedProjectProof(ctx, store, scope, messageID, nil, proofs[0])
	}
	receipt, executed, err := store.CommittedTurn(
		ctx, scope, imProjectOperationID(scope, messageID), messageID,
	)
	if err != nil || !executed || receipt == nil || !workspaceID(receipt.RevisionID) {
		return ErrWorkspaceUnavailable
	}
	return store.VerifyRevision(ctx, scope, receipt.RevisionID)
}

// An unchanged turn releases its reservation without committing a revision.
// Rebuild BeginTurn's exact request, including ordered file IDs and runtime.
// The released state is a successful read, not a failed committed-turn lookup.
func verifyUnchangedProjectProof(ctx context.Context, store *WorkspaceManifestStore, scope WorkspaceScope,
	messageID string, base *WorkspaceManifest, proof IMProjectOutputProof,
) error {
	revision := ""
	load := make([]string, 0)
	var runtime *WorkspaceRuntime
	if base != nil {
		revision, runtime = base.RevisionID, base.Runtime
		for _, file := range base.Files {
			load = append(load, file.FileID)
		}
	}
	payload, err := json.Marshal([]any{messageID, revision, revision, true, load, runtime})
	if err != nil {
		return ErrWorkspaceUnavailable
	}
	key, err := imWorkspaceStorageKey(store.files, false)
	if err != nil {
		return ErrWorkspaceUnavailable
	}
	return store.within(ctx, scope, "prepare", func(tx *gorm.DB, head workspaceHead) error {
		write := workspaceWrite{
			TenantID: scope.TenantID, ScopeKey: head.ScopeKey,
			OperationID: imProjectOperationID(scope, messageID),
		}
		var row workspaceWrite
		if !proof.Valid() || write.query(tx).Take(&row).Error != nil || row.State != "aborted" ||
			row.StoreKey != key || row.RequestHash != workspaceDigest(payload) ||
			!workspaceHash.MatchString(row.LeaseID) ||
			!hmac.Equal([]byte(proof.ProjectSourceDigest), []byte(proof.digest(row))) {
			return ErrWorkspaceUnavailable
		}
		_, err := store.permit(ctx, tx, scope, "read", &WorkspaceManifest{
			WorkspaceCommit: WorkspaceCommit{Files: []WorkspaceFile{{
				Sources: proof.ProjectSources, SourceRefs: proof.ProjectSourceRefs,
			}}},
		})
		return err
	})
}

func imWorkspaceScopeMatchesIdentity(scope WorkspaceScope, identity types.IMWorkspaceIdentity) bool {
	return scope.TenantID == identity.TenantID && scope.Channel == "im" &&
		scope.SessionID == identity.SessionID && scope.Subject == identity.Subject &&
		scope.AgentID == identity.AgentID && scope.ConnectionID == identity.ConnectionID &&
		scope.BotID == identity.AccountID && scope.BotGeneration == identity.BotGeneration &&
		scope.ConversationID == identity.ConversationID &&
		scope.ConversationKind == identity.ConversationKind &&
		scope.SubchannelID == identity.SubchannelID
}

// openRevisionVerification reconstructs the exact persisted workspace scope
// from the project head and authorizes read-only revision verification using
// current native IM identity and grant authority. It intentionally does not
// recreate the session pin or require a sandbox backend: a retired container
// must not strand an already persisted original, while source withdrawal,
// membership loss, channel/agent changes and delivery revocation still fail.
func (m *IMProjectTurnManager) openRevisionVerification(
	ctx context.Context,
	identity types.IMWorkspaceIdentity,
	files interfaces.FileService,
	runtimeGuard WorkspaceTurnRuntime,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	a := workspaceAccess{}
	binding, err := a.resolveIMWorkspaceBinding(ctx, m.db, identity, false)
	if err != nil || !validateIMWorkspaceBinding(binding) ||
		binding.OwnerDigest != imWorkspaceOwnerDigest(identity) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	return m.openRevisionVerificationForBinding(ctx, identity, files, binding, runtimeGuard)
}

func (m *IMProjectTurnManager) openRevisionVerificationForBinding(
	ctx context.Context,
	identity types.IMWorkspaceIdentity,
	files interfaces.FileService,
	binding imWorkspaceProjectBinding,
	runtimeGuard WorkspaceTurnRuntime,
) (*WorkspaceManifestStore, WorkspaceScope, error) {
	if !validateIMWorkspaceBinding(binding) || binding.OwnerDigest != imWorkspaceOwnerDigest(identity) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	key, err := imWorkspaceStorageKey(files, false)
	if err != nil || key != binding.StorageKey {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	var head workspaceHead
	if err := m.db.WithContext(ctx).Where("tenant_id = ? AND scope_key = ?", identity.TenantID, binding.ScopeDigest).
		Take(&head).Error; err != nil {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	var scope WorkspaceScope
	if json.Unmarshal([]byte(head.IdentityJSON), &scope) != nil ||
		head.TenantID != identity.TenantID || head.ScopeKey != binding.ScopeDigest ||
		workspaceDigest([]byte(head.IdentityJSON)) != head.ScopeKey ||
		scope.ProjectID != binding.ProjectID || scope.Channel != "im" ||
		workspaceScopeDigest(scope) != binding.ScopeDigest ||
		!scope.valid() || !imWorkspaceScopeMatchesIdentity(scope, identity) {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	authorize := func(
		call context.Context, tx *gorm.DB, current WorkspaceScope, action string, manifest *WorkspaceManifest,
	) (WorkspaceDecision, error) {
		if action != "read" || current != scope || call == nil || call.Err() != nil {
			return WorkspaceDecision{}, ErrWorkspaceUnavailable
		}
		live, err := imWorkspaceIdentityFromContext(call)
		grant, grantOK := types.IMSandboxGrantFromContext(call)
		if err != nil || !live.Project || !imWorkspaceScopeMatchesIdentity(scope, live) ||
			!grantOK || !grant.AllowProject || grant.Revalidate(call) != nil ||
			!types.HasIMKnowledgeScope(call) {
			return WorkspaceDecision{}, ErrWorkspaceUnavailable
		}
		if manifest != nil {
			actor := workspaceActor{scope: scope}
			for _, file := range manifest.Files {
				for _, src := range file.Sources {
					if !actor.allowsSource(call, tx, src) {
						return WorkspaceDecision{}, ErrWorkspaceUnavailable
					}
				}
				for _, src := range file.SourceRefs {
					if !actor.allowsSourceKB(call, src.KnowledgeBaseID) ||
						VerifyWorkspaceSource(call, tx, scope, src) != nil {
						return WorkspaceDecision{}, ErrWorkspaceUnavailable
					}
				}
			}
			if manifest.Runtime != nil {
				if runtimeGuard == nil || runtimeGuard(call, scope, manifest) != nil {
					return WorkspaceDecision{}, ErrWorkspaceUnavailable
				}
			}
		}
		return WorkspaceDecision{OwnerTenant: scope.TenantID, CanRead: true}, nil
	}
	store := newWorkspaceManifestStore(m.db, files, authorize)
	store.audit = true
	return store, scope, nil
}

func (m *IMProjectTurnManager) admission(
	files interfaces.FileService,
	pin SandboxPin,
) WorkspaceAdmission {
	// openActor calls admission synchronously before publishing the store.
	// Keep the persisted key for its lifetime, even if the mount changes.
	var pinnedKey string
	return func(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, manifest *WorkspaceManifest) (WorkspacePolicyInput, error) {
		if ctx == nil || ctx.Err() != nil {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		identity, identityOK := types.IMWorkspaceIdentityFromContext(ctx)
		if !ok || !identityOK || !grant.AllowProject || !identity.Project ||
			grant.SessionID != scope.SessionID || grant.TenantID != scope.TenantID ||
			identity.SessionID != scope.SessionID || identity.TenantID != scope.TenantID ||
			identity.AgentID != scope.AgentID || grant.Revalidate(ctx) != nil {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		bound, ok := files.(workspaceDriver)
		if !ok || !bound.SupportsWorkspaceObjects() {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		if pinnedKey == "" {
			binding, err := (workspaceAccess{}).resolveIMWorkspaceBinding(ctx, tx, identity, false)
			switch {
			case errors.Is(err, ErrWorkspaceNoProject) && action == "read" && manifest == nil:
				// Ensure preflights a new project before provisioning its volume.
				// It opens the persisted binding again before returning the store.
			case err != nil || binding.ProjectID != scope.ProjectID || binding.ScopeDigest != workspaceScopeDigest(scope):
				return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
			default:
				pinnedKey = binding.StorageKey
			}
		}
		boundKey := bound.WorkspaceStoreKey(false)
		if pinnedKey != "" && (!workspaceHash.MatchString(boundKey) || boundKey != pinnedKey) {
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		}
		if m.storageResolver != nil {
			liveFiles, err := m.resolveFiles(ctx, scope.TenantID)
			if err != nil {
				return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
			}
			live, ok := liveFiles.(workspaceDriver)
			if !ok || !live.SupportsWorkspaceObjects() || live.WorkspaceBackendID() != bound.WorkspaceBackendID() ||
				(boundKey != "" && live.WorkspaceStoreKey(false) != boundKey) {
				return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
			}
		}
		remaining, err := m.storageRemaining(ctx, files)
		if err != nil {
			return WorkspacePolicyInput{}, err
		}
		return WorkspacePolicyInput{
			Pin: pin, Supported: true, Isolated: true, Authorized: true, Writable: true,
			FileDelivery: identity.Delivery, Project: identity.Project,
			StorageRemaining: remaining,
		}, nil
	}
}

func imProjectOperationID(scope WorkspaceScope, turnID string) string {
	return "op_" + workspaceDigest([]byte(fmt.Sprintf("im-project-turn:%d:%s:%s", scope.TenantID, scope.ProjectID, turnID)))
}

func imProjectNewFileID(scope WorkspaceScope, relative string) string {
	return "pf_" + workspaceDigest([]byte(fmt.Sprintf("im-project-file:%d:%s:%s", scope.TenantID, scope.ProjectID, relative)))
}

func imProjectStageError(stage string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("IM project turn %s: %w", stage, err)
}

// Begin opens the bound project, reserves the turn, restores every existing
// project file through the fixed project helper, and returns the source/lease
// verifier that must travel with the main turn context.
func (m *IMProjectTurnManager) Begin(ctx context.Context, start IMProjectTurnStart) (IMProjectTurnSession, error) {
	if m == nil || m.db == nil || ctx == nil || ctx.Err() != nil || !workspaceID(start.TurnID) || start.Fence == nil {
		return nil, ErrWorkspaceUnavailable
	}
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil || !identity.Project || !types.HasIMKnowledgeScope(ctx) {
		return nil, ErrWorkspaceUnavailable
	}
	if err := start.Fence(ctx); err != nil {
		return nil, imProjectStageError("lease", err)
	}
	// Reject malformed and foreign bindings before pinning a sandbox. Only
	// new native mappings may proceed to lazy allocation.
	if _, err := ResolveIMWorkspaceProject(ctx, m.db); err != nil {
		if !errors.Is(err, ErrWorkspaceNoProject) {
			return nil, imProjectStageError("binding", err)
		}
		_, legacy, stateErr := loadIMWorkspaceBindingState(ctx, m.db, identity, false)
		if stateErr != nil {
			return nil, imProjectStageError("binding", stateErr)
		}
		if legacy {
			return nil, ErrWorkspaceNoProject
		}
	}
	guard, grant, pin, err := m.guard(ctx)
	if err != nil {
		return nil, imProjectStageError("sandbox", err)
	}
	return m.beginGuarded(ctx, start, guard, grant, pin)
}

func (m *IMProjectTurnManager) beginGuarded(ctx context.Context, start IMProjectTurnStart,
	guard *imGuardedSandbox, grant types.IMSandboxGrant, pin SandboxPin,
) (IMProjectTurnSession, error) {
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != grant.TenantID {
		return nil, imProjectStageError("tenant", ErrWorkspaceUnavailable)
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return nil, imProjectStageError("files", err)
	}
	admit := m.admission(files, pin)
	// Ensure opens an existing binding unchanged and allocates only for a
	// verified native mapping. Legacy metadata still returns ErrWorkspaceNoProject.
	store, scope, err := EnsureIMWorkspaceProject(ctx, m.db, files, nil, admit)
	if err != nil {
		return nil, imProjectStageError("open", err)
	}
	operationID := imProjectOperationID(scope, start.TurnID)
	if receipt, executed, err := store.CommittedTurn(ctx, scope, operationID, start.TurnID); err != nil {
		return nil, imProjectStageError("receipt", err)
	} else if executed {
		if err := start.Fence(ctx); err != nil {
			return nil, imProjectStageError("lease", err)
		}
		return &IMProjectTurn{manager: m, store: store, scope: scope, replayed: receipt}, nil
	}
	head, err := store.Head(ctx, scope)
	if err != nil {
		return nil, imProjectStageError("head", err)
	}
	load := make([]string, 0)
	var restoreBytes int64
	if head != nil {
		if head.Runtime != nil {
			if m.skills == nil {
				return nil, imProjectStageError("runtime", ErrWorkspaceUnavailable)
			}
			compat, err := store.AssessRuntime(ctx, scope, head.RevisionID, m.skills)
			if err != nil || !compat.Editable {
				return nil, imProjectStageError("runtime", ErrWorkspaceUnavailable)
			}
		}
		if len(head.Files) > sandbox.IMMaxProjectFiles {
			return nil, imProjectStageError("head_limit", ErrWorkspaceUnavailable)
		}
		for _, file := range head.Files {
			if file.Size < 0 || file.Size > sandbox.IMMaxProjectFileBytes ||
				file.Size > sandbox.IMMaxProjectBytes-restoreBytes {
				return nil, imProjectStageError("head_limit", ErrWorkspaceUnavailable)
			}
			restoreBytes += file.Size
			load = append(load, file.FileID)
		}
	}
	leaseID := start.LeaseID
	if leaseID == "" {
		leaseID = uuid.NewString()
	}
	baseRevision, expectedRevision := "", ""
	if head != nil {
		baseRevision, expectedRevision = head.RevisionID, head.RevisionID
	}
	reservationTTL := start.ReservationTTL
	if reservationTTL <= 0 {
		reservationTTL = 5 * time.Minute
	}
	req := WorkspaceTurnRequest{
		OperationID: operationID, TurnID: start.TurnID, LeaseID: leaseID,
		BaseRevision: baseRevision, ExpectedRevision: expectedRevision,
		ReservedBytes: 0, ScratchBytes: restoreBytes, LoadIDs: load,
		ReserveActualBytes: true,
		// This is an internal abandoned-reservation cleanup lease, not a
		// task deadline. The active turn renews it from its live lease.
		ExpiresAt: time.Now().UTC().Add(reservationTTL),
	}
	if head != nil {
		req.Runtime = head.Runtime
	}
	if err = grant.TurnBarrier.BindLeaseCheck(start.Fence); err != nil {
		return nil, imProjectStageError("lease", err)
	}
	var runtimeGuard WorkspaceTurnRuntime
	if req.Runtime != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	turn, err := store.BeginTurn(ctx, scope, req, start.Fence, runtimeGuard)
	if err != nil {
		return nil, imProjectStageError("reserve", err)
	}
	handle := &IMProjectTurn{
		manager: m, store: store, scope: scope, base: head, turn: turn,
		guard: guard, grant: grant,
		reservationTTL: reservationTTL, renewCtx: context.WithoutCancel(ctx),
		renewParentDone: ctx.Done(), renewStop: make(chan struct{}),
	}
	if turn.receipt != nil {
		handle.replayed = turn.receipt
		return handle, nil
	}
	handle.source = func(checkCtx context.Context) error {
		_, err := store.permit(checkCtx, store.db.WithContext(checkCtx), scope, "read", head)
		return err
	}
	handle.startRenew()
	restoreCtx := WithIMProjectSourceCheck(ctx, handle.source)
	if err = turn.Restore(restoreCtx, func(file WorkspaceFile) (io.WriteCloser, error) {
		reader, writer := io.Pipe()
		done := make(chan error, 1)
		go func() {
			restoreErr := guard.RestoreIMProjectFile(
				restoreCtx, grant.SessionID, file.Path, file.SHA256, file.Size, reader,
			)
			_ = reader.Close()
			done <- restoreErr
		}()
		return &imProjectRestoreSink{PipeWriter: writer, done: done}, nil
	}); err != nil {
		handle.stopRenew()
		return nil, imProjectStageError("restore", err)
	}
	return handle, nil
}

type imProjectRestoreSink struct {
	*io.PipeWriter
	done chan error
}

func (s *imProjectRestoreSink) Close() error {
	closeErr := s.PipeWriter.Close()
	restoreErr := <-s.done
	if restoreErr != nil {
		return restoreErr
	}
	return closeErr
}

// AlreadyExecuted reports a server-verified committed receipt without an
// active reservation or working copy.
func (t *IMProjectTurn) AlreadyExecuted() bool {
	return t != nil && t.replayed != nil
}

func (t *IMProjectTurn) committedReceipt() *WorkspaceManifest {
	if t == nil {
		return nil
	}
	if t.committed != nil {
		return t.committed
	}
	return t.replayed
}

// HeadRevision exposes only the already committed project revision identity.
// It is used to associate derived outputs from a no-change turn with the
// current project head; it never creates an empty revision.
func (t *IMProjectTurn) HeadRevision() string {
	if t == nil {
		return ""
	}
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
	if t.committed != nil {
		return t.committed.RevisionID
	}
	if t.replayed != nil {
		return t.replayed.RevisionID
	}
	if t.base != nil {
		return t.base.RevisionID
	}
	return ""
}

// BindDelivery associates one already-persisted output row with the exact
// committed revision member. Derived outputs deliberately have no link.
func (t *IMProjectTurn) BindDelivery(
	ctx context.Context, revisionID, messageID string, index int, digest string,
) error {
	receipt := t.committedReceipt()
	if receipt == nil || receipt.RevisionID != revisionID || t.store == nil {
		return ErrWorkspaceConflict
	}
	return t.store.BindDelivery(ctx, t.scope, revisionID, messageID, index, digest)
}

// VerifyDelivery rechecks the committed revision's live sources and the bound
// turn lease before any external disclosure.
func (t *IMProjectTurn) VerifyDelivery(ctx context.Context, revisionID string) error {
	if t == nil || t.store == nil || ctx == nil {
		return ErrWorkspaceUnavailable
	}
	receipt := t.committedReceipt()
	committedMatch := receipt != nil && receipt.RevisionID == revisionID
	// A no-change turn has no new receipt. Its derived outputs may still be
	// delivered only after rechecking the current committed head and lease;
	// exact member binding remains a separate, TurnID-bound operation.
	headMatch := receipt == nil && t.base != nil && t.base.RevisionID == revisionID
	if (!committedMatch && !headMatch) || revisionID == "" {
		return ErrWorkspaceUnavailable
	}
	if t.grant.TurnBarrier == nil {
		return ErrWorkspaceUnavailable
	}
	if err := t.grant.TurnBarrier.CheckLease(ctx); err != nil {
		return err
	}
	if err := t.store.VerifyRevision(ctx, t.scope, revisionID); err != nil {
		return err
	}
	if headMatch {
		if t.turn == nil {
			return ErrWorkspaceUnavailable
		}
		proof := t.UnchangedProvenance()
		if proof.ProjectSourceDigest != "" || t.turn.request.OperationID == imProjectOperationID(t.scope, t.turn.request.TurnID) {
			return verifyUnchangedProjectProof(ctx, t.store, t.scope, t.turn.request.TurnID, t.base, proof)
		}
	}
	return nil
}

// read_file must use the same guarded helper even without Shell/Skill.
// Keep the generic file store and output-only delivery reader unchanged.
type imProjectToolReader struct{ *imGuardedSandbox }

func (r imProjectToolReader) StatSessionFile(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	stat, _, _, err := r.StatSessionFileWithDigest(ctx, sid, file)
	return stat, err
}

// The optional inline body keeps older backends to one download per call.
func (r imProjectToolReader) StatSessionFileWithDigest(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, string, []byte, error) {
	if !sandbox.IsIMProjectPath(file) {
		stat, err := r.imGuardedSandbox.StatSessionFile(ctx, sid, file)
		return stat, "", nil, err
	}
	stat := &sandbox.RemoteStatEntry{Path: file, Type: sandbox.RemoteEntryFile}
	if _, ok := r.backend.(sandbox.WorkingProjectFileStatter); !ok {
		body, err := r.ReadWorkingProjectFile(ctx, sid, file, imMaxSandboxReadFileBytes)
		if err != nil {
			return nil, "", nil, err
		}
		stat.Size = int64(len(body))
		return stat, workspaceDigest(body), append([]byte{}, body...), nil
	}
	size, digest, err := r.StatWorkingProjectFile(ctx, sid, file, imMaxSandboxReadFileBytes)
	stat.Size = size
	return stat, digest, nil, err
}

func (m *imGuardedSandbox) StatWorkingProjectFile(ctx context.Context, sid, file string, limit int64) (int64, string, error) {
	var size int64
	var digest string
	err := m.withWorkingProject(ctx, sid, func(call context.Context, store sandbox.WorkingProjectFiles) error {
		statter, ok := store.(sandbox.WorkingProjectFileStatter)
		if !ok {
			return types.ErrIMSandboxDenied
		}
		var err error
		size, digest, err = statter.StatWorkingProjectFile(call, sid, file, limit)
		return err
	})
	if err != nil {
		return 0, "", err
	}
	return size, digest, nil
}

func (r imProjectToolReader) ReadSessionFile(ctx context.Context, sid, file string) ([]byte, error) {
	if sandbox.IsIMProjectPath(file) {
		return r.ReadWorkingProjectFile(ctx, sid, file, imMaxSandboxReadFileBytes)
	}
	return r.imGuardedSandbox.ReadSessionFile(ctx, sid, file)
}

// Only Apply can enable tools for a successfully opened, reserved turn.
// A raw grant (including an unbound legacy mapping) is insufficient.
type activeIMProjectKey struct{}

func (m *imGuardedSandbox) withWorkingProject(
	ctx context.Context, sid string, use func(context.Context, sandbox.WorkingProjectFiles) error,
) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	store, supported := m.backend.(sandbox.WorkingProjectFiles)
	if !ok || !supported || !grant.AllowProject || grant.SessionID != sid ||
		grant.TurnBarrier == nil || ctx.Value(activeIMProjectKey{}) != grant.TurnBarrier {
		return types.ErrIMSandboxDenied
	}
	// A read for editing belongs to the open write phase. The final snapshot
	// reader is intentionally unavailable until after quiescence.
	safe, id, done, err := m.guardKind(ctx, sid, imGuardProjectWrite)
	if err != nil {
		return err
	}
	defer done()
	return m.withAuthorizationWatch(safe, sid, id, true, func(call context.Context) error {
		return use(call, store)
	})
}

func (m *imGuardedSandbox) ReadWorkingProjectFile(ctx context.Context, sid, file string, limit int64) ([]byte, error) {
	var data []byte
	err := m.withWorkingProject(ctx, sid, func(call context.Context, store sandbox.WorkingProjectFiles) error {
		var err error
		data, err = store.ReadWorkingProjectFile(call, sid, file, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (m *imGuardedSandbox) WriteWorkingProjectFile(ctx context.Context, sid, file string, data []byte, previous string) error {
	return m.withWorkingProject(ctx, sid, func(call context.Context, store sandbox.WorkingProjectFiles) error {
		return store.WriteWorkingProjectFile(call, sid, file, data, previous)
	})
}

// Apply installs the periodic source checks on the main execution context.
func (t *IMProjectTurn) Apply(ctx context.Context) context.Context {
	if t == nil || ctx == nil {
		return ctx
	}
	ctx = context.WithValue(ctx, activeIMProjectKey{}, t.grant.TurnBarrier)
	return WithIMProjectSourceCheck(ctx, t.source)
}

func (t *IMProjectTurn) startRenew() {
	if t == nil || t.turn == nil || t.reservationTTL <= 0 || t.renewCtx == nil || t.renewStop == nil {
		return
	}
	interval := t.reservationTTL / 3
	if interval < time.Second {
		interval = time.Second
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-t.renewStop:
				return
			case <-t.renewParentDone:
				return
			case <-ticker.C:
				if t.source != nil {
					// Renewal is also the long-turn source check. A revoked
					// source therefore stops extending the abandoned
					// reservation and every guarded operation rechecks it
					// directly before doing work. Do not renew inside each
					// revalidate callback: that would race every restore
					// read transaction with a cleanup-lease write.
					if err := t.source(t.renewCtx); err != nil {
						continue
					}
				}
				_ = t.turn.Renew(t.renewCtx, t.reservationTTL)
			}
		}
	}()
}

func (t *IMProjectTurn) stopRenew() {
	if t == nil || t.renewStop == nil {
		return
	}
	t.renewOnce.Do(func() { close(t.renewStop) })
}

// Recheck staged exports even when no project revision will be created.
func (t *IMProjectTurn) verifyUnchangedOutputs(ctx context.Context) error {
	if evidence, ok := imProjectSourceEvidenceFromContext(ctx); ok && evidence.RequireSourceRevalidation {
		if err := t.grant.TurnBarrier.CheckLease(ctx); err != nil {
			return err
		}
		provenance, err := t.projectProvenance(ctx)
		if err != nil {
			return err
		}
		proof := IMProjectOutputProof{
			ProjectSources: provenance.Sources, ProjectSourceRefs: provenance.SourceRefs,
		}
		if len(proof.ProjectSources)+len(proof.ProjectSourceRefs) > 64 {
			return ErrWorkspaceUnavailable
		}
		proof.ProjectSourceDigest = proof.digest(t.turn.write)
		if !proof.Valid() {
			return ErrWorkspaceUnavailable
		}
		t.unchangedProof = proof
	}
	return nil
}

// Finish seals project writes, verifies the frozen container and lease, reads
// and validates the final snapshot, and commits only when content digests
// changed. Missing restored base files are rejected instead of implicitly
// deleting them. The barrier stops the container last, including when commit
// validation fails.
func (t *IMProjectTurn) Finish(ctx context.Context) (*WorkspaceManifest, bool, error) {
	if t == nil || t.turn == nil || t.store == nil || t.grant.TurnBarrier == nil {
		return nil, false, ErrWorkspaceUnavailable
	}
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
	defer t.stopRenew()
	abort := func() {
		base := context.Background()
		if ctx != nil {
			base = context.WithoutCancel(ctx)
		}
		cleanup, cancel := context.WithTimeout(base, 5*time.Second)
		defer cancel()
		_ = t.turn.Abort(cleanup)
	}
	if receipt := t.replayed; receipt != nil {
		stopCtx := ctx
		if stopCtx == nil {
			stopCtx = context.Background()
		}
		return receipt, true, t.grant.TurnBarrier.SealAndStop(stopCtx)
	}
	if t.committed != nil {
		stopCtx := ctx
		if stopCtx == nil {
			stopCtx = context.Background()
		}
		return t.committed, true, t.grant.TurnBarrier.SealAndStop(stopCtx)
	}
	if ctx == nil || ctx.Err() != nil {
		abort()
		if ctx == nil {
			return nil, false, ErrWorkspaceUnavailable
		}
		return nil, false, ctx.Err()
	}
	// Close admission before testing for an unused sandbox. A first writer
	// may still be starting the container and have no binding yet.
	if err := t.grant.TurnBarrier.SealProjectWrites(ctx); err != nil {
		abort()
		if errors.Is(err, types.ErrIMSandboxProjectUnbound) && (t.base == nil || len(t.base.Files) == 0) {
			return nil, false, t.verifyUnchangedOutputs(ctx)
		}
		return nil, false, err
	}
	var (
		result  *WorkspaceManifest
		changed bool
	)
	err := t.grant.TurnBarrier.SealProject(ctx, func(commitCtx context.Context) error {
		snapshot, err := t.guard.InspectIMProject(commitCtx, t.scope.SessionID)
		if err != nil {
			return err
		}
		changes, err := t.deltas(commitCtx, snapshot)
		if err != nil {
			return err
		}
		if len(changes) == 0 {
			return t.verifyUnchangedOutputs(commitCtx)
		}
		result, err = t.turn.Save(commitCtx, changes)
		if err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		if changed && result != nil {
			// The project revision committed; only container stop/cleanup
			// failed. Keep the receipt and let the durable turn lock quarantine
			// and reconcile the stop. Never abort a committed revision.
			t.committed = result
			return result, true, err
		}
		abort()
		return nil, false, err
	}
	if !changed {
		abort()
		return nil, false, nil
	}
	t.committed = result
	return result, true, nil
}

func (t *IMProjectTurn) deltas(
	ctx context.Context, snapshot sandbox.IMProjectSnapshot,
) ([]WorkspaceDelta, error) {
	baseByPath := map[string]WorkspaceFile{}
	if t.base != nil {
		for _, file := range t.base.Files {
			baseByPath[file.Path] = file
		}
	}
	if !snapshot.Present && len(baseByPath) > 0 {
		return nil, errors.New("IM project working copy disappeared")
	}
	if !snapshot.Present && len(snapshot.Files) != 0 {
		return nil, ErrWorkspaceManifest
	}
	if len(snapshot.Files) > sandbox.IMMaxProjectFiles || snapshot.TotalBytes < 0 ||
		snapshot.TotalBytes > sandbox.IMMaxProjectBytes {
		return nil, ErrWorkspaceManifest
	}
	seen := make(map[string]bool, len(snapshot.Files))
	var changes []WorkspaceDelta
	var provenance imProjectProvenance
	var total int64
	for _, current := range snapshot.Files {
		if seen[current.Path] || !safeWorkspacePath(current.Path) ||
			current.Size < 0 || current.Size > sandbox.IMMaxProjectFileBytes ||
			current.Size > sandbox.IMMaxProjectBytes-total ||
			strings.Count(current.Path, "/") > sandbox.IMMaxProjectDepth {
			return nil, ErrWorkspaceManifest
		}
		seen[current.Path] = true
		total += current.Size
		old, existed := baseByPath[current.Path]
		if existed && old.Size == current.Size && old.SHA256 == current.SHA256 {
			continue
		}
		// A text-only turn has no durable provenance to create. Validate
		// once, inside the seal, before reading the first changed file.
		if len(changes) == 0 {
			var err error
			provenance, err = t.projectProvenance(ctx)
			if err != nil {
				return nil, err
			}
		}
		maxBytes := current.Size
		if maxBytes <= 0 {
			maxBytes = 1
		}
		data, err := t.guard.ReadIMProjectFile(
			ctx, t.scope.SessionID, current.Path, current.SHA256, current.Size, maxBytes,
		)
		if err != nil || int64(len(data)) != current.Size ||
			workspaceDigest(data) != current.SHA256 {
			return nil, ErrWorkspaceUnavailable
		}
		fileID := imProjectNewFileID(t.scope, current.Path)
		kind := "file"
		if existed {
			fileID, kind = old.FileID, old.Kind
		}
		body := append([]byte(nil), data...)
		changes = append(changes, WorkspaceDelta{
			FileID: fileID, Path: current.Path, Kind: kind,
			Size: current.Size, SHA256: current.SHA256,
			Sources:    append([]types.KnowledgeOriginalRef(nil), provenance.Sources...),
			SourceRefs: append([]types.WorkspaceSourceRef(nil), provenance.SourceRefs...),
			Open:       func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(string(body))), nil },
		})
	}
	for relative := range baseByPath {
		if !seen[relative] {
			return nil, fmt.Errorf("IM project deletion is not supported: %s", path.Base(relative))
		}
	}
	if total != snapshot.TotalBytes {
		return nil, ErrWorkspaceManifest
	}
	return changes, nil
}

// Abort is idempotent and preserves the last committed revision.
func (t *IMProjectTurn) Abort(ctx context.Context) error {
	if t == nil || t.turn == nil {
		return nil
	}
	t.finishMu.Lock()
	committed := t.committed != nil || t.replayed != nil
	t.finishMu.Unlock()
	if committed {
		return nil
	}
	t.stopRenew()
	if ctx == nil {
		ctx = context.Background()
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return t.turn.Abort(cleanup)
}
