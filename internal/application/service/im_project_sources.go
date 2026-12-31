package service

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"gorm.io/gorm"
)

type imProjectOpenFile struct {
	KnowledgeBaseID string
	KnowledgeID     string
	Name            string
	SHA256          string
	Revision        string
	ResourceID      string
}

type imProjectQualitySource struct {
	SourceDocs      string `json:"source_docs,omitempty"`
	Library         string `json:"library"`
	WikiSlug        string `json:"wiki_slug,omitempty"`
	Version         int    `json:"wiki_version,omitempty"`
	Digest          string `json:"wiki_digest,omitempty"`
	ChunkID         string `json:"chunk_id,omitempty"`
	ContentRevision int    `json:"content_revision,omitempty"`
	ContentDigest   string `json:"content_digest,omitempty"`
	DocumentID      string `json:"document_id,omitempty"`
	DocumentVersion string `json:"document_version,omitempty"`
	DocumentDigest  string `json:"document_digest,omitempty"`
	DocumentPages   string `json:"document_pages,omitempty"`
}

type imProjectQualityTurn struct {
	Status    string                   `json:"status"`
	Sources   []imProjectQualitySource `json:"sources,omitempty"`
	Truncated bool                     `json:"truncated,omitempty"`
}

// IMProjectSourceEvidence is the server-verified, turn-local provenance that
// may be attached to files created or changed by one controlled project turn.
// It is populated only from the live OriginalCatalog and server-observed source
// proof; model output and attachment text are never accepted as provenance.
type IMProjectSourceEvidence struct {
	RequireSourceRevalidation bool
	Originals                 []types.KnowledgeOriginalRef
	References                types.References
	QualityJSON               string
	// ResumeSources is the server-validated ResultSourceProof source set for
	// this turn. It covers resource and managed-document reads that never
	// appear in KnowledgeReferences or QualityJSON.
	ResumeSources []types.ResumeSource
	// ResumeSourcesErr records an incomplete or malformed ResultSourceProof
	// detected before Finish. Pure text turns without staged outputs or
	// project mutations do not call projectProvenance, while any project
	// mutation or export revalidation fails closed when this is non-nil.
	ResumeSourcesErr error
	// ValidateResumeSources re-runs the server's exact managed-document and
	// resource view validator at the project seal boundary. The preflight
	// check alone is not sufficient because a view can change before commit.
	ValidateResumeSources func(context.Context, []types.ResumeSource) error
}

// WithIMProjectSourceEvidence carries trusted source evidence to the project
// commit boundary. The evidence is revalidated before any file records it.
func WithIMProjectSourceEvidence(ctx context.Context, evidence IMProjectSourceEvidence) context.Context {
	if ctx == nil {
		return ctx
	}
	evidence.Originals = append([]types.KnowledgeOriginalRef(nil), evidence.Originals...)
	evidence.References = append(types.References(nil), evidence.References...)
	evidence.ResumeSources = append([]types.ResumeSource(nil), evidence.ResumeSources...)
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.imProjectSourceEvidence = evidence
		s.hasIMProjectSourceEvidence = true
	})
}

func imProjectSourceEvidenceFromContext(ctx context.Context) (IMProjectSourceEvidence, bool) {
	if s := serviceTurnStateFromContext(ctx); s != nil && s.hasIMProjectSourceEvidence {
		return s.imProjectSourceEvidence, true
	}
	return IMProjectSourceEvidence{}, false
}

const (
	maxIMProjectOutputProofSources = 4096
	// Keep one independent proof well below octo_resend's 1 MiB metadata budget
	// across up to 12 concurrent retained pointers (12 * 64 KiB = 768 KiB).
	maxIMProjectOutputProofBytes = 64 << 10
)

// IMProjectOutputProof is the sealed, content-free source set for an
// unchanged project turn. Even a source-free export requires a valid digest.
type IMProjectOutputProof struct {
	ProjectSources      []types.KnowledgeOriginalRef `json:",omitempty"`
	ProjectSourceRefs   []types.WorkspaceSourceRef   `json:",omitempty"`
	ProjectSourceDigest string                       `json:",omitempty"`
}

// Valid reports whether the persisted output proof has a well-formed digest
// and stays within the source count and serialized size bounds.
func (p IMProjectOutputProof) Valid() bool {
	if len(p.ProjectSources)+len(p.ProjectSourceRefs) > maxIMProjectOutputProofSources || !workspaceHash.MatchString(p.ProjectSourceDigest) {
		return false
	}
	raw, err := json.Marshal(p)
	return err == nil && len(raw) <= maxIMProjectOutputProofBytes
}

