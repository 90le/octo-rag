package service

import (
	"bytes"
	"context"
	"crypto/hmac"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/sandbox/workspace"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

type openKnowledgeFileSource interface {
	GetKnowledgeFile(context.Context, string) (io.ReadCloser, string, error)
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
	openFiles       openKnowledgeFileSource
}

// WithOpenFileSource wires the tenant knowledge file reader so original-file
// workspace verification can self-heal and backfill missing resources.content_hash.
func (m *IMProjectTurnManager) WithOpenFileSource(source openKnowledgeFileSource) *IMProjectTurnManager {
	if m == nil {
		return nil
	}
	m.openFiles = source
	return m
}

func (m *IMProjectTurnManager) withOpenFiles(ctx context.Context) context.Context {
	if m == nil || m.openFiles == nil {
		return ctx
	}
	return withOpenKnowledgeFileSourceContext(ctx, m.openFiles)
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
	direct          *SessionWorkspaceFileStore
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
	leaseLost       atomic.Bool
	finishMu        sync.Mutex
	aborted         atomic.Bool
	abortOnce       sync.Once
	abortCh         chan struct{}
	// committed is the durable receipt returned by turn.Save. Once set, a
	// retry may only retry stopping the container and must never run the
	// commit callback or abort the saved revision.
	committed        *WorkspaceManifest
	unchangedProof   IMProjectOutputProof
	mirrored         map[string]sandbox.IMProjectFile // successful guarded writes, by relative name
	mirroredExisting map[string]sandbox.IMProjectFile // idempotent matches with existing working files
	limits           types.IMProjectLimits
}

type imWorkspaceFreeBytes interface {
	WorkspaceFreeBytes(context.Context) (int64, error)
}

func (m *IMProjectTurnManager) resolveFiles(ctx context.Context, tenant uint64) (interfaces.FileService, error) {
	if m == nil {
		return nil, ErrWorkspaceUnavailable
	}
	if m.storageResolver != nil {
		files, provider, err := m.storageResolver.ResolveFileService(ctx, &types.Tenant{ID: tenant}, "", "", "")
		if err != nil || files == nil || (provider != "" && provider != "local") {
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
	ctx = m.withOpenFiles(ctx)
	store, scope, err := m.deliveryStore(ctx)
	if err != nil {
		return err
	}
	return store.VerifyRevision(ctx, scope, revisionID)
}

func (m *IMProjectTurnManager) deliveryStore(ctx context.Context) (*WorkspaceManifestStore, WorkspaceScope, error) {
	identity, err := imWorkspaceIdentityFromContext(ctx)
	if err != nil || !identity.Project {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	if tenant == 0 || tenant != identity.TenantID {
		return nil, WorkspaceScope{}, ErrWorkspaceUnavailable
	}
	files, err := m.resolveFiles(ctx, tenant)
	if err != nil {
		return nil, WorkspaceScope{}, err
	}
	var runtimeGuard WorkspaceTurnRuntime
	if m.skills != nil {
		runtimeGuard = m.skills.GuardWorkspaceRuntime
	}
	return m.openRevisionVerification(ctx, identity, files, runtimeGuard)
}

func (m *IMProjectTurnManager) verifyRevisionForTurn(
	ctx context.Context, revisionID, messageID string, allowHeadRevision bool, proofs ...IMProjectOutputProof,
) error {
	store, scope, err := m.deliveryStore(ctx)
	if err != nil {
		return err
	}
	manifest, err := store.Read(ctx, scope, revisionID)
	if err != nil || manifest == nil || manifest.RevisionID != revisionID {
		return ErrWorkspaceUnavailable
	}
	// An explicit attachment has a durable link to its source revision.
	// Verify links targeting this revision against the already-read manifest
	// in memory, and verify older revisions once via verifyLinkedRevisions.
	var links []workspaceDelivery
	if err := store.db.WithContext(ctx).Where("scope_key=? AND message_id=?", workspaceScopeDigest(scope), messageID).Find(&links).Error; err != nil {
		return ErrWorkspaceUnavailable
	}
	var older []workspaceDelivery
	for _, link := range links {
		if link.RevisionID != revisionID {
			older = append(older, link)
			continue
		}
		if !workspaceHash.MatchString(link.ArtifactSHA256) || !slices.ContainsFunc(manifest.Files, func(f WorkspaceFile) bool {
			return f.SHA256 == link.ArtifactSHA256
		}) {
			return ErrWorkspaceUnavailable
		}
	}
	if err := verifyLinkedRevisions(ctx, store, scope, older); err != nil {
		return err
	}
	captureIMManifestSources(ctx, manifest)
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

func verifyLinkedRevisions(ctx context.Context, store *WorkspaceManifestStore, scope WorkspaceScope, links []workspaceDelivery) error {
	// Group only within this live recheck. Every later disclosure must
	// reauthorize the full source manifest and reverify the linked bytes.
	byRevision := make(map[string]map[string]bool)
	for _, link := range links {
		if !workspaceID(link.RevisionID) || !workspaceHash.MatchString(link.ArtifactSHA256) {
			return ErrWorkspaceUnavailable
		}
		if byRevision[link.RevisionID] == nil {
			byRevision[link.RevisionID] = map[string]bool{}
		}
		byRevision[link.RevisionID][link.ArtifactSHA256] = true
	}
	for _, id := range slices.Sorted(maps.Keys(byRevision)) {
		source, err := store.readSelected(ctx, scope, id, workspaceReadSelection{digests: byRevision[id]})
		if err != nil || source == nil {
			return ErrWorkspaceUnavailable
		}
		captureIMManifestSources(ctx, source)
	}
	return nil
}

// VerifyWorkspaceCopyLinks verifies that every persisted explicit workspace
// artifact row has a matching durable delivery link, without re-reading objects
// that VerifyOutputRevision immediately verifies in the same recheck.
func (m *IMProjectTurnManager) VerifyWorkspaceCopyLinks(ctx context.Context, messageID string) error {
	sid, ok := types.SessionIDFromContext(ctx)
	if !ok || sid == "" || !workspaceID(messageID) || m == nil || m.db == nil {
		return ErrWorkspaceUnavailable
	}
	store, scope, err := m.deliveryStore(ctx)
	if err != nil || scope.SessionID != sid {
		return ErrWorkspaceUnavailable
	}
	_, err = m.loadWorkspaceCopyLinks(ctx, store, scope, messageID)
	return err
}

// VerifyWorkspaceCopies requires a durable link for each explicit copy.
// Older receipts additionally pin their revision in the source URI.
func (m *IMProjectTurnManager) VerifyWorkspaceCopies(ctx context.Context, messageID string) error {
	sid, ok := types.SessionIDFromContext(ctx)
	if !ok || sid == "" || !workspaceID(messageID) || m == nil || m.db == nil {
		return ErrWorkspaceUnavailable
	}
	store, scope, err := m.deliveryStore(ctx)
	if err != nil || scope.SessionID != sid {
		return ErrWorkspaceUnavailable
	}
	selected, err := m.loadWorkspaceCopyLinks(ctx, store, scope, messageID)
	if err != nil || len(selected) == 0 {
		return err
	}
	return verifyLinkedRevisions(ctx, store, scope, selected)
}

func (m *IMProjectTurnManager) loadWorkspaceCopyLinks(
	ctx context.Context, store *WorkspaceManifestStore, scope WorkspaceScope, messageID string,
) ([]workspaceDelivery, error) {
	const legacy = "workspace-version://"
	var records []types.MessageArtifactRecord
	if err := store.db.WithContext(ctx).Where("session_id = ? AND message_id = ?", scope.SessionID, messageID).
		Where("((source_path LIKE ? AND source_path NOT LIKE ?) OR source_path LIKE ?)", "/workspace/%", "/workspace/output/%", legacy+"%").
		Find(&records).Error; err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	if len(records) == 0 {
		return nil, nil
	}
	var links []workspaceDelivery
	if err := store.db.WithContext(ctx).Where("scope_key=? AND message_id=?", workspaceScopeDigest(scope), messageID).Find(&links).Error; err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	byPosition := make(map[int]workspaceDelivery, len(links))
	for _, link := range links {
		byPosition[link.ArtifactIndex] = link
	}
	selected := make([]workspaceDelivery, 0, len(records))
	for _, record := range records {
		link, ok := byPosition[record.Position]
		if !ok || link.ArtifactSHA256 != record.ContentHash {
			return nil, ErrWorkspaceUnavailable
		}
		if ref, old := strings.CutPrefix(record.SourcePath, legacy); old {
			if revision, _, ok := strings.Cut(ref, "/"); !ok || revision != link.RevisionID {
				return nil, ErrWorkspaceUnavailable
			}
		}
		selected = append(selected, link)
	}
	return selected, nil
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
	ctx = m.withOpenFiles(ctx)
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
	a := workspaceAccess{}
	binding, err := a.resolveIMWorkspaceBinding(ctx, m.db, identity, false)
	if errors.Is(err, ErrWorkspaceNoProject) && !standalone {
		return nil
	}
	if err != nil || !identity.Project || !workspaceID(messageID) {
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
	captureIMManifestSources(ctx, receipt)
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
		// Re-read the native mapping even after pinning the volume. A cached
		// volume identity alone cannot prove that the mapping is still active.
		binding, err := (workspaceAccess{}).resolveIMWorkspaceBinding(ctx, tx, identity, false)
		switch {
		case pinnedKey == "" && errors.Is(err, ErrWorkspaceNoProject) && action == "read" && manifest == nil:
			// Ensure preflights a new project before provisioning its volume.
			// It opens the persisted binding again before returning the store.
		case err != nil || binding.ProjectID != scope.ProjectID || binding.ScopeDigest != workspaceScopeDigest(scope):
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
		case pinnedKey == "":
			pinnedKey = binding.StorageKey
		case pinnedKey != binding.StorageKey:
			return WorkspacePolicyInput{}, ErrWorkspaceUnavailable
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

// A rename keeps the original ID even if the old path becomes available.
func allocateProjectFileID(scope WorkspaceScope, base *WorkspaceManifest, used map[string]bool, rel string) string {
	id := imProjectNewFileID(scope, rel)
	for used[id] || base != nil && slices.ContainsFunc(base.Files, func(f WorkspaceFile) bool { return f.FileID == id }) {
		id = "pf_" + workspaceDigest([]byte("im-project-file:"+uuid.NewString()))
	}
	if used != nil {
		used[id] = true
	}
	return id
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
	ctx = m.withOpenFiles(ctx)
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
	return m.openTurn(ctx, start, guard, grant, pin, true)
}

func (m *IMProjectTurnManager) beginGuarded(ctx context.Context, start IMProjectTurnStart,
	guard *imGuardedSandbox, grant types.IMSandboxGrant, pin SandboxPin,
) (IMProjectTurnSession, error) {
	// Legacy callers supplying an already managed working copy do not own
	// fresh container startup. Production Begin always requests lazy hydration.
	return m.openTurn(ctx, start, guard, grant, pin, IsIMSandboxFreshTurn(ctx))
}

func (m *IMProjectTurnManager) openTurn(ctx context.Context, start IMProjectTurnStart, guard *imGuardedSandbox, grant types.IMSandboxGrant, pin SandboxPin, lazy bool) (IMProjectTurnSession, error) {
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
	// Exclude standalone writes before selecting the base, including calls
	// with the original grant that have not received the Apply context.
	if lazy {
		err = grant.TurnBarrier.ClaimLazyProjectTurn()
	} else {
		err = grant.TurnBarrier.ClaimProjectTurn()
	}
	if err != nil {
		return nil, imProjectStageError("claim", err)
	}
	limits := m.resolveEffectiveProjectLimits(ctx, tenant, pin, guard)
	ctx = types.WithIMProjectLimits(ctx, limits)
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
		if validateProjectCapacityWithLimits(head.Files, limits.MaxProjectBytes, limits.MaxFileBytes) != nil {
			return nil, imProjectStageError("head_limit", ErrWorkspaceUnavailable)
		}
		for _, file := range head.Files {
			if file.Size < 0 || file.Size > limits.MaxFileBytes ||
				file.Size > limits.MaxProjectBytes-restoreBytes {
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
		guard: guard, grant: grant, limits: limits,
		reservationTTL: reservationTTL, renewCtx: context.WithoutCancel(ctx),
		renewParentDone: ctx.Done(), renewStop: make(chan struct{}), abortCh: make(chan struct{}),
	}
	if turn.receipt != nil {
		handle.replayed = turn.receipt
		return handle, nil
	}
	// Recheck cancellation at WorkspaceTurn's final transactional fence too.
	turn.fence = func(call context.Context) error {
		if handle.aborted.Load() {
			return ErrWorkspaceConflict
		}
		if err := start.Fence(call); err != nil {
			return err
		}
		if handle.aborted.Load() {
			return ErrWorkspaceConflict
		}
		return nil
	}
	if lazy {
		if guard == nil {
			_ = turn.Abort(ctx)
			return nil, ErrWorkspaceUnavailable
		}
		handle.direct = newSessionWorkspaceFileStore(handle)
		handle.source = handle.direct.checkSources
		handle.startRenew()
		return handle, nil
	}
	handle.source = func(checkCtx context.Context) error {
		if handle.leaseLost.Load() {
			return errIMLeaseLost
		}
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
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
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

func imPersistentTarget(ctx context.Context, file string) bool {
	if sandbox.IsIMProjectPath(file) {
		return true
	}
	d := sessionFiles(ctx)
	return d != nil && !d.legacy && workspace.IsUnder(file, workspace.Root) &&
		!workspace.IsUnder(file, workspace.InputDir) && !workspace.IsUnder(file, workspace.OutputDir) &&
		!workspace.IsUnder(file, workspace.Root+"/.skills") && !workspace.IsUnder(file, workspace.Root+"/tmp")
}

func (r imProjectToolReader) StatSessionFile(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, error) {
	stat, _, _, err := r.StatSessionFileWithDigest(ctx, sid, file)
	return stat, err
}

// The optional inline body keeps older backends to one download per call.
func (r imProjectToolReader) StatSessionFileWithDigest(ctx context.Context, sid, file string) (*sandbox.RemoteStatEntry, string, []byte, error) {
	if !imPersistentTarget(ctx, file) {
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
	if d := sessionFiles(ctx); d != nil {
		rel, pathErr := d.relative(file)
		_, maxFile := effectiveIMProjectLimits(ctx)
		if limit <= 0 || limit > maxFile {
			return 0, "", sandbox.ErrIMProjectCapacity
		}
		if pathErr != nil {
			return 0, "", sandbox.ErrIMProjectInvalid
		}
		var info WorkspaceFile
		file = projectRoot + "/" + rel
		handled, err := d.withDirect(ctx, sid, func(context.Context, *directWorkspaceOp) error {
			var ok bool
			info, ok = projectFile(d.tree(), rel)
			if !ok {
				return ErrWorkspaceUnavailable
			}
			// working-stat rejects an oversized file as invalid before hashing it.
			if info.Size > limit {
				return sandbox.ErrIMProjectInvalid
			}
			return nil
		})
		if handled {
			if err != nil {
				return 0, "", err
			}
			return info.Size, info.SHA256, nil
		}
	}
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
	if imPersistentTarget(ctx, file) {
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
	if d := sessionFiles(ctx); d != nil {
		rel, pathErr := d.relative(file)
		_, maxFile := effectiveIMProjectLimits(ctx)
		if pathErr != nil || limit <= 0 || limit > maxFile {
			return nil, sandbox.ErrIMProjectInvalid
		}
		var read SessionWorkspaceReadResult
		file = projectRoot + "/" + rel
		handled, err := d.withDirect(ctx, sid, func(call context.Context, _ *directWorkspaceOp) error {
			var err error
			read, err = d.read(call, rel, limit)
			return err
		})
		if handled {
			if err != nil {
				return nil, err
			}
			return read.Data, nil
		}
	}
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
	if d := sessionFiles(ctx); d != nil {
		rel, pathErr := d.relative(file)
		if pathErr != nil {
			return sandbox.ErrIMProjectInvalid
		}
		file = projectRoot + "/" + rel
		handled, err := d.withDirect(ctx, sid, func(call context.Context, op *directWorkspaceOp) error {
			return d.write(call, SessionWorkspaceWriteRequest{RelPath: rel, Data: data, ExpectedSHA256: previous}, false, op)
		})
		if handled {
			return err
		}
	}
	return m.withWorkingProject(ctx, sid, func(call context.Context, store sandbox.WorkingProjectFiles) error {
		return store.WriteWorkingProjectFile(call, sid, file, data, previous)
	})
}

// Apply installs the periodic source checks on the main execution context.
func (t *IMProjectTurn) Apply(ctx context.Context) context.Context {
	if t == nil || ctx == nil {
		return ctx
	}
	if t.limits.MaxProjectBytes > 0 || t.limits.MaxFileBytes > 0 {
		ctx = types.WithIMProjectLimits(ctx, t.limits)
	}
	ctx = t.manager.withOpenFiles(ctx)
	ctx = context.WithValue(ctx, activeIMProjectKey{}, t.grant.TurnBarrier)
	ctx = agent.WithActiveIMProject(ctx, t.grant.TurnBarrier)
	if t.direct != nil {
		ctx = context.WithValue(ctx, sessionWorkspaceKey{}, t.direct)
		if t.direct.legacy {
			ctx = sandbox.WithLegacyIMProject(ctx, t.grant.TurnBarrier)
		}
	}
	return WithIMProjectSourceCheck(ctx, t.source)
}

var errIMLeaseLost = errors.Join(types.ErrIMWorkspaceLeaseLost, ErrWorkspaceConflict)

// A storage failure is retryable while the last committed lease is valid.
// Only the renewal goroutine owns the consecutive failure counter.
func (t *IMProjectTurn) recordRenewFailure(err error, failures int) bool {
	lost := errors.Is(err, ErrWorkspaceConflict) || !time.Now().UTC().Before(t.turn.ExpiresAt())
	logger.Warnf(context.Background(), "[IMWorkspace] renewal failed consecutive=%d lease_lost=%t", failures, lost)
	if !lost {
		return false
	}
	if t.direct != nil {
		t.direct.markFailedWith(errIMLeaseLost)
	} else {
		t.leaseLost.Store(true)
	}
	return true
}

func (t *IMProjectTurn) startRenew() {
	if t == nil || t.turn == nil || t.reservationTTL <= 0 || t.renewCtx == nil || t.renewStop == nil {
		return
	}
	// The cleanup TTL can be shorter than a second. Keep two renewal
	// opportunities before expiry even during a long restore.
	interval := max(t.reservationTTL/3, time.Nanosecond)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		failures := 0
		for {
			select {
			case <-t.renewStop:
				return
			case <-t.renewParentDone:
				return
			case <-t.abortCh:
				return
			case <-ticker.C:
				if t.aborted.Load() {
					return
				}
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
				err := t.turn.Renew(t.renewCtx, t.reservationTTL)
				if err == nil {
					failures = 0
					continue
				}
				if t.aborted.Load() {
					return
				}
				select {
				case <-t.renewStop:
					return
				case <-t.renewParentDone:
					return
				case <-t.abortCh:
					return
				default:
				}
				failures++
				if t.recordRenewFailure(err, failures) {
					return
				}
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

// The channel creates one shared evidence set before the QA and finalization
// contexts diverge. A per-read capture is published only after authorization.
type (
	imArtifactEvidenceKey struct{}
	imArtifactCaptureKey  struct{}
	imArtifactEvidence    struct {
		mu      sync.Mutex
		sources imProjectProvenance
	}
)

func mergeIMArtifactSources(dst *imProjectProvenance, src imProjectProvenance) {
	for _, original := range src.Sources {
		if !slices.Contains(dst.Sources, original) {
			dst.Sources = append(dst.Sources, original)
		}
	}
	for _, ref := range src.SourceRefs {
		if !slices.Contains(dst.SourceRefs, ref) {
			dst.SourceRefs = append(dst.SourceRefs, ref)
		}
	}
}

func (e *imArtifactEvidence) add(src imProjectProvenance) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	next := e.sources
	mergeIMArtifactSources(&next, src)
	if len(next.Sources)+len(next.SourceRefs) > maxIMProjectOutputProofSources {
		return false
	}
	e.sources = next
	return true
}

// CaptureIMOutputProof adds only the server-verified independent or head-only
// receipt. Ordinary project outputs inherit the verified manifest below.
func CaptureIMOutputProof(ctx context.Context, proof IMProjectOutputProof) {
	if dst, _ := ctx.Value(imArtifactCaptureKey{}).(*imProjectProvenance); dst != nil {
		mergeIMArtifactSources(dst, imProjectProvenance{Sources: proof.ProjectSources, SourceRefs: proof.ProjectSourceRefs})
	}
}

func captureIMManifestSources(ctx context.Context, m *WorkspaceManifest) {
	if dst, _ := ctx.Value(imArtifactCaptureKey{}).(*imProjectProvenance); dst != nil {
		for _, f := range m.Files {
			mergeIMArtifactSources(dst, imProjectProvenance{Sources: f.Sources, SourceRefs: f.SourceRefs})
		}
	}
}

// These are already sealed references, not newly staged originals or model
// citations. Recheck their original versions under this project's live policy.
func (t *IMProjectTurn) sealedProvenance(ctx context.Context) (imProjectProvenance, error) {
	p, err := t.projectProvenance(ctx)
	e, _ := ctx.Value(imArtifactEvidenceKey{}).(*imArtifactEvidence)
	if err != nil || e == nil {
		return p, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.sources.Sources)+len(e.sources.SourceRefs) == 0 {
		return p, nil
	}
	m := &WorkspaceManifest{WorkspaceCommit: WorkspaceCommit{Files: []WorkspaceFile{{
		Sources: e.sources.Sources, SourceRefs: e.sources.SourceRefs,
	}}}}
	if _, err := t.store.permit(ctx, t.store.db.WithContext(ctx), t.scope, "read", m); err != nil {
		return imProjectProvenance{}, err
	}
	mergeIMArtifactSources(&p, e.sources)
	sortProjectOriginalRefs(p.Sources)
	sortProjectSourceRefs(p.SourceRefs)
	return p, nil
}

// Recheck staged exports even when no project revision will be created.
func (t *IMProjectTurn) verifyUnchangedOutputs(ctx context.Context) error {
	if evidence, ok := imProjectSourceEvidenceFromContext(ctx); ok && evidence.RequireSourceRevalidation {
		if err := t.grant.TurnBarrier.CheckLease(ctx); err != nil {
			return err
		}
		provenance, err := t.sealedProvenance(ctx)
		if err != nil {
			return err
		}
		proof := IMProjectOutputProof{
			ProjectSources: provenance.Sources, ProjectSourceRefs: provenance.SourceRefs,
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
// and validates the final snapshot, and commits content or path changes.
// An empty working copy cannot clear a project. The barrier stops the
// container last, including when commit validation fails.
func (t *IMProjectTurn) Finish(ctx context.Context) (*WorkspaceManifest, bool, error) {
	if t == nil || t.turn == nil || t.store == nil || t.grant.TurnBarrier == nil {
		return nil, false, ErrWorkspaceUnavailable
	}
	barrier := t.grant.TurnBarrier
	var sealErr error
	if t.direct != nil {
		// Close admission without taking the tree or receipt lock. Abort must
		// remain able to release the reservation while a starter drains.
		t.direct.closeWrites()
		if ctx != nil && ctx.Err() == nil {
			sealErr = barrier.SealProjectWrites(ctx)
			if sealErr == nil || errors.Is(sealErr, types.ErrIMSandboxProjectUnbound) {
				if err := t.direct.waitDirect(ctx); err != nil {
					sealErr = err
				}
			}
		}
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
	if t.aborted.Load() {
		// Abort owns reservation cleanup. Do not delay it behind a second DB call.
		return nil, false, ErrWorkspaceConflict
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
	if t.direct == nil {
		sealErr = barrier.SealProjectWrites(ctx)
		if t.leaseLost.Load() {
			abort()
			return nil, false, errors.Join(ErrWorkspaceUnavailable, sealErr, errIMLeaseLost)
		}
	}
	var (
		result  *WorkspaceManifest
		changed bool
	)
	if errors.Is(sealErr, types.ErrIMSandboxProjectUnbound) {
		err := barrier.SealProjectDirect(ctx, func(call context.Context) error {
			if t.aborted.Load() {
				return ErrWorkspaceConflict
			}
			if t.direct == nil {
				if t.base != nil && len(t.base.Files) != 0 {
					return types.ErrIMSandboxProjectUnbound
				}
				return t.verifyUnchangedOutputs(call)
			}
			// A failed first startup can leave no binding after the drain.
			if t.direct.failed.Load() {
				if t.direct.containerUnavailable.Load() && !t.direct.hasStagedChanges() {
					return ErrIMWorkspaceHydrationFailed
				}
				return t.direct.failure(ErrWorkspaceUnavailable)
			}
			var commitErr error
			result, changed, commitErr = t.finishDirect(call)
			return commitErr
		})
		if err != nil && t.direct != nil && t.direct.failed.Load() {
			err = t.direct.failure(err)
		}
		if !changed {
			abort()
		}
		return result, changed, err
	}
	if t.direct != nil && t.direct.failed.Load() {
		abort()
		if t.direct.containerUnavailable.Load() && !t.direct.hasStagedChanges() {
			return nil, false, ErrIMWorkspaceHydrationFailed
		}
		return nil, false, errors.Join(t.direct.failure(ErrWorkspaceUnavailable), sealErr)
	}
	if sealErr != nil {
		abort()
		return nil, false, sealErr
	}
	err := barrier.SealProject(ctx, func(commitCtx context.Context) error {
		if t.aborted.Load() {
			return ErrWorkspaceConflict
		}
		snapshot, err := t.guard.InspectIMProject(commitCtx, t.scope.SessionID)
		if err != nil {
			return err
		}
		changes, err := t.deltas(commitCtx, snapshot)
		if err != nil {
			return err
		}
		if len(t.mirrored) > 0 {
			changes = t.reserveMirroredChanges(commitCtx, changes)
		}
		if len(changes) == 0 {
			return t.verifyUnchangedOutputs(commitCtx)
		}
		if t.aborted.Load() {
			return ErrWorkspaceConflict
		}
		changes, err = t.retainDeletedSources(commitCtx, changes)
		if err != nil {
			return err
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
	if len(baseByPath) > 0 && len(snapshot.Files) == 0 {
		return nil, fmt.Errorf("IM project deletion is not supported: %s", path.Base(t.base.Files[0].Path))
	}
	if !snapshot.Present && len(snapshot.Files) != 0 {
		return nil, ErrWorkspaceManifest
	}
	maxProj, maxFile := effectiveIMProjectLimits(ctx)
	snapshotMaxProj := maxProj
	if len(t.mirrored) > 0 {
		// Mirrored outputs are optional and may temporarily push the pre-filter
		// container snapshot above policy session_bytes until reserveMirroredChanges
		// drops them in favor of working edits. Still bound by tmpfs headroom.
		if headroom := t.tmpfsHeadroomBytes(); headroom > snapshotMaxProj {
			snapshotMaxProj = headroom
		}
	}
	if len(snapshot.Files) > sandbox.IMMaxProjectFiles || snapshot.TotalBytes < 0 ||
		snapshot.TotalBytes > snapshotMaxProj {
		return nil, ErrWorkspaceManifest
	}
	used := make(map[string]bool)
	seen := make(map[string]bool, len(snapshot.Files))
	var changes []WorkspaceDelta
	type identity struct {
		hash string
		size int64
	}
	added := make(map[identity][]int)
	var provenance imProjectProvenance
	var total int64
	for _, current := range snapshot.Files {
		if t.direct != nil && !t.direct.validMember(current.Path) {
			return nil, ErrWorkspaceManifest
		}
		if seen[current.Path] || !restorableProjectPath(current.Path) ||
			current.Size < 0 || current.Size > maxFile ||
			current.Size > snapshotMaxProj-total ||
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
			provenance, err = t.sealedProvenance(ctx)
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
		fileID, kind := old.FileID, old.Kind
		if !existed {
			fileID, kind = allocateProjectFileID(t.scope, t.base, used, current.Path), "file"
			key := identity{current.SHA256, current.Size}
			added[key] = append(added[key], len(changes))
		}
		body := data
		changes = append(changes, WorkspaceDelta{
			FileID: fileID, Path: current.Path, Kind: kind,
			Size: current.Size, SHA256: current.SHA256,
			Sources:    append([]types.KnowledgeOriginalRef(nil), provenance.Sources...),
			SourceRefs: append([]types.WorkspaceSourceRef(nil), provenance.SourceRefs...),
			Open:       func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(body)), nil },
		})
	}
	if total != snapshot.TotalBytes {
		return nil, ErrWorkspaceManifest
	}
	if t.base == nil {
		return changes, nil
	}
	// Only a one-to-one match identifies a rename. Never guess which of
	// several identical files owns the old ID and its provenance.
	missing := make(map[identity]int)
	for _, old := range t.base.Files {
		if !seen[old.Path] {
			missing[identity{old.SHA256, old.Size}]++
		}
	}
	for _, old := range t.base.Files {
		if seen[old.Path] {
			continue
		}
		key := identity{old.SHA256, old.Size}
		if indexes := added[key]; missing[key] == 1 && len(indexes) == 1 {
			change := &changes[indexes[0]]
			change.FileID, change.Kind = old.FileID, old.Kind
			change.Open = nil // planWithDeps reuses the resource and inherits all old sources.
			continue
		}
		changes = append(changes, WorkspaceDelta{FileID: old.FileID, Delete: true})
	}
	return changes, nil
}

// Project authorization is cumulative across revisions. Carry any last copy
// of a removed file's evidence onto a survivor, without uploading its bytes.
func (t *IMProjectTurn) retainDeletedSources(ctx context.Context, changes []WorkspaceDelta) ([]WorkspaceDelta, error) {
	deleted := make(map[string]bool)
	target := -1
	for i, change := range changes {
		if change.Delete {
			deleted[change.FileID] = true
		} else if target < 0 {
			target = i
		}
	}
	if len(deleted) == 0 {
		return changes, nil
	}
	var carry imProjectProvenance
	retainedSources := make(map[types.KnowledgeOriginalRef]bool)
	retainedRefs := make(map[types.WorkspaceSourceRef]bool)
	dependencies := make(map[string]bool)
	for _, old := range t.base.Files {
		if deleted[old.FileID] {
			continue
		}
		for _, src := range old.Sources {
			retainedSources[src] = true
		}
		for _, ref := range old.SourceRefs {
			retainedRefs[ref] = true
		}
		for id := range old.Dependencies {
			dependencies[id] = true
		}
	}
	for _, change := range changes {
		if change.Delete {
			continue
		}
		for _, src := range change.Sources {
			retainedSources[src] = true
		}
		for _, ref := range change.SourceRefs {
			retainedRefs[ref] = true
		}
	}
	for _, old := range t.base.Files {
		if !deleted[old.FileID] {
			continue
		}
		var missing imProjectProvenance
		for _, src := range old.Sources {
			if !retainedSources[src] {
				missing.Sources = append(missing.Sources, src)
			}
		}
		for _, ref := range old.SourceRefs {
			if !retainedRefs[ref] {
				missing.SourceRefs = append(missing.SourceRefs, ref)
			}
		}
		mergeIMArtifactSources(&carry, missing)
	}
	if target < 0 {
		// A deletion alone produces no content. An accompanying export
		// still needs a sealed proof on the revision used for delivery.
		if evidence, ok := imProjectSourceEvidenceFromContext(ctx); ok && evidence.RequireSourceRevalidation {
			p, err := t.sealedProvenance(ctx)
			if err != nil {
				return nil, err
			}
			for _, src := range p.Sources {
				if !retainedSources[src] {
					mergeIMArtifactSources(&carry, imProjectProvenance{Sources: []types.KnowledgeOriginalRef{src}})
				}
			}
			for _, ref := range p.SourceRefs {
				if !retainedRefs[ref] {
					mergeIMArtifactSources(&carry, imProjectProvenance{SourceRefs: []types.WorkspaceSourceRef{ref}})
				}
			}
		}
		if len(carry.Sources)+len(carry.SourceRefs) == 0 {
			return changes, nil
		}
		// Attaching provenance can change VersionID. Select a file whose
		// version is not pinned by another surviving file.
		i := slices.IndexFunc(t.base.Files, func(f WorkspaceFile) bool {
			return !deleted[f.FileID] && !dependencies[f.FileID]
		})
		if i < 0 {
			return nil, ErrWorkspaceManifest
		}
		survivor := t.base.Files[i]
		target = len(changes)
		changes = append(changes, WorkspaceDelta{
			FileID: survivor.FileID, Path: survivor.Path, Kind: survivor.Kind,
			SHA256: survivor.SHA256, Size: survivor.Size,
		})
	}
	if len(carry.Sources)+len(carry.SourceRefs) == 0 {
		return changes, nil
	}
	change := &changes[target]
	change.Sources = append(change.Sources, carry.Sources...)
	change.SourceRefs = append(change.SourceRefs, carry.SourceRefs...)
	return changes, nil
}

// Abort is idempotent and preserves the last committed revision.
func (t *IMProjectTurn) Abort(ctx context.Context) error {
	if t == nil || t.turn == nil {
		return nil
	}
	t.aborted.Store(true)
	t.abortOnce.Do(func() {
		if t.abortCh != nil {
			close(t.abortCh)
		}
	})
	if t.direct != nil {
		t.direct.closeWrites()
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

// Check the same policy, usage buckets, active holds and physical headroom as
// growReservation. Retained versions already count in usage, so a replacement
// consumes its entire new size, not just the difference from the old file.
func (t *IMProjectTurn) checkMirrorCapacity(ctx context.Context, files []WorkspaceDelta) error {
	if t.turn == nil || t.store == nil {
		return ErrWorkspaceUnavailable
	}
	base := map[string]WorkspaceFile{}
	var total, extra int64
	if t.base != nil {
		for _, f := range t.base.Files {
			base[f.FileID] = f
			total += f.Size
		}
	}
	count := len(base)
	for _, f := range files {
		// Preflight knows only paths. The sealed snapshot also identifies
		// renames and deletions by stable file ID.
		old, exists := base[f.FileID]
		if f.FileID == "" {
			old, exists = projectFile(t.base, f.Path)
		}
		if f.Delete {
			count--
			total -= old.Size
			continue
		}
		if !exists {
			count++
		}
		total += f.Size - old.Size
		if old.SHA256 != f.SHA256 || old.Size != f.Size ||
			slices.ContainsFunc(f.Sources, func(src types.KnowledgeOriginalRef) bool { return !slices.Contains(old.Sources, src) }) ||
			slices.ContainsFunc(f.SourceRefs, func(src types.WorkspaceSourceRef) bool { return !slices.Contains(old.SourceRefs, src) }) {
			extra += f.Size
		}
	}
	maxProj, _ := effectiveIMProjectLimits(ctx)
	if total > maxProj || count > sandbox.IMMaxProjectFiles {
		return sandbox.ErrIMProjectCapacity
	}
	return t.store.within(ctx, t.scope, "stage", func(tx *gorm.DB, h workspaceHead) error {
		if _, err := t.turn.current(ctx, tx, h); err != nil {
			return err
		}
		d, err := t.store.permit(ctx, tx, t.scope, "commit", t.base)
		if err != nil {
			return err
		}
		if limit, ok := d.Limits["max_files"]; ok && int64(count) > limit {
			return ErrWorkspaceUnavailable
		}
		for _, f := range files {
			if f.Size > d.Limits["file_bytes"] {
				return ErrWorkspaceUnavailable
			}
		}
		if err = lockWorkspaceStorage(tx); err != nil {
			return err
		}
		if err = lockWorkspaceUsage(tx, t.scope.TenantID); err != nil {
			return err
		}
		return workspaceCapacity(tx, t.scope, d, extra, nil)
	})
}

// Only the sealed snapshot includes every manual edit. Reserve the final
// batch before Save, omitting optional copies if the working files consumed
// the headroom or another writer acquired it since the preflight.
func (t *IMProjectTurn) reserveMirroredChanges(ctx context.Context, changes []WorkspaceDelta) []WorkspaceDelta {
	var working, optional []WorkspaceDelta
	fold := cases.Fold().String
	occupied := map[string]bool{}
	for _, d := range changes {
		if d.Delete {
			working = append(working, d)
			continue
		}
		if m, ok := t.mirrored[d.Path]; d.Open != nil && ok && m.SHA256 == d.SHA256 && m.Size == d.Size {
			optional = append(optional, d)
		} else {
			working = append(working, d)
			root, _, _ := strings.Cut(d.Path, "/")
			occupied[fold(root)] = true
		}
	}
	if len(optional) == 0 {
		return changes
	}
	kept := optional[:0]
	for _, d := range optional {
		if occupied[fold(d.Path)] {
			logger.Warnf(ctx, "[IM] skipped project copy conflicting with a working file")
			continue
		}
		kept = append(kept, d)
	}
	if len(kept) == 0 {
		return working
	}
	changes = append(working, kept...)
	if t.checkMirrorCapacity(ctx, changes) != nil || t.turn.growReservation(ctx, changes) != nil {
		logger.Warnf(ctx, "[IM] skipped optional project copies at final capacity check")
		return working
	}
	// The upload hold is complete. Save still reserves logical versions
	// once the manifest has resolved inherited sources and dependencies.
	t.turn.uploadsReserved = true
	return changes
}

func (t *IMProjectTurn) matchesWorkingFile(ctx context.Context, sid, name string, wantSize int64, wantDigest string) (matched bool, exists bool) {
	file := "/workspace/project/" + name
	_, maxFile := effectiveIMProjectLimits(ctx)
	size, digest, err := t.guard.StatWorkingProjectFile(ctx, sid, file, maxFile)
	if err != nil {
		// Fall back to bounded read if the backend lacks WorkingProjectFileStatter.
		if errors.Is(err, types.ErrIMSandboxDenied) {
			body, readErr := t.guard.ReadWorkingProjectFile(ctx, sid, file, maxFile)
			if readErr != nil {
				return false, false
			}
			return int64(len(body)) == wantSize && workspaceDigest(body) == wantDigest, true
		}
		return false, false
	}
	return size == wantSize && digest == wantDigest, true
}

// MirrorOutput runs before sealing. Never use an unconditional working write:
// restore is create-only, and replacement requires the pre-turn digest. Both
// helpers enforce NOFOLLOW, the pinned container and live tree quotas.
// If /workspace/<name> already exists in the current turn with identical size
// and SHA-256, treat it as idempotent success while keeping conflict protection
// when content differs.
func (t *IMProjectTurn) MirrorOutput(ctx context.Context, name string, data []byte) error {
	_, maxFile := effectiveIMProjectLimits(ctx)
	if t == nil || ctx == nil || t.guard == nil || t.grant.TurnBarrier == nil ||
		ctx.Value(activeIMProjectKey{}) != t.grant.TurnBarrier || !restorableProjectPath(name) ||
		strings.Contains(name, "/") || int64(len(data)) > maxFile {
		return types.ErrIMSandboxDenied
	}
	digest := workspaceDigest(data)
	candidate := sandbox.IMProjectFile{Path: name, Size: int64(len(data)), SHA256: digest}
	// In-memory mirrors participate in the same cancellable direct drain as
	// file tools. Do not keep the finish lock while rechecking authorization.
	if t.direct != nil {
		if _, err := workspace.IMWorkspaceRelative(name); err != nil || sessionFiles(ctx) != t.direct || types.SharedSandboxSessionIDFromContext(ctx) != "" {
			return types.ErrIMSandboxDenied
		}
		handled, err := t.direct.mirror(ctx, name, data)
		if handled {
			return err
		}
		t.direct.mu.Lock()
		existing, touched := t.direct.staged[name]
		t.direct.mu.Unlock()
		if touched {
			if existing.Size == candidate.Size && existing.SHA256 == digest {
				t.finishMu.Lock()
				if t.mirroredExisting == nil {
					t.mirroredExisting = make(map[string]sandbox.IMProjectFile)
				}
				t.mirroredExisting[name] = candidate
				t.finishMu.Unlock()
				return nil
			}
			return ErrWorkspaceConflict
		}
	}
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
	if t.replayed != nil || t.committed != nil || (t.direct != nil && t.direct.closed.Load()) {
		return ErrWorkspaceConflict
	}
	fold := cases.Fold().String
	key := fold(name)
	var previous string
	var candidates []WorkspaceDelta
	for p, file := range t.mirrored {
		if fold(p) == key {
			if p == name && file.Size == candidate.Size && file.SHA256 == digest {
				return nil
			}
			return ErrWorkspaceConflict
		}
		candidates = append(candidates, WorkspaceDelta{Path: file.Path, Size: file.Size, SHA256: file.SHA256})
	}
	for p, file := range t.mirroredExisting {
		if fold(p) == key {
			if p == name && file.Size == candidate.Size && file.SHA256 == digest {
				return nil
			}
			return ErrWorkspaceConflict
		}
	}
	if t.base != nil {
		for _, old := range t.base.Files {
			if old.Path == name {
				previous = old.SHA256
			} else if folded := fold(old.Path); folded == key || strings.HasPrefix(folded, key+"/") {
				return ErrWorkspaceConflict
			}
		}
	}
	candidates = append(candidates, WorkspaceDelta{Path: name, Size: candidate.Size, SHA256: digest})
	if err := t.checkMirrorCapacity(ctx, candidates); err != nil {
		return err
	}
	sid := t.scope.SessionID
	var writeErr error
	if previous == "" {
		writeErr = t.guard.RestoreIMProjectFile(ctx, sid, name, digest, int64(len(data)), bytes.NewReader(data))
	} else {
		file := "/workspace/project/" + name
		writeErr = t.guard.WriteWorkingProjectFile(ctx, sid, file, data, previous)
	}
	if writeErr != nil {
		if !errors.Is(writeErr, types.ErrIMSandboxDenied) && !errors.Is(writeErr, context.Canceled) {
			if matched, exists := t.matchesWorkingFile(ctx, sid, name, candidate.Size, digest); matched {
				if t.mirroredExisting == nil {
					t.mirroredExisting = make(map[string]sandbox.IMProjectFile)
				}
				t.mirroredExisting[name] = candidate
				return nil
			} else if exists {
				return ErrWorkspaceConflict
			}
		}
		return writeErr
	}
	if t.mirrored == nil {
		t.mirrored = make(map[string]sandbox.IMProjectFile)
	}
	t.mirrored[name] = candidate
	return nil
}

// BindMirroredDelivery records the trusted copy made before the seal. The
// ordinary BindDelivery contract requires identical resource handles, whereas
// downloads have their own retention and must never expose a workspace URL.
func (t *IMProjectTurn) BindMirroredDelivery(ctx context.Context, revisionID, messageID string, index int, artifact types.MessageArtifact) error {
	receipt := t.committedReceipt()
	matched := t.mirrored[artifact.FileName].SHA256 == artifact.ContentHash ||
		t.mirroredExisting[artifact.FileName].SHA256 == artifact.ContentHash
	if receipt == nil || receipt.RevisionID != revisionID || receipt.TurnID != messageID || index < 0 ||
		t.store == nil || artifact.ContentHash == "" || !matched {
		return ErrWorkspaceConflict
	}
	return t.store.within(ctx, t.scope, "bind", func(tx *gorm.DB, h workspaceHead) error {
		return t.bindProjectCopy(ctx, tx, h, artifact.FileName, revisionID, messageID, index, artifact)
	})
}

// HasBaseFile compares a re-export against the pinned, verified base.
func (t *IMProjectTurn) HasBaseFile(rel, digest string) bool {
	file, ok := projectFile(t.base, rel)
	return ok && file.SHA256 == digest
}

// WorkspaceFileChanged compares a committed member with the pinned base,
// so unrelated turns do not repeat large attachment warnings.
func (t *IMProjectTurn) WorkspaceFileChanged(f WorkspaceFile) bool {
	old, ok := projectFile(t.base, f.Path)
	return !ok || old.SHA256 != f.SHA256
}

// ReadWorkspaceDelivery obtains bytes from this turn only. A historical
// revision is immutable and must never fall back to the live working copy.
func (t *IMProjectTurn) ReadWorkspaceDelivery(ctx context.Context, rel, revision string) ([]byte, error) {
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || t.direct == nil || sessionFiles(ctx) != t.direct || g.TurnBarrier != t.grant.TurnBarrier ||
		!g.AllowProject || !g.AllowFileDelivery || types.SharedSandboxSessionIDFromContext(ctx) != "" ||
		!g.TurnBarrier.ProjectWritesOpen() || g.Revalidate(ctx) != nil {
		return nil, ErrWorkspaceUnavailable
	}
	if !t.direct.validMember(rel) {
		return nil, ErrWorkspaceManifest
	}
	if revision == "" {
		_, maxFile := effectiveIMProjectLimits(ctx)
		return t.guard.ReadWorkingProjectFile(ctx, t.scope.SessionID, projectRoot+"/"+rel, maxFile)
	}
	// Historical reads participate in the same admission and drain as
	// direct file operations, even if the turn has hydrated a container.
	if t.direct.failed.Load() || !t.direct.beginDirect() {
		return nil, ErrWorkspaceUnavailable
	}
	defer t.direct.endDirect()
	result, err := t.direct.service.ReadVersion(ctx, t.scope, rel, revision)
	if err != nil || result.RevisionID != revision || t.direct.closed.Load() || t.direct.failed.Load() ||
		g.Revalidate(ctx) != nil || !g.TurnBarrier.ProjectWritesOpen() || g.TurnBarrier.CheckLease(ctx) != nil {
		return nil, ErrWorkspaceUnavailable
	}
	return result.Data, nil
}

// StageOutputDelivery reads a deliverable written under /workspace/output/
// during this turn, mirrors it into the persistent workspace root under its
// basename, and returns the mirrored workspace relative path and bytes so
// deliver_artifact(workspace_path="/workspace/output/<file>") works identically
// to persistent /workspace/<file> delivery.
func (t *IMProjectTurn) StageOutputDelivery(ctx context.Context, outputRel string) (string, []byte, error) {
	g, ok := types.IMSandboxGrantFromContext(ctx)
	if t == nil || t.guard == nil || !ok || t.direct == nil || sessionFiles(ctx) != t.direct || g.TurnBarrier != t.grant.TurnBarrier ||
		!g.AllowProject || !g.AllowFileDelivery || types.SharedSandboxSessionIDFromContext(ctx) != "" ||
		!g.TurnBarrier.ProjectWritesOpen() || g.Revalidate(ctx) != nil {
		return "", nil, ErrWorkspaceUnavailable
	}
	cleaned, err := workspace.IMOutputRelative("output/" + outputRel)
	if err != nil {
		return "", nil, ErrWorkspaceManifest
	}
	targetRel := path.Base(cleaned)
	if !t.direct.validMember(targetRel) {
		return "", nil, ErrWorkspaceManifest
	}
	_, maxFile := effectiveIMProjectLimits(ctx)
	data, err := t.guard.ReadSessionFileBounded(ctx, t.scope.SessionID, sandbox.SessionOutputRoot+"/"+cleaned, maxFile)
	if err != nil {
		return "", nil, err
	}
	if len(data) == 0 || int64(len(data)) > maxFile {
		return "", nil, ErrWorkspaceManifest
	}
	if err := t.MirrorOutput(ctx, targetRel, data); err != nil {
		return "", nil, err
	}
	return targetRel, data, nil
}

// VerifyWorkspaceDelivery prevents a staged selection from silently changing
// when more edits arrive before sealing. Empty revision means the sealed head.
func (t *IMProjectTurn) VerifyWorkspaceDelivery(ctx context.Context, rel, revision, digest string) error {
	if t.direct == nil || !t.direct.closed.Load() || t.grant.TurnBarrier.CheckLease(ctx) != nil {
		return ErrWorkspaceUnavailable
	}
	head := t.HeadRevision()
	if head == "" || !t.direct.validMember(rel) {
		return ErrWorkspaceUnavailable
	}
	if revision == "" {
		revision = head
	}
	// The batch preflight verifies the full head once. At the send boundary
	// re-open only this member, retaining live authority for both revisions.
	m, err := t.store.readVerified(ctx, t.scope, revision, rel)
	if err != nil {
		return err
	}
	f, ok := projectFile(m, rel)
	if !ok || f.SHA256 != digest || f.Size > effectiveIMAttachmentBytes(ctx) {
		return ErrWorkspaceConflict
	}
	if revision != head {
		if err = t.store.within(ctx, t.scope, "read", func(tx *gorm.DB, h workspaceHead) error {
			_, e := t.store.authorizedManifest(ctx, tx, t.scope, h, head, "read")
			return e
		}); err != nil {
			return err
		}
	}
	if t.committedReceipt() == nil {
		if t.turn == nil {
			return ErrWorkspaceUnavailable
		}
		return verifyUnchangedProjectProof(ctx, t.store, t.scope, t.turn.request.TurnID, t.base, t.UnchangedProvenance())
	}
	return t.grant.TurnBarrier.CheckLease(ctx)
}

// BindWorkspaceDelivery links a separately retained download to its exact
// source revision, including an older revision from this same project.
func (t *IMProjectTurn) BindWorkspaceDelivery(ctx context.Context, rel, revision, messageID string, index int, artifact types.MessageArtifact) error {
	if t.VerifyWorkspaceDelivery(ctx, rel, revision, artifact.ContentHash) != nil {
		return ErrWorkspaceConflict
	}
	return t.store.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return t.BindWorkspaceDeliveryTx(ctx, tx, rel, revision, messageID, index, artifact)
	})
}

// BindWorkspaceDeliveryTx joins the message registration transaction. The
// caller preflights immutable bytes before taking DB locks. Recheck live
// authority, membership and the exact persisted download under those locks.
func (t *IMProjectTurn) BindWorkspaceDeliveryTx(ctx context.Context, tx *gorm.DB, rel, revision, messageID string, index int, artifact types.MessageArtifact) error {
	if tx == nil || t.turn == nil || t.turn.request.TurnID != messageID || index < 0 || path.Base(rel) != artifact.FileName ||
		artifact.SourcePath != sandbox.IMWorkspaceSourcePath(rel, sandbox.LegacyIMProject(ctx)) || artifact.FileSize > effectiveIMAttachmentBytes(ctx) ||
		t.direct == nil || !t.direct.closed.Load() || !t.direct.validMember(rel) || t.grant.TurnBarrier.CheckLease(ctx) != nil {
		return ErrWorkspaceConflict
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return ErrWorkspaceConflict
	}
	head := t.HeadRevision()
	if head == "" {
		return ErrWorkspaceConflict
	}
	if revision == "" {
		revision = head
	}
	return t.store.withinTx(ctx, tx, t.scope, "bind", func(tx *gorm.DB, h workspaceHead) error {
		if revision != head {
			if _, err := t.store.authorizedManifest(ctx, tx, t.scope, h, head, "read"); err != nil {
				return err
			}
		}
		return t.bindProjectCopy(ctx, tx, h, rel, revision, messageID, index, artifact)
	})
}

func (t *IMProjectTurn) bindProjectCopy(ctx context.Context, tx *gorm.DB, h workspaceHead, rel, revisionID, messageID string, index int, artifact types.MessageArtifact) error {
	handle, ok := types.ParseResourcePath(artifact.URL)
	if !ok {
		return ErrWorkspaceConflict
	}
	revision, err := t.store.loadMember(ctx, tx, t.scope, h, revisionID, "read", rel)
	if err != nil {
		return err
	}
	member := false
	for _, file := range revision.Files {
		if file.Path == rel && file.Size == artifact.FileSize && file.SHA256 == artifact.ContentHash {
			member = true
			break
		}
	}
	if !member {
		return ErrWorkspaceConflict
	}
	var row types.MessageArtifactRecord
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where(
		"session_id = ? AND message_id = ? AND position = ? AND deleted_at IS NULL",
		t.scope.SessionID, messageID, index).Take(&row).Error; err != nil || row.URL != artifact.URL || row.FileName != artifact.FileName ||
		row.FileSize != artifact.FileSize || row.ContentHash != artifact.ContentHash || row.SourcePath != artifact.SourcePath {
		return ErrWorkspaceConflict
	}
	var obj types.StoredResource
	if err := tx.Where("tenant_id = ? AND handle = ? AND state = ?", t.scope.TenantID, handle, types.ResourceStateActive).Take(&obj).Error; err != nil ||
		obj.Size != row.FileSize || obj.ContentHash != row.ContentHash {
		return ErrWorkspaceUnavailable
	}
	var count int64
	if err := tx.Model(&types.ResourceBinding{}).Where("tenant_id = ? AND resource_id = ? AND owner_type = ? AND owner_id = ? AND relation = ?",
		t.scope.TenantID, obj.ID, types.ResourceOwnerMessage, messageID, types.ResourceRelationArtifact).Count(&count).Error; err != nil || count != 1 {
		return ErrWorkspaceUnavailable
	}
	revision.Delivery = &WorkspaceDeliveryRef{MessageID: messageID, ArtifactIndex: index, SHA256: row.ContentHash}
	if _, err := t.store.permit(ctx, tx, t.scope, "bind", revision); err != nil {
		return err
	}
	link := workspaceDelivery{ScopeKey: h.ScopeKey, RevisionID: revisionID, MessageID: messageID, ArtifactIndex: index, ArtifactSHA256: row.ContentHash}
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&link).Error; err != nil {
		return err
	}
	var saved workspaceDelivery
	if err := tx.Where("message_id = ? AND artifact_index = ?", messageID, index).Take(&saved).Error; err != nil || saved != link {
		return ErrWorkspaceConflict
	}
	return nil
}
