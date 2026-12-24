package tools

import (
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/Tencent/WeKnora/internal/types"
)

// OriginalInputWriter is implemented only by the turn-guarded IM sandbox.
type OriginalInputWriter interface {
	StageOriginalInput(context.Context, string, io.Reader, types.KnowledgeOriginalRef) (string, error)
}

// WithOriginalInput binds the verified turn. A path or filename never grants access.
func (t *ReadFileTool) WithOriginalInput(sessionID string, writer OriginalInputWriter) *ReadFileTool {
	t.originalSession = sessionID
	t.originalInput = writer
	t.updateDescription()
	return t
}

func (t *ReadFileTool) readOriginalInput(ctx context.Context, input ReadFileInput) (*types.ToolResult, error) {
	unavailable := func(reason string) (*types.ToolResult, error) {
		return &types.ToolResult{Success: false, Error: reason}, nil
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	sid, _ := types.SessionIDFromContext(ctx)
	if !ok || sid != t.originalSession || sid != grant.SessionID || t.originalInput == nil || (!grant.AllowShell && !grant.AllowSkills) || grant.Revalidate(ctx) != nil {
		return unavailable("office_input_unavailable")
	}
	if input.Offset != 0 || input.LineOffset != 0 || input.Limit != 0 || input.MaxBytes != 0 || input.Detail != "" || input.Focus != "" || input.Query != "" || input.Regex {
		return unavailable("original_input_requires_exact_reference")
	}
	selected, err := types.SelectedOriginal(ctx, input.Path)
	if err != nil || selected.TenantID != grant.TenantID || !types.IMKnowledgeScopeAllows(ctx, selected.KnowledgeBaseID) ||
		(selected.Kind != "original" && selected.Kind != "source_image") {
		return unavailable("original_unavailable")
	}
	file, ref, done, err := types.StageKnowledgeOriginal(ctx, input.Path, 192<<20)
	if errors.Is(err, types.ErrOriginalCapacity) {
		return unavailable("office_input_capacity")
	}
	if err != nil {
		return unavailable("original_unavailable")
	}
	defer done()
	if selected != ref || grant.Revalidate(ctx) != nil {
		return unavailable("original_unavailable")
	}
	if err := types.RegisterOriginalInput(ctx, input.Path, ref); err != nil {
		if errors.Is(err, types.ErrOriginalCapacity) {
			return unavailable("office_input_capacity")
		}
		return unavailable("original_unavailable")
	}
	target, err := t.originalInput.StageOriginalInput(ctx, sid, file, ref)
	if errors.Is(err, types.ErrOriginalCapacity) {
		return unavailable("office_input_capacity")
	}
	if err != nil || target == "" || grant.Revalidate(ctx) != nil || types.CheckOriginalInputs(ctx) != nil || ctx.Err() != nil {
		return unavailable("office_input_unavailable")
	}
	data := map[string]any{"staged_path": target, "sha256": ref.SHA256, "source_sha256": ref.SourceSHA256, "knowledge_id": ref.KnowledgeID, "knowledge_base_id": ref.KnowledgeBaseID, "version": ref.Version, "source_revision": ref.SourceRevision, "kind": ref.Kind, "bytes": ref.Size, "image_index": ref.ImageIndex}
	raw, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	proof := &types.ToolSourceProof{Complete: false}
	if ref.KnowledgeBaseID != "" && ref.KnowledgeID != "" && ref.ResourceID != "" &&
		ref.SourceRevision != "" && ref.SourceSHA256 != "" {
		proof = &types.ToolSourceProof{
			Complete: true,
			Sources: []types.ResumeSource{{
				Kind: types.ResumeSourceKindResource, KnowledgeBaseID: ref.KnowledgeBaseID,
				KnowledgeID: ref.KnowledgeID, ResourceID: ref.ResourceID, ResourceRef: input.Path,
				ResourceKind: ref.Kind, DocumentRevision: ref.SourceRevision,
				Digest: ref.SourceSHA256,
			}},
		}
	}
	return &types.ToolResult{Success: true, Data: data, Output: string(raw), SourceProof: proof}, nil
}
