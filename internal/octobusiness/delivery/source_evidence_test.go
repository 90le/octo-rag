package delivery

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func evidenceDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	pool, err := db.DB()
	require.NoError(t, err)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { require.NoError(t, pool.Close()) })
	require.NoError(t, db.AutoMigrate(&types.Knowledge{}, &types.Chunk{}, &types.WikiPage{}))
	doc := types.Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1, EnableStatus: "enabled", FileName: "guide.md", FilePath: "manual-markdown", Type: types.KnowledgeTypeManual}
	require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("guide", types.ManualKnowledgeStatusPublish, 1)))
	require.NoError(t, db.Create(&doc).Error)
	return db
}

func evidenceJSON(t *testing.T, sources ...shared.QualitySource) string {
	t.Helper()
	raw, err := json.Marshal(shared.QualityTurn{Status: "answered", Sources: sources})
	require.NoError(t, err)
	return string(raw)
}

func TestVerifyIMSourceEvidenceOverflow(t *testing.T) {
	db := evidenceDB(t)
	ctx := shared.WithRetrievalTrace(t.Context())
	trace, ok := shared.RetrievalTraceFromContext(ctx)
	require.True(t, ok)
	var refs types.References
	for i := range shared.QualityTurnMaxSources + 1 {
		id := fmt.Sprintf("block-%d", i)
		refs = append(refs, &types.SearchResult{ID: id, KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: "earlier"})
		require.NoError(t, db.Create(&types.Chunk{ID: id, KnowledgeBaseID: "kb", KnowledgeID: "doc", TenantID: 1, Content: "current", ContentRevision: 2, IsEnabled: true, ChunkType: types.ChunkTypeText}).Error)
	}
	shared.RecordQualityTurn(ctx, refs, false)
	check := shared.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, QualityJSON: shared.EncodedQualityTurn(ctx), RequireSources: true}
	var turn shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(check.QualityJSON), &turn))
	require.False(t, turn.Truncated)
	require.NotEmpty(t, turn.Sources)
	require.Less(t, len(turn.Sources), len(refs))
	check.References = refs
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))
	check.References = nil
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))
	trace.AddGraphWitnesses(refs)
	shared.RecordQualityTurn(ctx, nil, false)
	mandatory := check
	mandatory.QualityJSON = shared.EncodedQualityTurn(ctx)
	var lost shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(mandatory.QualityJSON), &lost))
	require.True(t, lost.Truncated)
	require.NotEmpty(t, lost.Sources)
	// Audit JSON compaction (Truncated=true) must not destroy a completed turn
	// when every retained source and reference is still authorized and live.
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, mandatory))
	revokedMandatory := mandatory
	revokedMandatory.AllowedKnowledgeBases = map[string]bool{}
	require.ErrorIs(t, VerifyIMSourceEvidence(ctx, db, revokedMandatory), shared.ErrSourceEvidenceDenied)
	require.NoError(t, db.Model(&types.Chunk{}).Where("id = ?", turn.Sources[0].ChunkID).UpdateColumn("is_enabled", false).Error)
	require.ErrorIs(t, VerifyIMSourceEvidence(ctx, db, check), shared.ErrSourceEvidenceDenied)
}

