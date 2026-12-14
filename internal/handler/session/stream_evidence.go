package session

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
)

// A reconnect can span several batches. Keep the dependencies, never a
// cached allow decision. Check them again before each nonempty batch.
type streamEvidence struct {
	refs      types.References
	retrieval bool
}

func streamReferences(raw any) (types.References, bool) {
	switch refs := raw.(type) {
	case types.References:
		return refs, true
	case []*types.SearchResult:
		return types.References(refs), true
	case []any:
		// Redis round trips the underlying map. Decode the full shape including
		// composite references that a display-only projection would discard.
		data, err := json.Marshal(refs)
		if err != nil {
			return nil, false
		}
		var parsed types.References
		if json.Unmarshal(data, &parsed) != nil {
			return nil, false
		}
		return parsed, true
	default:
		return nil, false
	}
}

func (h *Handler) currentStreamEvents(ctx context.Context, evidence *streamEvidence, events []interfaces.StreamEvent) ([]interfaces.StreamEvent, bool) {
	out := slices.Clone(events)
	groups := []types.References{evidence.refs}
	positions := []int{-1}
	answer := false
	for i, evt := range out {
		switch evt.Type {
		case types.ResponseTypeReferences:
			refs, ok := streamReferences(evt.Data["references"])
			if !ok {
				return nil, false
			}
			groups = append(groups, refs)
			positions = append(positions, i)
		case types.ResponseTypeToolResult, types.ResponseTypeToolCall:
			name, _ := evt.Data["tool_name"].(string)
			if agent.IsKnowledgeHistoryTool(name) {
				// Search can return uncited documents. Replay only the activity, never
				// cached arguments or tool payloads.
				out[i].Data = map[string]any{"tool_name": name, "tool_call_id": evt.Data["tool_call_id"]}
				out[i].Content = ""
				if evt.Type == types.ResponseTypeToolResult {
					evidence.retrieval = true
				}
			}
		case types.ResponseTypeAnswer:
			answer = answer || evt.Content != ""
		}
	}
	var local types.References
	for _, refs := range groups {
		for _, r := range refs {
			if r == nil {
				return nil, false
			}
			if !streamWebReference(r) {
				local = append(local, r)
			}
		}
	}
	if len(local) > 0 {
		reader, ok := h.sessionService.(interface {
			CurrentStreamReferences(context.Context, types.References) (types.References, bool)
		})
		if !ok {
			return nil, false
		}
		live, ok := reader.CurrentStreamReferences(ctx, local)
		if !ok || len(live) != len(local) {
			return nil, false
		}
		local = live
	}
	seen := make(map[string]bool)
	evidence.refs = nil
	for i, raw := range groups {
		refs := slices.Clone(raw)
		for j, ref := range refs {
			if streamWebReference(ref) {
				continue
			}
			current := local[0]
			local = local[1:]
			refs[j] = current
			if !seen[current.ID] {
				evidence.refs = append(evidence.refs, current)
				seen[current.ID] = true
			}
		}
		if i > 0 {
			out[positions[i]].Data = map[string]any{"references": refs}
			out[positions[i]].Content = ""
		}
	}
	if evidence.retrieval && answer && len(evidence.refs) == 0 {
		return nil, false
	}
	return out, true
}

func streamWebReference(r *types.SearchResult) bool {
	return r.MatchType == types.MatchTypeWebSearch && r.ChunkType == string(types.ChunkTypeWebSearch) && r.KnowledgeBaseID == ""
}
