package types

import (
	"testing"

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
