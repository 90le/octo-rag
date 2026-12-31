package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// Resolve only the admitted same-tenant Docker config. A saved pin is a
// storage binding, never a permission; mismatch and read errors fail closed.
func resolveIMSandboxForExecution(
	ctx context.Context,
	resolver sandbox.TenantSandboxResolver,
	fallback sandbox.Manager,
	pinner *SessionSandboxPinner,
	tenantID uint64,
	sessionID,
	configID string,
	policy WorkspaceSandboxPolicy,
	opts ...resolveOption,
) (sandbox.Manager, SandboxPin, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) {
		return sandbox.NewDisabledManager(), SandboxPin{}, nil
	}
	if applyResolveOptions(opts).liteOnly ||
		tenantID != grant.TenantID ||
		sessionID != grant.SessionID ||
		strings.TrimSpace(configID) != grant.ConfigID ||
		pinner == nil {
		return nil, SandboxPin{}, types.ErrIMSandboxDenied
	}
	pin, err := validateIMSandboxPin(ctx, pinner, sessionID, true)
	if err != nil {
		return nil, SandboxPin{}, err
	}
	baseline, ok := imSandboxConfigBaselineFromContext(ctx)
	if !ok {
		return nil, SandboxPin{}, fmt.Errorf("octo sandbox: configuration baseline unavailable: %w", types.ErrIMSandboxDenied)
	}
	current, err := pin.fingerprint()
	if err != nil || current != baseline {
		return nil, SandboxPin{}, types.ErrIMSandboxDenied
	}
	if policy != nil {
		disabled, err := policy.WorkspaceScriptsDisabled(ctx, tenantID)
		if err != nil || disabled {
			return nil, SandboxPin{}, types.ErrIMSandboxDenied
		}
	}
	mgr, err := resolveTenantSandboxForConfig(ctx, resolver, fallback, tenantID, grant.ConfigID, nil)
	if err != nil {
		return nil, SandboxPin{}, err
	}
	backend, ok := mgr.(*sandbox.SessionBoundManager)
	if !ok || backend.GetType() != sandbox.SandboxTypeDocker {
		return nil, SandboxPin{}, errors.New("octo sandbox: isolated Docker manager required")
	}
	if err := backend.RequireIMDiskIsolation(); err != nil {
		return nil, SandboxPin{}, err
	}
	winner, err := pinner.Pin(ctx, sessionID, SandboxPin{ConfigID: grant.ConfigID, TenantID: grant.TenantID})
	if err != nil || winner.ConfigID != grant.ConfigID || winner.TenantOr(grant.TenantID) != grant.TenantID {
		return nil, SandboxPin{}, types.ErrIMSandboxDenied
	}
	if winner.TenantID == 0 {
		// Session pins written before sandbox_config_tenant_id existed have a
		// zero owner, while workspace admission normalizes the owner to the
		// session tenant. Persist the same owner once so both views bind the
		// exact same physical config and legacy sessions stay usable.
		if err := pinner.recordOwner(ctx, sessionID, grant.TenantID); err != nil {
			return nil, SandboxPin{}, types.ErrIMSandboxDenied
		}
		owned, found, readErr := pinner.read(ctx, sessionID)
		if readErr != nil || !found || owned.ConfigID != winner.ConfigID || owned.TenantID != grant.TenantID {
			return nil, SandboxPin{}, types.ErrIMSandboxDenied
		}
		winner = owned
	}
	if _, err := ValidateIMSandboxPin(ctx, pinner, sessionID, false); err != nil {
		return nil, SandboxPin{}, err
	}
	return &imGuardedSandbox{backend: backend, pinner: pinner, configFingerprint: baseline}, winner, nil
}

func (pin validatedIMPin) fingerprint() ([32]byte, error) {
	if pin.config == nil {
		return [32]byte{}, types.ErrIMSandboxDenied
	}
	// Normalize operational knobs that do not weaken sandbox isolation or
	// runtime identity so editing them takes effect on the next turn instead
	// of aborting an active turn.
	normalized := *pin.config
	normalized.DefaultTimeoutSec = 0
	normalized.TerminalIdleDisconnectSec = 0
	normalized.SkillRollout = ""
	normalized.AllocationMode = ""
	normalized.UserSandboxEmptyRetentionDays = nil
	if normalized.Docker != nil {
		dockerCopy := *normalized.Docker
		dockerCopy.IdleTTLSeconds = 0
		normalized.Docker = &dockerCopy
	}
	raw, err := json.Marshal(&normalized)
	if err != nil {
		return [32]byte{}, types.ErrIMSandboxDenied
	}
	return sha256.Sum256(raw), nil
}

// imSandboxPreparationError exposes a fixed stage for safe diagnostics while
// preserving the original error for errors.Is/As and authorization checks.
type imSandboxPreparationError struct {
	stage string
	err   error
}

func (e *imSandboxPreparationError) Error() string                   { return "im sandbox preparation failed" }
func (e *imSandboxPreparationError) Unwrap() error                   { return e.err }
func (e *imSandboxPreparationError) SandboxPreparationStage() string { return e.stage }

func sandboxPreparationError(stage string, err error) error {
	if err == nil {
		return nil
	}
	return &imSandboxPreparationError{stage: stage, err: err}
}

// IsIMSandboxFreshTurn reports that the lock holder stopped the previous
// session container before beginning this turn.
func IsIMSandboxFreshTurn(ctx context.Context) bool {
	s := serviceTurnStateFromContext(ctx)
	return s != nil && s.imSandboxFreshTurn
}

// PrepareIMSandboxTurn must run while holding the IM session turn lock.
// Stopping the old container discards its tmpfs before any new work starts.
func (s *sessionService) PrepareIMSandboxTurn(ctx context.Context) (context.Context, error) {
	prepared, err := s.PrepareIMSandboxContext(ctx, true)
	if err != nil {
		return nil, err
	}
	grant, _ := types.IMSandboxGrantFromContext(prepared)
	prepared, err = prepareIMSandboxBinding(prepared, s.sandboxPinner, s.sandboxResolver, grant.SessionID)
	if err != nil {
		return nil, sandboxPreparationError("reconcile", err)
	}
	return withIMSandboxFreshTurn(prepared, true), nil
}

