package im

import (
	"context"
	"crypto/sha256"
	"database/sql/driver"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type sourceEvidenceFixture struct {
	db       *gorm.DB
	chunkRef *types.SearchResult
	document octobusiness.QualitySource
	wiki     octobusiness.QualitySource
}

func newSourceEvidenceFixture(t *testing.T) sourceEvidenceFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "source-evidence.db")), &gorm.Config{})
	require.NoError(t, err)
	raw, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = raw.Close() })
	require.NoError(t, db.AutoMigrate(
		&types.Knowledge{}, &types.Chunk{}, &types.WikiPage{}, &types.StoredResource{}, &types.ResourceBinding{},
	))
	require.NoError(t, db.Exec(`CREATE TABLE knowledge_bases (
		id TEXT PRIMARY KEY, tenant_id INTEGER, type TEXT, is_temporary BOOLEAN, deleted_at DATETIME, im_visibility TEXT NOT NULL DEFAULT 'restricted')`).Error)
	require.NoError(t, db.Exec(`CREATE TABLE octo_open_knowledge_files (
		tenant_id INTEGER, policy_revision TEXT, knowledge_base_id TEXT, knowledge_id TEXT,
		name TEXT, resource_id TEXT, revision TEXT, sha256 TEXT
	)`).Error)
	require.NoError(t, db.Exec(`INSERT INTO knowledge_bases(id,tenant_id,type,is_temporary,deleted_at) VALUES ('kb', 1, 'document', false, NULL)`).Error)

	chunkDoc := &types.Knowledge{
		ID: "doc-chunk", TenantID: 1, KnowledgeBaseID: "kb", Title: "chunk doc",
		Type: "file", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled",
	}
	require.NoError(t, db.Create(chunkDoc).Error)
	chunk := &types.Chunk{
		ID: "chunk-1", TenantID: 1, KnowledgeID: chunkDoc.ID, KnowledgeBaseID: "kb",
		Content: "chunk evidence", ContentRevision: 2, ChunkType: types.ChunkTypeText,
		IsEnabled: true, IndexStatus: "ready",
	}
	require.NoError(t, db.Create(chunk).Error)

	now := time.Now().UTC().Truncate(time.Second)
	wiki := &types.WikiPage{
		ID: "wiki-1", TenantID: 1, KnowledgeBaseID: "kb", Slug: "guide",
		Title: "Guide", Content: "wiki evidence", Status: types.WikiPageStatusPublished,
		Version: 3, UpdatedAt: now,
	}
	require.NoError(t, db.Create(wiki).Error)

	const handle = "AbCdEfGhIjKlMnOpQrStUv"
	content := []byte("%PDF-1.7 source evidence fixture")
	sum := sha256.Sum256(content)
	digest := hex.EncodeToString(sum[:])
	resource := &types.StoredResource{
		ID: "res-source-pdf", Handle: handle, TenantID: 1, Provider: "local",
		PhysicalPath: "local://source-evidence.pdf", LocationHash: "source-location",
		Kind: "file", OriginalName: "source.pdf", Size: int64(len(content)), ContentHash: digest,
		Lifecycle: types.ResourceLifecyclePersistent, State: types.ResourceStateActive, UpdatedAt: now,
	}
	require.NoError(t, db.Create(resource).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{
		ResourceID: resource.ID, TenantID: 1, OwnerType: types.ResourceOwnerKnowledge,
		OwnerID: "doc-pdf", Relation: types.ResourceRelationSourceFile,
	}).Error)
	require.NoError(t, db.Create(&types.Knowledge{
		ID: "doc-pdf", TenantID: 1, KnowledgeBaseID: "kb", Title: "source.pdf",
		Type: "file", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled",
		FileName: "source.pdf", FileType: "pdf", FilePath: types.BuildResourcePath(handle),
		FileSize: int64(len(content)), FileHash: digest, UpdatedAt: now,
	}).Error)
	var liveDoc types.Knowledge
	require.NoError(t, db.Where("id = ?", "doc-pdf").First(&liveDoc).Error)
	var liveResource types.StoredResource
	require.NoError(t, db.Where("id = ?", resource.ID).First(&liveResource).Error)
	version := types.KnowledgeDistributionFingerprint(&liveDoc)
	revisionRaw, err := json.Marshal([]any{
		version, liveResource.ID, liveResource.LocationHash, liveResource.Size,
		liveResource.UpdatedAt.UTC().UnixMicro(),
	})
	require.NoError(t, err)
	revisionSum := sha256.Sum256(revisionRaw)
	openRevision := hex.EncodeToString(revisionSum[:])
	require.NoError(t, db.Exec(`INSERT INTO octo_open_knowledge_files VALUES (1, 'policy', 'kb', 'doc-pdf', 'source.pdf', ?, ?, ?)`,
		liveResource.ID, openRevision, digest).Error)

	return sourceEvidenceFixture{
		db: db,
		chunkRef: &types.SearchResult{
			ID: "chunk-1", KnowledgeID: "doc-chunk", KnowledgeBaseID: "kb",
			Content: "chunk evidence", ContentRevision: 2, ChunkType: string(types.ChunkTypeText),
		},
		document: octobusiness.QualitySource{
			Library: "kb", DocumentID: "doc-pdf", DocumentVersion: version,
			DocumentDigest: digest, DocumentPages: "1,2",
		},
		wiki: octobusiness.QualitySource{
			Library: "kb", WikiSlug: "guide", Version: 3, Digest: types.WikiContentDigest("wiki evidence"),
		},
	}
}

