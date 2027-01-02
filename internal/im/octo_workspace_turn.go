package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"mime"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	persistent "github.com/Tencent/WeKnora/internal/workspace"
	"github.com/google/uuid"
	"golang.org/x/text/cases"
	"gorm.io/gorm"
)

type workspaceDeliveryTurn interface {
	ReadWorkspaceDelivery(context.Context, string, string) ([]byte, error)
	VerifyWorkspaceDelivery(context.Context, string, string, string) error
	BindWorkspaceDeliveryTx(context.Context, *gorm.DB, string, string, string, int, types.MessageArtifact) error
}

type workspaceSelection struct {
	rel, revision string
	file          appservice.StagedIMArtifact
}

type imProjectOutputStage struct {
	workspace       []workspaceSelection
	blockedAuto     map[string]bool
	skippedExplicit map[string]string
	sealed          bool
	mu              sync.Mutex
	text            []OctoReportArtifact
	sandbox         []appservice.StagedIMArtifact
	snapshot        *appservice.IMArtifactSnapshot
	stageErr        error
	maxAttachBytes  int64
	maxBatchBytes   int64
}

func (s *imProjectOutputStage) effectiveMaxAttachBytes() int64 {
	if s != nil && s.maxAttachBytes > 0 {
		return s.maxAttachBytes
	}
	return sandbox.IMMaxAttachmentBytes
}

func (s *imProjectOutputStage) effectiveMaxBatchBytes() int64 {
	if s != nil && s.maxBatchBytes > 0 {
		return s.maxBatchBytes
	}
	return appservice.IMArtifactBatchBytes
}

var errIMBatchCapacity = errors.New("IM delivery batch limit exceeded")

func (s *imProjectOutputStage) blockAuto(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blockAutoLocked(rel)
}

func (s *imProjectOutputStage) hasWorkspace(rel string) bool {
	if s == nil {
		return false
	}
	key := cases.Fold().String(path.Base(rel))
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, sel := range s.workspace {
		if cases.Fold().String(sel.file.FileName) == key {
			return true
		}
	}
	return false
}

func (s *imProjectOutputStage) evictAndBlock(rel string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return
	}
	key := s.blockAutoLocked(rel)
	s.workspace = slices.DeleteFunc(s.workspace, func(sel workspaceSelection) bool {
		return cases.Fold().String(sel.file.FileName) == key
	})
}

func (s *imProjectOutputStage) blockAutoLocked(rel string) string {
	if s.blockedAuto == nil {
		s.blockedAuto = map[string]bool{}
	}
	key := cases.Fold().String(path.Base(rel))
	s.blockedAuto[key] = true
	return key
}

func (s *imProjectOutputStage) addWorkspace(legacy bool, snapshot *appservice.IMArtifactSnapshot, rel, revision string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sealed {
		return ErrScopeDenied
	}
	sum := sha256.Sum256(data)
	item := appservice.StagedIMArtifact{FileName: path.Base(rel), SourcePath: sandbox.IMWorkspaceSourcePath(rel, legacy), ContentHash: hex.EncodeToString(sum[:]), FileSize: int64(len(data)), Data: data}
	key := cases.Fold().String(item.FileName)
	total := item.FileSize
	for _, old := range s.workspace {
		if cases.Fold().String(old.file.FileName) == key {
			if old.rel == rel && old.revision == revision && old.file.ContentHash == item.ContentHash {
				delete(s.blockedAuto, key)
				delete(s.skippedExplicit, key)
				return nil
			}
			return ErrScopeDenied
		}
		total += old.file.FileSize
	}
	if total > s.effectiveMaxBatchBytes() || len(s.workspace) >= appservice.IMArtifactBatchFiles {
		if s.skippedExplicit == nil {
			s.skippedExplicit = make(map[string]string)
		}
		s.skippedExplicit[key] = safeIMOutputName(item.FileName)
		return errIMBatchCapacity
	}
	delete(s.blockedAuto, key)
	delete(s.skippedExplicit, key)
	s.snapshot = snapshot
	s.workspace = append(s.workspace, workspaceSelection{rel, revision, item})
	return nil
}

func (s *imProjectOutputStage) sealWorkspace() []workspaceSelection {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sealed = true
	// A correction still being checked at seal time also supersedes the old copy.
	s.workspace = slices.DeleteFunc(s.workspace, func(sel workspaceSelection) bool {
		return s.blockedAuto[cases.Fold().String(sel.file.FileName)]
	})
	return s.workspace
}

// Use the same name folding, priority and capacity at collection and seal.
type imDeliveryBudget struct {
	seen           map[string]bool
	files          int
	bytes          int64
	maxAttachBytes int64
	maxBatchBytes  int64
	skipped        []string
}

func (b *imDeliveryBudget) take(name string, size int64) bool {
	key := cases.Fold().String(name)
	if b.seen[key] {
		return false
	}
	b.seen[key] = true
	maxAttach := b.maxAttachBytes
	if maxAttach <= 0 {
		maxAttach = sandbox.IMMaxAttachmentBytes
	}
	maxBatch := b.maxBatchBytes
	if maxBatch <= 0 {
		maxBatch = appservice.IMArtifactBatchBytes
	}
	if b.files >= appservice.IMArtifactBatchFiles || size < 0 || size > maxBatch-b.bytes || size > maxAttach {
		b.skipped = append(b.skipped, safeIMOutputName(name))
		return false
	}
	b.files++
	b.bytes += size
	return true
}

// budgetDelivery reserves space for explicitly selected workspace files
// first, then text and finally automatic outputs. The original mirror
// candidates remain independent of the channel's attachment limits.
func (s *imProjectOutputStage) budgetDelivery(texts []OctoReportArtifact, files []appservice.StagedIMArtifact) []string {
	maxAttach := s.effectiveMaxAttachBytes()
	budget := imDeliveryBudget{
		seen:           map[string]bool{},
		maxAttachBytes: maxAttach,
		maxBatchBytes:  s.effectiveMaxBatchBytes(),
	}
	selected := s.workspace
	s.workspace = nil
	for _, sel := range selected {
		// addWorkspace already bounds the retained bytes. Count them against
		// this same budget before accepting any additional items.
		if budget.take(sel.file.FileName, int64(len(sel.file.Data))) {
			s.workspace = append(s.workspace, sel)
			s.sandbox = append(s.sandbox, sel.file)
		}
	}
	for _, file := range texts {
		if budget.take(file.Name, int64(len(file.Content))) {
			s.text = append(s.text, file)
		}
	}
	for _, file := range files {
		// Larger Skill outputs go through archive-only confirmation instead.
		if file.FileSize <= maxAttach && budget.take(file.FileName, int64(len(file.Data))) {
			s.sandbox = append(s.sandbox, file)
		}
	}
	return budget.skipped
}

func (s *imProjectOutputStage) verifySelections(ctx context.Context, turn appservice.IMProjectTurnSession) error {
	if s == nil || len(s.workspace) == 0 {
		return nil
	}
	active, ok := turn.(workspaceDeliveryTurn)
	if !ok {
		return ErrScopeDenied
	}
	for _, sel := range s.workspace {
		if active.VerifyWorkspaceDelivery(ctx, sel.rel, sel.revision, sel.file.ContentHash) != nil {
			return ErrScopeDenied
		}
	}
	return nil
}

func (s *imProjectOutputStage) addText(file OctoReportArtifact) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file.Content = string([]byte(file.Content))
	s.text = append(s.text, file)
}

func (s *imProjectOutputStage) snapshotOutputs() (
	[]OctoReportArtifact, []appservice.StagedIMArtifact,
	*appservice.IMArtifactSnapshot, error,
) {
	if s == nil {
		return nil, nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]OctoReportArtifact(nil), s.text...),
		append([]appservice.StagedIMArtifact(nil), s.sandbox...),
		s.snapshot, s.stageErr
}

type imArtifactStager interface {
	StageIM(context.Context, *appservice.IMArtifactSnapshot, string, func(string, bool) appservice.IMArtifactSelection) ([]appservice.StagedIMArtifact, error)
}

type imStagedArtifactPersister interface {
	PersistIMStaged(context.Context, *appservice.IMArtifactSnapshot, string, []appservice.StagedIMArtifact) (types.MessageArtifacts, error)
}

type imArtifactDiscarder interface {
	DiscardDeliveredText(context.Context, string, types.MessageArtifact) error
}

type imProjectTurnRuntime interface {
	Begin(context.Context, appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error)
	VerifyRevision(context.Context, string) error
	VerifyOutputRevision(context.Context, string, string, bool, bool, ...appservice.IMProjectOutputProof) error
}

// ErrIMProjectTurnAlreadyExecuted means the assistant turn already owns a
// committed project receipt. Re-entering the turn stops before the model
// runs and never creates a second revision or retries external delivery.
var ErrIMProjectTurnAlreadyExecuted = errors.New("IM project turn already committed")

