package types

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestCurrentReferenceChunkSeparatesLivenessFromExactMatch(t *testing.T) {
	k := &Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1, EnableStatus: "enabled"}
	c := &Chunk{ID: "block", KnowledgeID: k.ID, KnowledgeBaseID: "kb", TenantID: 1, IsEnabled: true, Content: "current", ContentRevision: 2, ChunkType: ChunkTypeText}
	r := &SearchResult{ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: "kb", Content: "earlier", ContentRevision: 1}
	require.True(t, IsCurrentReferenceChunk(k, c, r))
	require.True(t, IsCurrentCitedChunk(k, c, r))
	require.True(t, IsCurrentIMTextChunk(k, c, r))
	require.False(t, MatchesReferenceChunk(k, c, r))
	require.False(t, MatchesIMTextReference(k, c, r))
	r.Content, r.ContentRevision = c.Content, c.ContentRevision
	require.True(t, IsCurrentCitedChunk(k, c, r))
	require.True(t, MatchesReferenceChunk(k, c, r))
	require.True(t, MatchesIMTextReference(k, c, r))
	// Empty metadata-only reference and tampered same-revision subset must fail closed.
	empty := *r
	empty.Content, empty.ContentRevision = "", 0
	require.False(t, IsCurrentCitedChunk(k, c, &empty))
	require.False(t, IsCurrentIMTextChunk(k, c, &empty))
	tampered := *r
	tampered.Content = "curren"
	require.False(t, IsCurrentCitedChunk(k, c, &tampered))
	require.False(t, IsCurrentIMTextChunk(k, c, &tampered))
	// Future/rolled-back revision fails closed.
	future := *r
	future.ContentRevision = c.ContentRevision + 1
	require.False(t, IsCurrentCitedChunk(k, c, &future))
	require.False(t, IsCurrentIMTextChunk(k, c, &future))
	c.Content = "<image_ocr>only</image_ocr>"
	require.False(t, IsCurrentIMTextChunk(k, c, r))
	c.Content = r.Content
	r.ChunkType = string(ChunkTypeFAQ)
	require.False(t, IsCurrentIMTextChunk(k, c, r))
	r.ChunkType = ""
	r.KnowledgeBaseID = ""
	require.True(t, IsCurrentReferenceChunk(k, c, r))
	r.SubChunkID = []string{"other"}
	require.False(t, IsCurrentReferenceChunk(k, c, r))
	r.SubChunkID = nil
	k.EnableStatus = "disabled"
	require.False(t, IsCurrentReferenceChunk(k, c, r))
	require.False(t, IsCurrentIMTextChunk(k, c, r))
}

func TestWikiSourceDocsCanonicalIDs(t *testing.T) {
	raw := CanonicalWikiSourceDocs([]string{" b | title | suffix", "a", "b", " ", ""})
	require.Equal(t, "[\"a\",\"b\"]", raw)
	ids, ok := ParseWikiSourceDocs(raw)
	require.True(t, ok)
	require.Equal(t, []string{"a", "b"}, ids)
	require.Empty(t, CanonicalWikiSourceDocs(nil))
	for _, bad := range []string{"null", "[]", "[\"\"]", "[\"a|title\"]", "[\"b\",\"a\"]", "[\"a\",\"a\"]", "malformed"} {
		_, ok = ParseWikiSourceDocs(bad)
		require.False(t, ok, bad)
	}
}

func TestCurrentReferenceChunkGeneration(t *testing.T) {
	k := &Knowledge{ID: "doc", KnowledgeBaseID: "kb", TenantID: 1, EnableStatus: "enabled"}
	c := &Chunk{ID: "id", KnowledgeID: k.ID, KnowledgeBaseID: "kb", TenantID: 1, IsEnabled: true, Content: "same", ChunkType: ChunkTypeText}
	r := &SearchResult{ID: c.ID, KnowledgeID: k.ID, KnowledgeBaseID: "kb", Content: c.Content}
	for _, tc := range []struct {
		active, chunk int64
		want          bool
	}{{0, 0, true}, {2, 3, false}, {2, 1, false}, {2, 2, true}} {
		k.ActiveParseGeneration, c.ParseGeneration = tc.active, tc.chunk
		require.Equal(t, tc.want, IsCurrentReferenceChunk(k, c, r))
		require.Equal(t, tc.want, IsCurrentCitedChunk(k, c, r))
		require.Equal(t, tc.want, MatchesReferenceChunk(k, c, r))
		require.Equal(t, tc.want, IsCurrentIMTextChunk(k, c, r))
	}
}

func TestCancelledReparseRetainsOnlyPublishedReferences(t *testing.T) {
	now := time.Now()
	for _, gen := range []int64{0, 1} {
		k := &Knowledge{ID: "doc", TenantID: 1, KnowledgeBaseID: "kb", EnableStatus: "enabled", ParseStatus: ParseStatusCancelled, ActiveParseGeneration: gen}
		c := &Chunk{ID: "c", TenantID: 1, KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "live", ChunkType: ChunkTypeText, IsEnabled: true, ParseGeneration: gen}
		r := &SearchResult{ID: "c", KnowledgeID: "doc", Content: "live"}
		require.False(t, IsCurrentCitedChunk(k, c, r))
		k.StorageSize = 128
		require.True(t, IsCurrentCitedChunk(k, c, r), "completed cloned doc with storage_size>0 stays visible after cancelled reparse")
		k.StorageSize = 0
		k.ProcessedAt = &now
		require.True(t, IsCurrentCitedChunk(k, c, r))
		c.ParseGeneration++
		require.False(t, IsCurrentCitedChunk(k, c, r))
		k.EnableStatus = "disabled"
		require.False(t, IsCurrentReferenceDocument(k))
		k.EnableStatus = "enabled"
		k.Type = KnowledgeTypeManual
		require.NoError(t, k.SetManualMetadata(NewManualKnowledgeMetadata("draft", ManualKnowledgeStatusDraft, 1)))
		require.False(t, IsCurrentReferenceDocument(k))
	}
}