func sourceQuality(t *testing.T, sources ...octobusiness.QualitySource) string {
	t.Helper()
	raw, err := json.Marshal(octobusiness.QualityTurn{Status: "retrieved", Sources: sources})
	require.NoError(t, err)
	return string(raw)
}

func TestVerifyIMSourceEvidenceCoversChunkWikiAndDocument(t *testing.T) {
	fixture := newSourceEvidenceFixture(t)
	allowed := map[string]bool{"kb": true}
	check := func(ctx context.Context, refs types.References, quality string) error {
		return octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, octobusiness.SourceEvidenceCheck{
			TenantID: 1, AllowedKnowledgeBases: allowed, OpenOriginals: "policy",
			References: refs, QualityJSON: quality,
		})
	}
	ctx := t.Context()
	require.NoError(t, check(ctx, types.References{fixture.chunkRef}, ""))
	require.NoError(t, check(ctx, nil, sourceQuality(t, fixture.document)))
	require.NoError(t, check(ctx, nil, sourceQuality(t, fixture.wiki)))
	require.Error(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, octobusiness.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: allowed, OpenOriginals: "policy", RequireSources: true,
	}))

	require.NoError(t, fixture.db.Model(&types.Chunk{}).Where("id = ?", "chunk-1").Update("is_enabled", false).Error)
	require.Error(t, check(ctx, types.References{fixture.chunkRef}, ""))
	require.NoError(t, fixture.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1").Update("version", 4).Error)
	// Routine version refreshes on a published Wiki page remain authorized.
	require.NoError(t, check(ctx, nil, sourceQuality(t, fixture.wiki)))
	unbackedWiki := fixture.wiki
	unbackedWiki.SourceDocs = types.WikiSourceDocsNone
	require.NoError(t, check(ctx, nil, sourceQuality(t, unbackedWiki)))
	require.NoError(t, fixture.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1").Update("status", types.WikiPageStatusDraft).Error)
	require.ErrorIs(t, check(ctx, nil, sourceQuality(t, unbackedWiki)), shared.ErrSourceEvidenceDenied)
	require.NoError(t, fixture.db.Exec("DELETE FROM octo_open_knowledge_files").Error)
	require.Error(t, check(ctx, nil, sourceQuality(t, fixture.document)))
}

func TestVerifyIMSourceEvidenceWikiSourceFreshnessPolicy(t *testing.T) {
	f := newSourceEvidenceFixture(t)
	pageTime := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	page := f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1")
	require.NoError(t, page.UpdateColumns(map[string]any{
		"source_refs": types.StringArray{"doc-chunk"}, "updated_at": pageTime,
	}).Error)
	var doc types.Knowledge
	require.NoError(t, f.db.First(&doc, "id = ?", "doc-chunk").Error)
	require.True(t, doc.UpdatedAt.After(pageTime))
	require.Nil(t, doc.OctoLifecycle)
	verify := func() error {
		return octobusiness.VerifyIMSourceEvidence(t.Context(), f.db, octobusiness.SourceEvidenceCheck{
			TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, QualityJSON: sourceQuality(t, f.wiki),
		})
	}
	require.NoError(t, verify())
	contentTime := pageTime.Add(time.Second)
	require.NoError(t, doc.SetContentUpdatedAt(contentTime))
	require.NoError(t, f.db.Model(&doc).UpdateColumn("metadata", doc.Metadata).Error)
	require.NoError(t, verify(), "a routine content edit does not revoke a published contributor")
	pageTime = contentTime
	require.NoError(t, page.UpdateColumn("updated_at", pageTime).Error)
	require.NoError(t, verify())
	require.NoError(t, f.db.Model(&doc).UpdateColumn("updated_at", pageTime.Add(time.Second)).Error)
	require.NoError(t, verify())
	require.NoError(t, f.db.Model(&doc).UpdateColumn("enable_status", "disabled").Error)
	// Published Wiki page stays valid even when a historical contributor doc is disabled;
	// unpublishing or deleting the Wiki page itself revokes it.
	require.NoError(t, verify())
	require.NoError(t, page.UpdateColumn("status", types.WikiPageStatusDraft).Error)
	require.ErrorIs(t, verify(), shared.ErrSourceEvidenceDenied)
	require.NoError(t, page.UpdateColumn("status", types.WikiPageStatusPublished).Error)
	require.NoError(t, verify())

	reviewedAt := pageTime.Add(time.Second)
	doc.UpdatedAt = pageTime
	raw, err := json.Marshal(types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "sample", Version: "1", SourceRef: "manual",
		SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: reviewedAt, ValidFrom: reviewedAt,
		ValidUntil: reviewedAt.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(&doc),
	})
	require.NoError(t, err)
	// The lifecycle service writes this read-only model field directly.
	require.NoError(t, f.db.Exec(`UPDATE knowledges SET enable_status = 'enabled',
		octo_lifecycle = ?, updated_at = ? WHERE id = ?`, string(raw), doc.UpdatedAt, doc.ID).Error)
	require.NoError(t, verify(), "the approved document remains published")
	require.NoError(t, page.UpdateColumn("updated_at", reviewedAt.Add(time.Second)).Error)
	require.NoError(t, verify())
}