// ConfigureIMProjectTurns installs the production project turn manager. The
// manager is shared with Web only through the existing workspace service; the
// IM side reaches it solely through this server-owned runtime.
func (s *Service) ConfigureIMProjectTurns(runtime imProjectTurnRuntime) {
	if s != nil {
		s.projectTurns = runtime
	}
}

// WithIMProjectTurnRequest marks an explicit server-owned project action, such
// as a confirmed project control or a future structured tool call. It is not
// parsed from user text and is never inferred from Shell or Skills.
func WithIMProjectTurnRequest(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.projectTurnRequested = true
	})
}

func imProjectTurnWanted(ctx context.Context) bool {
	st := imTurnStateFromContext(ctx)
	if st != nil && st.prohibitPersistence {
		return false
	}
	if st != nil && st.projectTurnRequested {
		return true
	}
	if st == nil || !st.hasProhibitPersistence {
		if p, ok := resolveOctoBusinessPortFromContext(ctx).PrincipalFromContext(ctx); ok && types.ExplicitlyProhibitsPersistence(p.MessageText) {
			return false
		}
	}
	if st != nil && (st.saveOnly || st.fileRequest) {
		return true
	}
	// Project itself enables the file tools. No text classifier or extra
	// revision lookup is needed. Begin verifies the persisted native mapping.
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	identity, native := types.IMWorkspaceIdentityFromContext(ctx)
	return ok && grant.AllowProject && native && identity.Project &&
		identity.MappingID != "" && validDigest(identity.StableIdentity) &&
		identity.SessionID == grant.SessionID && identity.TenantID == grant.TenantID
}

func imProjectFence(check context.Context) error {
	if check == nil {
		return types.ErrIMSandboxDenied
	}
	if err := check.Err(); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(check); err != nil {
		return err
	}
	grant, ok := types.IMSandboxGrantFromContext(check)
	if !ok || !grant.AllowProject {
		return types.ErrIMSandboxDenied
	}
	if err := types.CheckOriginalInputs(check); err != nil {
		return err
	}
	return grant.Revalidate(check)
}

func withIMProjectProofCheck(ctx context.Context) context.Context {
	if proof := imSourceProofFromContext(ctx); proof != nil {
		return appservice.WithIMProjectSourceCheck(ctx, proof.check)
	}
	return ctx
}

// imProjectResumeSourcesFromProof extracts server-observed ResumeSource
// records from a turn's ResultSourceProof / ProjectSourceProof.
// For IM project commits, authorization is enforced at the KB + published-doc
// visibility boundary; incomplete proof flags (e.g. from child agents calling
// Wiki/list/read/graph or external consultation tools) or >4096 entries must
// never abort a completed authorized turn. Only invalid schema version or
// tampered non-runtime authority is rejected.
func imProjectResumeSourcesFromProof(proof *types.ResultSourceProof) ([]types.ResumeSource, error) {
	if proof == nil {
		return nil, nil
	}
	if proof.Version != types.ResultSourceProofVersion ||
		proof.Authority != types.SourceProofAuthorityRuntime {
		return nil, ErrScopeDenied
	}
	if len(proof.Sources) == 0 {
		return nil, nil
	}
	limit := min(len(proof.Sources), 4096)
	return append([]types.ResumeSource(nil), proof.Sources[:limit]...), nil
}

// imProjectResumeSourcesFromMessage reads only the server-generated
// ResultSourceProof attached to the completed agent message. Model text and
// client-supplied fields never enter this path. Only invalid schema version or
// tampered non-runtime authority is rejected.
func imProjectResumeSourcesFromMessage(msg *types.Message) ([]types.ResumeSource, error) {
	if msg == nil || msg.ExecutionContext.ResultSourceProof == nil {
		return nil, nil
	}
	return imProjectResumeSourcesFromProof(msg.ExecutionContext.ResultSourceProof)
}

func imProjectResumeSourcesForTurn(ctx context.Context, msg *types.Message) ([]types.ResumeSource, error) {
	if proof := imSourceProofFromContext(ctx).projectProofSnapshot(); proof != nil {
		return imProjectResumeSourcesFromProof(proof)
	}
	return imProjectResumeSourcesFromMessage(msg)
}

