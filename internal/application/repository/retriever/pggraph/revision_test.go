package pggraph

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/types"
)

func testRevision(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "doc")
	ctx := t.Context()
	g := pair("doc", "Alpha", "Beta", "old-edge")
	write(t, r, "doc", g)
	old, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, old.Graph.Relation, 1)
	require.Equal(t, []string{"from-doc"}, old.Graph.Node[0].Attributes)
	// Simulate a completed edit and successful re-index under the same ID.
	require.NoError(t, db.Exec("UPDATE chunks SET content_revision=1,index_status='ready' WHERE id='cdoc'").Error)
	chunk := &types.Chunk{ID: "cdoc", KnowledgeBaseID: "kb", KnowledgeID: "doc"}
	current, err := r.AddGraphForChunk(ctx, chunk, g)
	require.NoError(t, err)
	require.False(t, current)
	hidden, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Empty(t, hidden.Graph.Node)
	require.Empty(t, hidden.Graph.Relation)
	walk, err := r.SearchNode(ctx, kbScope, []string{"Alpha"})
	require.NoError(t, err)
	require.Empty(t, walk.Node)
	require.Empty(t, walk.Relation)
	// Two refreshed endpoints do not prove the old edge.
	chunk.ContentRevision = 1
	g.Node[0].Attributes = []string{"current"}
	current, err = r.AddGraphForChunk(ctx, chunk, &types.GraphData{Node: g.Node})
	require.NoError(t, err)
	require.True(t, current)
	fresh, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, fresh.Graph.Node, 1)
	require.Equal(t, []string{"current"}, fresh.Graph.Node[0].Attributes)
	require.Empty(t, fresh.Graph.Relation)
	g.Relation[0].Type = "new-edge"
	write(t, r, "doc", g)
	walk, err = r.SearchNode(ctx, kbScope, []string{"Alpha"})
	require.NoError(t, err)
	require.Len(t, walk.Relation, 1)
	require.Equal(t, "new-edge", walk.Relation[0].Type)
	var revisions []int
	require.NoError(t, db.Table("graph_entity_mentions").Pluck("chunk_content_revision", &revisions).Error)
	require.Equal(t, []int{1, 1}, revisions)
}

func testLegacyRevision(t *testing.T, db *gorm.DB) {
	r := New(db)
	ctx := t.Context()
	document(t, db, "a")
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES('second','a')").Error)
	ns := types.NameSpace{KnowledgeBase: "kb", Knowledge: "a"}
	g := pair("a", "Alpha", "Beta", "legacy")
	for _, n := range g.Node {
		n.Chunks = []string{"ca", "second"}
	}
	g.Node = append(g.Node, &types.GraphNode{Name: "OnlyA", Chunks: []string{"ca"}})
	require.NoError(t, r.ImportLegacyGraph(ctx, ns, g))
	before, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, before.Graph.Relation, 1)
	require.Equal(t, []string{"from-a"}, before.Graph.Node[0].Attributes)
	require.NoError(t, db.Exec("UPDATE chunks SET content_revision=2 WHERE id='ca'").Error)
	for i := range 2 {
		if i == 1 {
			// A backfill performed after an edit must never bless old facts.
			require.NoError(t, r.ImportLegacyGraph(ctx, ns, g))
		}
		got, err := r.SearchGraph(ctx, kbScope, "Alpha")
		require.NoError(t, err)
		require.Len(t, got.Graph.Node, 1)
		require.Equal(t, []string{"second"}, got.Graph.Node[0].Chunks)
		require.Empty(t, got.Graph.Node[0].Attributes)
		require.Empty(t, got.Graph.Relation)
		single, err := r.SearchGraph(ctx, kbScope, "OnlyA")
		require.NoError(t, err)
		require.Empty(t, single.Graph.Node)
	}
	fresh := pair("a", "Alpha", "Beta", "current")
	fresh.Node[0].Attributes = []string{"new-attr"}
	write(t, r, "a", fresh)
	got, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, got.Graph.Relation, 1)
	require.Equal(t, "current", got.Graph.Relation[0].Type)
	require.Equal(t, []string{"new-attr"}, got.Graph.Node[0].Attributes)
}