func TestIMSourceProofBindsOnlyWhenEvidenceExists(t *testing.T) {
	ctx := event.WithCompletionEvidence(t.Context())
	var revoked atomic.Bool
	verify := func(context.Context, types.References, string) error {
		if revoked.Load() {
			return ErrScopeDenied
		}
		return nil
	}
	ctx, proof := withIMSourceProof(ctx, verify)
	proof.record(nil, "")
	proof.bindIfEvidence(ctx)
	require.False(t, event.HasCompletionEvidence(ctx), "no-source quick QA must retain plain fallback semantics")

	proof.record(types.References{{ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb"}}, "")
	proof.bindIfEvidence(ctx)
	require.False(t, event.HasCompletionEvidence(ctx), "ordinary bare display references must not become a proof boundary")

	proof.record(types.References{{
		ID: "chunk-1", KnowledgeID: "doc-1", KnowledgeBaseID: "kb",
		Content: "current evidence", ContentRevision: 2,
	}}, "")
	proof.bindIfEvidence(ctx)
	require.True(t, event.HasCompletionEvidence(ctx))
	require.NoError(t, event.CheckCompletionEvidence(ctx))
	revoked.Store(true)
	require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
}

type sourceProofAdapter struct {
	*completionBoundaryAdapter
	scope   *ExecutionScope
	revoked atomic.Bool
}

func (a *sourceProofAdapter) AuthorizeExecution(context.Context, *IMChannel, *IncomingMessage) (*ExecutionScope, error) {
	if a.revoked.Load() {
		return nil, ErrScopeDenied
	}
	return a.scope, nil
}

func TestIMFirstWriteSourceVerifierBlocksRevocation(t *testing.T) {
	type scenario struct {
		name       string
		agent      bool
		mode       string
		sourceKind string
		revoke     bool
		platform   Platform
		direct     bool
	}
	for _, tc := range []scenario{
		{name: "quick-chunk-full-revoked", mode: "full", sourceKind: "chunk", revoke: true},
		{name: "quick-chunk-stream-revoked", mode: "stream", sourceKind: "chunk", revoke: true},
		{name: "quick-chunk-plain-revoked", mode: "plain", sourceKind: "chunk", revoke: true},
		{name: "quick-chunk-full-allowed", mode: "full", sourceKind: "chunk"},
		{name: "quick-bare-ordinary-full-allowed", mode: "full", sourceKind: "bare"},
		{name: "octo-direct-quick-full-revoked", mode: "full", sourceKind: "chunk", revoke: true, platform: platformOcto, direct: true},
		{name: "single-agent-chunk-full-revoked", agent: true, mode: "full", sourceKind: "chunk", revoke: true},
		{name: "single-agent-chunk-stream-revoked", agent: true, mode: "stream", sourceKind: "chunk", revoke: true},
		{name: "single-agent-bare-ordinary-full-allowed", agent: true, mode: "full", sourceKind: "bare"},
		{name: "single-agent-wiki-full-revoked", agent: true, mode: "full", sourceKind: "wiki", revoke: true},
		{name: "single-agent-wiki-full-allowed", agent: true, mode: "full", sourceKind: "wiki"},
		{name: "single-agent-pdf-full-revoked", agent: true, mode: "full", sourceKind: "document", revoke: true},
		{name: "single-agent-pdf-full-allowed", agent: true, mode: "full", sourceKind: "document"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newSourceEvidenceFixture(t)
			scope := &ExecutionScope{KnowledgeBaseIDs: []string{"kb"}, Revision: "r1", OpenOriginals: "policy"}
			adapter := &sourceProofAdapter{completionBoundaryAdapter: &completionBoundaryAdapter{}, scope: scope}
			var customAgent *types.CustomAgent
			if tc.agent {
				customAgent = &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			}
			platform := tc.platform
			if platform == "" {
				platform = PlatformFeishu
			}
			channel := &IMChannel{Platform: string(platform), TenantID: 1, KnowledgeBaseID: "kb"}
			msg := &IncomingMessage{Platform: platform, UserID: "user", Content: "question"}
			if tc.direct {
				msg.ChatType = ChatTypeDirect
			}
			service := wireTestOctoService(&Service{
				db:             fixture.db,
				messageService: &fullOutputMessageService{},
				streamManager:  &fullOutputStreamManager{},
			})
			service.sessionService = &exitSessionService{run: func(ctx context.Context, bus *event.EventBus) error {
				switch tc.sourceKind {
				case "chunk":
					refs := []*types.SearchResult{fixture.chunkRef}
					if tc.agent {
						if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
							FinalAnswer: "grounded answer", KnowledgeRefs: []interface{}{fixture.chunkRef},
						}}); err != nil {
							return err
						}
					} else {
						if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentReferences, Data: event.AgentReferencesData{References: refs}}); err != nil {
							return err
						}
						if err := bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "grounded answer", Done: true}}); err != nil {
							return err
						}
					}
				case "bare":
					bare := &types.SearchResult{ID: "one", KnowledgeID: "used", KnowledgeBaseID: "kb"}
					if tc.agent {
						if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{
							FinalAnswer: "ordinary sourced answer", KnowledgeRefs: []interface{}{bare},
						}}); err != nil {
							return err
						}
					} else {
						if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentReferences, Data: event.AgentReferencesData{References: []*types.SearchResult{bare}}}); err != nil {
							return err
						}
						if err := bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: "ordinary sourced answer", Done: true}}); err != nil {
							return err
						}
					}
				case "wiki":
					octobusiness.RecordWikiEvidence(ctx, []types.WikiReadEvidence{{
						KnowledgeBaseID: fixture.wiki.Library, Slug: fixture.wiki.WikiSlug,
						Version: fixture.wiki.Version, ContentDigest: fixture.wiki.Digest,
					}})
					if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "wiki answer"}}); err != nil {
						return err
					}
				case "document":
					octobusiness.RecordDocumentEvidence(ctx, []types.DocumentReadEvidence{{
						KnowledgeBaseID: fixture.document.Library, KnowledgeID: fixture.document.DocumentID,
						Version: fixture.document.DocumentVersion, Digest: fixture.document.DocumentDigest,
						Pages: fixture.document.DocumentPages,
					}})
					if err := bus.EmitAndWait(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{FinalAnswer: "pdf answer"}}); err != nil {
						return err
					}
				}
				if tc.revoke {
					adapter.revoked.Store(true)
				}
				return nil
			}}
			req := &qaRequest{adapter: adapter, channel: channel, msg: msg, scope: scope}
			ctx, _ := service.withIMSourceEvidenceProof(octobusiness.EnsureRetrievalTrace(t.Context()), req)
			session := &types.Session{ID: "source-proof-" + tc.name}
			var err error
			switch tc.mode {
			case "full":
				err = service.handleMessageFullOutput(ctx, msg, session, customAgent, nil, nil, nil, adapter, adapter, "user", nil)
			case "stream":
				err = service.handleMessageStream(ctx, msg, session, customAgent, nil, nil, nil, adapter, adapter, "user", nil)
			default:
				err = service.fallbackNonStream(ctx, msg, session, customAgent, nil, nil, nil, adapter, "user", nil)
			}
			finalWrites, endWrites, replies, content := adapter.snapshot()
			if tc.revoke {
				require.ErrorIs(t, err, ErrScopeDenied)
				require.Zero(t, finalWrites)
				require.Zero(t, endWrites)
				require.Zero(t, replies)
				require.Empty(t, content)
			} else {
				require.NoError(t, err)
				require.Equal(t, 1, finalWrites+replies)
				require.NotEmpty(t, content)
			}
		})
	}
}

