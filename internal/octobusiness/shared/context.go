package shared

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

type turnCarrierKey struct{}

// WorkspaceDraftReader is an optional capability supplied at the IM principal
// boundary. Use the invocation context for live session and source checks.
type WorkspaceDraftReader interface {
	ReadWorkspaceDraft(ctx context.Context, path, revision string) (rel, title, content, revisionID string, err error)
}

// TurnCarrier consolidates turn-local octobusiness context state under a single
// context key. Every derivation clones the carrier (copy-on-write) so child
// turns and nested authority checks never mutate a parent context's bindings.
type TurnCarrier struct {
	WorkspaceDraftReader   WorkspaceDraftReader
	Principal              *Principal
	FileDeliverySink       any
	FileDeliveryAuthority  any
	FileDeliveryExtraCheck func(context.Context) error
	LegacyMarkdownCall     bool
	OriginalTurn           any
	ReportAuthority        string
	HasReportAuthority     bool
	ReportSink             ReportSink
	RetrievalTrace         *RetrievalTrace
}

// TurnCarrierFromContext implements the TurnCarrierFromContext operation.
func TurnCarrierFromContext(ctx context.Context) (*TurnCarrier, bool) {
	if ctx == nil {
		return nil, false
	}
	c, ok := ctx.Value(turnCarrierKey{}).(*TurnCarrier)
	if !ok || c == nil {
		return nil, false
	}
	out := *c
	if c.Principal != nil {
		p := clonePrincipal(*c.Principal)
		out.Principal = &p
	}
	return &out, true
}

// WithTurnCarrier implements the WithTurnCarrier operation.
func WithTurnCarrier(ctx context.Context, fn func(*TurnCarrier)) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	var next TurnCarrier
	if cur, ok := TurnCarrierFromContext(ctx); ok {
		next = *cur
	}
	if fn != nil {
		fn(&next)
	}
	if next.Principal != nil {
		p := clonePrincipal(*next.Principal)
		next.Principal = &p
	}
	return context.WithValue(ctx, turnCarrierKey{}, &next)
}

func clonePrincipal(p Principal) Principal {
	p.KnowledgeBaseIDs = slices.Clone(p.KnowledgeBaseIDs)
	p.ManageKnowledgeBaseIDs = slices.Clone(p.ManageKnowledgeBaseIDs)
	p.ReadIssueScopeIDs = slices.Clone(p.ReadIssueScopeIDs)
	p.ReadIssueKnowledgeBaseIDs = slices.Clone(p.ReadIssueKnowledgeBaseIDs)
	p.Attachments = slices.Clone(p.Attachments)
	return p
}

func samePrincipalIdentity(a, b Principal) bool {
	return a.TenantID == b.TenantID && a.AccountID == b.AccountID && a.ChannelID == b.ChannelID &&
		a.UserID == b.UserID && a.ScopeID == b.ScopeID && a.IsDirect == b.IsDirect && a.Console == b.Console
}

// WithPrincipal freezes transport facts and the principal's admitted permissions.
func WithPrincipal(ctx context.Context, principal Principal) context.Context {
	reader, _ := ctx.(WorkspaceDraftReader)
	ctx = types.WithOctoDialogueTurn(ctx, !principal.Console)
	return WithTurnCarrier(ctx, func(c *TurnCarrier) {
		c.Principal = &principal
		c.WorkspaceDraftReader = reader
	})
}

// PrincipalFromContext implements the PrincipalFromContext operation.
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	c, ok := TurnCarrierFromContext(ctx)
	if !ok || c.Principal == nil {
		return Principal{}, false
	}
	return *c.Principal, true
}

// ValidatedPrincipal refreshes the native authorization before an outbound
// integration uses scoped metadata such as citation links.
func ValidatedPrincipal(ctx context.Context) (Principal, error) { return CurrentPrincipal(ctx) }

