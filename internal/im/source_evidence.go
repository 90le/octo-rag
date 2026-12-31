package im

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

type sourceEvidenceCheck struct {
	TenantID              uint64
	AllowedKnowledgeBases map[string]bool
	OpenOriginals         string
	References            types.References
	QualityJSON           string
	RequireSources        bool
}

type imSourceProof struct {
	mu           sync.Mutex
	denied       bool
	refs         types.References
	quality      string
	projectProof *types.ResultSourceProof
	verify       func(context.Context, types.References, string) error
}

func withIMSourceProof(
	ctx context.Context, verify func(context.Context, types.References, string) error,
) (context.Context, *imSourceProof) {
	proof := &imSourceProof{verify: verify}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.sourceProof = proof
	}), proof
}

func imSourceProofFromContext(ctx context.Context) *imSourceProof {
	st := imTurnStateFromContext(ctx)
	if st == nil {
		return nil
	}
	return st.sourceProof
}

func (p *imSourceProof) record(refs []*types.SearchResult, quality string) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.refs = cloneIMSourceReferences(types.References(refs))
	p.quality = quality
	p.mu.Unlock()
}

// snapshot returns the latest server-observed source proof for durable project
// provenance. Callers must run check(ctx) on the same live turn before using it.
func (p *imSourceProof) snapshot() (types.References, string) {
	if p == nil {
		return nil, ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneIMSourceReferences(p.refs), p.quality
}

func (p *imSourceProof) recordProjectProof(raw interface{}) {
	if p == nil {
		return
	}
	proof, ok := raw.(*types.ResultSourceProof)
	p.mu.Lock()
	if ok && proof != nil {
		p.projectProof = collaboration.CloneResultSourceProof(proof)
	} else {
		p.projectProof = nil
	}
	p.mu.Unlock()
}

func (p *imSourceProof) projectProofSnapshot() *types.ResultSourceProof {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return collaboration.CloneResultSourceProof(p.projectProof)
}

func (p *imSourceProof) bind(ctx context.Context) bool {
	if p == nil || ctx == nil {
		return false
	}
	if event.HasCompletionEvidence(ctx) {
		return true
	}
	event.BindCompletionEvidence(ctx, event.AgentCompleteData{
		RequiresEvidence: true,
		RecheckEvidence:  p.check,
	})
	return event.HasCompletionEvidence(ctx)
}

func (p *imSourceProof) bindIfEvidence(ctx context.Context) bool {
	if p == nil || !p.hasEvidence() {
		return false
	}
	return p.bind(ctx)
}

func (p *imSourceProof) hasEvidence() bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, ref := range p.refs {
		if imSourceReferenceCarriesProof(ref) {
			return true
		}
	}
	if strings.TrimSpace(p.quality) == "" {
		return false
	}
	var quality struct {
		Status    string `json:"status"`
		Truncated bool   `json:"truncated"`
		Sources   []struct {
			WikiSlug   string `json:"wiki_slug"`
			DocumentID string `json:"document_id"`
			ChunkID    string `json:"chunk_id"`
		} `json:"sources"`
	}
	if json.Unmarshal([]byte(p.quality), &quality) != nil {
		return true
	}
	if quality.Truncated || quality.Status == "failed" || strings.TrimSpace(p.quality) == "null" {
		return true
	}
	for _, source := range quality.Sources {
		if source.WikiSlug != "" || source.DocumentID != "" {
			return true
		}
	}
	return (quality.Status == "retrieved" || quality.Status == "retrieval_warning") && len(quality.Sources) > 0
}

func imSourceReferenceCarriesProof(ref *types.SearchResult) bool {
	if ref == nil || ref.ID == "" || ref.KnowledgeBaseID == "" {
		return false
	}
	if strings.HasPrefix(ref.ID, "document:") {
		return true
	}
	return ref.ContentRevision > 0 || strings.TrimSpace(ref.Content) != "" || ref.ContentRewritten ||
		len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 || len(ref.MatchedImages) > 0 || len(ref.CitationSources) > 0
}

func (p *imSourceProof) check(ctx context.Context) error {
	if p == nil {
		return ErrScopeDenied
	}
	p.mu.Lock()
	if p.denied || ctx == nil || ctx.Err() != nil || p.verify == nil {
		p.denied = true
		p.mu.Unlock()
		return ErrScopeDenied
	}
	refs := cloneIMSourceReferences(p.refs)
	quality := p.quality
	verify := p.verify
	p.mu.Unlock()
	// The event guard sees only the terminal result. Direct checks at seal
	// and delivery use the same budget, never a second round of retries.
	err := event.RetryEvidenceCheck(ctx, func(call context.Context) error {
		err := verify(call, refs, quality)
		if errors.Is(err, ErrScopeDenied) || errors.Is(err, types.ErrIMSandboxDenied) || errors.Is(err, ErrOctoDenied) {
			return ErrScopeDenied
		}
		return err
	}, ErrOctoMembershipUnavailable)
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil || p.denied {
		p.denied = true
		if err != nil && !errors.Is(err, context.Canceled) {
			logger.Warnf(ctx, "[IM] source proof verification failed sub_reason=source_proof_mismatch: %v", err)
		}
		return ErrScopeDenied
	}
	return nil
}