func TestIMSourceProofRequiresCurrentDocumentVersion(t *testing.T) {
	fixture := newSourceEvidenceFixture(t)
	ctx := t.Context()
	allowed := map[string]bool{"kb": true}
	quality := sourceQuality(t, fixture.document)
	require.NoError(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, octobusiness.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: allowed, OpenOriginals: "policy", QualityJSON: quality,
	}))
	require.NoError(t, fixture.db.Model(&types.Knowledge{}).Where("id = ?", "doc-pdf").Update("octo_content_revision", 2).Error)
	require.Error(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, octobusiness.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: allowed, OpenOriginals: "policy", QualityJSON: quality,
	}))
}

// The two retrieval directions produce different private sources. Neither
// the rendered body nor a model-authored citation can manufacture a proof.
type wikiGraphEvidenceTool struct {
	types.Tool
	name   string
	result *types.ToolResult
}

func (t wikiGraphEvidenceTool) Name() string { return t.name }
func (t wikiGraphEvidenceTool) Execute(context.Context, json.RawMessage) (*types.ToolResult, error) {
	return t.result, nil
}

func TestVerifyIMSourceEvidenceGraphLinkedPage(t *testing.T) {
	fixture := newSourceEvidenceFixture(t)
	ctx := octobusiness.WithRetrievalTrace(t.Context())
	page := fixture.wiki
	evidence := types.WikiReadEvidence{
		KnowledgeBaseID: page.Library, Slug: page.WikiSlug, Version: page.Version,
		ContentDigest: page.Digest, SourceDocs: types.WikiSourceDocsNone,
	}
	_, err := octobusiness.TrackRetrieval(wikiGraphEvidenceTool{name: "query_knowledge_graph", result: &types.ToolResult{
		Success: true, Data: map[string]interface{}{"read_evidence": []types.WikiReadEvidence{evidence}},
	}}).Execute(ctx, nil)
	require.NoError(t, err)
	octobusiness.RecordQualityTurn(ctx, nil, false)
	check := octobusiness.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, RequireSources: true, QualityJSON: octobusiness.EncodedQualityTurn(ctx)}
	require.NoError(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, check))
	require.NoError(t, fixture.db.Model(&types.WikiPage{}).Where("id=?", "wiki-1").Update("content", "edited").Error)
	require.NoError(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, check))
	// Routine content edits on a published Wiki page stay authorized regardless of SourceDocs;
	// deleting the Wiki page revokes it immediately.
	legacyCheck := check
	legacyCheck.QualityJSON = sourceQuality(t, fixture.wiki)
	require.NoError(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, legacyCheck))
	require.NoError(t, fixture.db.Delete(&types.WikiPage{}, "id = ?", "wiki-1").Error)
	require.ErrorIs(t, octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, check), shared.ErrSourceEvidenceDenied)
}