func TestVerifyIMSourceEvidenceLiveCitations(t *testing.T) {
	db := evidenceDB(t)
	ctx := t.Context()
	chunk := types.Chunk{ID: "block", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: "updated", ContentRevision: 2, IsEnabled: true, IndexStatus: "ready", ChunkType: types.ChunkTypeText}
	require.NoError(t, db.Create(&chunk).Error)
	page := types.WikiPage{ID: "wiki", TenantID: 1, KnowledgeBaseID: "kb", Slug: "guide", PageType: "concept", Version: 2, Status: types.WikiPageStatusPublished, Content: "updated", SourceRefs: types.StringArray{"doc|source"}}
	require.NoError(t, db.Create(&page).Error)
	ref := &types.SearchResult{ID: "block", KnowledgeBaseID: "kb", KnowledgeID: "doc", Content: "earlier", ContentRevision: 1}
	check := shared.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, RequireSources: true}
	verify := func(refs types.References, quality string, allowed bool) {
		t.Helper()
		check.References, check.QualityJSON = refs, quality
		err := VerifyIMSourceEvidence(ctx, db, check)
		if allowed {
			require.NoError(t, err)
		} else {
			require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
		}
	}
	chunks := func(ok bool) {
		t.Helper()
		verify(types.References{{ID: "combined", KnowledgeBaseID: "kb", KnowledgeID: "doc", ContentRewritten: true, CitationSources: types.References{ref}}}, "", ok)
		verify(nil, evidenceJSON(t, shared.ChunkQualitySource(ref)), ok)
	}
	wiki := func(ok bool) {
		t.Helper()
		verify(nil, evidenceJSON(t, shared.QualitySource{Library: "kb", WikiSlug: "guide", SourceDocs: types.CanonicalWikiSourceDocs(page.SourceRefs), Version: 1, Digest: types.WikiContentDigest("earlier")}), ok)
	}
	chunks(true)
	wiki(true)
	check.AllowedKnowledgeBases["kb"] = false
	chunks(false)
	wiki(false)
	check.AllowedKnowledgeBases["kb"] = true
	for _, tc := range []struct {
		model          any
		column         string
		value, restore any
		verify         func(bool)
	}{
		{&chunk, "is_enabled", false, true, chunks},
		{&chunk, "content", "", "updated", chunks},
		{&page, "status", types.WikiPageStatusDraft, types.WikiPageStatusPublished, wiki},
		{&page, "deleted_at", gorm.Expr("CURRENT_TIMESTAMP"), nil, wiki},
	} {
		require.NoError(t, db.Model(tc.model).UpdateColumn(tc.column, tc.value).Error)
		tc.verify(false)
		require.NoError(t, db.Unscoped().Model(tc.model).UpdateColumn(tc.column, tc.restore).Error)
		tc.verify(true)
	}
	// Transient re-index status must not abort a completed answer while the
	// parent document remains enabled and published.
	require.NoError(t, db.Model(&chunk).UpdateColumn("index_status", "pending").Error)
	chunks(true)
	require.NoError(t, db.Model(&chunk).UpdateColumn("index_status", "ready").Error)
	require.NoError(t, db.Model(&chunk).UpdateColumns(map[string]any{"is_enabled": false, "deleted_at": gorm.Expr("CURRENT_TIMESTAMP")}).Error)
	require.NoError(t, db.Exec("UPDATE knowledges SET active_parse_generation=1").Error)
	chunks(true)
	check.AllowedKnowledgeBases["kb"] = false
	chunks(false)
	check.AllowedKnowledgeBases["kb"] = true
	draft, err := types.NewManualKnowledgeMetadata("guide", types.ManualKnowledgeStatusDraft, 2).ToJSON()
	require.NoError(t, err)
	for _, change := range []map[string]any{{"enable_status": "disabled"}, {"deleted_at": gorm.Expr("CURRENT_TIMESTAMP")}, {"metadata": draft}} {
		parent := db
		tx := parent.Begin()
		require.NoError(t, tx.Error)
		require.NoError(t, tx.Model(&types.Knowledge{}).Where("id = ?", "doc").UpdateColumns(change).Error)
		db = tx
		chunks(false)
		// Published Wiki page stays valid even if a historical source_ref doc changes;
		// unpublishing/deleting the Wiki page itself or revoking the KB blocks it.
		wiki(true)
		require.NoError(t, tx.Rollback().Error)
		db = parent
	}
}

func TestVerifyIMSourceEvidenceLiveOriginal(t *testing.T) {
	db := evidenceDB(t)
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases(id TEXT,tenant_id INTEGER,type TEXT,is_temporary BOOLEAN,deleted_at DATETIME); INSERT INTO knowledge_bases VALUES ('kb',1,'document',FALSE,NULL)").Error)
	require.NoError(t, db.Exec("UPDATE knowledges SET file_path=''").Error)
	var doc types.Knowledge
	require.NoError(t, db.Take(&doc).Error)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("guide")))
	check := func(hash string) error {
		return VerifyIMSourceEvidence(t.Context(), db, shared.SourceEvidenceCheck{
			TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, OpenOriginals: types.IMOriginalsLiveMode, RequireSources: true,
			References: types.References{{
				ID: types.DocumentResultSourceID(doc.ID), KnowledgeID: doc.ID, KnowledgeBaseID: "kb",
				ResultDocumentVersion: types.KnowledgeDistributionFingerprint(&doc), ResultDocumentDigest: hash, ResultDocumentPages: "1",
			}},
		})
	}
	require.NoError(t, check(digest))
	require.ErrorIs(t, check(strings.Repeat("0", 64)), shared.ErrSourceEvidenceDenied)
	updated, err := types.NewManualKnowledgeMetadata("new guide", types.ManualKnowledgeStatusPublish, 2).ToJSON()
	require.NoError(t, err)
	require.NoError(t, db.Exec("UPDATE knowledges SET octo_content_revision=2,metadata=?", updated).Error)
	require.NoError(t, check(digest))
	require.NoError(t, db.Exec(`UPDATE knowledges SET metadata='{"status":"draft","content":"guide","version":1}'`).Error)
	require.ErrorIs(t, check(digest), shared.ErrSourceEvidenceDenied)
	require.NoError(t, db.Exec("UPDATE knowledges SET metadata=?,deleted_at=CURRENT_TIMESTAMP", doc.Metadata).Error)
	require.ErrorIs(t, check(digest), shared.ErrSourceEvidenceDenied)
}

