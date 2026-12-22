package im

import (
	"context"
	"io"

	"github.com/Tencent/WeKnora/internal/types"
)

type officePDFRenderer interface {
	RenderPublishedPDF(context.Context, *types.CustomAgent, []string, io.Reader, types.KnowledgeOriginalRef, []int) ([]types.PDFPage, error)
}

// ConfigureOfficePDF wires the fixed reader independently of shell and skills.
func (s *Service) ConfigureOfficePDF(r officePDFRenderer) { s.officePDF = r }

func (b *octoExecutionBinding) withPDFRenderer(ctx context.Context, agent *types.CustomAgent) context.Context {
	if agent == nil || b.service.officePDF == nil || agent.Config.IMManagedSandbox == nil {
		return ctx
	}
	return types.WithPDFRenderer(ctx, func(call context.Context, stream io.Reader, ref types.KnowledgeOriginalRef, pages []int) ([]types.PDFPage, error) {
		sid, ok := types.SessionIDFromContext(call)
		if !ok || sid != b.sessionID || ref.TenantID != b.tenantID || agent.ID != b.agentID || ref.Kind != "original" {
			return nil, ErrScopeDenied
		}
		ch, err := b.recheck(call)
		if err != nil {
			return nil, err
		}
		allowed, err := managedChannelIDs(ch)
		if err != nil || len(allowed) == 0 {
			return nil, ErrScopeDenied
		}
		return b.service.officePDF.RenderPublishedPDF(call, agent, allowed, stream, ref, pages)
	})
}
