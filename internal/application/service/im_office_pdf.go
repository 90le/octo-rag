package service

import (
	"context"
	"io"

	"github.com/Tencent/WeKnora/internal/types"
)

type officePDFBackend interface {
	RenderIMOfficePDF(context.Context, uint64, string, func(context.Context) error, io.Reader, types.KnowledgeOriginalRef, []int) ([]types.PDFPage, error)
}

// RenderPublishedPDF permits a fixed reader only in an already verified office
// environment common to this agent and this channel. No user tool is granted.
func (s *TenantSkillService) RenderPublishedPDF(ctx context.Context, a *types.CustomAgent, allowed []string, stream io.Reader, ref types.KnowledgeOriginalRef, pages []int) ([]types.PDFPage, error) {
	if s == nil || a == nil || a.TenantID != ref.TenantID || ref.SourceSHA256 == "" || ref.SHA256 != ref.SourceSHA256 || !types.IMKnowledgeScopeAllows(ctx, ref.KnowledgeBaseID) {
		return nil, types.ErrIMSandboxDenied
	}
	backend, ok := s.sandboxes.(officePDFBackend)
	if !ok {
		return nil, types.ErrIMSandboxDenied
	}
	id, receipt, err := s.matchIMOffice(ctx, a, allowed, "", false, nil, nil)
	if err != nil {
		return nil, err
	}
	check := func(call context.Context) error {
		digest, err := types.RecheckIMOriginal(call, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
		if err != nil || digest != ref.SourceSHA256 {
			return types.ErrIMSandboxDenied
		}
		selected, current, err := s.matchIMOffice(call, a, allowed, id, false, nil, nil)
		if err != nil || selected != id || receipt.revision != current.revision || receipt.Image != current.Image || !current.Checks["render-v1"] {
			return types.ErrIMSandboxDenied
		}
		return nil
	}
	return backend.RenderIMOfficePDF(ctx, ref.TenantID, id, check, stream, ref, pages)
}