func TestVerifyIMSourceEvidenceOriginalRequiresExactProof(t *testing.T) {
	db := evidenceDB(t)
	var doc types.Knowledge
	require.NoError(t, db.Where("id = ?", "doc").Take(&doc).Error)
	version := types.KnowledgeDistributionFingerprint(&doc)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte("guide")))
	raw, err := json.Marshal([]any{version, 1, digest})
	require.NoError(t, err)
	revision := fmt.Sprintf("%x", sha256.Sum256(raw))
	require.NoError(t, db.Exec("CREATE TABLE octo_open_knowledge_files (tenant_id INTEGER,policy_revision TEXT,knowledge_base_id TEXT,knowledge_id TEXT,name TEXT,sha256 TEXT,revision TEXT,resource_id TEXT)").Error)
	require.NoError(t, db.Exec("INSERT INTO octo_open_knowledge_files VALUES (1,'policy','kb','doc',?,?,?,?)", doc.FileName, digest, revision, doc.FilePath).Error)
	for _, tc := range []struct {
		version, digest, policy string
		allowed                 bool
	}{
		{version, digest, "policy", true}, {version, strings.Repeat("0", 64), "policy", false}, {strings.Repeat("0", 64), digest, "policy", false}, {version, digest, "", false},
	} {
		check := shared.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, OpenOriginals: tc.policy, RequireSources: true}
		check.References = types.References{{ID: types.DocumentResultSourceID(doc.ID), KnowledgeID: doc.ID, KnowledgeBaseID: "kb", ResultDocumentVersion: tc.version, ResultDocumentDigest: tc.digest, ResultDocumentPages: "1"}}
		for i := range 2 {
			if i == 1 {
				check.References = nil
				check.QualityJSON = evidenceJSON(t, shared.QualitySource{Library: "kb", DocumentID: doc.ID, DocumentVersion: tc.version, DocumentDigest: tc.digest, DocumentPages: "1"})
			}
			err := VerifyIMSourceEvidence(t.Context(), db, check)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
			}
		}
	}
}

func TestVerifyIMSourceEvidenceAllowsSummaryChunksWithoutOpenOriginals(t *testing.T) {
	db := evidenceDB(t)
	ctx := t.Context()
	summary := types.Chunk{
		ID: "summary-1", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "table summary", ContentRevision: 1, IsEnabled: true, IndexStatus: "ready",
		ChunkType: types.ChunkTypeSummary,
	}
	require.NoError(t, db.Create(&summary).Error)
	ref := &types.SearchResult{
		ID: "summary-1", KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "table summary", ContentRevision: 1, ChunkType: string(types.ChunkTypeSummary),
	}
	check := shared.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true},
		References: types.References{ref}, RequireSources: true,
	}
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))
	// Under open-originals text projection, non-text/FAQ chunks stay rejected.
	check.OpenOriginals = "policy"
	require.ErrorIs(t, VerifyIMSourceEvidence(ctx, db, check), shared.ErrSourceEvidenceDenied)
}