// CurrentPrincipal implements the CurrentPrincipal operation.
func CurrentPrincipal(ctx context.Context) (Principal, error) {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.TenantID == 0 || p.UserID == "" || p.ChannelID == "" {
		return Principal{}, ErrDenied
	}
	if p.Validate != nil {
		fresh, err := p.Validate(ctx)
		if err != nil || !samePrincipalIdentity(fresh, p) {
			return Principal{}, ErrDenied
		}
		// Message identity/content are immutable transport facts, not refreshed model input.
		fresh.MessageID, fresh.MessageText, fresh.Attachments = p.MessageID, p.MessageText, p.Attachments
		fresh.QuotedReplyID = p.QuotedReplyID
		return clonePrincipal(fresh), nil
	}
	if !p.Console {
		return Principal{}, ErrDenied
	}
	return p, nil
}

// ReportAuthority implements the ReportAuthority operation.
func ReportAuthority(p Principal) string {
	ids := append([]string(nil), p.KnowledgeBaseIDs...)
	ids = append(ids, p.ReadIssueKnowledgeBaseIDs...)
	sort.Strings(ids)
	scopes := append([]string(nil), p.ReadIssueScopeIDs...)
	sort.Strings(scopes)
	return Digest(FmtTenant(p.TenantID), p.AccountID, p.ChannelID, p.ScopeID, p.UserID, fmt.Sprint(p.IsDirect), strings.Join(ids, ","), strings.Join(scopes, ","))
}

// WithReportAuthority fixes the authorization used while querying a report.
// The sink must compare it again after upload and before the message is sent.
func WithReportAuthority(ctx context.Context, p Principal) context.Context {
	return WithTurnCarrier(ctx, func(c *TurnCarrier) {
		c.ReportAuthority = ReportAuthority(p)
		c.HasReportAuthority = true
	})
}

// ValidateReportAuthority implements the ValidateReportAuthority operation.
func ValidateReportAuthority(ctx context.Context) error {
	c, ok := TurnCarrierFromContext(ctx)
	if !ok || !c.HasReportAuthority {
		return nil
	} // Non-report artifacts keep their ordinary authorization.
	current, err := CurrentPrincipal(ctx)
	if err != nil || ReportAuthority(current) != c.ReportAuthority {
		return ErrDenied
	}
	return nil
}

// WithReportSink implements the WithReportSink operation.
func WithReportSink(ctx context.Context, sink ReportSink) context.Context {
	return WithTurnCarrier(ctx, func(c *TurnCarrier) {
		c.ReportSink = sink
	})
}

var confirmationRE = regexp.MustCompile(`(?i)^(确认|确认执行|确认保存|confirm|取消|取消操作|cancel)\s+(OP-[0-9a-f-]{36})[。.!！]?$`)

// Confirmation parses transport-origin message text, never model arguments.
// A native @ prefix should be removed by the adapter before setting MessageText.
func Confirmation(text string) (id string, cancel bool, ok bool) {
	m := confirmationRE.FindStringSubmatch(strings.TrimSpace(text))
	if len(m) != 3 {
		return "", false, false
	}
	return m[2], strings.HasPrefix(m[1], "取消") || strings.EqualFold(m[1], "cancel"), true
}

// QualityTurnMaxBytes and QualityTurnMaxSources keep durable inbox evidence
// aligned with the bounded model-visible transcript/read budgets. Chunk
// citations remain verifiable through the assistant message references; Wiki and
// document-only proofs and uncited graph witnesses must survive compaction.
const (
	QualityTurnMaxBytes   = 64 << 10
	QualityTurnMaxSources = 512
)

// RetrievalTrace tracks trusted retrieval outcomes for one request.
type RetrievalTrace struct {
	mu                sync.Mutex
	succeeded, failed bool
	sources           []SourceCitation
	citationsEnabled  bool
	quality           *QualityTurn
	wikiRead          []QualitySource
	wikiSources       types.WikiReadSources
	graphRead         []QualitySource
	graphIncomplete   bool
	documentRead      []QualitySource
}