func withIMSandboxConfigBaseline(ctx context.Context, pinner *SessionSandboxPinner) (context.Context, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) {
		return ctx, nil
	}
	pin, err := validateIMSandboxPin(ctx, pinner, grant.SessionID, true)
	if err != nil {
		return nil, err
	}
	return pin.withBaseline(ctx)
}

func (pin validatedIMPin) withBaseline(ctx context.Context) (context.Context, error) {
	fingerprint, err := pin.fingerprint()
	if err != nil {
		return nil, err
	}
	if previous, ok := imSandboxConfigBaselineFromContext(ctx); ok && previous != fingerprint {
		return nil, types.ErrIMSandboxDenied
	}
	return withIMSandboxConfigBaselineValue(ctx, fingerprint), nil
}

// The workspace policy identifies the allowed sandbox/Skill state. The native
// grant separately rechecks the complete configuration for the running turn.
func withIMSandboxPolicy(ctx context.Context) (context.Context, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) {
		return ctx, nil
	}
	config, ok := imSandboxConfigBaselineFromContext(ctx)
	if !ok || grant.AgentSandboxDigest == "" {
		return nil, types.ErrIMSandboxDenied
	}
	var skills [32]byte
	if grant.AllowSkills {
		var hasSkills bool
		skills, hasSkills = imSkillFingerprintFromContext(ctx)
		if !hasSkills {
			return nil, types.ErrIMSandboxDenied
		}
	}
	material, err := json.Marshal(struct {
		Version                  int
		Tenant                   uint64
		Session, ConfigID, Agent string
		Config, Skills           [32]byte
		Shell, Skill             bool
		Project                  bool `json:"Project,omitempty"`
	}{
		3,
		grant.TenantID,
		grant.SessionID,
		grant.ConfigID,
		grant.AgentSandboxDigest,
		config,
		skills,
		grant.AllowShell,
		grant.AllowSkills,
		grant.AllowProject,
	})
	if err != nil {
		return nil, err
	}
	digest := sha256.Sum256(material)
	next := fmt.Sprintf("%x", digest)
	if previous := types.IMSandboxPolicyFromContext(ctx); previous != "" && previous != next {
		return nil, types.ErrIMSandboxDenied
	}
	return types.WithIMSandboxPolicy(ctx, next), nil
}

// PrepareIMSandboxContext freezes and revalidates the native grant, sandbox
// config and selected Skill snapshot without creating a pin or container.
// Artifact begin may allow an absent pin; every later read must pass false.
// The returned context must be retained for the entire turn.
func (s *sessionService) PrepareIMSandboxContext(ctx context.Context, allowUnpinned bool) (context.Context, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) {
		return nil, errors.New("octo sandbox: execution authorization unavailable")
	}
	if sid, exists := types.SessionIDFromContext(ctx); exists && sid != grant.SessionID {
		return nil, types.ErrIMSandboxDenied
	}
	ctx = types.WithSessionID(ctx, grant.SessionID)
	pin, err := validateIMSandboxPin(ctx, s.sandboxPinner, grant.SessionID, allowUnpinned)
	if err != nil {
		return nil, sandboxPreparationError("pin", err)
	}
	ctx, err = pin.withBaseline(ctx)
	if err != nil {
		return nil, sandboxPreparationError("configuration", err)
	}
	if grant.AllowSkills {
		ctx, err = s.withIMSkillsCheck(ctx, &types.AgentConfig{SkillsEnabled: true})
		if err != nil {
			return nil, sandboxPreparationError("skills", err)
		}
	}
	ctx, err = withIMSandboxPolicy(ctx)
	if err != nil {
		return nil, sandboxPreparationError("policy", err)
	}
	if err = sandbox.RequireIMBoundedOutput(); err != nil {
		return nil, sandboxPreparationError("output_limit", err)
	}
	return ctx, nil
}

// ReconcileIMSandboxBeforeTurn confirms the old bound container is stopped
// before snapshot or execution. The caller must hold a renewable, fenced turn
// lock; a lost lease or unresolved prior daemon must quarantine the session.
// An empty DB pin plus an existing binding is stopped but remains an error.
func ReconcileIMSandboxBeforeTurn(
	ctx context.Context,
	pinner *SessionSandboxPinner,
	resolver sandbox.TenantSandboxResolver,
	sessionID string,
) error {
	_, err := prepareIMSandboxBinding(ctx, pinner, resolver, sessionID)
	return err
}