func (s *Service) validateIMProjectResumeSources(
	ctx context.Context, sources []types.ResumeSource,
) error {
	if len(sources) == 0 {
		return nil
	}
	if s == nil || s.sessionService == nil || ctx == nil || ctx.Err() != nil {
		if ctx != nil {
			logger.Warnf(ctx, "[IM] project resume sources denied stage=validate_precheck")
		}
		return ErrScopeDenied
	}
	st := imTurnStateFromContext(ctx)
	var turn *imArtifactTurn
	if st != nil {
		turn = st.artifactTurn
	}
	if turn == nil || turn.req == nil || turn.req.scope == nil {
		logger.Warnf(ctx, "[IM] project resume sources denied stage=missing_turn_scope")
		return ErrScopeDenied
	}
	scope := turn.req.scope
	kbIDs := append([]string(nil), scope.KnowledgeBaseIDs...)
	for _, group := range [][]string{scope.ManageKnowledgeBaseIDs, scope.ReadIssueKnowledgeBaseIDs} {
		for _, id := range group {
			if id != "" && !containsString(kbIDs, id) {
				kbIDs = append(kbIDs, id)
			}
		}
	}
	req := &types.QARequest{
		Session: turn.req.session, CustomAgent: turn.req.agent,
		KnowledgeBaseIDs: kbIDs,
	}
	if validator, ok := s.sessionService.(interface {
		ValidateIMProjectCommitSources(context.Context, *types.QARequest, []types.ResumeSource) error
	}); ok {
		if err := validator.ValidateIMProjectCommitSources(ctx, req, sources); err != nil {
			logger.Warnf(ctx, "[IM] project resume sources denied stage=commit_sources count=%d: %v", len(sources), err)
			return ErrScopeDenied
		}
		return nil
	}
	// The project layer requires published reference documents only. A
	// management-only draft can still be used by the ordinary tools, but it
	// cannot enter long-lived project provenance.
	if validator, ok := s.sessionService.(interface {
		ValidateIMProjectResumeSources(context.Context, *types.QARequest, []types.ResumeSource) error
	}); ok {
		if err := validator.ValidateIMProjectResumeSources(ctx, req, sources); err != nil {
			logger.Warnf(ctx, "[IM] project resume sources denied stage=project_resume_sources count=%d: %v", len(sources), err)
			return ErrScopeDenied
		}
		return nil
	}
	// Never claim that a generic validator proved project eligibility when it
	// cannot distinguish drafts from published reference documents.
	for _, source := range sources {
		if source.Kind == types.ResumeSourceKindDocument {
			logger.Warnf(ctx, "[IM] project resume sources denied stage=generic_validator_doc_unsupported")
			return ErrScopeDenied
		}
	}
	validator, ok := s.sessionService.(interface {
		ValidateResumeSources(context.Context, *types.QARequest, []types.ResumeSource) error
	})
	if !ok {
		logger.Warnf(ctx, "[IM] project resume sources denied stage=no_resume_validator")
		return ErrScopeDenied
	}
	if err := validator.ValidateResumeSources(ctx, req, sources); err != nil {
		logger.Warnf(ctx, "[IM] project resume sources denied stage=generic_resume_sources count=%d: %v", len(sources), err)
		return ErrScopeDenied
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// The existing manifest callback accepts only the legacy revision fields.
// Carry its full immutable selection for every access path, including the
// transport's repeated authorization checks, without changing turn state.
type outputVerification struct {
	binding *octoExecutionBinding
	item    outputPointer
}

func (v *outputVerification) clone() *outputVerification {
	if v == nil {
		return nil
	}
	out := *v
	out.item.External = slices.Clone(v.item.External)
	out.item.Hashes = slices.Clone(v.item.Hashes)
	out.item.States = slices.Clone(v.item.States)
	out.item.Resends = slices.Clone(v.item.Resends)
	out.item.Origins = slices.Clone(v.item.Origins)
	out.item.ProjectSources = slices.Clone(v.item.ProjectSources)
	out.item.ProjectSourceRefs = slices.Clone(v.item.ProjectSourceRefs)
	return &out
}

func withOutputVerification(ctx context.Context, b *octoExecutionBinding, item outputPointer) context.Context {
	return withIMTurnState(ctx, func(s *imTurnState) { s.outputVerification = (&outputVerification{binding: b, item: item}).clone() })
}

func outputVerificationFromContext(ctx context.Context) *outputVerification {
	if s := imTurnStateFromContext(ctx); s != nil {
		return s.outputVerification
	}
	return nil
}

func (s *Service) verifyProjectOutputPointer(ctx context.Context, item outputPointer) error {
	if !item.validProjectProof() {
		return ErrScopeDenied
	}
	if item.ProjectSourceMessage != "" {
		selected := outputVerificationFromContext(ctx)
		if selected == nil || selected.binding == nil || selected.item.Message != item.Message || !sameProjectProof(selected.item, item) {
			return ErrScopeDenied
		}
		live, err := selected.binding.findOutput(ctx, item.Input)
		if err != nil || live.Message != item.Message || live.Version != item.Version || !sameProjectProof(live, item) {
			return ErrScopeDenied
		}
	}
	if s.projectTurns == nil {
		if item.ProjectRevision == "" && !item.ProjectBound && !item.ProjectIndependent && !item.ProjectHeadOnly {
			return nil
		}
		return ErrScopeDenied
	}
	if item.ProjectBound && len(item.Hashes) > 0 {
		// When VerifyOutputRevision runs next with a revision ID, it already
		// reads and verifies all linked revisions; only verify DB link integrity
		// here to avoid downloading the same workspace objects twice.
		if linkVerifier, ok := s.projectTurns.(interface {
			VerifyWorkspaceCopyLinks(context.Context, string) error
		}); ok && item.ProjectRevision != "" {
			if linkVerifier.VerifyWorkspaceCopyLinks(ctx, item.projectProofMessage()) != nil {
				return ErrScopeDenied
			}
		} else if verifier, ok := s.projectTurns.(interface {
			VerifyWorkspaceCopies(context.Context, string) error
		}); ok {
			if verifier.VerifyWorkspaceCopies(ctx, item.projectProofMessage()) != nil {
				return ErrScopeDenied
			}
		}
	}
	var proofs []appservice.IMProjectOutputProof
	if item.ProjectIndependent || item.ProjectHeadOnly {
		proofs = append(proofs, item.IMProjectOutputProof)
	}
	if err := s.projectTurns.VerifyOutputRevision(ctx, item.ProjectRevision, item.projectProofMessage(),
		item.ProjectBound, item.ProjectHeadOnly, proofs...); err != nil {
		return ErrScopeDenied
	}
	return nil
}

// verifyProjectOutputRevision rechecks the exact committed project revision
// before a saved project output (member or derived) is disclosed again. A
// legacy pointer without ProjectRevision is resolved only through the durable
// assistant-message-to-project-turn receipt; ambiguous or unprovable project
// outputs fail closed while non-project legacy outputs remain unchanged.
func (s *Service) verifyProjectOutputRevision(
	ctx context.Context, revisionID, messageID string, projectBound, headOnly bool,
) error {
	if s == nil || ctx == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	item := outputPointer{Message: messageID, ProjectRevision: revisionID, ProjectBound: projectBound, ProjectHeadOnly: headOnly}
	if selected := outputVerificationFromContext(ctx); selected != nil {
		pinned := selected.item
		if selected.binding == nil || pinned.Message != messageID || pinned.ProjectRevision != revisionID ||
			pinned.ProjectBound != projectBound || pinned.ProjectHeadOnly != headOnly {
			return ErrScopeDenied
		}
		if pinned.hasProject() && pinned.ProjectSourceMessage == "" {
			live, err := selected.binding.findOutput(ctx, pinned.Input)
			if err != nil || live.Message != messageID || live.Version != pinned.Version || !sameProjectProof(live, pinned) {
				return ErrScopeDenied
			}
		}
		item = pinned
	} else if s.projectTurns != nil {
		// Only legacy callers lack a pinned pointer. The runtime rejects
		// missing proofs whenever a matching reservation exists.
		if err := s.projectTurns.VerifyOutputRevision(ctx, revisionID, messageID, projectBound, headOnly); err != nil {
			return ErrScopeDenied
		}
		return nil
	}
	return s.verifyProjectOutputPointer(ctx, item)
}

// startIMProjectTurn is the single launch point used by both streaming and
// blocking IM paths after the assistant message ID has been persisted and
// before AgentQA. A legacy mapping without a server project keeps its previous
// behavior; malformed or revoked bindings fail closed.
func (s *Service) startIMProjectTurn(
	ctx context.Context,
	assistantID string,
) (context.Context, appservice.IMProjectTurnSession, bool, error) {
	if s == nil || ctx == nil || assistantID == "" {
		return ctx, nil, false, nil
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject {
		return ctx, nil, false, nil
	}
	if !imProjectTurnWanted(ctx) {
		return ctx, nil, false, nil
	}
	if grant.TurnBarrier == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	if s.projectTurns == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	if !ok || !identity.Project || identity.SessionID != grant.SessionID || identity.TenantID != grant.TenantID {
		return ctx, nil, false, ErrScopeDenied
	}
	turn, err := s.projectTurns.Begin(ctx, appservice.IMProjectTurnStart{
		TurnID: assistantID, LeaseID: uuid.NewString(), Fence: imProjectFence,
	})
	if errors.Is(err, appservice.ErrWorkspaceNoProject) {
		return ctx, nil, false, nil
	}
	if err != nil {
		return ctx, nil, false, err
	}
	if turn == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	if turn.AlreadyExecuted() {
		return ctx, nil, true, nil
	}
	ctx = withIMProjectProofCheck(turn.Apply(ctx))
	legacyLayout := sandbox.LegacyIMProject(ctx)
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.projectTurnActive = true
		s.projectDeferredDelivery = true
		s.projectOutputStage = &imProjectOutputStage{
			maxAttachBytes: effectiveIMAttachmentBytes(ctx),
			maxBatchBytes:  effectiveIMAttachmentBatchBytes(ctx),
		}
		s.useProjectDeliveryInstruction(ctx, grant, legacyLayout)
	})
	return s.withWorkspaceDelivery(ctx, turn, assistantID), turn, false, nil
}

func withIMProjectOutputStage(base, project context.Context) context.Context {
	if base == nil {
		return project
	}
	if st := imTurnStateFromContext(project); st != nil && st.projectOutputStage != nil {
		stage := st.projectOutputStage
		base = withIMTurnState(base, func(s *imTurnState) {
			s.projectOutputStage = stage
			// Streaming builds the model request using the outer context.
			if st.artifactTurn != nil && st.artifactTurn == s.artifactTurn {
				s.executionContext = st.executionContext
			}
		})
	}
	return base
}

// projectStagingPlan checks whether mid-turn artifact staging is permitted.
// Unlike projectDeliveryPlan (which verifies final completion at turn end),
// staging is allowed while a collaboration group has not yet been created or
// is still active/running with !stopping && !failed && plan.revision == 0 &&
// FilesAllowed().
func projectStagingPlan(ctx context.Context, msg *types.Message) (*teamPlan, bool, error) {
	plan, err := currentTeamPlan(ctx)
	if err != nil || plan == nil {
		return nil, err == nil, err
	}
	if msg == nil || plan.message != msg.ID {
		return nil, false, ErrScopeDenied
	}
	allowed, err := plan.allowStaging(ctx)
	if err != nil {
		return nil, false, err
	}
	return plan, allowed, nil
}

func projectStagingPlanCurrent(ctx context.Context, msg *types.Message, expected *teamPlan) bool {
	plan, allowed, err := projectStagingPlan(ctx, msg)
	return err == nil && allowed && (plan == expected || (plan != nil && expected != nil && *plan == *expected))
}

// Project staging holds unversioned bytes. A revised collaboration can
// deliver only originals whose creating plan is independently established.
func projectOutputPlan(ctx context.Context, msg *types.Message) (*teamPlan, bool, error) {
	plan, allowed, err := projectDeliveryPlan(ctx, msg)
	return plan, allowed && (plan == nil || plan.revision == 0), err
}

func projectDeliveryPlan(ctx context.Context, msg *types.Message) (*teamPlan, bool, error) {
	plan, err := currentTeamPlan(ctx)
	if err != nil || plan == nil {
		return nil, err == nil, err
	}
	if msg == nil || plan.message != msg.ID {
		return nil, false, ErrScopeDenied
	}
	group, err := plan.read(ctx)
	if err != nil {
		// In auto mode, collaboration tools are bound up-front, but the model
		// may complete the turn solo without ever creating a collaboration
		// group row or delegating any child work. Allow final delivery when
		// live authorization still holds and no child tasks were created.
		if plan.revision == 0 {
			plan.turn.mu.Lock()
			groupID := plan.turn.status.GroupID
			hasMembers := len(plan.turn.status.Tasks) > 0
			auth := plan.turn.authorize
			plan.turn.mu.Unlock()
			if !hasMembers && (auth == nil || auth(ctx) == nil) {
				if groupID == "" {
					if exists, dbErr := plan.hasGroupRow(ctx); dbErr == nil && !exists {
						return nil, true, nil
					}
				}
				if errors.Is(err, errTeamPlanNotReady) {
					return nil, true, nil
				}
			}
		}
		return nil, false, err
	}
	return plan, group.FilesAllowed(), nil
}

func projectPlanCurrent(ctx context.Context, msg *types.Message, expected *teamPlan) bool {
	plan, allowed, err := projectOutputPlan(ctx, msg)
	return err == nil && allowed && (plan == expected || (plan != nil && expected != nil && *plan == *expected))
}

func imProjectDenied(err error) bool {
	return errors.Is(err, ErrScopeDenied) || errors.Is(err, ErrOctoDenied) || errors.Is(err, event.ErrCompletionEvidence) ||
		errors.Is(err, types.ErrIMSandboxDenied) || errors.Is(err, appservice.ErrWorkspaceSourceProvenance) ||
		errors.Is(err, types.ErrOriginalNotReleased) || errors.Is(err, types.ErrOriginalVersionChanged) ||
		errors.Is(err, errOctoTaskStopped) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func checkIMProjectBoundary(ctx context.Context) error {
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		return err
	}
	return event.CheckCompletionEvidence(ctx)
}

// Explicit workspace copies have a status-only failure contract. Withhold
// derived data and close the shared run gate before returning that status to
// the finalizer. No following attachment or text delivery can use this run.
func withholdIMWorkspaceCopies(ctx context.Context, msg *types.Message, notice string) (context.Context, string, error) {
	ctx = event.EnsureCompletionEvidence(ctx)
	event.DenyCompletionEvidence(ctx)
	msg.WithholdDerivedOutput()
	ctx = withIMTurnState(ctx, func(st *imTurnState) { st.projectDeliveryBlocked = true })
	return ctx, notice, nil
}

// A storage error may be reported alongside the answer only while its
// independent authorization still holds, including any inherited sources.
func (s *Service) verifyIMProjectTextBoundary(ctx context.Context, revisionID string) error {
	if gateErr := checkIMProjectBoundary(ctx); gateErr != nil {
		return gateErr
	}
	if proof := imSourceProofFromContext(ctx); proof != nil && proof.check(ctx) != nil {
		return ErrScopeDenied
	}
	if types.CheckOriginalInputs(ctx) != nil {
		return ErrScopeDenied
	}
	if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && grant.Revalidate(ctx) != nil {
		return ErrScopeDenied
	}
	if st := imTurnStateFromContext(ctx); st != nil && st.outputBinding != nil {
		if _, checkErr := st.outputBinding.recheck(ctx); checkErr != nil {
			return ErrScopeDenied
		}
	}
	if revisionID != "" && (s.projectTurns == nil || s.projectTurns.VerifyRevision(ctx, revisionID) != nil) {
		return ErrScopeDenied
	}
	return nil
}

func (s *Service) imProjectSaveFailure(ctx context.Context, turn appservice.IMProjectTurnSession, answer string, err error) (context.Context, string, error) {
	if imProjectDenied(err) {
		return ctx, "", err
	}
	if gateErr := s.verifyIMProjectTextBoundary(ctx, turn.HeadRevision()); gateErr != nil {
		return ctx, "", gateErr
	}
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.projectTurnFinished = true
		st.projectDeliveryBlocked = true
		st.projectOutputStage = nil
	})
	notice := "项目保存未确认"
	switch {
	case errors.Is(err, sandbox.ErrIMProjectCapacity):
		notice = "项目超出容量限制，未保存本轮更改"
	case errors.Is(err, appservice.ErrWorkspaceConflict):
		notice = "项目版本冲突，未保存本轮更改"
	}
	return ctx, appendIMProjectAnswer(imUnconfirmedArtifactAnswer(answer), notice+"。本轮未登记成品，未发送附件。"), nil
}