// TestVerifyIMSourceEvidenceIncompleteAudit covers the default optional-source call.
func TestVerifyIMSourceEvidenceIncompleteAudit(t *testing.T) {
	db := evidenceDB(t)
	check := shared.SourceEvidenceCheck{TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}}
	for _, raw := range []string{
		`{"status":"failed"}`, "{", "null",
		strings.Repeat(" ", shared.QualityTurnMaxBytes) + "{}",
		evidenceJSON(t, make([]shared.QualitySource, shared.QualityTurnMaxSources+1)...),
	} {
		check.QualityJSON = raw
		require.ErrorIs(t, VerifyIMSourceEvidence(t.Context(), db, check), shared.ErrSourceEvidenceDenied)
	}
	check.QualityJSON = `{"truncated":true}`
	require.NoError(t, VerifyIMSourceEvidence(t.Context(), db, check))
	check.RequireSources = true
	require.ErrorIs(t, VerifyIMSourceEvidence(t.Context(), db, check), shared.ErrSourceEvidenceDenied)
	check.RequireSources = false
	check.QualityJSON = `{"status":"answered"}`
	require.NoError(t, VerifyIMSourceEvidence(t.Context(), db, check))
	check.RequireSources = true
	require.ErrorIs(t, VerifyIMSourceEvidence(t.Context(), db, check), shared.ErrSourceEvidenceDenied)
}

// TestVerifyIMSourceEvidenceGeneration distinguishes manual removals from a
// generation switch in both answer references and independent audit witnesses.
func TestVerifyIMSourceEvidenceGeneration(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		active, generation                     int64
		enabled, deleted, purged, faq, allowed bool
	}{
		{name: "current", active: 1, generation: 1, enabled: true, allowed: true},
		{name: "live old generation", active: 1, enabled: true, allowed: true},
		{name: "manual deletion", active: 1, generation: 1, enabled: true, deleted: true},
		{name: "disabled then deleted", active: 1, generation: 1, deleted: true},
		{name: "before first reparse", deleted: true},
		{name: "still enabled", active: 1, enabled: true, deleted: true},
		{name: "FAQ deletion", deleted: true, faq: true},
		{name: "FAQ never retires", active: 1, deleted: true, faq: true},
		{name: "missing without reparse", purged: true},
		{name: "missing FAQ", active: 1, purged: true, faq: true},
		{name: "retired", active: 2, generation: 1, deleted: true, allowed: true},
		{name: "purged", active: 2, purged: true, allowed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := evidenceDB(t)
			kind, chunkType := "file", types.ChunkTypeText
			if tc.faq {
				kind, chunkType = types.KnowledgeTypeFAQ, types.ChunkTypeFAQ
			}
			require.NoError(t, db.Exec("UPDATE knowledges SET type=?, active_parse_generation=?", kind, tc.active).Error)
			ref := &types.SearchResult{ID: "block", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "text", ChunkType: string(chunkType)}
			if !tc.purged {
				c := types.Chunk{ID: ref.ID, TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", ChunkType: chunkType, Content: ref.Content, IsEnabled: true, ParseGeneration: tc.generation}
				require.NoError(t, db.Create(&c).Error)
				if !tc.enabled {
					require.NoError(t, db.Model(&c).UpdateColumn("is_enabled", false).Error)
				}
				if tc.deleted {
					require.NoError(t, db.Delete(&c).Error)
				}
			}
			verify := func(refs types.References, raw string, want bool) {
				t.Helper()
				err := VerifyIMSourceEvidence(t.Context(), db, shared.SourceEvidenceCheck{
					TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, OpenOriginals: types.IMOriginalsLiveMode,
					References: refs, QualityJSON: raw,
				})
				if want {
					require.NoError(t, err)
				} else {
					require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
				}
			}
			raw := evidenceJSON(t, shared.ChunkQualitySource(ref))
			verify(types.References{ref}, "", tc.allowed)
			verify(nil, raw, tc.allowed && !tc.purged)
			verify(types.References{ref}, raw, tc.allowed)
			if tc.purged && tc.allowed {
				ref.ChunkType = string(types.ChunkTypeSummary)
				// Live mode allows summary chunks; pinned policy mode still restricts to text/FAQ.
				verify(types.References{ref}, "", true)
				err := VerifyIMSourceEvidence(t.Context(), db, shared.SourceEvidenceCheck{
					TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true}, OpenOriginals: "policy",
					References: types.References{ref},
				})
				require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
			}
		})
	}
}

type evidenceFileReader struct {
	data  map[string][]byte
	calls atomic.Int32
}

func (r *evidenceFileReader) GetKnowledgeFile(_ context.Context, id string) (io.ReadCloser, string, error) {
	r.calls.Add(1)
	b, ok := r.data[id]
	if !ok {
		return nil, "", io.EOF
	}
	return io.NopCloser(bytes.NewReader(b)), id, nil
}