// Pin the physical address to the authenticated turn before the first
// inspection. Every later manager instance must use the same address.
func prepareIMSandboxBinding(
	ctx context.Context, pinner *SessionSandboxPinner, resolver sandbox.TenantSandboxResolver, sessionID string,
) (context.Context, error) {
	grant, err := ValidateIMSandboxPin(ctx, pinner, sessionID, true)
	if err != nil {
		return nil, err
	}
	if resolver == nil {
		return nil, errors.New("octo sandbox: binding resolver unavailable")
	}
	pin, err := pinner.Read(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	manager, err := resolver.Resolve(ctx, grant.TenantID, grant.ConfigID)
	if err != nil {
		return nil, err
	}
	backend, ok := manager.(*sandbox.SessionBoundManager)
	if !ok || backend.GetType() != sandbox.SandboxTypeDocker {
		return nil, errors.New("octo sandbox: isolated Docker manager required")
	}
	ctx, err = backend.PrepareIMBinding(ctx, sessionID, !pin.IsZero())
	if err != nil {
		return nil, err
	}
	// Never remove an orphan binding where the owning session lacks its
	// authoritative SQL pin. Quiesce still stops it if ownership is proven.
	var checkReplacement func(context.Context) error
	if !pin.IsZero() {
		checkReplacement = func(checkCtx context.Context) error {
			_, err := ValidateIMSandboxPin(checkCtx, pinner, sessionID, false)
			return err
		}
	}
	_, err = backend.QuiesceIMSession(ctx, sessionID, checkReplacement)
	if errors.Is(err, sandbox.ErrIMSandboxNotFound) {
		// A pin can be saved before the first command creates a container.
		// A successful authoritative lookup proving no binding is safe.
		return ctx, nil
	}
	if err != nil {
		if errors.Is(err, sandbox.ErrIMStopUnconfirmed) {
			// Preparation owns no guarded operation yet. Retain a retry in the
			// existing barrier so a stop failure cannot fall through to a
			// released session lock after the turn aborts.
			retainIMStopRetry(ctx, sessionID, func(stopCtx context.Context) error {
				_, retryErr := backend.QuiesceIMSession(stopCtx, sessionID, checkReplacement)
				if errors.Is(retryErr, sandbox.ErrIMSandboxNotFound) {
					return nil
				}
				return retryErr
			})
		}
		return nil, err
	}
	if pin.IsZero() {
		return nil, ErrIMSandboxBaselineNotEmpty
	}
	return ctx, nil
}

func retainIMStopRetry(ctx context.Context, sessionID string, retry func(context.Context) error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || grant.TurnBarrier == nil || retry == nil {
		return
	}
	track, done, err := grant.TurnBarrier.Begin()
	if err != nil {
		return
	}
	track("prepare-stop:"+sessionID, retry)
	done()
}

// ErrIMSandboxBaselineNotEmpty means a pin or underlying session binding
// exists; callers must not treat its previous output as an empty baseline.
var ErrIMSandboxBaselineNotEmpty = errors.New("octo sandbox: existing session binding prevents an empty baseline")

// ValidateIMSandboxEmptyBaseline permits an empty pre-turn snapshot only when
// both the DB pin and authoritative sandbox binding are definitely absent.
// ctx must be prepared by PrepareIMSandboxContext; this function never pins,
// creates, reads files, destroys a container, or substitutes another backend.
func ValidateIMSandboxEmptyBaseline(
	ctx context.Context,
	pinner *SessionSandboxPinner,
	resolver sandbox.TenantSandboxResolver,
	sessionID string,
) error {
	grant, err := ValidateIMSandboxPin(ctx, pinner, sessionID, true)
	if err != nil {
		return err
	}
	if resolver == nil {
		return errors.New("octo sandbox: binding resolver unavailable")
	}
	pin, err := pinner.Read(ctx, sessionID)
	if err != nil {
		return err
	}
	if !pin.IsZero() {
		return ErrIMSandboxBaselineNotEmpty
	}
	manager, err := resolver.Resolve(ctx, grant.TenantID, grant.ConfigID)
	if err != nil {
		return err
	}
	backend, ok := manager.(*sandbox.SessionBoundManager)
	if !ok || backend.GetType() != sandbox.SandboxTypeDocker {
		return errors.New("octo sandbox: isolated Docker manager required")
	}
	_, err = backend.EnsureIMSession(ctx, sessionID, false)
	if errors.Is(err, sandbox.ErrIMSandboxNotFound) {
		// Re-read the SQL state after the binding lookup; a concurrently
		// deleted session or newly written pin is never an empty baseline.
		if _, err = ValidateIMSandboxPin(ctx, pinner, sessionID, true); err != nil {
			return err
		}
		pin, err = pinner.Read(ctx, sessionID)
		if err != nil {
			return err
		}
		if !pin.IsZero() {
			return ErrIMSandboxBaselineNotEmpty
		}
		return nil
	}
	if err == nil {
		return ErrIMSandboxBaselineNotEmpty
	}
	return err
}

type imSkillRevalidator func(context.Context, validatedIMPin) error

func withIMSkillRevalidator(ctx context.Context, check imSkillRevalidator) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imSkillRevalidator = check
	})
}

type imSandboxBackend interface {
	StageIMSkillBatch(context.Context, string, string, string, []sandbox.SessionWorkspaceFile, bool) error
	VerifyIMSkill(context.Context, string, string, string, string) (bool, error)
	sandbox.SessionFileStore
	EnsureIMSession(context.Context, string, bool) (string, error)
	StopIMSession(context.Context, string, string) error
	ExecIMShell(
		context.Context,
		string,
		string,
		string,
		string,
		time.Duration,
		map[string]string,
	) (*sandbox.ExecuteResult, error)
	ListIMSessionFiles(context.Context, string, string) ([]sandbox.RemoteDirEntry, error)
}

type imGuardedSandbox struct {
	backend           imSandboxBackend
	pinner            *SessionSandboxPinner
	configFingerprint [32]byte
}

// WithIMProjectSourceCheck installs the current project manifest verifier on
// the turn context. Every guarded sandbox watch and final read calls it, so a
// revoked document, chunk, Wiki page or original stops the running command.
func WithIMProjectSourceCheck(ctx context.Context, check func(context.Context) error) context.Context {
	if ctx == nil || check == nil {
		return ctx
	}
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		if existing := s.imProjectSourceCheck; existing != nil {
			s.imProjectSourceCheck = func(call context.Context) error {
				if err := existing(call); err != nil {
					return err
				}
				return check(call)
			}
			return
		}
		s.imProjectSourceCheck = check
	})
}

// CheckIMProjectSources runs the current turn's composed server source checks
// (persisted project sources plus any live answer/original provenance).
func CheckIMProjectSources(ctx context.Context) error {
	if ctx == nil {
		return types.ErrIMSandboxDenied
	}
	s := serviceTurnStateFromContext(ctx)
	if s == nil || s.imProjectSourceCheck == nil {
		return nil
	}
	return s.imProjectSourceCheck(ctx)
}

