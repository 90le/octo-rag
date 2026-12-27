package delivery

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
)

// ManagedDocumentContentLimit defines ManagedDocumentContentLimit.
const ManagedDocumentContentLimit = 200000

// ManagedDocumentView implements the ManagedDocumentView operation.
func ManagedDocumentView(k *types.Knowledge, includeContent bool) (shared.ManagedDocument, error) {
	view := shared.ManagedDocument{
		KnowledgeBaseID:   k.KnowledgeBaseID,
		KnowledgeID:       k.ID,
		Title:             k.Title,
		Type:              k.Type,
		PublicationStatus: "not_manual",
		ParseStatus:       k.ParseStatus,
		EnableStatus:      k.EnableStatus,
		Revision:          k.UpdatedAt.UTC().Format(time.RFC3339Nano),
	}
	if !k.IsManual() {
		if includeContent {
			view.Notice = "Only status is returned for imported files. Use the native document page for file editing; do not replace an imported file with guessed manual content."
		}
		return view, nil
	}
	metadata, err := k.ManualMetadata()
	if err != nil {
		return shared.ManagedDocument{}, shared.ErrInvalid
	}
	view.PublicationStatus = "unknown"
	if metadata != nil {
		if metadata.Status == types.ManualKnowledgeStatusDraft || metadata.Status == types.ManualKnowledgeStatusPublish {
			view.PublicationStatus = metadata.Status
		}
		if includeContent {
			if len(metadata.Content) > ManagedDocumentContentLimit {
				view.Notice = "The exact body exceeds the chat maintenance limit. Use the native document editor; do not publish a truncated or reconstructed body."
			} else {
				view.Content = metadata.Content
				view.ContentAvailable = true
			}
		}
	}
	return view, nil
}

// Documents executes the Documents operation on Service.
func (s *Service) Documents(ctx context.Context, in shared.ManagedDocumentQuery) (any, error) {
	intake, ok := shared.PrincipalFromContext(ctx)
	if !ok || !intake.CanManageScope {
		return nil, shared.ErrDenied
	}
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.CanManageScope {
		return nil, shared.ErrDenied
	}
	if in.Action != "list" && in.Action != "get" {
		return nil, shared.ArgumentError("action must be list or get; this tool never publishes or modifies a document.")
	}
	if in.Action == "list" && (len(in.Keyword) > 300 || in.Page < 0 || in.Page > 100000 || in.PageSize < 0 || in.PageSize > 50) {
		return nil, shared.ArgumentError("Use page >= 1, page_size from 1 to 50, and a short document-title keyword.")
	}
	if in.Action == "get" && !shared.ValidText(in.KnowledgeID, 128) {
		return nil, shared.ArgumentError("get requires knowledge_id from the authorized document list.")
	}
	if len(p.ManageKnowledgeBaseIDs) == 0 {
		return nil, shared.ErrDenied
	}
	if in.KnowledgeBaseID == "" {
		if len(p.ManageKnowledgeBaseIDs) == 1 {
			in.KnowledgeBaseID = p.ManageKnowledgeBaseIDs[0]
		} else {
			return nil, shared.ArgumentError("Resolve the intended manageable knowledge_base_id with octo_configuration. Multiple manageable libraries are not interchangeable.")
		}
	}
	if !shared.Contains(intake.ManageKnowledgeBaseIDs, in.KnowledgeBaseID) || !shared.Contains(p.ManageKnowledgeBaseIDs, in.KnowledgeBaseID) {
		return nil, shared.ErrDenied
	}
	kb, err := s.CheckKB(ctx, p, in.KnowledgeBaseID, true)
	if err != nil {
		return nil, err
	}
	caller := types.CallerFromContext(ctx)
	if caller.TenantID != p.TenantID {
		return nil, shared.ErrDenied
	}
	grant, err := access.ResolveKB(ctx, access.KBRequest{Caller: caller}, kb, types.OrgRoleEditor, nil, nil)
	if err != nil {
		return nil, err
	}
	ctx = grant.Context(ctx)
	knowledgeSvc := s.KnowledgeService()
	if knowledgeSvc == nil {
		return nil, shared.ErrInvalid
	}
	switch in.Action {
	case "list":
		page := &types.Pagination{Page: in.Page, PageSize: in.PageSize}
		result, e := knowledgeSvc.ListPagedKnowledgeByKnowledgeBaseID(ctx, kb.ID, page, types.KnowledgeListFilter{Keyword: strings.TrimSpace(in.Keyword)})
		if e != nil {
			return nil, e
		}
		if result == nil {
			return nil, shared.ErrInvalid
		}
		rows, ok := result.Data.([]*types.Knowledge)
		if !ok {
			return nil, shared.ErrInvalid
		}
		out := &shared.ManagedDocumentPage{
			KnowledgeBaseID: kb.ID,
			Items:           []shared.ManagedDocument{},
			Total:           result.Total,
			Page:            result.Page,
			PageSize:        result.PageSize,
			Notice:          "Management-only catalog, including drafts. Use get for the exact manual body before a publish preview. This is not public RAG evidence and an empty result is not a knowledge gap.",
		}
		for _, row := range rows {
			if row == nil || row.TenantID != p.TenantID || row.KnowledgeBaseID != kb.ID || row.DeletedAt.Valid {
				return nil, shared.ErrDenied
			}
			view, e := ManagedDocumentView(row, false)
			if e != nil {
				return nil, e
			}
			out.Items = append(out.Items, view)
		}
		return out, nil
	case "get":
		row, e := knowledgeSvc.GetKnowledgeByID(ctx, in.KnowledgeID)
		if e != nil {
			return nil, e
		}
		if row == nil || row.TenantID != p.TenantID || row.KnowledgeBaseID != kb.ID || row.DeletedAt.Valid {
			return nil, shared.ErrDenied
		}
		return ManagedDocumentView(row, true)
	default:
		return nil, shared.ArgumentError("action must be list or get; this tool never publishes or modifies a document.")
	}
}