// RetrievalTraceFromContext implements the RetrievalTraceFromContext operation.
func RetrievalTraceFromContext(ctx context.Context) (*RetrievalTrace, bool) {
	c, ok := TurnCarrierFromContext(ctx)
	if !ok || c.RetrievalTrace == nil {
		return nil, false
	}
	return c.RetrievalTrace, true
}

// SourceCitations implements the SourceCitations operation.
func SourceCitations(ctx context.Context) []SourceCitation {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return nil
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return append([]SourceCitation(nil), trace.sources...)
}

// WithRetrievalTrace starts a turn-local trace. This is never persisted to chat
// history and model text cannot mark a failed retrieval as successful.
func WithRetrievalTrace(ctx context.Context) context.Context {
	trace := &RetrievalTrace{citationsEnabled: true}
	ctx = WithTurnCarrier(ctx, func(c *TurnCarrier) { c.RetrievalTrace = trace })
	return types.WithWikiReadSources(ctx, &trace.wikiSources)
}

// EnsureRetrievalTrace preserves the trace opened by the request owner and
// starts one only for a top-level turn that does not have it yet.
func EnsureRetrievalTrace(ctx context.Context) context.Context {
	if _, ok := RetrievalTraceFromContext(ctx); ok {
		return ctx
	}
	return WithRetrievalTrace(ctx)
}

// SetCitationRenderingEnabled records the resolved agent setting on the
// existing turn trace. IM owns the trace for the entire delivery lifecycle,
// while AgentQA resolves the effective setting later in the pipeline.
func SetCitationRenderingEnabled(ctx context.Context, enabled bool) {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return
	}
	trace.mu.Lock()
	trace.citationsEnabled = enabled
	trace.mu.Unlock()
}

// CitationRenderingEnabled defaults to true to preserve existing Octo source
// rendering for contexts that do not carry an IM retrieval trace.
func CitationRenderingEnabled(ctx context.Context) bool {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return true
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.citationsEnabled
}

// RetrievalReady implements the RetrievalReady operation.
func RetrievalReady(ctx context.Context) bool {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return false
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return trace.succeeded && !trace.failed
}

// Succeeded executes the Succeeded operation on RetrievalTrace.
func (t *RetrievalTrace) Succeeded() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.succeeded
}

// SetSucceeded executes the SetSucceeded operation on RetrievalTrace.
func (t *RetrievalTrace) SetSucceeded(v bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.succeeded = v
}

// SetFailed executes the SetFailed operation on RetrievalTrace.
func (t *RetrievalTrace) SetFailed(v bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.failed = v
}

// RecordOutcome executes the RecordOutcome operation on RetrievalTrace.
func (t *RetrievalTrace) RecordOutcome(succeeded, failed, countsAsSearch bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !succeeded || failed:
		t.failed = true
	case countsAsSearch:
		t.succeeded = true
	}
}

// AddWikiRead executes the AddWikiRead operation on RetrievalTrace.
func (t *RetrievalTrace) AddWikiRead(item QualitySource) {
	if item.SourceDocs == "" {
		item.SourceDocs = t.wikiSources.Lookup(types.WikiReadEvidence{
			KnowledgeBaseID: item.Library, Slug: item.WikiSlug, Version: item.Version, ContentDigest: item.Digest,
		})
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	recordWikiQualitySource(&t.wikiRead, item)
}

// AddDocumentRead executes the AddDocumentRead operation on RetrievalTrace.
func (t *RetrievalTrace) AddDocumentRead(item QualitySource) {
	t.mu.Lock()
	defer t.mu.Unlock()
	recordDocumentQualitySource(&t.documentRead, item)
}

// AddSourceCitation executes the AddSourceCitation operation on RetrievalTrace.
func (t *RetrievalTrace) AddSourceCitation(item SourceCitation) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.sources = append(t.sources, item)
}