func cloneIMSourceReferences(refs types.References) types.References {
	if len(refs) == 0 {
		return nil
	}
	out := make(types.References, 0, len(refs))
	for _, ref := range refs {
		if ref == nil {
			out = append(out, nil)
			continue
		}
		copied := *ref
		if len(ref.CitationSources) > 0 {
			copied.CitationSources = make([]*types.SearchResult, 0, len(ref.CitationSources))
			for _, source := range ref.CitationSources {
				if source == nil {
					copied.CitationSources = append(copied.CitationSources, nil)
					continue
				}
				sourceCopy := *source
				sourceCopy.CitationSources = nil
				copied.CitationSources = append(copied.CitationSources, &sourceCopy)
			}
		}
		out = append(out, &copied)
	}
	return out
}

// SourceEvidenceAllowedMap returns every library id in an authorized IM scope.
func SourceEvidenceAllowedMap(scope *ExecutionScope) map[string]bool {
	if scope == nil {
		return nil
	}
	allowed := map[string]bool{}
	for _, ids := range [][]string{scope.KnowledgeBaseIDs, scope.ManageKnowledgeBaseIDs, scope.ReadIssueKnowledgeBaseIDs} {
		for _, id := range ids {
			if id != "" {
				allowed[id] = true
			}
		}
	}
	return allowed
}

func sourceEvidenceTenant(ctx context.Context, req *qaRequest) uint64 {
	if req != nil && req.channel != nil && req.channel.TenantID != 0 {
		return req.channel.TenantID
	}
	tenant, _ := types.TenantIDFromContext(ctx)
	return tenant
}

func (s *Service) withIMSourceEvidenceProof(
	ctx context.Context, req *qaRequest,
) (context.Context, *imSourceProof) {
	if s == nil || req == nil || req.channel == nil {
		return ctx, nil
	}
	allowed := SourceEvidenceAllowedMap(req.scope)
	if allowed == nil && req.channel.KnowledgeBaseID != "" {
		allowed = map[string]bool{req.channel.KnowledgeBaseID: true}
	}
	tenant := sourceEvidenceTenant(ctx, req)
	verify := func(checkCtx context.Context, refs types.References, quality string) error {
		if checkCtx == nil || checkCtx.Err() != nil {
			return ErrScopeDenied
		}
		if octoBusinessPortFromContext(checkCtx) == nil && s.octoBusiness != nil {
			checkCtx = withOctoBusinessPort(checkCtx, s.octoBusiness)
		}
		if req.scope != nil {
			if req.octoBinding != nil {
				if _, err := req.octoBinding.recheck(checkCtx); err != nil {
					return err
				}
			} else {
				if req.adapter == nil || req.msg == nil || req.channel == nil {
					return ErrScopeDenied
				}
				current, err := authorizeExecution(checkCtx, req.adapter, req.channel, req.msg)
				if err != nil {
					return err
				}
				if !current.MonotonicallyCovers(req.scope) {
					return ErrScopeDenied
				}
			}
		}
		openOriginals := ""
		if req.scope != nil {
			openOriginals = req.scope.OpenOriginals
		}
		if openOriginals == "" {
			openOriginals, _ = types.IMOriginalsFromContext(checkCtx)
		}
		// Preserve transport errors until the retry boundary. The ordinary
		// one-shot IM helper intentionally collapses all failures to denial.
		port := octoBusinessPortFromContext(checkCtx)
		if port == nil {
			return ErrScopeDenied
		}
		return port.VerifyIMSourceEvidence(checkCtx, OctoSourceEvidenceCheck{
			TenantID: tenant, AllowedKnowledgeBases: allowed, OpenOriginals: openOriginals,
			References: refs, QualityJSON: quality,
		})
	}
	return withIMSourceProof(ctx, verify)
}

func captureIMSourceProof(ctx context.Context, refs []*types.SearchResult) {
	proof := imSourceProofFromContext(ctx)
	if proof == nil {
		return
	}
	proof.record(refs, encodedIMQualityTurn(ctx))
}

func guardIMEvidenceBoundary(ctx context.Context, proof *imSourceProof, trustedAgent bool) {
	if (proof != nil && proof.bindIfEvidence(ctx)) || trustedAgent {
		event.GuardCompletionEvidence(ctx)
	}
}