// The server-generated per-turn lease fingerprint stays in the write
// ledger. Bind the proof to its exact project and operation so changing
// the pointer alone cannot substitute another turn or strip its sources.
func (p IMProjectOutputProof) digest(w workspaceWrite) string {
	p.ProjectSourceDigest = ""
	mac := hmac.New(sha256.New, []byte(w.LeaseID))
	if json.NewEncoder(mac).Encode([]any{"im-output-proof-v1", w.ScopeKey, w.OperationID, p}) != nil {
		return ""
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// UnchangedProvenance returns a cloned copy of the sealed source proof
// validated for an unchanged project turn.
func (t *IMProjectTurn) UnchangedProvenance() IMProjectOutputProof {
	t.finishMu.Lock()
	defer t.finishMu.Unlock()
	proof := t.unchangedProof
	proof.ProjectSources = slices.Clone(proof.ProjectSources)
	proof.ProjectSourceRefs = slices.Clone(proof.ProjectSourceRefs)
	return proof
}

type imProjectProvenance struct {
	Sources    []types.KnowledgeOriginalRef
	SourceRefs []types.WorkspaceSourceRef
}

// projectProvenance rechecks trusted originals, document/chunk/Wiki references
// before commit. Originals and managed documents remain version-bound.
func (t *IMProjectTurn) projectProvenance(ctx context.Context) (imProjectProvenance, error) {
	evidence, ok := imProjectSourceEvidenceFromContext(ctx)
	if !ok {
		return imProjectProvenance{}, nil
	}
	if ctx != nil && ctx.Err() != nil {
		return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
	}
	if t == nil || t.manager == nil || t.manager.db == nil {
		return imProjectProvenance{}, ErrWorkspaceUnavailable
	}
	if evidence.ResumeSourcesErr != nil {
		if errors.Is(evidence.ResumeSourcesErr, context.Canceled) || errors.Is(evidence.ResumeSourcesErr, context.DeadlineExceeded) {
			return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, evidence.ResumeSourcesErr)
		}
		logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=resume_proof_err")
		return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, ErrWorkspaceSourceProvenance, evidence.ResumeSourcesErr)
	}
	if len(evidence.Originals) > 0 || len(evidence.References) > 0 || strings.TrimSpace(evidence.QualityJSON) != "" {
		openOriginals, _ := types.IMOriginalsFromContext(ctx)
		if err := verifyIMProjectSourceEvidence(
			ctx, t.manager.db, t.scope.TenantID, openOriginals,
			evidence.References, evidence.QualityJSON,
		); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
				}
				return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, err)
			}
			logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=verify_evidence refs=%d originals=%d has_quality=%t",
				len(evidence.References), len(evidence.Originals), strings.TrimSpace(evidence.QualityJSON) != "")
			return imProjectProvenance{}, errWorkspaceProvenance()
		}
	}
	if len(evidence.ResumeSources) > 0 {
		// This call runs inside SealProject's frozen commit callback. The
		// server validator rebuilds the current managed-document view or
		// re-reads the current resource bytes/ProofDigest, so a proof that
		// became stale between preflight and seal is rejected before Save.
		if evidence.ValidateResumeSources == nil {
			logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=validate_resume_sources count=%d", len(evidence.ResumeSources))
			return imProjectProvenance{}, errWorkspaceProvenance()
		}
		if validateErr := evidence.ValidateResumeSources(ctx, evidence.ResumeSources); validateErr != nil {
			if ctx.Err() != nil || errors.Is(validateErr, context.Canceled) || errors.Is(validateErr, context.DeadlineExceeded) {
				if ctx.Err() != nil {
					return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, ctx.Err())
				}
				return imProjectProvenance{}, errors.Join(ErrWorkspaceUnavailable, validateErr)
			}
			logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=validate_resume_sources count=%d", len(evidence.ResumeSources))
			return imProjectProvenance{}, errWorkspaceProvenance()
		}
	}
	for _, ref := range evidence.Originals {
		if !types.HasOriginalInput(ctx, ref) {
			logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=original_input kb=%s doc=%s", ref.KnowledgeBaseID, ref.KnowledgeID)
			return imProjectProvenance{}, errWorkspaceProvenance()
		}
	}
	refs, err := workspaceSourceRefsFromEvidence(ctx, t.manager.db, t.scope, evidence.References, evidence.QualityJSON)
	if err != nil {
		logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=evidence_refs refs=%d", len(evidence.References))
		return imProjectProvenance{}, err
	}
	var files interfaces.FileService
	if len(evidence.ResumeSources) > 0 {
		resolved, resolveErr := t.manager.resolveFiles(ctx, t.scope.TenantID)
		if resolveErr != nil || resolved == nil {
			logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=resolve_files")
			return imProjectProvenance{}, ErrWorkspaceUnavailable
		}
		files = resolved
	}
	resumeOriginals, resumeRefs, err := workspaceSourceRefsFromResumeSources(
		ctx, t.manager.db, files, t.scope, evidence.ResumeSources, evidence.Originals, true,
	)
	if err != nil {
		logger.Warnf(ctx, "[IMProjectSource] provenance rejected stage=resume_refs count=%d", len(evidence.ResumeSources))
		return imProjectProvenance{}, err
	}
	originals := append([]types.KnowledgeOriginalRef(nil), evidence.Originals...)
	originals = mergeProjectOriginalRefs(originals, resumeOriginals)
	refs = append(refs, resumeRefs...)
	sortProjectOriginalRefs(originals)
	sortProjectSourceRefs(refs)
	refs = slices.Compact(refs)
	return imProjectProvenance{
		Sources:    originals,
		SourceRefs: refs,
	}, nil
}