func TestVerifyIMSourceEvidenceWikiGraphWitness(t *testing.T) {
	fixture := newSourceEvidenceFixture(t)
	ctx := octobusiness.WithRetrievalTrace(t.Context())
	page := fixture.wiki
	evidence := types.WikiReadEvidence{KnowledgeBaseID: page.Library, Slug: page.WikiSlug, Version: page.Version, ContentDigest: page.Digest}
	require.NoError(t, fixture.db.Model(&types.WikiPage{}).Where("id=?", "wiki-1").Update("source_refs", types.StringArray{"doc-pdf"}).Error)
	result, err := octobusiness.TrackRetrieval(wikiGraphEvidenceTool{name: "wiki_read_page", result: &types.ToolResult{
		Success: true, Output: "<wiki_page>guide</wiki_page>",
		Data: map[string]interface{}{"related_graph_evidence": types.References{fixture.chunkRef}, "found_kbs": map[string][]string{"guide": {"kb"}}, "read_evidence": []types.WikiReadEvidence{evidence}},
	}}).Execute(ctx, nil)
	require.NoError(t, err)
	octobusiness.RecordQualityTurn(ctx, nil, false)
	quality := octobusiness.EncodedQualityTurn(ctx)
	var turn octobusiness.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(quality), &turn))
	require.Len(t, turn.Sources, 2)
	require.NotContains(t, quality, fixture.chunkRef.Content)
	check := octobusiness.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, RequireSources: true, QualityJSON: quality}
	verify := func() error { return octobusiness.VerifyIMSourceEvidence(ctx, fixture.db, check) }
	require.NoError(t, verify())
	doc := fixture.db.Model(&types.Knowledge{}).Where("id=?", "doc-chunk")
	require.NoError(t, doc.Update("enable_status", "disabled").Error)
	require.Error(t, verify())
	require.NoError(t, doc.Update("enable_status", "enabled").Error)
	require.NoError(t, verify())
	// When a chunk is cited as well as retrieved, the proof stays unique.
	require.Empty(t, result.ResultSources)
	require.NotContains(t, result.Data, "related_graph_evidence")
	octobusiness.RecordQualityTurn(ctx, types.References{fixture.chunkRef}, false)
	check.QualityJSON = octobusiness.EncodedQualityTurn(ctx)
	require.NoError(t, json.Unmarshal([]byte(check.QualityJSON), &turn))
	require.Len(t, turn.Sources, 2)
	check.References = types.References{fixture.chunkRef}
	require.NoError(t, verify())
	require.NoError(t, fixture.db.Model(&types.Chunk{}).Where("id=?", "chunk-1").Update("content_revision", 3).Error)
	require.NoError(t, verify())
	check.References = nil
	check.QualityJSON = quality
	require.NoError(t, verify(), "trace-only revision refresh")
	chunk := fixture.db.Model(&types.Chunk{}).Where("id=?", "chunk-1")
	require.NoError(t, chunk.Update("content_revision", 2).Error)
	require.NoError(t, verify())
	require.NoError(t, chunk.Update("content", "different bytes at the same revision").Error)
	require.NoError(t, verify())
	require.NoError(t, chunk.Update("content", fixture.chunkRef.Content).Error)
	require.NoError(t, verify())
	require.NoError(t, chunk.Update("index_status", "pending").Error)
	require.NoError(t, verify(), "transient re-index status must not revoke an authorized chunk")
	require.NoError(t, chunk.Update("index_status", "ready").Error)
	require.NoError(t, verify())
	require.NoError(t, fixture.db.Delete(&types.Knowledge{}, "id=?", "doc-chunk").Error)
	require.Error(t, verify())
}