// finishIMProjectTurn first stages raw outputs while the sandbox is still
// open, then seals project writes, reads a frozen snapshot, commits the
// project revision, and finally stops the container through SealProject.
// Visible artifact rows, delivery bindings and external sends happen only
// after the project commit succeeds.
func (s *Service) finishIMProjectTurn(
	ctx context.Context,
	turn appservice.IMProjectTurnSession,
	msg *types.Message,
	answer string,
) (context.Context, string, error) {
	if turn == nil {
		return ctx, answer, nil
	}
	if err := checkIMProjectBoundary(ctx); err != nil {
		logger.Warnf(ctx, "[IM] project turn denied stage=entry_boundary reason_code=%s", imLogReason(err))
		s.abortIMProjectTurn(ctx, turn)
		return ctx, "", err
	}
	proof := imSourceProofFromContext(ctx)
	if proof != nil {
		if err := proof.check(ctx); err != nil {
			logger.Warnf(ctx, "[IM] project turn source proof rejected sub_reason=source_proof_mismatch: %v", err)
			s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
			return ctx, answer, ErrScopeDenied
		}
	}
	originals, err := types.RegisteredOriginalInputs(ctx)
	if err != nil {
		logger.Warnf(ctx, "[IM] project turn denied stage=registered_originals: %v", err)
		s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
		return ctx, answer, ErrScopeDenied
	}
	plan, allowed, planErr := projectDeliveryPlan(ctx, msg)
	if planErr != nil {
		if errors.Is(planErr, errTeamPlanNotReady) {
			// A non-completed or still-draining collaboration group must not be
			// misclassified as a permission revocation; skip automatic file
			// delivery while preserving the completed text answer.
			logger.Warnf(ctx, "[IM] project delivery plan not ready; preserving answer without attachment delivery: %v", planErr)
			plan, allowed = nil, false
		} else {
			logger.Warnf(ctx, "[IM] project turn denied stage=delivery_plan: %v", planErr)
			s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
			return ctx, imUnconfirmedArtifactAnswer(answer), ErrScopeDenied
		}
	}
	var stage *imProjectOutputStage
	var deferredOutputs bool
	allowOutputs := allowed && (plan == nil || plan.revision == 0)
	if st := imTurnStateFromContext(ctx); st != nil {
		allowed = allowed && !st.privateOriginalTurn && (!st.prohibitFileDelivery || st.saveOnly)
		allowOutputs = allowOutputs && allowed
		// Member and selected external originals are collected after the
		// project seal, but need the same source evidence as staged files.
		if allowed && st.octoTeamTurn != nil && st.outputBinding != nil && msg != nil && msg.ID != "" {
			if outputs, err := appservice.ReadChannelTaskOutputs(ctx, s.db, msg.SessionID, msg.ID); err == nil {
				deferredOutputs = hasChannelOutputFiles(outputs)
			}
		}
		if src := st.externalSources; allowOutputs && src != nil {
			src.mu.Lock()
			deferredOutputs = deferredOutputs || len(src.files.selected) > 0
			src.mu.Unlock()
		}
		if allowOutputs {
			stage = st.projectOutputStage
		}
	}
	selected := stage.sealWorkspace()
	s.stageIMProjectOutputs(ctx, msg, answer, stage)
	// Staged outputs require preflight even when the project is unchanged.
	// For text alone, the sealed commit validates sources only on a mutation.
	texts, files, snapshot, stageErr := stage.snapshotOutputs()
	if imProjectDenied(stageErr) {
		s.abortIMProjectTurn(ctx, turn)
		return ctx, "", stageErr
	}
	var skipped []string
	// Commit only the batch whose sources are checked at this seal.
	if stage != nil {
		// Neither text nor sandbox output may replace a failed explicit
		// selection. Successful selections also own their names at seal time.
		names := map[string]bool{}
		stage.mu.Lock()
		for key := range stage.blockedAuto {
			names[key] = true
		}
		for _, name := range stage.skippedExplicit {
			skipped = append(skipped, name)
		}
		stage.mu.Unlock()
		slices.Sort(skipped)
		for _, sel := range selected {
			names[cases.Fold().String(sel.file.FileName)] = true
		}
		texts = slices.DeleteFunc(texts, func(f OctoReportArtifact) bool { return names[cases.Fold().String(f.Name)] })
		files = slices.DeleteFunc(files, func(f appservice.StagedIMArtifact) bool { return names[cases.Fold().String(f.FileName)] })
		stage = &imProjectOutputStage{
			snapshot: snapshot, stageErr: stageErr, workspace: selected, sealed: true,
			maxAttachBytes: effectiveIMAttachmentBytes(ctx),
			maxBatchBytes:  effectiveIMAttachmentBatchBytes(ctx),
		}
		skipped = append(skipped, stage.budgetDelivery(texts, files)...)
		seen := make(map[string]bool, len(skipped))
		skipped = slices.DeleteFunc(skipped, func(name string) bool {
			key := cases.Fold().String(name)
			duplicate := seen[key]
			seen[key] = true
			return duplicate
		})
	}
	hasOutputs := len(selected) != 0 || len(texts) != 0 || len(files) != 0 || deferredOutputs
	resumeSources, resumeErr := imProjectResumeSourcesForTurn(ctx, msg)
	if hasOutputs {
		if resumeErr != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=resume_sources_extract: %v", resumeErr)
			s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
			return ctx, answer, ErrScopeDenied
		}
		if err := s.validateIMProjectResumeSources(ctx, resumeSources); err != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=resume_sources_validate count=%d: %v", len(resumeSources), err)
			s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
			return ctx, answer, ErrScopeDenied
		}
	}
	if hasOutputs || proof != nil || len(originals) > 0 || len(resumeSources) > 0 || resumeErr != nil {
		refs, quality := proof.snapshot()
		ctx = appservice.WithIMProjectSourceEvidence(ctx, appservice.IMProjectSourceEvidence{
			RequireSourceRevalidation: hasOutputs,
			Originals:                 originals, References: refs, QualityJSON: quality, ResumeSources: resumeSources,
			ResumeSourcesErr: resumeErr,
			ValidateResumeSources: func(checkCtx context.Context, sources []types.ResumeSource) error {
				return s.validateIMProjectResumeSources(checkCtx, sources)
			},
		})
	}
	var mirrored map[string]string
	_, canMirror := turn.(imProjectOutputMirror)
	if st := imTurnStateFromContext(ctx); canMirror && allowOutputs && stage != nil && st != nil && !st.prohibitPersistence && projectPlanCurrent(ctx, msg, plan) {
		var mirrorErr error
		mirrored, mirrorErr = mirrorIMProjectOutputs(ctx, turn, texts, files)
		if mirrorErr != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=mirror_outputs reason_code=%s", imLogReason(mirrorErr))
			s.abortIMProjectTurn(ctx, turn)
			return ctx, "", mirrorErr
		}
	}
	manifest, changed, finishErr := turn.Finish(ctx)
	stopUnconfirmed := false
	if finishErr != nil {
		logger.Warnf(ctx, "[IM] project turn finish failed changed=%t has_manifest=%t reason_code=%s",
			changed, manifest != nil, imLogReason(finishErr))
		if !changed || manifest == nil {
			s.abortIMProjectTurn(ctx, turn)
			// When container hydration failed for a non-revocation reason and
			// this turn has no workspace mutations to commit and no attachments
			// to deliver, allow the plain-text answer through after confirming
			// the text authorization boundary still holds.
			if !hasOutputs && errors.Is(finishErr, appservice.ErrIMWorkspaceHydrationFailed) &&
				!imProjectDenied(finishErr) &&
				s.verifyIMProjectTextBoundary(ctx, turn.HeadRevision()) == nil {
				logger.Warnf(ctx, "[IM] preserving plain-text answer after non-revocation hydration failure sub_reason=workspace_hydration_failed")
				ctx = withIMTurnState(ctx, func(st *imTurnState) {
					st.projectTurnFinished = true
					st.projectDeliveryBlocked = true
					st.projectOutputStage = nil
				})
				return ctx, answer, nil
			}
			return s.imProjectSaveFailure(ctx, turn, answer, finishErr)
		}
		if imProjectDenied(finishErr) {
			return ctx, "", finishErr
		}
		// A committed revision is never rolled back or retried because the
		// post-commit container stop was not confirmed. The outer turn lock
		// retains/quarantines that stop and reconciles it.
		stopUnconfirmed = true
	}
	if err := checkIMProjectBoundary(ctx); err != nil {
		return ctx, "", err
	}
	revisionID := ""
	if changed && manifest != nil {
		revisionID = manifest.RevisionID
	}
	if revisionID == "" {
		revisionID = turn.HeadRevision()
	}
	if !allowOutputs || !projectPlanCurrent(ctx, msg, plan) {
		stage = nil
		answer = imUnconfirmedArtifactAnswer(answer)
	}
	unchangedExport := hasOutputs && !changed && manifest == nil && (stage != nil || deferredOutputs)
	independent := unchangedExport && revisionID == "" && s.projectTurns != nil
	headOnly := unchangedExport && revisionID != ""
	var proofSet appservice.IMProjectOutputProof
	if independent || headOnly {
		proofSet = turn.UnchangedProvenance()
		if !proofSet.Valid() || msg == nil || s.projectTurns == nil ||
			s.projectTurns.VerifyOutputRevision(ctx, revisionID, msg.ID, headOnly, headOnly, proofSet) != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=unchanged_output_revision independent=%t head_only=%t valid=%t",
				independent, headOnly, proofSet.Valid())
			return ctx, imUnconfirmedArtifactAnswer(answer), ErrScopeDenied
		}
	}
	autoDelivery := imProjectAutoDeliveryAllowed(ctx, stopUnconfirmed)
	if !autoDelivery {
		if err := checkIMProjectBoundary(ctx); err != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=post_finish_boundary reason_code=%s", imLogReason(err))
			return ctx, "", err
		}
	}
	receiptState := "saved"
	if autoDelivery {
		receiptState = "unknown"
	}
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.projectTurnFinished = true
		s.projectOutputStage = stage
		s.projectDeliveryBlocked = stopUnconfirmed || !allowed
		s.projectDeferredOriginals = deferredOutputs
		s.projectOutputRevision = revisionID
		// Only issue the independent marker when the runtime can verify it
		// on resend. Incomplete/legacy receipts remain non-resendable.
		s.projectOutputIndependent = independent
		s.projectOutputProof = proofSet
		s.projectOutputPointer = !s.projectOutputIndependent
		s.projectOutputHeadOnly = headOnly
		s.projectOutputReceipt = receiptState
	})
	if stage != nil && msg != nil {
		if err := stage.verifySelections(ctx, turn); err != nil {
			logger.Warnf(ctx, "[IM] project turn denied stage=verify_selections count=%d: %v", len(selected), err)
			return ctx, "", err
		}
		if len(selected) > 0 && (revisionID == "" || (!autoDelivery && !stopUnconfirmed)) {
			ctx = withIMTurnState(ctx, func(st *imTurnState) { st.projectDeliveryBlocked = true })
			return ctx, appendIMProjectAnswer(imUnconfirmedArtifactAnswer(answer), "文件版本或投递授权已变化，未发送附件。请重新核对后再发送。"), nil
		}
		artifacts, partial, err := s.commitIMProjectOutputs(ctx, msg, stage, plan, turn)
		if err != nil {
			ctx = withIMTurnState(ctx, func(st *imTurnState) { st.projectDeliveryBlocked = true })
			const failure = "成品登记未确认，未发送附件。"
			// Workspace permits deliberately hide revocations behind the
			// same error as an unavailable revision. Never downgrade it.
			unavailable := errors.Is(err, appservice.ErrWorkspaceUnavailable)
			if len(selected) > 0 && (errors.Is(err, ErrScopeDenied) || unavailable) {
				return withholdIMWorkspaceCopies(ctx, msg, failure)
			}
			if imProjectDenied(err) {
				return ctx, "", err
			}
			if unavailable || s.verifyIMProjectTextBoundary(ctx, revisionID) != nil ||
				len(selected) > 0 && stage.verifySelections(ctx, turn) != nil {
				if len(selected) > 0 {
					return withholdIMWorkspaceCopies(ctx, msg, failure)
				}
				return ctx, "", ErrScopeDenied
			}
			notice := failure
			if changed {
				notice = "项目已保存，但" + notice
			}
			if stopUnconfirmed {
				notice += "沙箱停止未确认，系统会隔离核验，且不会重放项目提交。"
			}
			return ctx, appendIMProjectAnswer(imUnconfirmedArtifactAnswer(answer), notice), nil
		}
		if len(artifacts) > 0 {
			if err := checkIMProjectBoundary(ctx); err != nil {
				return ctx, "", err
			}
			stage.publish(ctx, msg, artifacts)
			if autoDelivery {
				ctx, answer, err = s.deliverIMProjectOutputs(ctx, turn, msg, manifest, artifacts, partial, answer, plan, mirrored)
				if err != nil {
					if len(selected) > 0 && errors.Is(err, ErrScopeDenied) {
						return withholdIMWorkspaceCopies(ctx, msg, "文件授权复核未通过，已停止发送。")
					}
					if errors.Is(err, appservice.ErrWorkspaceUnavailable) {
						event.DenyCompletionEvidence(ctx)
						msg.WithholdDerivedOutput()
					}
					return ctx, "", err
				}
			} else {
				answer = appendIMProjectAnswer(imUnconfirmedArtifactAnswer(answer), savedOutputAnswer(ctx, msg, partial))
			}
			ctx = withIMTurnState(ctx, func(s *imTurnState) {
				s.projectOutputCommitted = true
			})
		} else if partial {
			notice := savedOutputAnswer(ctx, msg, true)
			answer = appendIMProjectAnswer(answer, notice)
		}
	}
	base, hasBase := turn.(interface{ HasBaseFile(string, string) bool })
	if mirrored != nil && stage != nil {
		confirmed := 0
		if manifest != nil && changed {
			for _, file := range manifest.Files {
				if file.SHA256 != "" && mirrored[file.Path] == file.SHA256 {
					confirmed++
				}
			}
		} else if !changed && manifest == nil && hasBase {
			for name, hash := range mirrored {
				if base.HasBaseFile(name, hash) {
					confirmed++
				}
			}
		}
		if n := len(texts) + len(files) - confirmed; n > 0 {
			answer = appendIMProjectAnswer(answer, fmt.Sprintf("%d 份成品的项目副本未确认保存。", n))
		}
	}
	var limitErr *appservice.IMStagingLimitError
	if stage != nil && errors.As(stageErr, &limitErr) {
		names := make([]string, 0, len(limitErr.Names))
		for _, name := range limitErr.Names {
			names = append(names, safeIMOutputName(name))
		}
		answer = appendIMProjectAnswer(answer, "以下成品超出附件或工作区归档额度，本轮未收集，请拆分或分批处理："+strings.Join(names, "、")+"。")
	}
	maxAttach := effectiveIMAttachmentBytes(ctx)
	maxBatch := effectiveIMAttachmentBatchBytes(ctx)
	if len(skipped) > 0 && stage != nil {
		answer = appendIMProjectAnswer(answer, fmt.Sprintf("本轮 IM 附件最多 %d 个、合计 %d MiB、单个 %d MiB。以下文件超出额度，未登记为附件，也未发送，请分批处理：%s。", appservice.IMArtifactBatchFiles, maxBatch>>20, maxAttach>>20, strings.Join(skipped, "、")))
	}
	// Only a sealed member proves that a large output actually survived
	// mirroring, including when capacity forced an optional mirror to drop.
	sessionID := ""
	if msg != nil {
		sessionID = msg.SessionID
	}
	savedLarge := map[string]string{}
	if manifest != nil && changed {
		changes, ok := turn.(interface {
			WorkspaceFileChanged(appservice.WorkspaceFile) bool
		})
		for _, file := range manifest.Files {
			if file.Size <= maxAttach {
				continue
			}
			savedLarge[file.Path] = file.SHA256
			if !ok || changes.WorkspaceFileChanged(file) || mirrored[file.Path] == file.SHA256 {
				answer = appendIMProjectAnswer(answer, safeIMOutputName(file.Path)+"　"+workspaceLimitNoticeWithLimit(file.Size, maxAttach, sessionID))
			}
		}
	}
	for _, out := range files {
		if out.FileSize <= maxAttach {
			continue
		}
		if !changed && manifest == nil && headOnly && hasBase && base.HasBaseFile(out.FileName, out.ContentHash) {
			savedLarge[out.FileName] = out.ContentHash
			answer = appendIMProjectAnswer(answer, safeIMOutputName(out.FileName)+"　"+workspaceLimitNoticeWithLimit(out.FileSize, maxAttach, sessionID))
		}
		if savedLarge[out.FileName] != out.ContentHash {
			answer = appendIMProjectAnswer(answer, fmt.Sprintf("成品（%.1f MiB）超过 IM 单附件 %d MiB 上限，未发送且工作区归档未确认。请拆分或压缩。", float64(out.FileSize)/(1<<20), maxAttach>>20))
		}
	}
	if stopUnconfirmed {
		answer = appendIMProjectAnswer(answer, "项目已保存，但沙箱停止未确认；系统会隔离核验，且不会重放项目提交。")
	}
	return ctx, answer, nil
}