func sortProjectOriginalRefs(refs []types.KnowledgeOriginalRef) {
	slices.SortFunc(refs, func(a, b types.KnowledgeOriginalRef) int {
		return cmp.Or(
			cmp.Compare(a.TenantID, b.TenantID),
			cmp.Compare(a.KnowledgeBaseID, b.KnowledgeBaseID),
			cmp.Compare(a.KnowledgeID, b.KnowledgeID),
			cmp.Compare(a.ResourceID, b.ResourceID),
			cmp.Compare(a.PolicyRevision, b.PolicyRevision),
			cmp.Compare(a.SourceRevision, b.SourceRevision),
			cmp.Compare(a.SourceSHA256, b.SourceSHA256),
			cmp.Compare(a.SHA256, b.SHA256),
			cmp.Compare(a.Name, b.Name),
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.ImageIndex, b.ImageIndex),
			cmp.Compare(a.Size, b.Size),
		)
	})
}

type projectOriginalKey struct {
	TenantID                     uint64
	KnowledgeBaseID, KnowledgeID string
	ResourceID, PolicyRevision   string
	SourceRevision, SourceSHA256 string
	Kind                         string
	ImageIndex                   int
}

func projectOriginalKeyOf(ref types.KnowledgeOriginalRef) projectOriginalKey {
	kind := ref.Kind
	if kind == "" || kind == "file" {
		kind = "original"
	}
	return projectOriginalKey{
		TenantID: ref.TenantID, KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID,
		ResourceID: ref.ResourceID, PolicyRevision: ref.PolicyRevision,
		SourceRevision: ref.SourceRevision, SourceSHA256: ref.SourceSHA256,
		Kind: kind, ImageIndex: ref.ImageIndex,
	}
}

func mergeProjectOriginalRefs(existing, incoming []types.KnowledgeOriginalRef) []types.KnowledgeOriginalRef {
	out := append([]types.KnowledgeOriginalRef(nil), existing...)
	for _, ref := range incoming {
		key := projectOriginalKeyOf(ref)
		replaced := false
		for i := range out {
			if projectOriginalKeyOf(out[i]) != key {
				continue
			}
			if out[i].Kind == "file" && ref.Kind == "original" {
				out[i] = ref
			}
			replaced = true
			break
		}
		if !replaced {
			out = append(out, ref)
		}
	}
	return out
}

func verifyIMProjectResourceBytes(
	ctx context.Context,
	files interfaces.FileService,
	resource *types.StoredResource,
	expected string,
) error {
	const maxVerifyBytes int64 = 192 << 20
	if ctx == nil || ctx.Err() != nil || files == nil || resource == nil ||
		resource.PhysicalPath == "" || resource.Size <= 0 || resource.Size > maxVerifyBytes ||
		!workspaceHash.MatchString(expected) {
		return ErrWorkspaceUnavailable
	}
	reader, err := files.GetFile(ctx, resource.PhysicalPath)
	if err != nil || reader == nil {
		return ErrWorkspaceUnavailable
	}
	hash := sha256.New()
	n, readErr := io.Copy(hash, io.LimitReader(reader, resource.Size+1))
	closeErr := reader.Close()
	if readErr != nil || closeErr != nil || ctx.Err() != nil || n != resource.Size ||
		hex.EncodeToString(hash.Sum(nil)) != expected {
		return ErrWorkspaceUnavailable
	}
	return nil
}

func verifyIMProjectRegisteredOriginal(
	ctx context.Context,
	db *gorm.DB,
	files interfaces.FileService,
	document *types.Knowledge,
	ref types.KnowledgeOriginalRef,
) error {
	if ctx == nil || ctx.Err() != nil || db == nil || document == nil ||
		ref.TenantID == 0 || ref.TenantID != document.TenantID ||
		ref.KnowledgeBaseID != document.KnowledgeBaseID || ref.KnowledgeID != document.ID ||
		ref.ResourceID == "" || !workspaceHash.MatchString(ref.SourceSHA256) {
		return ErrWorkspaceUnavailable
	}
	if document.IsManual() {
		metadata, err := document.ManualMetadata()
		if err != nil || metadata == nil || workspaceDigest([]byte(metadata.Content)) != ref.SourceSHA256 {
			return ErrWorkspaceUnavailable
		}
		return nil
	}
	var resource types.StoredResource
	if err := db.WithContext(ctx).Where(
		"tenant_id = ? AND id = ? AND state = ? AND deleted_at IS NULL",
		ref.TenantID, ref.ResourceID, types.ResourceStateActive,
	).Take(&resource).Error; err != nil ||
		resource.TenantID != ref.TenantID || resource.ID != ref.ResourceID ||
		resource.Lifecycle != types.ResourceLifecyclePersistent || resource.ExpiresAt != nil ||
		(resource.ContentHash != "" && resource.ContentHash != ref.SourceSHA256) {
		return ErrWorkspaceUnavailable
	}
	return verifyIMProjectResourceBytes(ctx, files, &resource, ref.SourceSHA256)
}