func TestVerifyIMSourceEvidenceBackfillsEmptyResourceContentHash(t *testing.T) {
	db := evidenceDB(t)
	require.NoError(t, db.AutoMigrate(&types.StoredResource{}, &types.ResourceBinding{}))
	require.NoError(t, db.Exec("CREATE TABLE knowledge_bases(id TEXT,tenant_id INTEGER,type TEXT,is_temporary BOOLEAN,deleted_at DATETIME); INSERT INTO knowledge_bases VALUES ('kb',1,'document',FALSE,NULL)").Error)

	payload := []byte("uploaded enterprise contract pdf bytes")
	md5Sum := md5.Sum(payload)
	md5Hex := hex.EncodeToString(md5Sum[:])
	shaSum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(shaSum[:])

	fileDoc := types.Knowledge{
		ID: "file-doc", KnowledgeBaseID: "kb", TenantID: 1,
		Type: "file", ParseStatus: "completed", EnableStatus: "enabled",
		FileName: "contract.pdf", FilePath: "resource://AbCdEfGhIjKlMnOpQrStUv", FileHash: md5Hex,
	}
	require.NoError(t, db.Create(&fileDoc).Error)
	require.NoError(t, db.Where("id = ?", fileDoc.ID).Take(&fileDoc).Error)
	require.NoError(t, db.Create(&types.StoredResource{
		ID: "res-1", Handle: "AbCdEfGhIjKlMnOpQrStUv", TenantID: 1, Kind: "file",
		PhysicalPath: "local://1/file-doc/contract.pdf", LocationHash: "loc-1",
		ContentHash: "", Size: int64(len(payload)),
		State: types.ResourceStateActive, Lifecycle: types.ResourceLifecyclePersistent,
	}).Error)
	require.NoError(t, db.Create(&types.ResourceBinding{
		TenantID: 1, ResourceID: "res-1", OwnerID: "file-doc",
		OwnerType: types.ResourceOwnerKnowledge, Relation: types.ResourceRelationSourceFile,
	}).Error)

	reader := &evidenceFileReader{data: map[string][]byte{"file-doc": payload}}
	check := shared.SourceEvidenceCheck{
		TenantID:              1,
		AllowedKnowledgeBases: map[string]bool{"kb": true},
		OpenOriginals:         types.IMOriginalsLiveMode,
		OpenFileSource:        reader,
		RequireSources:        true,
		References: types.References{{
			ID:                    types.DocumentResultSourceID(fileDoc.ID),
			KnowledgeID:           fileDoc.ID,
			KnowledgeBaseID:       "kb",
			ResultDocumentVersion: types.KnowledgeDistributionFingerprint(&fileDoc),
			ResultDocumentDigest:  wantSHA,
			ResultDocumentPages:   "1,2",
		}},
	}

	// First read_document verification heals empty resources.content_hash and succeeds.
	require.NoError(t, VerifyIMSourceEvidence(t.Context(), db, check))
	require.Equal(t, int32(1), reader.calls.Load())

	var res types.StoredResource
	require.NoError(t, db.Where("id = ?", "res-1").Take(&res).Error)
	require.Equal(t, wantSHA, res.ContentHash)

	// Second verification reads directly from backfilled DB without re-reading storage.
	require.NoError(t, VerifyIMSourceEvidence(t.Context(), db, check))
	require.Equal(t, int32(1), reader.calls.Load())

	// Wrong digest or unauthorized KB still fails closed.
	badDigest := check
	badDigest.References = types.References{{
		ID:                    types.DocumentResultSourceID(fileDoc.ID),
		KnowledgeID:           fileDoc.ID,
		KnowledgeBaseID:       "kb",
		ResultDocumentVersion: types.KnowledgeDistributionFingerprint(&fileDoc),
		ResultDocumentDigest:  strings.Repeat("f", 64),
		ResultDocumentPages:   "1,2",
	}}
	require.ErrorIs(t, VerifyIMSourceEvidence(t.Context(), db, badDigest), shared.ErrSourceEvidenceDenied)

	revokedKB := check
	revokedKB.AllowedKnowledgeBases = map[string]bool{}
	require.ErrorIs(t, VerifyIMSourceEvidence(t.Context(), db, revokedKB), shared.ErrSourceEvidenceDenied)
}