func appendIMProjectAnswer(answer, notice string) string {
	if strings.TrimSpace(notice) == "" {
		return answer
	}
	if strings.TrimSpace(answer) == "" {
		return notice
	}
	return answer + "\n\n" + notice
}

func imProjectAutoDeliveryAllowed(ctx context.Context, stopUnconfirmed bool) bool {
	if ctx == nil || ctx.Err() != nil || stopUnconfirmed || event.CheckCompletionEvidence(ctx) != nil {
		return false
	}
	st := imTurnStateFromContext(ctx)
	if st != nil && (st.saveOnly || st.prohibitFileDelivery || st.privateOriginalTurn) {
		return false
	}
	var binding *octoExecutionBinding
	if st != nil {
		binding = st.outputBinding
	}
	if binding == nil || binding.adapter == nil {
		return false
	}
	if _, ok := binding.adapter.(generatedFileSender); !ok {
		return false
	}
	principal, ok := resolveOctoBusinessPortFromContext(ctx).PrincipalFromContext(ctx)
	return ok && principal.AllowFileDelivery && !types.ExplicitlyProhibitsFileDelivery(principal.MessageText)
}

type imProjectOutputMirror interface {
	MirrorOutput(context.Context, string, []byte) error
	BindMirroredDelivery(context.Context, string, string, int, types.MessageArtifact) error
}