// RecordWikiEvidence adds server-verified Wiki reads discovered from shared
// team evidence to the current turn trace. This keeps durable child reads in
// QualityTurn even when the parent did not execute wiki_read_page itself.
func RecordWikiEvidence(ctx context.Context, evidence []types.WikiReadEvidence) {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, ev := range evidence {
		recordWikiQualitySource(&trace.wikiRead, QualitySource{
			Library: ev.KnowledgeBaseID, WikiSlug: ev.Slug,
			Version: ev.Version, Digest: ev.ContentDigest, SourceDocs: ev.SourceDocs,
		})
	}
}

func recordWikiQualitySource(sources *[]QualitySource, item QualitySource) {
	if !slices.Contains(*sources, item) {
		*sources = append(*sources, item)
	}
}

// ChunkQualitySource fingerprints the exact chunk view without storing its body.
func ChunkQualitySource(ref *types.SearchResult) QualitySource {
	item := QualitySource{Library: ref.KnowledgeBaseID, ChunkID: ref.ID, ContentRevision: ref.ContentRevision}
	if ref.Content != "" {
		sum := sha256.Sum256([]byte(ref.Content))
		item.ContentDigest = hex.EncodeToString(sum[:])
	}
	return item
}

// AddGraphWitnesses retains mandatory evidence even when the final answer
// does not cite the chunk. A missing or over-budget proof invalidates the turn.
func (t *RetrievalTrace) AddGraphWitnesses(refs types.References) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(refs) == 0 {
		t.graphIncomplete = true
		return
	}
	for _, ref := range refs {
		if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" || ref.Content == "" || ref.ContentRevision < 0 {
			t.graphIncomplete = true
			return
		}
		item := ChunkQualitySource(ref)
		if slices.Contains(t.graphRead, item) {
			continue
		}
		if len(t.graphRead) >= QualityTurnMaxSources {
			t.graphIncomplete = true
			return
		}
		t.graphRead = append(t.graphRead, item)
	}
}

// RecordQualityTurn captures evidence from verified tool results and final citations.
func RecordQualityTurn(ctx context.Context, refs []*types.SearchResult, failed bool) {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	turn := &QualityTurn{Status: "answered", Truncated: trace.graphIncomplete, Sources: slices.Clone(trace.graphRead)}
	switch {
	case failed:
		turn.Status = "failed"
	case trace.failed:
		turn.Status = "retrieval_warning"
	case trace.succeeded:
		turn.Status = "retrieved"
	}
	for _, ref := range refs {
		if ref == nil || ref.ID == "" || ref.KnowledgeBaseID == "" {
			continue
		}
		if strings.HasPrefix(ref.ID, "document:") {
			if ref.KnowledgeID != "" && ref.ResultDocumentVersion != "" && len(ref.ResultDocumentDigest) == 64 &&
				types.ValidateDocumentPages(ref.ResultDocumentPages) {
				recordDocumentQualitySource(&trace.documentRead, QualitySource{
					Library: ref.KnowledgeBaseID, DocumentID: ref.KnowledgeID,
					DocumentVersion: ref.ResultDocumentVersion, DocumentDigest: ref.ResultDocumentDigest,
					DocumentPages: ref.ResultDocumentPages,
				})
			}
			continue
		}
		item := ChunkQualitySource(ref)
		if !slices.Contains(turn.Sources, item) {
			turn.Sources = append(turn.Sources, item)
		}
	}
	for _, src := range trace.wikiRead {
		if !slices.Contains(turn.Sources, src) {
			turn.Sources = append(turn.Sources, src)
		}
	}
	for _, src := range trace.documentRead {
		if !slices.Contains(turn.Sources, src) {
			turn.Sources = append(turn.Sources, src)
		}
	}
	compactQualityTurn(turn, trace.graphRead)
	trace.quality = turn
}