func TestVerifyIMSourceEvidenceWikiRebuildRetainsOriginalDocuments(t *testing.T) {
	f := newSourceEvidenceFixture(t)
	ctx := octobusiness.WithRetrievalTrace(t.Context())
	page := f.db.Model(&types.WikiPage{}).Where("id = ?", "wiki-1")
	refs := types.StringArray{"doc-pdf|source", "doc-chunk|text"}
	require.NoError(t, page.UpdateColumn("source_refs", refs).Error)
	ev := types.WikiReadEvidence{KnowledgeBaseID: "kb", Slug: "guide", Version: f.wiki.Version, ContentDigest: f.wiki.Digest, SourceDocs: types.CanonicalWikiSourceDocs(refs)}
	octobusiness.RecordWikiEvidence(ctx, []types.WikiReadEvidence{ev})
	octobusiness.RecordQualityTurn(ctx, nil, false)
	check := octobusiness.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, QualityJSON: octobusiness.EncodedQualityTurn(ctx), RequireSources: true}
	verify := func() error { return octobusiness.VerifyIMSourceEvidence(ctx, f.db, check) }
	require.NoError(t, verify())
	require.NoError(t, page.UpdateColumns(map[string]any{"content": "refreshed", "version": 4}).Error)
	require.NoError(t, verify())
	legacy := check
	legacy.QualityJSON = sourceQuality(t, f.wiki)
	require.NoError(t, octobusiness.VerifyIMSourceEvidence(ctx, f.db, legacy))
	require.NoError(t, page.UpdateColumns(map[string]any{"source_refs": types.StringArray{"doc-pdf"}, "version": 5}).Error)
	require.NoError(t, verify())
	// Deleting a historical contributor doc does not break a still-published Wiki page;
	// deleting or unpublishing the Wiki page itself denies immediately.
	require.NoError(t, f.db.Delete(&types.Knowledge{}, "id = ?", "doc-chunk").Error)
	require.NoError(t, verify())
	require.NoError(t, f.db.Delete(&types.WikiPage{}, "id = ?", "wiki-1").Error)
	require.ErrorIs(t, verify(), shared.ErrSourceEvidenceDenied)
}