func mirrorIMProjectOutputs(ctx context.Context, turn appservice.IMProjectTurnSession, texts []OctoReportArtifact, files []appservice.StagedIMArtifact) (map[string]string, error) {
	mirror, ok := turn.(imProjectOutputMirror)
	if !ok {
		return nil, nil
	}
	key := cases.Fold().String
	counts := map[string]int{}
	for _, text := range texts {
		counts[key(text.Name)]++
	}
	for _, file := range files {
		counts[key(file.FileName)]++
	}
	mirrored := map[string]string{}
	var fatalErr error
	// Ordinary mirror conflicts or unsupported paths omit only the affected
	// name and keep separate delivery eligible. Real denials or container/lease
	// losses abort with their actual cause rather than masquerading as scope revocation.
	save := func(name string, data []byte) {
		if fatalErr != nil {
			return
		}
		if ctx.Err() != nil {
			fatalErr = ctx.Err()
			return
		}
		_, maxProjFile := effectiveIMProjectLimits(ctx)
		if counts[key(name)] != 1 || !persistent.IsSafePersistentPath(name) || strings.Contains(name, "/") ||
			len(data) == 0 || int64(len(data)) > maxProjFile {
			logger.Warnf(ctx, "[IM] skipped ineligible or ambiguous project output")
			return
		}
		if err := mirror.MirrorOutput(ctx, name, data); err != nil {
			if errors.Is(err, types.ErrIMWorkspaceContainerLost) || errors.Is(err, types.ErrIMWorkspaceLeaseLost) {
				fatalErr = err
				return
			}
			if imProjectDenied(err) {
				if errors.Is(err, ErrScopeDenied) || errors.Is(err, ErrOctoDenied) ||
					errors.Is(err, event.ErrCompletionEvidence) || errors.Is(err, appservice.ErrWorkspaceSourceProvenance) ||
					errors.Is(err, types.ErrOriginalNotReleased) || errors.Is(err, types.ErrOriginalVersionChanged) ||
					errors.Is(err, errOctoTaskStopped) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					fatalErr = err
					return
				}
				// Bare ErrIMSandboxDenied (e.g. non-restorable filename or limit)
				// when live authorization still holds must not abort the turn as scope_revoked.
				if boundaryErr := checkIMProjectBoundary(ctx); boundaryErr != nil {
					fatalErr = boundaryErr
					return
				}
				logger.Warnf(ctx, "[IM] project output mirror rejected by sandbox rule; preserving existing work and separate delivery reason_code=%s", imLogReason(err))
				return
			}
			logger.Warnf(ctx, "[IM] project output not archived; preserving existing work and separate delivery")
			return
		}
		hash := sha256.Sum256(data)
		mirrored[name] = hex.EncodeToString(hash[:])
	}
	for _, text := range texts {
		save(text.Name, []byte(text.Content))
	}
	for _, file := range files {
		save(file.FileName, file.Data)
	}
	if fatalErr != nil {
		return nil, fatalErr
	}
	return mirrored, nil
}

func imProjectRevisionMember(
	manifest *appservice.WorkspaceManifest, messageID string, artifact types.MessageArtifact, mirrored map[string]string,
) bool {
	if manifest == nil || manifest.RevisionID == "" || manifest.TurnID != messageID {
		return false
	}
	for _, file := range manifest.Files {
		exactCopy := file.Path == artifact.FileName && file.SHA256 != "" && mirrored[file.Path] == file.SHA256
		if (file.Resource == artifact.URL || exactCopy) && file.SHA256 == artifact.ContentHash && file.Size == artifact.FileSize {
			return true
		}
	}
	return false
}

func markIMProjectOutputUncertain(ctx context.Context) context.Context {
	if ctx == nil {
		return withIMTurnState(context.Background(), func(s *imTurnState) {
			s.projectOutputUncertain = true
		})
	}
	if st := imTurnStateFromContext(ctx); st != nil && st.artifactTurn != nil {
		st.artifactTurn.uncertain = true
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.projectOutputUncertain = true
	})
}

// markIMProjectOutputRange persists known delivery states for positions that
// were not externally sent. It stops at the first durable receipt failure so
// every remaining position stays unresolved instead of being guessed.
func (s *Service) markIMProjectOutputRange(
	ctx context.Context,
	binding *octoExecutionBinding,
	msg *types.Message,
	artifacts types.MessageArtifacts,
	from int,
	state string,
	names []string,
) (context.Context, []string, bool) {
	if binding == nil || msg == nil {
		return markIMProjectOutputUncertain(ctx), names, true
	}
	for i := from; i < len(artifacts); i++ {
		if err := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, state); err != nil {
			return markIMProjectOutputUncertain(ctx), names, true
		}
		names = append(names, artifacts[i].FileName)
	}
	return ctx, names, false
}

func (s *Service) blockIMProjectOutputDelivery(
	ctx context.Context,
	binding *octoExecutionBinding,
	msg *types.Message,
	artifacts types.MessageArtifacts,
	partial bool,
	answer string,
	notice string,
) (context.Context, string, error) {
	ctx = withIMTurnState(ctx, func(st *imTurnState) { st.projectDeliveryBlocked = true })
	ctx, _, _ = s.markIMProjectOutputRange(ctx, binding, msg, artifacts, 0, "saved", nil)
	answer = appendIMProjectAnswer(imUnconfirmedArtifactAnswer(answer), savedOutputAnswer(ctx, msg, partial))
	answer = appendIMProjectAnswer(answer, notice)
	return ctx, answer, nil
}