// RecordDocumentEvidence adds server-verified physical document reads from
// shared team evidence to this turn's trace.
func RecordDocumentEvidence(ctx context.Context, evidence []types.DocumentReadEvidence) {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	for _, ev := range evidence {
		if ev.KnowledgeBaseID == "" || ev.KnowledgeID == "" || ev.Version == "" ||
			len(ev.Digest) != 64 || !types.ValidateDocumentPages(ev.Pages) {
			continue
		}
		recordDocumentQualitySource(&trace.documentRead, QualitySource{
			Library: ev.KnowledgeBaseID, DocumentID: ev.KnowledgeID,
			DocumentVersion: ev.Version, DocumentDigest: ev.Digest, DocumentPages: ev.Pages,
		})
	}
}

func recordDocumentQualitySource(sources *[]QualitySource, item QualitySource) {
	if item.Library == "" || item.DocumentID == "" || item.DocumentVersion == "" ||
		len(item.DocumentDigest) != 64 || !types.ValidateDocumentPages(item.DocumentPages) {
		return
	}
	for i := range *sources {
		existing := &(*sources)[i]
		if existing.Library != item.Library || existing.DocumentID != item.DocumentID ||
			existing.DocumentVersion != item.DocumentVersion || existing.DocumentDigest != item.DocumentDigest {
			continue
		}
		merged, ok := types.MergeDocumentPages(existing.DocumentPages, item.DocumentPages)
		if !ok {
			return
		}
		existing.DocumentPages = merged
		return
	}
	*sources = append(*sources, item)
}

func compactQualityTurn(turn *QualityTurn, graphRead []QualitySource) {
	if turn == nil {
		return
	}
	proof := make([]QualitySource, 0)
	chunks := make([]QualitySource, 0)
	for _, source := range turn.Sources {
		if source.WikiSlug != "" || source.DocumentID != "" || slices.Contains(graphRead, source) {
			if !slices.Contains(proof, source) {
				proof = append(proof, source)
			}
		} else if source.ChunkID != "" && !slices.Contains(chunks, source) {
			chunks = append(chunks, source)
		}
	}
	if len(proof) > QualityTurnMaxSources {
		proof = proof[:QualityTurnMaxSources]
		turn.Truncated = true
	}
	if chunkLimit := QualityTurnMaxSources - len(proof); len(chunks) > chunkLimit {
		chunks = chunks[:chunkLimit]
	}
	turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
	raw, _ := json.Marshal(turn)
	if len(raw) > QualityTurnMaxBytes {
		stripped := false
		for i := range proof {
			if proof[i].WikiSlug != "" && proof[i].SourceDocs != "" {
				proof[i].SourceDocs = ""
				stripped = true
			}
		}
		if stripped {
			deduped := make([]QualitySource, 0, len(proof))
			for _, item := range proof {
				if !slices.Contains(deduped, item) {
					deduped = append(deduped, item)
				}
			}
			proof = deduped
			turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
			raw, _ = json.Marshal(turn)
		}
	}
	for len(raw) > QualityTurnMaxBytes && len(chunks) > 0 {
		chunks = chunks[:len(chunks)-1]
		turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
		raw, _ = json.Marshal(turn)
	}
	for len(raw) > QualityTurnMaxBytes && len(proof) > 0 {
		turn.Truncated = true
		proof = proof[:len(proof)-1]
		turn.Sources = append(append([]QualitySource(nil), chunks...), proof...)
		raw, _ = json.Marshal(turn)
	}
	if len(raw) > QualityTurnMaxBytes {
		turn.Sources = nil
		turn.Truncated = true
	}
}

// EncodedQualityTurn returns optional server-produced inbox metadata.
func EncodedQualityTurn(ctx context.Context) string {
	trace, ok := RetrievalTraceFromContext(ctx)
	if !ok {
		return ""
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.quality == nil {
		return ""
	}
	compactQualityTurn(trace.quality, trace.graphRead)
	encoded, _ := json.Marshal(trace.quality)
	return string(encoded)
}
