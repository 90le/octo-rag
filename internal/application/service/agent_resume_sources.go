package service

import (
	"context"
	"strings"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

// ValidateResumeSourceExtensions re-reads resource and managed-document
// sources using the same live authorization and current bytes/view that the
// original tool call used. Any revocation, edit or deleted binding fails.
func (s *agentService) ValidateResumeSourceExtensions(
	ctx context.Context, _ *types.QARequest, targets types.SearchTargets, sources []types.ResumeSource,
) error {
	if s == nil || s.db == nil || s.knowledgeService == nil || len(sources) == 0 {
		return errResumeKnowledgeUnavailable
	}
	reader := &kbResourceReader{
		lookup: &gormKBResourceLookup{db: s.db}, knowledgeService: s.knowledgeService,
		fileService: s.fileService, searchTargets: targets,
	}
	documents := octobusiness.NewService(s.db, s.knowledgeBaseService, s.knowledgeService)
	for _, source := range sources {
		switch source.Kind {
		case types.ResumeSourceKindResource:
			if strings.HasPrefix(source.ResourceRef, "original://") {
				if !s.resumeOriginalSourceCurrent(ctx, source) {
					return errResumeKnowledgeUnavailable
				}
				continue
			}
			if reader == nil || reader.fileService == nil || source.ResourceRef == "" {
				return errResumeKnowledgeUnavailable
			}
			current, err := reader.ReadKnowledgeResource(ctx, source.ResourceRef, false)
			if err != nil || current == nil ||
				current.KnowledgeBaseID != source.KnowledgeBaseID ||
				current.KnowledgeID != source.KnowledgeID ||
				(source.ResourceID != "" && current.ResourceID != source.ResourceID) ||
				(source.ResourceKind != "" && current.Kind != source.ResourceKind) ||
				(source.ResourceRelation != "" && current.Relation != source.ResourceRelation) ||
				current.ProofDigest == "" || current.ProofDigest != source.Digest {
				return errResumeKnowledgeUnavailable
			}
		case types.ResumeSourceKindDocument:
			if !documents.ValidateResumeSource(ctx, source) {
				return errResumeKnowledgeUnavailable
			}
		default:
			return errResumeKnowledgeUnavailable
		}
	}
	return nil
}

func (s *agentService) resumeOriginalSourceCurrent(ctx context.Context, source types.ResumeSource) bool {
	if s == nil || s.db == nil || source.KnowledgeBaseID == "" || source.KnowledgeID == "" ||
		source.ResourceID == "" || source.DocumentRevision == "" || source.Digest == "" ||
		!types.IMKnowledgeScopeAllows(ctx, source.KnowledgeBaseID) {
		return false
	}
	if source.ResourceKind != "original" && source.ResourceKind != "source_image" {
		return false
	}
	tenant, ok := types.TenantIDFromContext(ctx)
	revision, open := types.IMOriginalsFromContext(ctx)
	if !ok || tenant == 0 || !open || revision == "" {
		return false
	}
	ref := types.KnowledgeOriginalRef{
		TenantID: tenant, KnowledgeBaseID: source.KnowledgeBaseID, KnowledgeID: source.KnowledgeID,
		ResourceID: source.ResourceID, SourceRevision: source.DocumentRevision, SourceSHA256: source.Digest,
	}
	if !checkCurrentIMWorkspaceSource(s.db, ref, revision) {
		return false
	}
	current, err := types.RecheckIMOriginal(ctx, source.KnowledgeBaseID, source.KnowledgeID, source.ResourceID)
	return err == nil && current == source.Digest
}