func TestVerifyIMSourceEvidenceDeepWikiCompactionAndDanglingSourceRef(t *testing.T) {
	db := evidenceDB(t)
	ctx := shared.WithRetrievalTrace(t.Context())
	trace, ok := shared.RetrievalTraceFromContext(ctx)
	require.True(t, ok)

	// Simulate a deep multi-round research turn that touches 220 published Wiki
	// pages, each carrying a large 20-UUID SourceDocs list and one dangling
	// historical source_ref (matching the live production entity/weibo case).
	bigDocs := make([]string, 20)
	for i := range bigDocs {
		bigDocs[i] = fmt.Sprintf("11111111-2222-3333-4444-%012d", i)
	}
	docsJSON, err := json.Marshal(bigDocs)
	require.NoError(t, err)
	for i := range 220 {
		slug := fmt.Sprintf("entity/platform-%03d", i)
		page := types.WikiPage{
			ID: fmt.Sprintf("wiki-%03d", i), TenantID: 1, KnowledgeBaseID: "kb",
			Slug: slug, PageType: "entity", Version: 2, Status: types.WikiPageStatusPublished,
			Content: "published content", SourceRefs: types.StringArray{"missing-deleted-doc-id"},
		}
		require.NoError(t, db.Create(&page).Error)
		trace.AddWikiRead(shared.QualitySource{
			Library: "kb", WikiSlug: slug, Version: 2,
			Digest: types.WikiContentDigest("published content"), SourceDocs: string(docsJSON),
		})
	}
	shared.RecordQualityTurn(ctx, nil, false)
	encoded := shared.EncodedQualityTurn(ctx)
	require.LessOrEqual(t, len(encoded), shared.QualityTurnMaxBytes)
	var compacted shared.QualityTurn
	require.NoError(t, json.Unmarshal([]byte(encoded), &compacted))
	// Stripping SourceDocs first lets all 220 Wiki pages fit without truncating.
	require.False(t, compacted.Truncated)
	require.Len(t, compacted.Sources, 220)

	check := shared.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true},
		OpenOriginals: types.IMOriginalsLiveMode, QualityJSON: encoded, RequireSources: true,
	}
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))

	// Even if a turn touches >512 pages and sets Truncated=true, verification
	// still passes when all retained pages are published and authorized.
	compacted.Truncated = true
	truncatedRaw, err := json.Marshal(compacted)
	require.NoError(t, err)
	check.QualityJSON = string(truncatedRaw)
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))

	// Unpublishing one retained Wiki page still strictly denies.
	require.NoError(t, db.Model(&types.WikiPage{}).Where("id = ?", "wiki-000").Update("status", types.WikiPageStatusDraft).Error)
	err = VerifyIMSourceEvidence(ctx, db, check)
	require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
	require.Contains(t, err.Error(), "reason=wiki_not_published")
}

func TestVerifyIMSourceEvidenceAllowsRichChunksWithoutCitationSourcesInLiveMode(t *testing.T) {
	db := evidenceDB(t)
	ctx := t.Context()
	summary := types.Chunk{
		ID: "chunk-rich", TenantID: 1, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "table summary", ContentRevision: 1, IsEnabled: true, IndexStatus: "pending",
		ChunkType: types.ChunkTypeSummary,
	}
	require.NoError(t, db.Create(&summary).Error)
	ref := &types.SearchResult{
		ID: "chunk-rich", KnowledgeBaseID: "kb", KnowledgeID: "doc",
		Content: "table summary", ContentRevision: 1, ChunkType: string(types.ChunkTypeSummary),
		MatchedImages: []types.MatchedImage{{URL: "https://example.com/chart.png"}},
		SubChunkID:    []string{"sub-1"},
	}
	check := shared.SourceEvidenceCheck{
		TenantID: 1, AllowedKnowledgeBases: map[string]bool{"kb": true},
		OpenOriginals: types.IMOriginalsLiveMode, References: types.References{ref}, RequireSources: true,
	}
	require.NoError(t, VerifyIMSourceEvidence(ctx, db, check))

	// Revoking the KB or deleting the parent doc still strictly blocks.
	revoked := check
	revoked.AllowedKnowledgeBases = map[string]bool{}
	err := VerifyIMSourceEvidence(ctx, db, revoked)
	require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
	require.Contains(t, err.Error(), "reason=kb_not_allowed")

	require.NoError(t, db.Delete(&types.Knowledge{}, "id = ?", "doc").Error)
	err = VerifyIMSourceEvidence(ctx, db, check)
	require.ErrorIs(t, err, shared.ErrSourceEvidenceDenied)
	require.Contains(t, err.Error(), "reason=doc_not_found")
}