func sortProjectSourceRefs(refs []types.WorkspaceSourceRef) {
	slices.SortFunc(refs, func(a, b types.WorkspaceSourceRef) int {
		return cmp.Or(
			cmp.Compare(a.Kind, b.Kind),
			cmp.Compare(a.KnowledgeBaseID, b.KnowledgeBaseID),
			cmp.Compare(a.KnowledgeID, b.KnowledgeID),
			cmp.Compare(a.ChunkID, b.ChunkID),
			cmp.Compare(a.WikiSlug, b.WikiSlug),
			cmp.Compare(a.SourceDocs, b.SourceDocs),
			cmp.Compare(a.Version, b.Version),
			cmp.Compare(a.ContentRevision, b.ContentRevision),
			cmp.Compare(a.WikiVersion, b.WikiVersion),
			cmp.Compare(a.Digest, b.Digest),
		)
	})
}

// workspaceSourceRefsFromEvidence converts server-observed source proof into
// the durable WorkspaceSourceRef identities used by revision source checks.
// Current database rows, not model text, determine every stored version and
// digest. Ordinary citations remain valid across content refreshes.
func workspaceSourceRefsFromEvidence(
	ctx context.Context,
	db *gorm.DB,
	scope WorkspaceScope,
	references types.References,
	qualityJSON string,
) ([]types.WorkspaceSourceRef, error) {
	if len(references) == 0 && strings.TrimSpace(qualityJSON) == "" {
		return nil, nil
	}
	if db == nil || !scope.valid() {
		return nil, ErrWorkspaceUnavailable
	}
	unique := map[types.WorkspaceSourceRef]bool{}
	add := func(ref types.WorkspaceSourceRef) error {
		if validateWorkspaceSourceRef(scope, ref) != nil {
			logger.Warnf(ctx, "[IMProjectSource] evidence ref rejected stage=validate_ref kind=%s kb=%s slug=%s",
				ref.Kind, ref.KnowledgeBaseID, ref.WikiSlug)
			return errWorkspaceProvenance()
		}
		if err := VerifyWorkspaceSource(ctx, db, scope, ref); err != nil {
			return err
		}
		unique[ref] = true
		return nil
	}
	var visit func(*types.SearchResult, int) error
	visit = func(ref *types.SearchResult, depth int) error {
		if ref == nil {
			return nil
		}
		if depth > 3 || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" {
			return ErrWorkspaceUnavailable
		}
		if ref.KnowledgeSource == "web_search" || strings.EqualFold(ref.ChunkType, string(types.ChunkTypeWebSearch)) {
			return nil
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.ID != types.DocumentResultSourceID(ref.KnowledgeID) ||
				ref.ResultDocumentVersion == "" || len(ref.ResultDocumentDigest) != 64 ||
				!types.ValidateDocumentPages(ref.ResultDocumentPages) {
				return ErrWorkspaceUnavailable
			}
			var document types.Knowledge
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, scope.TenantID).
				Take(&document).Error; err != nil || document.KnowledgeBaseID != ref.KnowledgeBaseID ||
				!types.IsCurrentReferenceDocument(&document) ||
				types.KnowledgeDistributionFingerprint(&document) != ref.ResultDocumentVersion {
				return ErrWorkspaceUnavailable
			}
			return add(types.WorkspaceSourceRef{
				Kind: types.WorkspaceSourceDocument, TenantID: scope.TenantID,
				KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID,
				Version: types.KnowledgeDistributionFingerprint(&document),
				Digest:  types.KnowledgeFingerprint(&document),
			})
		}
		if ref.ContentRewritten || len(ref.SubChunkID) > 0 || len(ref.EvidenceHandles) > 0 || len(ref.MatchedImages) > 0 {
			if len(ref.CitationSources) == 0 {
				return ErrWorkspaceUnavailable
			}
			for _, citation := range ref.CitationSources {
				if err := visit(citation, depth+1); err != nil {
					return err
				}
			}
			return nil
		}
		var document types.Knowledge
		if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.KnowledgeID, scope.TenantID).
			Take(&document).Error; err != nil || document.KnowledgeBaseID != ref.KnowledgeBaseID ||
			!types.IsCurrentReferenceDocument(&document) {
			return ErrWorkspaceUnavailable
		}
		var chunk types.Chunk
		if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", ref.ID, scope.TenantID).
			Take(&chunk).Error; err != nil {
			return ErrWorkspaceUnavailable
		}
		if _, scoped := types.IMOriginalsFromContext(ctx); scoped {
			if !types.IsCurrentIMTextChunk(&document, &chunk, ref) {
				return ErrWorkspaceUnavailable
			}
		} else if !types.IsCurrentCitedChunk(&document, &chunk, ref) {
			return ErrWorkspaceUnavailable
		}
		return add(types.WorkspaceSourceRef{
			Kind: types.WorkspaceSourceChunk, TenantID: scope.TenantID,
			KnowledgeBaseID: ref.KnowledgeBaseID, KnowledgeID: ref.KnowledgeID,
			ChunkID: chunk.ID, ContentRevision: chunk.ContentRevision,
			Digest: workspaceDigest([]byte(chunk.Content)),
		})
	}
	for _, ref := range references {
		if err := visit(ref, 0); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(qualityJSON) != "" {
		var quality imProjectQualityTurn
		if err := json.Unmarshal([]byte(qualityJSON), &quality); err != nil || quality.Status == "failed" || quality.Truncated {
			return nil, ErrWorkspaceUnavailable
		}
		for _, source := range quality.Sources {
			switch {
			case source.DocumentID != "":
				if !workspaceID(source.Library) || source.DocumentVersion == "" ||
					len(source.DocumentDigest) != 64 || !types.ValidateDocumentPages(source.DocumentPages) {
					return nil, ErrWorkspaceUnavailable
				}
				var document types.Knowledge
				if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.DocumentID, scope.TenantID).
					Take(&document).Error; err != nil || document.KnowledgeBaseID != source.Library ||
					!types.IsCurrentReferenceDocument(&document) ||
					types.KnowledgeDistributionFingerprint(&document) != source.DocumentVersion {
					return nil, ErrWorkspaceUnavailable
				}
				if err := add(types.WorkspaceSourceRef{
					Kind: types.WorkspaceSourceDocument, TenantID: scope.TenantID,
					KnowledgeBaseID: source.Library, KnowledgeID: source.DocumentID,
					Version: types.KnowledgeDistributionFingerprint(&document),
					Digest:  types.KnowledgeFingerprint(&document),
				}); err != nil {
					return nil, err
				}
			case source.ChunkID != "":
				var chunk types.Chunk
				if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.ChunkID, scope.TenantID).
					Take(&chunk).Error; err != nil || chunk.TenantID != scope.TenantID ||
					chunk.KnowledgeBaseID != source.Library || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
					(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") ||
					chunk.Content == "" {
					return nil, ErrWorkspaceUnavailable
				}
				// add rechecks the owning document and current KB authorization.
				if err := add(types.WorkspaceSourceRef{
					Kind: types.WorkspaceSourceChunk, TenantID: scope.TenantID,
					KnowledgeBaseID: source.Library, KnowledgeID: chunk.KnowledgeID,
					ChunkID: chunk.ID, ContentRevision: chunk.ContentRevision,
					Digest: workspaceDigest([]byte(chunk.Content)),
				}); err != nil {
					return nil, err
				}
			case source.WikiSlug != "":
				if !workspaceID(source.Library) || source.Version <= 0 || len(source.Digest) != 64 {
					return nil, ErrWorkspaceUnavailable
				}
				ref := types.WorkspaceSourceRef{
					Kind: types.WorkspaceSourceWiki, TenantID: scope.TenantID,
					KnowledgeBaseID: source.Library, WikiSlug: source.WikiSlug,
					WikiVersion: source.Version, Digest: source.Digest, SourceDocs: source.SourceDocs,
				}
				page, err := currentWorkspaceWiki(ctx, db.WithContext(ctx), scope, ref)
				if err != nil {
					return nil, err
				}
				// A legacy proof may acquire IDs only after an exact page match.
				if ref.SourceDocs == "" {
					ref.SourceDocs = types.CanonicalWikiSourceDocs(page.SourceRefs)
				}
				ref.WikiVersion, ref.Digest = page.Version, types.WikiContentDigest(page.Content)
				if err := add(ref); err != nil {
					return nil, err
				}
			default:
				return nil, ErrWorkspaceUnavailable
			}
		}
	}
	refs := make([]types.WorkspaceSourceRef, 0, len(unique))
	for ref := range unique {
		refs = append(refs, ref)
	}
	sortProjectSourceRefs(refs)
	return refs, nil
}