func testMentionSpelling(t *testing.T, db *gorm.DB) {
	r := New(db)
	ctx := t.Context()
	document(t, db, "hidden")
	document(t, db, "public")
	write(t, r, "hidden", pair("hidden", "iPhone", "Secret", "private"))
	require.NoError(t, db.Exec("UPDATE knowledges SET enable_status='disabled' WHERE id='hidden'").Error)
	require.NoError(t, db.Exec("INSERT INTO chunks(id,knowledge_id) VALUES('second','public')").Error)
	g := pair("public", " IPHONE ", "Device", "visible")
	g.Node[0].Chunks = append(g.Node[0].Chunks, "second")
	require.NoError(t, r.ImportLegacyGraph(ctx, types.NameSpace{KnowledgeBase: "kb", Knowledge: "public"}, g))
	for _, name := range []string{"iPhone", "IPHONE"} {
		got, err := r.SearchGraph(ctx, kbScope, name)
		require.NoError(t, err)
		walk, err := r.SearchNode(ctx, kbScope, []string{name})
		require.NoError(t, err)
		if name == "iPhone" {
			require.Empty(t, got.Graph.Node)
			require.Empty(t, walk.Node)
		} else {
			require.Len(t, got.Graph.Node, 2)
			require.Equal(t, "IPHONE", got.Graph.Node[0].Name)
			require.Equal(t, []string{"from-public"}, got.Graph.Node[0].Attributes)
			require.Len(t, walk.Relation, 1)
			require.Equal(t, "IPHONE", walk.Relation[0].Node1)
		}
		for _, req := range []types.GraphSearchRequest{
			{Mode: "focus", KnowledgeID: "public", Query: name},
			{Mode: "detail", KnowledgeID: "public", Query: name, RelatedName: "Device"},
			{Mode: "frontier", Anchors: []types.GraphAnchor{{KnowledgeID: "public", Name: name}}},
		} {
			res, err := r.BrowseGraph(ctx, kbScope, req)
			require.NoError(t, err)
			if name == "iPhone" {
				require.Empty(t, res.Graph.Node)
			} else {
				require.Len(t, res.Graph.Relation, 1)
				require.Equal(t, "IPHONE", res.Graph.Node[0].Name)
			}
		}
	}
	// Multiple visible spellings in one document still project a single node.
	write(t, r, "public", &types.GraphData{Node: []*types.GraphNode{{Name: "Iphone", Chunks: []string{"second"}}}})
	match, err := r.SearchGraph(ctx, kbScope, "Iphone")
	require.NoError(t, err)
	require.Len(t, match.Graph.Node, 2)
	require.Len(t, match.Graph.Node[0].Chunks, 2)
}

func testAliases(t *testing.T, db *gorm.DB) {
	r := New(db)
	document(t, db, "a")
	ctx := t.Context()
	ns := types.NameSpace{KnowledgeBase: "kb", Knowledge: "a"}
	graph := func(name string, attrs ...string) *types.GraphData {
		return &types.GraphData{Node: []*types.GraphNode{{Name: name, Chunks: []string{"ca"}, Attributes: attrs}}}
	}
	require.NoError(t, r.AddGraph(ctx, ns, []*types.GraphData{
		graph(" Alpha ", "a1", "a1"), graph("alpha"), graph("ALPHA", "a1", "a2"), graph("alpha"),
	}))
	counts(t, db, 1, 1, 0, 0)
	match, err := r.SearchGraph(ctx, kbScope, "Alpha")
	require.NoError(t, err)
	require.Len(t, match.Graph.Node, 1)
	require.Equal(t, []string{"a1", "a2"}, match.Graph.Node[0].Attributes)
	write(t, r, "a", graph("alpha", "updated"))
	match, err = r.SearchGraph(ctx, kbScope, "alpha")
	require.NoError(t, err)
	require.Len(t, match.Graph.Node, 1)
	require.Equal(t, []string{"updated"}, match.Graph.Node[0].Attributes)
}