// ValidateResumeSource re-runs the exact authorized management read and
// checks that the returned document view has not changed.
func (s *Service) ValidateResumeSource(ctx context.Context, source types.ResumeSource) bool {
	if s == nil || source.Kind != types.ResumeSourceKindDocument || source.KnowledgeBaseID == "" ||
		source.KnowledgeID == "" || source.DocumentRevision == "" || source.Digest == "" {
		return false
	}
	view, err := s.Documents(ctx, shared.ManagedDocumentQuery{
		Action: "get", KnowledgeBaseID: source.KnowledgeBaseID, KnowledgeID: source.KnowledgeID,
	})
	if err != nil {
		return false
	}
	document, ok := view.(shared.ManagedDocument)
	if !ok || document.Revision != source.DocumentRevision {
		return false
	}
	if source.DocumentState != "" && source.DocumentState != ManagedDocumentState(document) {
		return false
	}
	digest, err := types.ResumeDocumentDigest(document)
	return err == nil && digest == source.Digest
}

// RevalidateManagedDocumentResumeSource compares one ResultSourceProof
// document source with the exact current row loaded by the seal-time
// conversion.
func RevalidateManagedDocumentResumeSource(document *types.Knowledge, source types.ResumeSource) bool {
	if document == nil || !types.IsCurrentReferenceDocument(document) ||
		source.Kind != types.ResumeSourceKindDocument ||
		source.KnowledgeBaseID != document.KnowledgeBaseID ||
		source.KnowledgeID != document.ID || source.DocumentRevision == "" || source.Digest == "" {
		return false
	}
	view, err := ManagedDocumentView(document, true)
	if err != nil || view.Revision != source.DocumentRevision {
		return false
	}
	if source.DocumentState != "" && source.DocumentState != ManagedDocumentState(view) {
		return false
	}
	digest, err := types.ResumeDocumentDigest(view)
	return err == nil && digest == source.Digest
}

// ManagedDocumentState implements the ManagedDocumentState operation.
func ManagedDocumentState(view shared.ManagedDocument) string {
	return view.PublicationStatus + "/" + view.EnableStatus + "/" + view.ParseStatus
}

type knowledgeDocumentsTool struct{ service *Service }

// NewKnowledgeDocumentsTool constructs a new KnowledgeDocumentsTool instance.
func NewKnowledgeDocumentsTool(service *Service) types.Tool {
	return &knowledgeDocumentsTool{service: service}
}

// Name returns the tool identifier.
func (*knowledgeDocumentsTool) Name() string { return shared.ToolKnowledgeDocuments }

// Description returns the tool description for the model.
func (*knowledgeDocumentsTool) Description() string {
	return "List or get documents, draft publication state and the exact manual body in currently manageable " +
		"knowledge bases. Requires fresh group management permission and an explicit asset-management grant; " +
		"query-only users cannot read drafts. action=list supports title keyword and pagination; action=get " +
		"needs knowledge_id from that list. knowledge_base_id defaults only to the sole manageable KB, " +
		"including an authorized asset whose query binding was removed. Use this tool, NOT public RAG, " +
		"to locate a saved draft, check status or prepare publication. A missing management record is not " +
		"a knowledge gap. Before publish, get the exact title/body and pass them unchanged to " +
		"octo_knowledge_preview; do not publish when content_available=false. This tool does not mutate or publish."
}

// Parameters returns the JSON schema for tool arguments.
func (*knowledgeDocumentsTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
		`"action":{"type":"string","enum":["list","get"]},` +
		`"knowledge_base_id":{"type":"string","description":"A currently manageable KB from octo_configuration; defaults only with exactly one manageable library."},` +
		`"knowledge_id":{"type":"string","description":"Required for get; use the identifier returned by list, never guess it."},` +
		`"keyword":{"type":"string","description":"Optional title/file-name filter for list."},` +
		`"page":{"type":"integer","minimum":1},` +
		`"page_size":{"type":"integer","minimum":1,"maximum":50}` +
		`},"required":["action"]}`)
}

// Execute runs the tool with the supplied arguments.
func (t *knowledgeDocumentsTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.CanManageScope {
		return shared.ToolResult(nil, shared.ErrDenied)
	}
	var in shared.ManagedDocumentQuery
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&in) != nil {
		return shared.ToolResult(nil, shared.ArgumentError("Use the declared document query fields; identity and permissions cannot be supplied as arguments."))
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return shared.ToolResult(nil, shared.ArgumentError("Supply exactly one JSON object."))
	}
	if in.Action != "list" && in.Action != "get" {
		return shared.ToolResult(nil, shared.ArgumentError("action must be list or get."))
	}
	value, err := t.service.Documents(ctx, in)
	result, toolErr := shared.ToolResult(value, err)
	if err == nil && toolErr == nil && result != nil && result.Success {
		switch view := value.(type) {
		case shared.ManagedDocument:
			digest, digestErr := types.ResumeDocumentDigest(view)
			if digestErr == nil {
				result.SourceProof = &types.ToolSourceProof{
					Complete: true,
					Sources: []types.ResumeSource{{
						Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: view.KnowledgeBaseID,
						KnowledgeID: view.KnowledgeID, DocumentRevision: view.Revision,
						DocumentState: ManagedDocumentState(view), Digest: digest,
					}},
				}
			} else {
				result.SourceProof = &types.ToolSourceProof{Complete: false}
			}
		case *shared.ManagedDocumentPage:
			result.SourceProof = &types.ToolSourceProof{Complete: false}
		}
	}
	return result, toolErr
}