// workspaceSourceRefsFromResumeSources converts the server-generated
// ResultSourceProof into the durable source identities checked by every
// workspace authorization boundary. T0596 keeps all source failures closed.
// T0450 can later split stale versus revoked states in this IM-scoped layer
// without weakening the shared verifier.
func workspaceSourceRefsFromResumeSources(
	ctx context.Context,
	db *gorm.DB,
	files interfaces.FileService,
	scope WorkspaceScope,
	sources []types.ResumeSource,
	registered []types.KnowledgeOriginalRef,
	verified bool,
) ([]types.KnowledgeOriginalRef, []types.WorkspaceSourceRef, error) {
	if len(sources) == 0 {
		return nil, nil, nil
	}
	if !verified || db == nil || ctx == nil || ctx.Err() != nil || !scope.valid() || len(sources) > 4096 {
		return nil, nil, ErrWorkspaceUnavailable
	}
	var originals []types.KnowledgeOriginalRef
	var refs []types.WorkspaceSourceRef
	seen := make(map[types.WorkspaceSourceRef]bool)
	addRef := func(ref types.WorkspaceSourceRef) error {
		if ctx.Err() != nil {
			return errors.Join(ErrWorkspaceUnavailable, ctx.Err())
		}
		if validateWorkspaceSourceRef(scope, ref) != nil ||
			!types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
			return errWorkspaceProvenance()
		}
		if err := VerifyWorkspaceSource(ctx, db.WithContext(ctx), scope, ref); err != nil {
			return err
		}
		if !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
		return nil
	}
	addOriginal := func(ref types.KnowledgeOriginalRef) error {
		revision, ok := types.IMOriginalsFromContext(ctx)
		if !ok || revision == "" || ref.TenantID != scope.TenantID || ref.PolicyRevision != revision ||
			!workspaceID(ref.KnowledgeBaseID) || !workspaceID(ref.KnowledgeID) ||
			!workspaceID(ref.ResourceID) || !workspaceID(ref.SourceRevision) ||
			!workspaceHash.MatchString(ref.SourceSHA256) || !workspaceHash.MatchString(ref.SHA256) ||
			ref.Size <= 0 || ref.ImageIndex < 0 || !types.HasIMKnowledgeScope(ctx) ||
			!types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) ||
			!checkCurrentIMWorkspaceSource(db.WithContext(ctx), ref, revision) {
			return ErrWorkspaceUnavailable
		}
		digest, err := types.RecheckIMOriginal(ctx, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
		if err != nil || digest != ref.SourceSHA256 {
			return ErrWorkspaceUnavailable
		}
		originals = mergeProjectOriginalRefs(originals, []types.KnowledgeOriginalRef{ref})
		return nil
	}
	addDocument := func(knowledgeBaseID, knowledgeID string) (*types.Knowledge, error) {
		if !workspaceID(knowledgeBaseID) || !workspaceID(knowledgeID) ||
			!types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, knowledgeBaseID) {
			return nil, ErrWorkspaceUnavailable
		}
		var document types.Knowledge
		if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", knowledgeID, scope.TenantID).
			Take(&document).Error; err != nil || document.KnowledgeBaseID != knowledgeBaseID ||
			!types.IsCurrentReferenceDocument(&document) ||
			!workspaceKnowledgeBaseCurrent(db.WithContext(ctx), scope.TenantID, knowledgeBaseID, false) {
			return nil, ErrWorkspaceUnavailable
		}
		return &document, nil
	}
	addDocumentRef := func(document *types.Knowledge) error {
		return addRef(types.WorkspaceSourceRef{
			Kind: types.WorkspaceSourceDocument, TenantID: scope.TenantID,
			KnowledgeBaseID: document.KnowledgeBaseID, KnowledgeID: document.ID,
			Version: types.KnowledgeDistributionFingerprint(document),
			Digest:  types.KnowledgeFingerprint(document),
		})
	}
	registeredOriginal := func(source types.ResumeSource) (types.KnowledgeOriginalRef, bool) {
		for _, ref := range registered {
			if ref.TenantID == scope.TenantID && ref.KnowledgeBaseID == source.KnowledgeBaseID &&
				ref.KnowledgeID == source.KnowledgeID && ref.ResourceID == source.ResourceID &&
				ref.SourceRevision == source.DocumentRevision && ref.SourceSHA256 == source.Digest &&
				(source.ResourceKind == "" || ref.Kind == source.ResourceKind) {
				return ref, true
			}
		}
		return types.KnowledgeOriginalRef{}, false
	}
	openOriginal := func(
		source types.ResumeSource, document *types.Knowledge, resource *types.StoredResource,
	) (types.KnowledgeOriginalRef, error) {
		revision, ok := types.IMOriginalsFromContext(ctx)
		if !ok || revision == "" || source.ResourceID == "" || !workspaceID(source.ResourceID) {
			return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
		}
		originalRef := strings.HasPrefix(source.ResourceRef, "original://")
		var approved imProjectOpenFile
		if err := db.WithContext(ctx).Table("octo_open_knowledge_files").
			Where("tenant_id = ? AND policy_revision = ? AND knowledge_base_id = ? AND knowledge_id = ? AND resource_id = ?",
				scope.TenantID, revision, document.KnowledgeBaseID, document.ID, source.ResourceID).
			Take(&approved).Error; err != nil || approved.ResourceID != source.ResourceID ||
			approved.KnowledgeBaseID != document.KnowledgeBaseID || approved.KnowledgeID != document.ID ||
			!workspaceHash.MatchString(approved.SHA256) || !workspaceID(approved.Revision) {
			return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
		}
		kind := source.ResourceKind
		if kind == "" {
			kind = "original"
		}
		if kind == "source_image" {
			// ResultSourceProof carries the full original digest, not the
			// extracted image's byte digest/size/index. Only an already
			// registered OriginalCatalog ref can supply those exact fields.
			return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
		}
		var size int64
		version := approved.Revision
		if document.OctoLifecycle != nil {
			var lifecycle types.KnowledgeLifecycle
			if json.Unmarshal([]byte(*document.OctoLifecycle), &lifecycle) != nil {
				return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
			}
			version = lifecycle.Version
		}
		if document.IsManual() {
			metadata, err := document.ManualMetadata()
			if err != nil || metadata == nil {
				return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
			}
			body := []byte(metadata.Content)
			if workspaceDigest(body) != approved.SHA256 {
				return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
			}
			kind, size = "markdown_export", int64(len(body))
		} else {
			if resource == nil {
				var found types.StoredResource
				if err := db.WithContext(ctx).Where(
					"tenant_id = ? AND id = ? AND state = ? AND deleted_at IS NULL",
					scope.TenantID, approved.ResourceID, types.ResourceStateActive,
				).Take(&found).Error; err != nil {
					return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
				}
				resource = &found
			}
			if resource.ID != approved.ResourceID || resource.TenantID != scope.TenantID ||
				resource.State != types.ResourceStateActive || resource.Lifecycle != types.ResourceLifecyclePersistent ||
				resource.ExpiresAt != nil || resource.Size <= 0 ||
				(resource.ContentHash != "" && resource.ContentHash != approved.SHA256) ||
				(source.ResourceKind != "" && source.ResourceKind != resource.Kind &&
					source.ResourceKind != "original") {
				return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
			}
			size = resource.Size
			// Approved source-file resources are the durable original source,
			// even when the generic resource reader labels them "file".
			kind = "original"
			if err := verifyIMProjectResourceBytes(ctx, files, resource, approved.SHA256); err != nil {
				return types.KnowledgeOriginalRef{}, err
			}
		}
		if !originalRef && !document.IsManual() && resource != nil {
			relation := source.ResourceRelation
			if relation == "" {
				relation = types.ResourceRelationSourceFile
			}
			mimeType := strings.ToLower(strings.TrimSpace(resource.MimeType))
			originalName := strings.TrimSpace(resource.OriginalName)
			if originalName == "" && relation == types.ResourceRelationSourceFile {
				originalName = strings.TrimSpace(document.FileName)
			}
			contentDigest := types.ResumeResourceDigest(approved.SHA256, "", "")
			metadataDigest := types.ResumeResourceMetadataDigest(
				document.KnowledgeBaseID, document.ID, resource.ID, types.BuildResourcePath(resource.Handle),
				resource.Kind, relation, mimeType, originalName, strings.TrimSpace(document.Title), resource.Size,
			)
			if source.Digest != contentDigest && source.Digest != metadataDigest {
				return types.KnowledgeOriginalRef{}, ErrWorkspaceUnavailable
			}
		}
		ref := types.KnowledgeOriginalRef{
			TenantID: scope.TenantID, KnowledgeBaseID: document.KnowledgeBaseID,
			KnowledgeID: document.ID, ResourceID: source.ResourceID, PolicyRevision: revision,
			SourceRevision: approved.Revision, SourceSHA256: approved.SHA256,
			SHA256: approved.SHA256, Size: size, Name: imProjectDistributionName(approved), Kind: kind,
			Version: version, ImageIndex: 0,
		}
		if err := addOriginal(ref); err != nil {
			return types.KnowledgeOriginalRef{}, err
		}
		return ref, nil
	}
	for _, source := range sources {
		kind := source.Kind
		if kind == "" {
			kind = types.ResumeSourceKindChunk
		}
		if source.KnowledgeBaseID == "" || source.KnowledgeID == "" || source.Digest == "" ||
			!types.HasIMKnowledgeScope(ctx) || !types.IMKnowledgeScopeAllows(ctx, source.KnowledgeBaseID) {
			return nil, nil, ErrWorkspaceUnavailable
		}
		switch kind {
		case types.ResumeSourceKindChunk:
			if source.ChunkID == "" || source.ContentRevision < 0 || !workspaceHash.MatchString(source.Digest) {
				return nil, nil, ErrWorkspaceUnavailable
			}
			document, err := addDocument(source.KnowledgeBaseID, source.KnowledgeID)
			if err != nil {
				return nil, nil, err
			}
			var chunk types.Chunk
			if err := db.WithContext(ctx).Where("id = ? AND tenant_id = ?", source.ChunkID, scope.TenantID).
				Take(&chunk).Error; err != nil || chunk.KnowledgeBaseID != source.KnowledgeBaseID ||
				chunk.KnowledgeID != document.ID || chunk.DeletedAt.Valid || !chunk.IsEnabled ||
				(chunk.IndexStatus != "" && chunk.IndexStatus != "ready") ||
				chunk.Content == "" {
				return nil, nil, ErrWorkspaceUnavailable
			}
			if err := addRef(types.WorkspaceSourceRef{
				Kind: types.WorkspaceSourceChunk, TenantID: scope.TenantID,
				KnowledgeBaseID: source.KnowledgeBaseID, KnowledgeID: document.ID,
				ChunkID: chunk.ID, ContentRevision: chunk.ContentRevision, Digest: workspaceDigest([]byte(chunk.Content)),
			}); err != nil {
				return nil, nil, err
			}
		case types.ResumeSourceKindDocument:
			if source.DocumentRevision == "" || !workspaceHash.MatchString(source.Digest) {
				return nil, nil, ErrWorkspaceUnavailable
			}
			document, err := addDocument(source.KnowledgeBaseID, source.KnowledgeID)
			if err != nil {
				return nil, nil, err
			}
			if !revalidateManagedDocumentResumeSource(document, source) {
				return nil, nil, ErrWorkspaceUnavailable
			}
			if err := addDocumentRef(document); err != nil {
				return nil, nil, err
			}
		case types.ResumeSourceKindResource:
			if source.ResourceID == "" || !workspaceID(source.ResourceID) ||
				!workspaceHash.MatchString(source.Digest) {
				return nil, nil, ErrWorkspaceUnavailable
			}
			if strings.HasPrefix(source.ResourceRef, "original://") {
				if (source.ResourceKind != "original" && source.ResourceKind != "source_image") ||
					source.DocumentRevision == "" {
					return nil, nil, ErrWorkspaceUnavailable
				}
				document, err := addDocument(source.KnowledgeBaseID, source.KnowledgeID)
				if err != nil {
					return nil, nil, err
				}
				if ref, ok := registeredOriginal(source); ok {
					if ref.SourceRevision != source.DocumentRevision || ref.SourceSHA256 != source.Digest ||
						ref.Size <= 0 || ref.ImageIndex < 0 {
						return nil, nil, ErrWorkspaceUnavailable
					}
					if err := verifyIMProjectRegisteredOriginal(ctx, db, files, document, ref); err != nil {
						return nil, nil, err
					}
					if err := addOriginal(ref); err != nil {
						return nil, nil, err
					}
					continue
				}
				ref, err := openOriginal(source, document, nil)
				if err != nil || ref.SourceRevision != source.DocumentRevision || ref.SourceSHA256 != source.Digest {
					return nil, nil, ErrWorkspaceUnavailable
				}
				continue
			}
			handle, ok := types.ParseResourcePath(source.ResourceRef)
			if !ok {
				return nil, nil, ErrWorkspaceUnavailable
			}
			document, err := addDocument(source.KnowledgeBaseID, source.KnowledgeID)
			if err != nil {
				return nil, nil, err
			}
			var resource types.StoredResource
			if err := db.WithContext(ctx).Where("tenant_id = ? AND handle = ? AND state = ? AND deleted_at IS NULL",
				scope.TenantID, handle, types.ResourceStateActive).Take(&resource).Error; err != nil ||
				resource.ID != source.ResourceID || resource.Lifecycle != types.ResourceLifecyclePersistent ||
				resource.ExpiresAt != nil {
				return nil, nil, ErrWorkspaceUnavailable
			}
			relation := source.ResourceRelation
			if relation == "" {
				relation = types.ResourceRelationSourceFile
			}
			var binding types.ResourceBinding
			if err := db.WithContext(ctx).Where(
				"tenant_id = ? AND resource_id = ? AND owner_type = ? AND owner_id = ? AND relation = ?",
				scope.TenantID, resource.ID, types.ResourceOwnerKnowledge, document.ID, relation,
			).Take(&binding).Error; err != nil || binding.Relation != types.ResourceRelationSourceFile ||
				binding.OwnerType != types.ResourceOwnerKnowledge || binding.OwnerID != document.ID {
				return nil, nil, ErrWorkspaceUnavailable
			}
			if err := addDocumentRef(document); err != nil {
				return nil, nil, err
			}
			ref, err := openOriginal(source, document, &resource)
			if err != nil || ref.Size != resource.Size || ref.ImageIndex != 0 {
				return nil, nil, ErrWorkspaceUnavailable
			}
		default:
			return nil, nil, ErrWorkspaceUnavailable
		}
	}
	sortProjectOriginalRefs(originals)
	sortProjectSourceRefs(refs)
	return originals, refs, nil
}