// deliverIMProjectOutputs is the only automatic project-output sender. Exact
// revision members are bound and revalidated; derived or independent exports
// keep their existing file-delivery authorization path without a false
// revision association. Any binding or revision/source verification failure
// blocks every automatic send. Each channel result is persisted before the
// next send and an unknown result stops the batch for reconciliation only.
func (s *Service) deliverIMProjectOutputs(
	ctx context.Context,
	turn appservice.IMProjectTurnSession,
	msg *types.Message,
	manifest *appservice.WorkspaceManifest,
	artifacts types.MessageArtifacts,
	partial bool,
	answer string,
	plan *teamPlan,
	mirrored map[string]string,
) (context.Context, string, error) {
	st := imTurnStateFromContext(ctx)
	var binding *octoExecutionBinding
	if st != nil {
		binding = st.outputBinding
	}
	if binding == nil || msg == nil || turn == nil {
		return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
			"项目已保存，但交付关联未确认，未发送附件。")
	}
	sender, ok := binding.adapter.(generatedFileSender)
	if !ok {
		return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
			"当前渠道不支持附件投递，未发送附件。")
	}
	revisionID := ""
	if st != nil {
		revisionID = st.projectOutputRevision
	}
	if revisionID == "" && manifest != nil {
		revisionID = manifest.RevisionID
	}
	selections := map[string]*workspaceSelection{}
	if st != nil && st.projectOutputStage != nil {
		for i := range st.projectOutputStage.workspace {
			sel := &st.projectOutputStage.workspace[i]
			selections[sel.file.FileName] = sel
		}
	}
	if revisionID != "" {
		for index, artifact := range artifacts {
			var err error
			if selections[artifact.FileName] != nil {
				// Explicit selections were bound before the saved/send decision.
				continue
			}
			if imProjectRevisionMember(manifest, msg.ID, artifact, nil) {
				err = turn.BindDelivery(ctx, revisionID, msg.ID, index, artifact.ContentHash)
			} else if imProjectRevisionMember(manifest, msg.ID, artifact, mirrored) {
				err = turn.(imProjectOutputMirror).BindMirroredDelivery(ctx, revisionID, msg.ID, index, artifact)
			} else {
				continue
			}
			if err != nil {
				if imProjectDenied(err) || errors.Is(err, appservice.ErrWorkspaceUnavailable) {
					return ctx, "", err
				}
				return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
					"项目已保存，但成品与当前修订的交付关联未确认，未发送附件。")
			}
		}
		if err := turn.VerifyDelivery(ctx, revisionID); err != nil {
			if imProjectDenied(err) || errors.Is(err, appservice.ErrWorkspaceUnavailable) {
				return ctx, "", err
			}
			return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
				"项目来源、租约或交付授权复核未通过，未发送附件。")
		}
	}
	port := s.businessPort()
	report := outputReceipts(ctx, len(artifacts))
	var sent, failed, unknown []string
	for i, artifact := range artifacts {
		check := func(checkCtx context.Context) error {
			if checkCtx == nil || checkIMProjectBoundary(checkCtx) != nil ||
				!projectPlanCurrent(checkCtx, msg, plan) {
				return ErrScopeDenied
			}
			if _, err := binding.recheck(checkCtx); err != nil {
				return err
			}
			if sel := selections[artifact.FileName]; sel != nil {
				active, ok := turn.(workspaceDeliveryTurn)
				if !ok {
					return ErrScopeDenied
				}
				return active.VerifyWorkspaceDelivery(checkCtx, sel.rel, sel.revision, sel.file.ContentHash)
			}
			if revisionID != "" {
				return turn.VerifyDelivery(checkCtx, revisionID)
			}
			if st != nil && st.projectOutputIndependent {
				return s.projectTurns.VerifyOutputRevision(checkCtx, "", msg.ID, false, false, st.projectOutputProof)
			}
			return nil
		}
		callCtx, err := port.WithCurrentFileDeliveryAuthority(
			port.WithFileDeliveryExtraCheck(ctx, check), true,
		)
		if err != nil || port.ValidateFileDeliveryAuthority(callCtx) != nil {
			return ctx, "", ErrScopeDenied
		}
		data, readErr := s.readIMArtifact(callCtx, artifact)
		if check(callCtx) != nil || port.ValidateFileDeliveryAuthority(callCtx) != nil {
			return ctx, "", ErrScopeDenied
		}
		if readErr != nil {
			report(i, "failed")
			failed = append(failed, artifact.FileName)
			if receiptErr := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, "failed"); receiptErr != nil {
				if imProjectDenied(receiptErr) {
					return ctx, "", receiptErr
				}
				ctx = markIMProjectOutputUncertain(ctx)
				break
			}
			continue
		}
		contentType := mime.TypeByExtension(strings.ToLower(path.Ext(artifact.FileName)))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		sendErr := plan.sendFiles(callCtx, originalReceipts(i, artifacts[i:i+1]), func() error {
			if check(callCtx) != nil || port.ValidateFileDeliveryAuthority(callCtx) != nil {
				return ErrScopeDenied
			}
			if reporting, ok := sender.(interface {
				SendGeneratedFileWithResult(context.Context, *IncomingMessage, string, []byte, string) (string, error)
			}); ok {
				_, err := reporting.SendGeneratedFileWithResult(callCtx, &binding.msg, artifact.FileName, data, contentType)
				return err
			}
			return sender.SendGeneratedFile(callCtx, &binding.msg, artifact.FileName, data, contentType)
		})
		state := outputDeliveryState(sendErr)
		report(i, state)
		switch state {
		case "sent":
			recordTeamFile(ctx)
			sent = append(sent, artifact.FileName)
		case "failed":
			failed = append(failed, artifact.FileName)
		default:
			unknown = append(unknown, artifact.FileName)
		}
		receiptErr := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, state)
		if imProjectDenied(sendErr) || imProjectDenied(receiptErr) || checkIMProjectBoundary(ctx) != nil {
			return ctx, "", ErrScopeDenied
		}
		if receiptErr != nil {
			ctx = markIMProjectOutputUncertain(ctx)
			break
		}
		if state == "unknown" {
			ctx = markIMProjectOutputUncertain(ctx)
			if len(artifacts) > i+1 {
				ctx, _, _ = s.markIMProjectOutputRange(ctx, binding, msg, artifacts, i+1, "saved", nil)
			}
			break
		}
	}
	if state := imTurnStateFromContext(ctx); state != nil && state.projectOutputUncertain && len(unknown) == 0 {
		answer = appendIMProjectAnswer(answer, "投递回执保存未确认，请先核对会话。")
	}
	if manifest != nil && manifest.RevisionID != "" && (len(failed) > 0 || len(unknown) > 0) {
		answer = appendIMProjectAnswer(answer, "项目已保存。")
	}
	paused := artifacts[len(sent)+len(failed)+len(unknown):]
	if len(failed) > 0 || len(unknown) > 0 || len(paused) > 0 {
		answer = imDeliveryClaim.ReplaceAllString(answer, "文件发送状态待确认")
	}
	if len(sent) > 0 {
		answer = renderDeliveredArtifactNames(answer, sent)
		answer = appendIMProjectAnswer(answer, "已发送文件："+strings.Join(sent, "、")+"。")
	}
	if len(failed) > 0 {
		answer = renderIMArtifactAnswer(answer, failed, false)
		answer = appendIMProjectAnswer(answer, "原件已保存，本次文件发送失败："+strings.Join(failed, "、")+"。")
	}
	if len(unknown) > 0 {
		answer = renderIMArtifactAnswer(answer, unknown, false)
		answer = appendIMProjectAnswer(answer, "原件已保存；文件发送状态未知，请先检查会话再重试："+strings.Join(unknown, "、")+"。")
	}
	if len(paused) > 0 {
		pausedNames := make([]string, 0, len(paused))
		for _, file := range paused {
			pausedNames = append(pausedNames, file.FileName)
		}
		answer = renderIMArtifactAnswer(answer, pausedNames, false)
		answer = replaceBareSandboxLinks(answer, nil)
		answer = appendIMProjectAnswer(answer, fmt.Sprintf("其余 %d 份附件因回执未确认而暂停发送。", len(paused)))
	}
	if partial {
		answer = appendIMProjectAnswer(answer, "部分成品未能确认保存。")
	}
	return ctx, answer, nil
}