func (m *imGuardedSandbox) revalidate(ctx context.Context, sessionID string) error {
	if err := types.CheckOriginalInputs(ctx); err != nil {
		return imProbeError(err)
	}
	if s := serviceTurnStateFromContext(ctx); s != nil && s.imProjectSourceCheck != nil {
		if err := s.imProjectSourceCheck(ctx); err != nil {
			return imProbeError(err)
		}
	}
	pin, err := revalidateIMSandboxPin(ctx, m.pinner, sessionID)
	if err != nil {
		return err
	}
	fingerprint, err := pin.fingerprint()
	if err != nil || fingerprint != m.configFingerprint {
		return types.ErrIMSandboxDenied
	}
	if pin.grant.AllowSkills {
		verifier, ok := imSkillRevalidatorFromContext(ctx)
		if !ok || verifier == nil {
			return fmt.Errorf("octo sandbox: Skill authorization unavailable: %w", types.ErrIMSandboxDenied)
		}
		if err := verifier(ctx, pin); err != nil {
			return err
		}
	}
	return nil
}

type imGuardKind int

const (
	imGuardGeneral imGuardKind = iota
	imGuardProjectWrite
	imGuardProjectRead
	imGuardProbe
)

// The barrier keeps only the last stop callback per ID. Different guards
// (including frozen project readers) must therefore share one release.
type imTurnPinKey struct {
	barrier *types.IMSandboxTurnBarrier
	id      string
}

type imTurnPin struct {
	init           sync.Once
	release        func()
	writeAttempted atomic.Bool
}

var imTurnPins sync.Map // imTurnPinKey -> *imTurnPin

func (m *imGuardedSandbox) pinTurnContainer(key imTurnPinKey, mayWrite bool) *imTurnPin {
	pinner, ok := m.backend.(interface{ PinIMContainer(string) func() })
	if !ok || key.id == "" {
		return nil
	}
	value, _ := imTurnPins.LoadOrStore(key, &imTurnPin{})
	pin := value.(*imTurnPin)
	pin.init.Do(func() {
		unpin := pinner.PinIMContainer(key.id)
		pin.release = sync.OnceFunc(func() {
			imTurnPins.Delete(key)
			unpin()
		})
	})
	if mayWrite {
		pin.writeAttempted.Store(true)
	}
	return pin
}

func (d *SessionWorkspaceFileStore) hasStagedChanges() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.staged) != 0
}

func (m *imGuardedSandbox) guard(ctx context.Context, sessionID string) (context.Context, string, func(), error) {
	return m.guardKind(ctx, sessionID, imGuardGeneral)
}

func imBindingLost(err error) bool {
	return errors.Is(err, sandbox.ErrBoundSandboxChanged) || errors.Is(err, sandbox.ErrIMSandboxNotFound) ||
		errors.Is(err, sandbox.ErrIMStopUnconfirmed) || errors.Is(err, types.ErrIMSandboxProjectBinding) ||
		errors.Is(err, types.ErrIMWorkspaceContainerLost)
}

func imBoundOperationError(ctx context.Context, err error) error {
	if imBindingLost(err) {
		return imContainerLost(ctx, err)
	}
	return err
}

// Only call for the already-bound backend, never for admission, startup or
// an authorization check. Optional output snapshots may time out harmlessly.
func imContainerLost(ctx context.Context, err error) error {
	if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, types.ErrIMSandboxDenied) ||
		errors.Is(err, types.ErrIMWorkspaceLeaseLost) || sandbox.IMOutputSnapshotExpired(ctx) {
		return err
	}
	cause := types.ErrIMWorkspaceContainerLost
	if d := sessionFiles(ctx); d != nil {
		d.markFailedWith(cause)
		cause = d.failureCause()
	}
	if errors.Is(err, cause) {
		return errors.Join(types.ErrIMSandboxDenied, err)
	}
	return errors.Join(types.ErrIMSandboxDenied, cause, err)
}

