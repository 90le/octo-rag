package agent

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

const finishEvidenceRecheckTimeout = 5 * time.Second

var errSharedEvidence = errors.New("team evidence changed or is no longer authorized; start a fresh search")

// SetSharedEvidenceGuard binds the server's live source verifier. No model
// argument may replace the verifier or supply the accepted versions.
func (e *AgentEngine) SetSharedEvidenceGuard(b *collaboration.Binding, guard func(context.Context, []collaboration.EvidenceVersion) bool) {
	if b == nil {
		b = e.collaboration
	}
	e.evidenceBinding = b
	e.sharedEvidenceGuard = guard
}

// SetWikiEvidenceRecorder installs the application-owned turn trace sink.
// The agent layer carries only the neutral evidence struct; the caller decides
// how to persist or aggregate it.
func (e *AgentEngine) SetWikiEvidenceRecorder(record func(context.Context, []types.WikiReadEvidence)) {
	e.wikiEvidenceRecorder = record
}

// SetDocumentEvidenceRecorder installs the application-owned sink for
// version-bound physical document reads discovered in shared team evidence.
func (e *AgentEngine) SetDocumentEvidenceRecorder(record func(context.Context, []types.DocumentReadEvidence)) {
	e.docEvidenceRecorder = record
}

func (e *AgentEngine) checkSharedEvidence(ctx context.Context) error {
	b := e.evidenceBinding
	if b == nil || e.sharedEvidenceGuard == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	refs, err := b.EvidenceSources(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		e.sharedEvidenceRevoked.Store(true)
		return errors.Join(errSharedEvidence, err)
	}
	if len(refs) == 0 {
		if e.sharedEvidenceActive.Load() {
			e.sharedEvidenceRevoked.Store(true)
			return errSharedEvidence
		}
		return ctx.Err()
	}
	e.sharedEvidenceActive.Store(true)
	valid := e.sharedEvidenceGuard(ctx, refs)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !valid {
		e.sharedEvidenceRevoked.Store(true)
		return errSharedEvidence
	}
	return nil
}

// Capture only durable source fingerprints, identity and the verifier.
// Do not retain an engine, its cancellable context, or mutable group state
// across asynchronous IM delivery and Web file collection.
func (e *AgentEngine) completionEvidence(ctx context.Context) (bool, func(context.Context) error) {
	b, verify := e.evidenceBinding, e.sharedEvidenceGuard
	if b == nil || verify == nil {
		return false, nil
	}
	refs, err := b.EvidenceSources(ctx)
	if err != nil || (len(refs) == 0 && e.sharedEvidenceActive.Load()) {
		return true, nil
	}
	if len(refs) == 0 {
		return false, nil
	}
	tenant, ok := types.TenantIDFromContext(ctx)
	owner, explicit := ctx.Value(types.PrincipalContextKey).(types.Principal)
	if !ok || tenant == 0 || tenant != b.Scope.TenantID || !explicit || !owner.Valid() {
		return true, nil
	}
	owner = owner.Normalize()
	auth := types.PrincipalAuthSourceFromContext(ctx)
	im := types.HasIMKnowledgeScope(ctx)
	return true, func(call context.Context) error {
		if call == nil {
			return errSharedEvidence
		}
		if err := call.Err(); err != nil {
			return err
		}
		principal, present := call.Value(types.PrincipalContextKey).(types.Principal)
		t, _ := types.TenantIDFromContext(call)
		if !present || principal.Normalize() != owner || t != tenant || types.HasIMKnowledgeScope(call) != im ||
			types.PrincipalAuthSourceFromContext(call) != auth || !verify(call, refs) {
			return errSharedEvidence
		}
		return call.Err()
	}
}

func (e *AgentEngine) recordCompletionEvidence(ctx context.Context) {
	if e.evidenceBinding == nil || e.sharedEvidenceGuard == nil {
		return
	}
	refs, err := e.evidenceBinding.EvidenceSources(ctx)
	if err != nil {
		return
	}
	evidence := make([]types.WikiReadEvidence, 0)
	for _, ref := range refs {
		if !ref.WikiOnly() || len(ref.Digest) != 64 {
			continue
		}
		version, err := strconv.Atoi(ref.Version)
		if err != nil || version <= 0 {
			continue
		}
		ev := types.WikiReadEvidence{
			KnowledgeBaseID: ref.Library, Slug: ref.WikiSlug,
			Version: version, ContentDigest: ref.Digest,
		}
		// The shared guard already checked this exact page through WikiPageInScope.
		// Without that observation keep the conservative legacy proof.
		ev.SourceDocs = types.ObservedWikiSourceDocs(ctx, ev)
		evidence = append(evidence, ev)
	}
	if len(evidence) > 0 {
		if e.wikiEvidenceRecorder != nil {
			e.wikiEvidenceRecorder(ctx, evidence)
		}
	}

	documents := make([]types.DocumentReadEvidence, 0)
	for _, ref := range refs {
		if !ref.DocumentOnly() || ref.Library == "" || ref.Document == "" || ref.Version == "" ||
			len(ref.Digest) != 64 || !types.ValidateDocumentPages(ref.Pages) {
			continue
		}
		documents = append(documents, types.DocumentReadEvidence{
			KnowledgeBaseID: ref.Library,
			KnowledgeID:     ref.Document,
			Version:         ref.Version,
			Digest:          ref.Digest,
			Pages:           ref.Pages,
		})
	}
	if len(documents) > 0 && e.docEvidenceRecorder != nil {
		e.docEvidenceRecorder(ctx, documents)
	}
}

func (e *AgentEngine) finishEvidence(ctx context.Context, state *types.AgentState, err error) error {
	if err == nil && state.Suspended == nil {
		err = e.checkSharedEvidence(ctx)
	}
	if err != nil {
		// Preserve the original failure. Only the authorization verdict determines
		// whether the turn's derived material can survive cancellation. Bound the
		// detached verification so slow storage or auth calls cannot block exit.
		checkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finishEvidenceRecheckTimeout)
		defer cancel()
		if e.contextGuard != nil {
			if guardErr := e.contextGuard(checkCtx); guardErr != nil && !errors.Is(guardErr, collaboration.ErrConflict) {
				e.authorityRevoked.Store(true)
			}
		}
		if e.hasPagedEvidence() && e.checkPagedEvidence(checkCtx) != nil {
			e.authorityRevoked.Store(true)
		}
		if e.sharedEvidenceActive.Load() && !errors.Is(err, errSharedEvidence) {
			if checkErr := e.checkSharedEvidence(checkCtx); checkErr != nil {
				e.sharedEvidenceRevoked.Store(true)
			}
		}
	}
	if e.withholdDerived(err) {
		state.FinalAnswer = ""
		state.RoundSteps = nil
		state.SuspendedStep = nil
		e.progress.mu.Lock()
		e.progress.collaborationDeliveries = nil
		e.progress.mu.Unlock()
		state.KnowledgeRefs = nil
		state.IsComplete = false
		e.closeResultPages()
	}
	return err
}

func (e *AgentEngine) withholdDerived(err error) bool {
	return err != nil && (errors.Is(err, errSharedEvidence) || errors.Is(err, errExpiredPage) ||
		errors.Is(err, collaboration.ErrScope) || errors.Is(err, types.ErrIMSandboxDenied) ||
		e.sharedEvidenceRevoked.Load() || e.authorityRevoked.Load())
}