func (s *Service) imProjectArtifactSelector(ctx context.Context, t *imArtifactTurn, stage *imProjectOutputStage) (*appservice.IMArtifactSnapshot, func(string, bool) appservice.IMArtifactSelection) {
	fold := cases.Fold().String
	budget := imDeliveryBudget{seen: map[string]bool{}}
	handledNames := map[string]bool{}
	stage.mu.Lock()
	for _, sel := range stage.workspace {
		budget.take(sel.file.FileName, sel.file.FileSize)
	}
	for _, file := range stage.text {
		if !stage.blockedAuto[fold(file.Name)] {
			budget.take(file.Name, int64(len(file.Content)))
		}
	}
	for key := range stage.blockedAuto {
		handledNames[key] = true
	}
	stage.mu.Unlock()

	// Attempted names block substitution but only actual files cost capacity.
	if st := imTurnStateFromContext(ctx); st != nil && st.textOutput != nil {
		textStage := st.textOutput
		textStage.mu.Lock()
		for _, name := range textStage.attempted {
			handledNames[fold(name)] = true
		}
		for _, file := range textStage.files {
			budget.take(file.FileName, file.FileSize)
		}
		textStage.mu.Unlock()
	}
	port := s.businessPort()
	if delivered, err := port.DeliveredTextFiles(ctx); err == nil {
		for _, file := range delivered {
			budget.take(file.Name, int64(len(file.Content)))
		}
	}
	text := t.req.msg.Content
	if principal, ok := port.PrincipalFromContext(ctx); ok {
		text = principal.MessageText
	}
	return t.snapshot.WithDeliveryUsage(budget.files, budget.bytes), imArtifactSelector(text, func(name string) bool {
		key := fold(name)
		return handledNames[key] || budget.seen[key]
	})
}

// stageIMProjectOutputs reads selected sandbox outputs into memory before the
// project seal. It creates no provider object, MessageArtifactRecord or resend
// pointer; those remain unavailable if the project commit fails.
func (s *Service) stageIMProjectOutputs(
	ctx context.Context, msg *types.Message, _ string, stage *imProjectOutputStage,
) {
	if stage == nil || msg == nil {
		return
	}
	st := imTurnStateFromContext(ctx)
	var t *imArtifactTurn
	if st != nil {
		t = st.artifactTurn
	}
	if t == nil || t.snapshot == nil || st.privateOriginalTurn || (st.prohibitFileDelivery && !st.saveOnly) {
		return
	}
	// Listing outputs would itself start Docker on a fresh text-only turn.
	// All sandbox writers bind this barrier first. Text exports already
	// staged in memory still follow the normal delivery path.
	if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && grant.AllowProject {
		if !grant.AllowShell && !grant.AllowSkills {
			return
		}
		if _, bound := grant.TurnBarrier.ProjectSandboxID(); !bound {
			return
		}
	}
	if t.startErr != nil || t.authorize(ctx) != nil {
		stage.mu.Lock()
		stage.stageErr = errors.Join(stage.stageErr, ErrScopeDenied)
		stage.mu.Unlock()
		return
	}
	stager, ok := s.artifactCollector.(imArtifactStager)
	if !ok {
		return
	}
	snapshot, selector := s.imProjectArtifactSelector(ctx, t, stage)
	staged, err := stager.StageIM(ctx, snapshot, msg.ID, selector)
	// Keep the substitution guard even for adapters returning unfiltered results.
	staged = slices.DeleteFunc(staged, func(f appservice.StagedIMArtifact) bool {
		return selector(f.FileName, false) == appservice.IMArtifactAlreadyHandled
	})
	stage.mu.Lock()
	stage.sandbox = staged
	stage.snapshot = t.snapshot
	stage.stageErr = errors.Join(stage.stageErr, err)
	stage.mu.Unlock()
}

// commitIMProjectOutputs runs only after the project revision has committed.
// It persists staged bytes, records visible MessageArtifactRecord rows and a
// staged resend pointer. The existing post-message finalization converts that
// pointer to a saved batch that can be retrieved with “重发文件”; no external
// send happens in this first slice.
func (s *Service) commitIMProjectOutputs(
	ctx context.Context, msg *types.Message, stage *imProjectOutputStage, plan *teamPlan, turn appservice.IMProjectTurnSession,
) (types.MessageArtifacts, bool, error) {
	texts, sandbox, snapshot, stageErr := stage.snapshotOutputs()
	if len(texts) == 0 && len(sandbox) == 0 {
		return nil, stageErr != nil, nil
	}
	st := imTurnStateFromContext(ctx)
	var binding *octoExecutionBinding
	if st != nil {
		binding = st.outputBinding
	}
	if binding == nil {
		return nil, stageErr != nil, ErrScopeDenied
	}
	validate := func(check context.Context) error {
		if check.Err() != nil || event.CheckCompletionEvidence(check) != nil || !projectPlanCurrent(check, msg, plan) {
			return ErrScopeDenied
		}
		_, err := binding.recheck(check)
		return err
	}
	var persisted types.MessageArtifacts
	discard := func(artifacts types.MessageArtifacts) {
		cleaner, ok := s.artifactCollector.(imArtifactDiscarder)
		if !ok || len(artifacts) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, artifact := range artifacts {
			_ = cleaner.DiscardDeliveredText(cleanup, msg.ID, artifact)
		}
	}
	var textArtifacts types.MessageArtifacts
	if len(texts) > 0 {
		collector, ok := s.artifactCollector.(imDeliveredTextCollector)
		if !ok {
			return nil, true, errors.New("text artifact collector unavailable")
		}
		for _, file := range texts {
			data := []byte(file.Content)
			artifact, err := collector.PersistDeliveredText(
				ctx, binding.sessionID, msg.ID, binding.tenantID, file.Name, data, validate,
			)
			if err != nil {
				discard(persisted)
				return nil, true, err
			}
			persisted = append(persisted, artifact)
			saved, err := s.readIMArtifact(ctx, artifact)
			if err != nil || !bytes.Equal(saved, data) || artifact.FileName != file.Name {
				discard(persisted)
				return nil, true, errors.New("text artifact verification failed")
			}
			textArtifacts = append(textArtifacts, artifact)
		}
	}
	var sandboxArtifacts types.MessageArtifacts
	if len(sandbox) > 0 {
		persister, ok := s.artifactCollector.(imStagedArtifactPersister)
		if !ok || snapshot == nil {
			discard(persisted)
			return nil, true, errors.New("staged artifact persistence unavailable")
		}
		artifacts, err := persister.PersistIMStaged(ctx, snapshot, msg.ID, sandbox)
		if err != nil {
			discard(persisted)
			return nil, true, err
		}
		sandboxArtifacts = artifacts
		persisted = append(persisted, sandboxArtifacts...)
		if len(stage.workspace) > 0 {
			if len(artifacts) != len(sandbox) {
				discard(persisted)
				return nil, true, ErrScopeDenied
			}
			for i, sel := range stage.workspace {
				artifacts[i].SourcePath = sel.file.SourcePath
				a := artifacts[i]
				if a.FileName != sel.file.FileName || a.ContentHash != sel.file.ContentHash || a.FileSize != sel.file.FileSize {
					discard(persisted)
					return nil, true, ErrScopeDenied
				}
			}
		}
	}
	all := append(append(types.MessageArtifacts(nil), textArtifacts...), sandboxArtifacts...)
	if len(all) == 0 {
		return nil, stageErr != nil, nil
	}
	if !projectPlanCurrent(ctx, msg, plan) {
		discard(persisted)
		return nil, true, ErrScopeDenied
	}
	if err := binding.commitOutputBatchWithRows(ctx, msg, all, true, true, 0, func(tx *gorm.DB) error {
		return stage.bindWorkspaceCopies(ctx, tx, turn, msg.ID, all)
	}); err != nil {
		discard(persisted)
		return nil, true, err
	}
	return all, stageErr != nil, nil
}

// Artifact rows must exist before binding. Do not finalize the staged
// resend pointer or expose a saved receipt until every link is durable.
func (s *imProjectOutputStage) bindWorkspaceCopies(ctx context.Context, tx *gorm.DB, turn appservice.IMProjectTurnSession, messageID string, artifacts types.MessageArtifacts) error {
	if len(s.workspace) == 0 {
		return nil
	}
	active, ok := turn.(workspaceDeliveryTurn)
	if !ok || len(artifacts) < len(s.text)+len(s.workspace) {
		return ErrScopeDenied
	}
	// Text comes first, then explicit workspace copies, then collected files.
	for i, sel := range s.workspace {
		index := len(s.text) + i
		if err := active.BindWorkspaceDeliveryTx(ctx, tx, sel.rel, sel.revision, messageID, index, artifacts[index]); err != nil {
			return err
		}
	}
	return nil
}

func (s *imProjectOutputStage) publish(ctx context.Context, msg *types.Message, all types.MessageArtifacts) {
	st := imTurnStateFromContext(ctx)
	textArtifacts, sandboxArtifacts := all[:len(s.text)], all[len(s.text):]
	msg.Artifacts = append(types.MessageArtifacts(nil), all...)
	if len(textArtifacts) > 0 && st != nil && st.textOutput != nil {
		textStage := st.textOutput
		textStage.mu.Lock()
		textStage.files = append(textStage.files, textArtifacts...)
		textStage.mu.Unlock()
	}
	if len(sandboxArtifacts) > 0 && st != nil && st.artifactTurn != nil {
		t := st.artifactTurn
		t.outputs = append(t.outputs, sandboxArtifacts...)
	}
}

func (s *Service) abortIMProjectTurn(ctx context.Context, turn appservice.IMProjectTurnSession) {
	if turn == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = turn.Abort(cleanup)
}