func (m *imGuardedSandbox) guardKind(
	ctx context.Context, sessionID string, kind imGuardKind,
) (context.Context, string, func(), error) {
	var done func()
	// Probes require the same authorization as general tools.
	probe := kind == imGuardProbe
	snapshot := probe && sandbox.IsIMOutputSnapshot(ctx)
	if probe {
		kind = imGuardGeneral
	}
	success, containerAttempt := false, false
	defer func() {
		if success {
			return
		}
		// Admission errors affect only this call. Publish a failed container
		// attempt before releasing the barrier so Finish cannot commit it as text.
		if containerAttempt && (!snapshot || !sandbox.IMOutputSnapshotExpired(ctx)) {
			if d := sessionFiles(ctx); d != nil {
				d.markFailed()
			}
		}
		if done != nil {
			done()
		}
	}()
	if err := types.CheckSharedSandboxCaller(ctx); err != nil {
		return nil, "", nil, err
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || grant.TurnBarrier == nil {
		return nil, "", nil, types.ErrIMSandboxDenied
	}
	// Project capability is a narrow transfer permission. It never widens
	// generic session directory, listing or file operations that previously
	// required Shell or Skill authorization.
	if kind == imGuardGeneral && !grant.AllowShell && !grant.AllowSkills {
		return nil, "", nil, types.ErrIMSandboxDenied
	}
	if kind != imGuardGeneral && !grant.AllowProject {
		return nil, "", nil, types.ErrIMSandboxDenied
	}
	var (
		track func(string, func(context.Context) error)
		err   error
	)
	projectActive := grant.AllowProject
	// A raw grant shares the barrier but lacks the staged tree. It must
	// never consume the one-shot start or access the working copy.
	overlay := sessionFiles(ctx)
	if kind != imGuardProjectRead {
		if overlay != nil && (overlay.owner == nil || overlay.owner.grant.TurnBarrier != grant.TurnBarrier || !projectActive) {
			return nil, "", nil, types.ErrIMSandboxDenied
		}
		if overlay == nil && grant.TurnBarrier.RequiresProjectHydration() {
			return nil, "", nil, types.ErrIMSandboxDenied
		}
	}
	starter := false
	switch {
	case kind == imGuardProjectRead:
		track, done, err = grant.TurnBarrier.BeginProjectRead()
	case projectActive:
		// Shell, Skill and project operations all enter the same working copy.
		track, done, starter, err = grant.TurnBarrier.BeginGuardedProjectStart(ctx, overlay != nil)
	default:
		track, done, err = grant.TurnBarrier.Begin()
		if err == nil && grant.TurnBarrier.RequiresProjectHydration() {
			return nil, "", nil, types.ErrIMSandboxDenied
		}
	}
	if err != nil {
		return nil, "", nil, err
	}
	if starter {
		defer func() {
			if !containerAttempt {
				grant.TurnBarrier.CancelProjectAdmission()
			}
		}()
	}
	frozenProjectID := ""
	boundProjectID := ""
	projectBound := false
	switch kind {
	case imGuardProjectRead:
		frozenProjectID, projectBound = grant.TurnBarrier.ProjectSandboxID()
		if !projectBound || frozenProjectID == "" {
			return nil, "", nil, types.ErrIMSandboxProjectUnbound
		}
		boundProjectID = frozenProjectID
	case imGuardProjectWrite:
		boundProjectID, projectBound = grant.TurnBarrier.ProjectSandboxID()
	case imGuardGeneral:
		if projectActive {
			boundProjectID, projectBound = grant.TurnBarrier.ProjectSandboxID()
		}
	}
	// Optional metadata reads must never consume the project's one-shot
	// start, perform hydration, or create a fresh workspace.
	if snapshot && projectActive && !projectBound {
		return nil, "", nil, sandbox.ErrIMSandboxNotFound
	}
	if err = m.revalidate(ctx, sessionID); err != nil {
		if overlay != nil && overlay.failed.Load() {
			return nil, "", nil, errors.Join(types.ErrIMSandboxDenied, err)
		}
		return nil, "", nil, err
	}
	if err = grant.TurnBarrier.CheckLease(ctx); err != nil {
		if overlay != nil && errors.Is(err, ErrWorkspaceConflict) && ctx.Err() == nil {
			overlay.markFailedWith(errIMLeaseLost)
			return nil, "", nil, overlay.failure(err)
		}
		return nil, "", nil, err
	}
	lookupCtx := ctx
	create := !snapshot
	if snapshot {
		lookupCtx = sandbox.WithIMRequireRunning(ctx)
	}
	switch {
	case kind == imGuardProjectRead:
		create = false
		lookupCtx = sandbox.WithIMRequireRunning(
			sandbox.WithIMExpectedSandbox(ctx, sessionID, frozenProjectID),
		)
	case projectBound:
		// Once the turn has bound one container, another project write may
		// not create, restart or resume a replacement with a fresh tmpfs.
		create = false
		lookupCtx = sandbox.WithIMRequireRunning(
			sandbox.WithIMExpectedSandbox(ctx, sessionID, boundProjectID),
		)
	}
	if err = ctx.Err(); err != nil {
		return nil, "", nil, err
	}
	if overlay != nil && overlay.failed.Load() {
		if overlay.containerUnavailable.Load() {
			return nil, "", nil, ErrIMWorkspaceHydrationFailed
		}
		return nil, "", nil, overlay.failure(types.ErrIMSandboxDenied)
	}
	projectIO := projectActive && kind != imGuardProjectRead
	// Even a listing can create a container before inspection fails. Once
	// creation is attempted the one-shot admission must stay consumed.
	containerAttempt = projectIO
	sandboxID, err := m.backend.EnsureIMSession(lookupCtx, sessionID, create)
	if err != nil {
		if probe && projectBound && !create {
			// Never mask a lost binding after a possible write. Without a
			// tracked pin we cannot prove that the turn was read-only.
			value, tracked := imTurnPins.Load(imTurnPinKey{grant.TurnBarrier, boundProjectID})
			containerAttempt = !tracked || value.(*imTurnPin).writeAttempted.Load()
		}
		if projectBound && (containerAttempt || imBindingLost(err)) {
			err = imContainerLost(ctx, err)
		}
		return nil, "", nil, err
	}
	if projectBound && sandboxID != boundProjectID {
		return nil, "", nil, imContainerLost(ctx, types.ErrIMSandboxProjectBinding)
	}
	safeBase := ctx
	if kind != imGuardGeneral || projectActive || snapshot {
		safeBase = sandbox.WithIMRequireRunning(ctx)
	}
	if overlay != nil && overlay.legacy {
		safeBase = sandbox.WithLegacyIMProject(safeBase, grant.TurnBarrier)
	}
	safe := sandbox.WithIMExpectedSandbox(safeBase, sessionID, sandboxID)
	pin := m.pinTurnContainer(imTurnPinKey{grant.TurnBarrier, sandboxID}, projectIO && !probe)
	track(sandboxID, func(context.Context) error {
		if pin != nil {
			defer pin.release()
		}
		return m.backend.StopIMSession(safe, sessionID, sandboxID)
	})
	if projectActive && kind != imGuardProjectRead {
		verify := func(checkCtx context.Context) error {
			if err := m.revalidate(checkCtx, sessionID); err != nil {
				return err
			}
			checkCtx = sandbox.WithIMRequireRunning(
				sandbox.WithIMExpectedSandbox(checkCtx, sessionID, sandboxID),
			)
			checkedID, err := m.backend.EnsureIMSession(checkCtx, sessionID, false)
			if err != nil {
				return errors.Join(types.ErrIMSandboxDenied, imContainerLost(checkCtx, err))
			}
			if checkedID != sandboxID {
				return imContainerLost(checkCtx, types.ErrIMSandboxProjectBinding)
			}
			return nil
		}
		if !projectBound {
			if err = grant.TurnBarrier.BindProjectSandbox(sandboxID, verify); err != nil {
				return nil, "", nil, m.stopAfterRevocation(safe, sessionID, sandboxID, err)
			}
			if starter && IsIMSandboxFreshTurn(ctx) {
				// Turn preparation confirmed the old container stopped and this
				// is the unique first operation. Start it here, before any
				// helper can run with a non-strict context. All actual project
				// operations below remain strict and may never restart a lost
				// working copy.
				startCtx := sandbox.WithIMExpectedSandbox(ctx, sessionID, sandboxID)
				if err = startIMProjectSession(startCtx, m.backend, sessionID, sandboxID); err != nil {
					return nil, "", nil, m.stopAfterRevocation(safe, sessionID, sandboxID, err)
				}
			}
		}
	}
	if containerAttempt && !projectBound {
		if err = grant.TurnBarrier.MarkProjectSandboxStarted(sandboxID); err != nil {
			return nil, "", nil, m.stopAfterRevocation(safe, sessionID, sandboxID, err)
		}
		// Only the caller that established the running binding hydrates it.
		// Source checks on delegated contexts must never initiate a transfer.
		if overlay != nil {
			// Binding blocks new direct edits. Wait for any earlier writer
			// before hydration transfers staged bytes out of the overlay.
			if probe && pin != nil && overlay.hasStagedChanges() {
				pin.writeAttempted.Store(true)
			}
			if err = overlay.beforeSandboxIO(overlay.manifestContext(safe)); err != nil {
				// Hydration runs its own authorization watch and stops on failure.
				return nil, "", nil, err
			}
		}
	}
	if err = m.revalidate(ctx, sessionID); err != nil {
		if snapshot && sandbox.IMOutputSnapshotExpired(ctx) && errors.Is(err, context.DeadlineExceeded) {
			return nil, "", nil, err
		}
		return nil, "", nil, m.stopAfterRevocation(safe, sessionID, sandboxID, err)
	}
	success = true
	return safe, sandboxID, done, nil
}

type imSessionStarter interface {
	StartIMSession(context.Context, string, string) error
}

func startIMProjectSession(ctx context.Context, backend imSandboxBackend, sessionID, sandboxID string) error {
	starter, ok := backend.(imSessionStarter)
	if !ok {
		return errors.New("octo sandbox: project container start is unavailable")
	}
	return starter.StartIMSession(ctx, sessionID, sandboxID)
}

// Even a failed read can reveal that a running turn has lost authority.
// Stop only the tracked container; the turn barrier still verifies cleanup.
func (m *imGuardedSandbox) stopAfterRevocation(ctx context.Context, sid, id string, err error) error {
	if stopErr := m.backend.StopIMSession(ctx, sid, id); stopErr != nil {
		return errors.Join(err, sandbox.ErrIMStopUnconfirmed)
	}
	return err
}

// A command may outlive its admission. Poll the current native grant, pin,
// Agent and Skill state. Denials cancel immediately on detection. Only
// consecutive probe deadlines have a bounded retry allowance. The
// Docker backend stops and inspects the exact container on cancellation.
// This bounds detection latency but does not promise immediate revocation.
const (
	imRevalidationInterval    = 5 * time.Second
	imRevalidationTimeout     = 5 * time.Second
	imRevalidationMaxTimeouts = 2
)

func (m *imGuardedSandbox) withAuthorizationWatch(
	ctx context.Context,
	sid,
	id string,
	stopOnCancel bool,
	run func(context.Context) error,
) error {
	runCtx, cancel := context.WithCancel(ctx)
	finished := make(chan error, 1)
	defer cancel()
	go func() {
		err := watchIMAuthorizationWithRetries(runCtx, imRevalidationInterval, imRevalidationTimeout,
			imRevalidationMaxTimeouts, cancel, func(checkCtx context.Context) error {
				return m.revalidate(checkCtx, sid)
			})
		if errors.Is(err, context.DeadlineExceeded) && sandbox.IMOutputSnapshotExpired(ctx) {
			err = nil
		}
		if err != nil {
			err = m.stopAfterRevocation(ctx, sid, id, err)
			err = fmt.Errorf("octo sandbox: authorization changed or could not be checked: %w", err)
		}
		finished <- err
	}()
	// This is also the final dispatch point for WorkingProjectFiles.
	// A child can expire while the guard is inspecting the container.
	err := types.CheckSharedSandboxCaller(runCtx)
	if err == nil {
		err = run(runCtx)
	}
	cancel()
	if checkErr := <-finished; checkErr != nil {
		// Never expose a failed command's stderr after revocation. Preserve
		// only the fact that Docker termination was not confirmed.
		if errors.Is(err, sandbox.ErrIMStopUnconfirmed) {
			return errors.Join(checkErr, sandbox.ErrIMStopUnconfirmed)
		}
		return checkErr
	}
	if stopOnCancel && ctx.Err() != nil {
		err = errors.Join(err, ctx.Err())
		if stopErr := m.backend.StopIMSession(ctx, sid, id); stopErr != nil {
			err = errors.Join(err, sandbox.ErrIMStopUnconfirmed)
		}
	}
	if authErr := m.revalidate(ctx, sid); authErr != nil {
		if ctx.Err() == nil {
			authErr = m.stopAfterRevocation(ctx, sid, id, authErr)
		}
		if errors.Is(err, sandbox.ErrIMStopUnconfirmed) {
			return errors.Join(authErr, sandbox.ErrIMStopUnconfirmed)
		}
		return authErr
	}
	return imBoundOperationError(ctx, err)
}

// The generic shell tool cleans work_dir before dispatch. Check the raw
// components on unified turns before that normalization can erase "..".
type imProjectShellTool struct{ *tools.ShellExecTool }

func (t imProjectShellTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var input struct {
		WorkDir string `json:"work_dir"`
	}
	if json.Unmarshal(args, &input) == nil && invalidIMWorkDir(input.WorkDir) {
		return &types.ToolResult{Error: "Invalid IM work_dir: use a directory without parent traversal."}, nil
	}
	return t.ShellExecTool.Execute(ctx, args)
}

func invalidIMWorkDir(dir string) bool {
	return strings.Contains("/"+strings.TrimSpace(dir)+"/", "/../") || strings.ContainsAny(dir, "\\\x00")
}

// A unified working copy has one fixed alias pointing back to its root. Map
// only that component, without following links or changing bootstrap rules.
func imShellWorkDir(ctx context.Context, dir string) (string, error) {
	if d := sessionFiles(ctx); d == nil || d.legacy || dir == "" {
		return dir, nil
	}
	if invalidIMWorkDir(dir) {
		return "", sandbox.ErrIMProjectInvalid
	}
	clean := path.Clean(strings.TrimSpace(dir))
	if clean == sandbox.SessionProjectRoot {
		return sandbox.SessionWorkspaceRoot, nil
	}
	if suffix, ok := strings.CutPrefix(clean, sandbox.SessionProjectRoot+"/"); ok {
		return sandbox.SessionWorkspaceRoot + "/" + suffix, nil
	}
	return dir, nil
}

func (m *imGuardedSandbox) execWatched(
	ctx context.Context,
	sid,
	id,
	command,
	workDir string,
	timeout time.Duration,
	env map[string]string,
) (*sandbox.ExecuteResult, error) {
	var result *sandbox.ExecuteResult
	err := m.withAuthorizationWatch(ctx, sid, id, true, func(runCtx context.Context) error {
		var err error
		result, err = m.backend.ExecIMShell(runCtx, sid, id, command, workDir, timeout, env)
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (m *imGuardedSandbox) GetType() sandbox.SandboxType  { return sandbox.SandboxTypeDocker }
func (m *imGuardedSandbox) GetSandbox() sandbox.Sandbox   { return nil }
func (m *imGuardedSandbox) Cleanup(context.Context) error { return nil }
func (m *imGuardedSandbox) Execute(context.Context, *sandbox.ExecuteConfig) (*sandbox.ExecuteResult, error) {
	return nil, errors.New("octo sandbox: use the guarded session execution capability")
}
func (m *imGuardedSandbox) SessionShellExecutor() sandbox.SessionShellExecutor { return m }
func (m *imGuardedSandbox) SessionFileStore() sandbox.SessionFileStore         { return m }
func (m *imGuardedSandbox) SessionWorkspaceLayout(context.Context, string) (sandbox.WorkspaceLayout, error) {
	return sandbox.RemoteWorkspaceLayout(), nil
}

func (m *imGuardedSandbox) ExecShellCommand(
	ctx context.Context,
	sid,
	command,
	workDir string,
	timeout time.Duration,
	env map[string]string,
) (*sandbox.ExecuteResult, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowShell {
		return nil, types.ErrIMSandboxDenied
	}
	workDir, err := imShellWorkDir(ctx, workDir)
	if err != nil {
		return nil, err
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return nil, err
	}
	defer done()
	return m.execWatched(safe, sid, id, command, workDir, timeout, env)
}

// ExecApprovedSkill is reachable only through the package-script tool.
func (m *imGuardedSandbox) ExecApprovedSkill(
	ctx context.Context,
	sid,
	command,
	workDir string,
	timeout time.Duration,
	env map[string]string,
) (*sandbox.ExecuteResult, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowSkills {
		return nil, types.ErrIMSandboxDenied
	}
	workDir, err := imShellWorkDir(ctx, workDir)
	if err != nil {
		return nil, err
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return nil, err
	}
	defer done()
	return m.execWatched(safe, sid, id, command, workDir, timeout, env)
}

// Hold the turn barrier and watch grant, binding and version throughout I/O.
func (m *imGuardedSandbox) withSkillStage(
	ctx context.Context, sid string, run func(context.Context, string) error,
) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowSkills || !sandbox.IsIMSkillStaging(ctx) {
		return types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return m.withAuthorizationWatch(safe, sid, id, true, func(call context.Context) error {
		return run(call, id)
	})
}

func (m *imGuardedSandbox) StageIMSkillBatch(
	ctx context.Context, sid, dir string, files []sandbox.SessionWorkspaceFile, first bool,
) error {
	return m.withSkillStage(ctx, sid, func(call context.Context, id string) error {
		return m.backend.StageIMSkillBatch(call, sid, id, dir, files, first)
	})
}

func (m *imGuardedSandbox) VerifyIMSkill(ctx context.Context, sid, dir, digest string) (bool, error) {
	var intact bool
	err := m.withSkillStage(ctx, sid, func(call context.Context, id string) error {
		var err error
		intact, err = m.backend.VerifyIMSkill(call, sid, id, dir, digest)
		return err
	})
	return intact && err == nil, err
}

func (m *imGuardedSandbox) EnsureSessionDir(ctx context.Context, sid, p string) error {
	if sandbox.IsIMProjectPath(p) {
		return types.ErrIMSandboxDenied
	}
	safe, _, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return m.backend.EnsureSessionDir(safe, sid, p)
}

func (m *imGuardedSandbox) ListSessionFiles(ctx context.Context, sid, p string) ([]sandbox.RemoteDirEntry, error) {
	return m.listSessionFiles(ctx, sid, p, false)
}

func (m *imGuardedSandbox) listSessionFiles(ctx context.Context, sid, p string, projectOnly bool) ([]sandbox.RemoteDirEntry, error) {
	safe, id, done, err := m.guardKind(ctx, sid, imGuardProbe)
	if err != nil {
		return nil, err
	}
	defer done()
	var items []sandbox.RemoteDirEntry
	err = m.withAuthorizationWatch(safe, sid, id, false, func(runCtx context.Context) error {
		var e error
		if lister, ok := m.backend.(interface {
			ListIMProjectFiles(context.Context, string) ([]sandbox.RemoteDirEntry, error)
		}); ok && projectOnly && p == sandbox.SessionWorkspaceRoot {
			items, e = lister.ListIMProjectFiles(runCtx, sid)
		} else {
			items, e = m.backend.ListIMSessionFiles(runCtx, sid, p)
		}
		return e
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func (m *imGuardedSandbox) StatSessionFile(ctx context.Context, sid, p string) (*sandbox.RemoteStatEntry, error) {
	if len(p) > 4096 {
		return nil, errors.New("octo sandbox: path is too long")
	}
	safe, id, done, err := m.guardKind(ctx, sid, imGuardProbe)
	if err != nil {
		return nil, err
	}
	defer done()
	var item *sandbox.RemoteStatEntry
	err = m.withAuthorizationWatch(safe, sid, id, true, func(runCtx context.Context) error {
		var e error
		item, e = m.backend.StatSessionFile(runCtx, sid, p)
		return e
	})
	if err != nil {
		return nil, err
	}
	return item, nil
}

const imMaxSandboxReadFileBytes int64 = 8 << 20

// ReadSessionFile serves tools. Approved packages use separate digest checks.
// Images (e.g. visual QA sheets and generated charts) routinely exceed the 256 KiB
// shell stdout cap, so read_file permits up to 8 MiB while shell output stays 256 KiB.
func (m *imGuardedSandbox) ReadSessionFile(ctx context.Context, sid, p string) ([]byte, error) {
	return m.readSessionFileBounded(ctx, sid, p, imMaxSandboxReadFileBytes, false)
}

// ReadSessionFileBounded is the artifact collector capability. It permits
// only a canonical path under this session's output root and requires the
// provider's component-by-component NOFOLLOW implementation. The caller must
// separately authorize file delivery immediately before publishing.
func (m *imGuardedSandbox) ReadSessionFileBounded(ctx context.Context, sid, p string, maxBytes int64) ([]byte, error) {
	return m.readSessionFileBounded(ctx, sid, p, maxBytes, true)
}

const imMaxFileDeliveryBytes int64 = 20 << 20

func (m *imGuardedSandbox) readSessionFileBounded(
	ctx context.Context,
	sid,
	p string,
	maxBytes int64,
	outputOnly bool,
) ([]byte, error) {
	limit := effectiveIMAttachmentBytes(ctx)
	if outputOnly && sessionFiles(ctx) != nil {
		_, maxFile := effectiveIMProjectLimits(ctx)
		limit = max(maxFile, limit)
	}
	if maxBytes <= 0 || maxBytes > limit || len(p) > 4096 || strings.ContainsAny(p, "\\\x00") {
		return nil, errors.New("octo sandbox: invalid bounded file read")
	}
	if outputOnly && (!path.IsAbs(p) || path.Clean(p) != p || !strings.HasPrefix(p, sandbox.SessionOutputRoot+"/")) {
		return nil, errors.New("octo sandbox: file must be under this session's output directory")
	}
	safe, id, done, err := m.guardKind(ctx, sid, imGuardProbe)
	if err != nil {
		return nil, err
	}
	defer done()
	// Docker's raw stream cap includes framing; the provider independently
	// enforces maxBytes and no-follow resolution before returning content.
	safe, err = sandbox.WithIMDockerOutputLimit(safe, maxBytes+1)
	if err != nil {
		return nil, err
	}
	reader, ok := any(m.backend).(interface {
		ReadSessionFileBounded(context.Context, string, string, int64) ([]byte, error)
	})
	if !ok {
		return nil, errors.New("octo sandbox: bounded file reading is unavailable")
	}
	var data []byte
	err = m.withAuthorizationWatch(safe, sid, id, true, func(runCtx context.Context) error {
		var e error
		data, e = reader.ReadSessionFileBounded(runCtx, sid, p, maxBytes)
		return e
	})
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, errors.New("octo sandbox: file exceeded bounded read limit")
	}
	return data, nil
}

func (m *imGuardedSandbox) WriteSessionInputFile(ctx context.Context, sid, p string, data []byte) error {
	safe, _, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return m.backend.WriteSessionInputFile(safe, sid, p, data)
}

func (m *imGuardedSandbox) WriteSessionWorkspaceFile(ctx context.Context, sid, p string, data []byte) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowShell {
		return types.ErrIMSandboxDenied
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	if err := types.CheckSharedSandboxCaller(safe); err != nil {
		return err
	}
	if types.SharedSandboxSessionIDFromContext(ctx) != "" {
		return m.withAuthorizationWatch(safe, sid, id, true, func(call context.Context) error {
			return m.backend.WriteSessionWorkspaceFile(call, sid, p, data)
		})
	}
	return imBoundOperationError(safe, m.backend.WriteSessionWorkspaceFile(safe, sid, p, data))
}

func (m *imGuardedSandbox) WriteSessionWorkspaceFiles(
	ctx context.Context,
	sid string,
	files []sandbox.SessionWorkspaceFile,
) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || (!grant.AllowShell && (!grant.AllowSkills || !sandbox.IsIMSkillStaging(ctx))) {
		return types.ErrIMSandboxDenied
	}
	safe, _, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	if err := types.CheckSharedSandboxCaller(safe); err != nil {
		return err
	}
	return imBoundOperationError(safe, m.backend.WriteSessionWorkspaceFiles(safe, sid, files))
}

func (m *imGuardedSandbox) RemoveSessionInputPath(ctx context.Context, sid, p string) error {
	safe, _, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	return m.backend.RemoveSessionInputPath(safe, sid, p)
}

var (
	_ sandbox.Manager                   = (*imGuardedSandbox)(nil)
	_ sandbox.SessionCapabilityProvider = (*imGuardedSandbox)(nil)
	_ sandbox.SessionFileStore          = (*imGuardedSandbox)(nil)
)

func (m *imGuardedSandbox) WriteSessionWorkspaceFileIfMatch(ctx context.Context, sid, file string, data []byte, expected string) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowShell || grant.SessionID != sid {
		return types.ErrIMSandboxDenied
	}
	writer, ok := m.backend.(sandbox.AtomicSessionFileWriter)
	if !ok {
		return sandbox.ErrSandboxCASUnsupported
	}
	safe, id, done, err := m.guard(ctx, sid)
	if err != nil {
		return err
	}
	defer done()
	if err := types.CheckSharedSandboxCaller(safe); err != nil {
		return err
	}
	return m.withAuthorizationWatch(safe, sid, id, true, func(call context.Context) error {
		return writer.WriteSessionWorkspaceFileIfMatch(call, sid, file, data, expected)
	})
}