func testPublicationProjection(t *testing.T, db *gorm.DB) {
	r := New(db)
	ctx := t.Context()
	s := scope{postgres: db.Name() == "postgres"}
	body := strings.Repeat("manual-body-", 16000)
	for _, id := range []string{"live", "draft", "untouched", "other", "lifecycle", "connector", "broken"} {
		document(t, db, id)
		if id != "untouched" {
			write(t, r, id, pair(id, "Alpha", "Beta", "link"))
		}
		status := "publish"
		if id == "draft" {
			status = "draft"
		}
		meta, err := json.Marshal(map[string]string{"status": status, "content": body})
		require.NoError(t, err)
		require.NoError(t, db.Exec("UPDATE knowledges SET type='manual',metadata=? WHERE id=?", string(meta), id).Error)
	}
	require.NoError(t, db.Exec(`UPDATE knowledges SET type='file', channel='github',metadata='{"sync_target_external_id":"pending"}' WHERE id='connector'`).Error)
	// jsonb rejects malformed JSON at insertion. Check corrupt objects on both
	// dialects and syntactically invalid JSON on SQLite.
	require.NoError(t, db.Exec(`UPDATE knowledges SET metadata='{"status":"publish","content":[]}' WHERE id='broken'`).Error)
	now := time.Now().UTC().Truncate(time.Second)
	doc := &types.Knowledge{ID: "lifecycle", KnowledgeBaseID: "kb", TenantID: 1, UpdatedAt: now, OctoContentRevision: 3, FileHash: "hash"}
	approval := types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Product: "demo", Owner: "owner", SourceRef: "ref", Version: "v1",
		SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: now.Add(-time.Hour), ValidFrom: now.Add(-time.Hour), ValidUntil: now.Add(time.Hour),
		Fingerprint: types.KnowledgeFingerprint(doc),
	}
	raw, err := json.Marshal(approval)
	require.NoError(t, err)
	require.NoError(t, db.Exec(`UPDATE knowledges SET type='file',file_hash=?,updated_at=?,octo_content_revision=?,octo_lifecycle=? WHERE id=?`,
		doc.FileHash, now, doc.OctoContentRevision, string(raw), doc.ID).Error)
	project := func(ns types.NameSpace, ids []string) []string {
		t.Helper()
		source, args, err := s.visibleSource(ns, ids, types.GraphSearchScope{})
		require.NoError(t, err)
		var rows []struct {
			ID       string
			Metadata *string
		}
		require.NoError(t, s.publicationQuery(db, source, args).Scan(&rows).Error)
		var result []string
		for _, row := range rows {
			result = append(result, row.ID)
			if row.ID == "lifecycle" {
				require.Nil(t, row.Metadata)
			}
			if row.Metadata != nil {
				require.Less(t, len(*row.Metadata), 100)
				require.NotContains(t, *row.Metadata, "content")
			}
		}
		return result
	}
	require.ElementsMatch(t, []string{"live", "draft", "other", "connector", "broken", "lifecycle"}, project(kbScope, nil))
	require.Equal(t, []string{"live"}, project(types.NameSpace{KnowledgeBase: "kb", Knowledge: "live"}, nil))
	require.ElementsMatch(t, []string{"live", "other"}, project(kbScope, []string{"live", "other"}))
	// Inspect the actual publication query from each browse entry point.
	// Filtering only the later seed query would give identical graph results.
	var checks [][]any
	require.NoError(t, db.Callback().Row().Before("gorm:row").Register("test:publication_scope", func(tx *gorm.DB) {
		if strings.HasPrefix(tx.Statement.SQL.String(), "SELECT k.id,k.tenant_id,") {
			checks = append(checks, append([]any(nil), tx.Statement.Vars...))
		}
	}))
	for _, tc := range []struct {
		req  types.GraphSearchRequest
		args []any
	}{
		{types.GraphSearchRequest{Query: "Alpha", SourceDocument: "live"}, []any{"kb", "live"}},
		{types.GraphSearchRequest{Mode: "focus", KnowledgeID: "other", Query: "Alpha"}, []any{"kb", "other"}},
		{types.GraphSearchRequest{Mode: "detail", KnowledgeID: "live", Query: "Alpha"}, []any{"kb", "live"}},
		{types.GraphSearchRequest{Mode: "frontier", Anchors: []types.GraphAnchor{{Name: "Alpha", KnowledgeID: "live"}, {Name: "Beta", KnowledgeID: "other"}}}, []any{"kb", "live", "other"}},
	} {
		checks = nil
		_, err := r.BrowseGraph(ctx, kbScope, tc.req)
		require.NoError(t, err)
		require.Equal(t, [][]any{tc.args}, checks)
	}
	check := func() {
		got, err := r.SearchGraph(ctx, kbScope, "Alpha")
		require.NoError(t, err)
		var docs []string
		for _, n := range got.Graph.Node {
			if n.Name == "Alpha" {
				docs = append(docs, n.KnowledgeID)
			}
		}
		require.ElementsMatch(t, []string{"live", "other", "lifecycle"}, docs)
	}
	check()
	if !s.postgres {
		require.NoError(t, db.Exec(`UPDATE knowledges SET metadata='{"status":"publish"' WHERE id='broken'`).Error)
		check()
	}
	require.NoError(t, db.Exec("UPDATE knowledges SET file_hash='different' WHERE id='lifecycle'").Error)
	got, err := r.BrowseGraph(ctx, kbScope, types.GraphSearchRequest{Mode: "focus", KnowledgeID: "lifecycle", Query: "Alpha"})
	require.NoError(t, err)
	require.Empty(t, got.Graph.Node)
}