func TestIMSourceEvidenceRetryBoundary(t *testing.T) {
	for _, tc := range []struct {
		err            error
		failures, want int
	}{
		{driver.ErrBadConn, 1, 2},
		{ErrOctoMembershipUnavailable, 2, 3},
		{driver.ErrBadConn, 3, 3},
		{ErrScopeDenied, 1, 1},
		{shared.ErrSourceEvidenceDenied, 1, 1},
		{types.ErrIMSandboxDenied, 1, 1},
		{context.Canceled, 1, 1},
		{context.DeadlineExceeded, 1, 1},
	} {
		calls := 0
		ctx, proof := withIMSourceProof(event.WithCompletionEvidence(t.Context()), func(context.Context, types.References, string) error {
			calls++
			if calls <= tc.failures {
				return fmt.Errorf("wrapped: %w", tc.err)
			}
			return nil
		})
		require.True(t, proof.bind(ctx))
		err := event.CheckCompletionEvidence(ctx)
		if tc.want > tc.failures {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, event.ErrCompletionEvidence)
			require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
		}
		require.Equal(t, tc.want, calls)
	}
}

func TestIMSourceEvidenceDatabaseRecoveryThenRevocation(t *testing.T) {
	f := newSourceEvidenceFixture(t)
	service := wireTestOctoService(&Service{db: f.db})
	ctx, proof := service.withIMSourceEvidenceProof(event.WithCompletionEvidence(t.Context()), &qaRequest{channel: &IMChannel{TenantID: 1, KnowledgeBaseID: "kb"}})
	proof.record(types.References{f.chunkRef}, "")
	require.True(t, proof.bindIfEvidence(ctx))
	var reads atomic.Int32
	require.NoError(t, f.db.Callback().Query().Before("gorm:query").Register("test:interrupt_source_read", func(tx *gorm.DB) {
		if tx.Statement.Table == "chunks" && reads.Add(1) == 1 {
			_ = tx.AddError(fmt.Errorf("simulated database interruption"))
		}
	}))
	require.NoError(t, event.CheckCompletionEvidence(ctx))
	require.Equal(t, int32(2), reads.Load())
	require.NoError(t, f.db.Exec("UPDATE chunks SET is_enabled=false").Error)
	require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
	require.NoError(t, f.db.Exec("UPDATE chunks SET is_enabled=true").Error)
	require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
	require.Equal(t, int32(3), reads.Load())
}

func TestIMSourceEvidenceCancellationDuringRetryIsTerminal(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	calls := 0
	_, proof := withIMSourceProof(ctx, func(context.Context, types.References, string) error {
		calls++
		return ErrOctoMembershipUnavailable
	})
	require.ErrorIs(t, proof.check(ctx), ErrScopeDenied)
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.ErrorIs(t, proof.check(context.WithoutCancel(ctx)), ErrScopeDenied)
	require.Equal(t, 1, calls)
}
