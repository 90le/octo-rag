package tools

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type wikiLiveKnowledge struct {
	*readDocKnowledgeService
	calls int
	err   error
}

func (s *wikiLiveKnowledge) GetKnowledgeBatch(ctx context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	return s.readDocKnowledgeService.GetKnowledgeBatch(ctx, tenant, ids)
}

func approveWikiTestSource(t *testing.T, doc *types.Knowledge, reviewedAt time.Time) {
	t.Helper()
	raw, err := json.Marshal(types.KnowledgeLifecycle{
		Revision: 1, State: "approved", Owner: "owner", Product: "sample", Version: "1", SourceRef: "manual",
		SubmittedBy: "author", ReviewedBy: "reviewer", ReviewedAt: reviewedAt, ValidFrom: reviewedAt, ValidUntil: reviewedAt.Add(time.Hour), Fingerprint: types.KnowledgeFingerprint(doc),
	})
	require.NoError(t, err)
	doc.OctoLifecycle = new(string)
	*doc.OctoLifecycle = string(raw)
}

func TestWikiAnswerRechecksSourcesAndRebuild(t *testing.T) {
	now := time.Now().UTC()
	doc := &types.Knowledge{ID: "managed", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled", UpdatedAt: now.Add(-2 * time.Hour)}
	approveWikiTestSource(t, doc, now)
	legacy := &types.Knowledge{ID: "legacy", UpdatedAt: now.Add(time.Minute), TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled"}
	docs := &wikiLiveKnowledge{readDocKnowledgeService: &readDocKnowledgeService{docs: map[string]*types.Knowledge{"legacy": legacy, "managed": doc}}}
	p := &types.WikiPage{TenantID: 7, KnowledgeBaseID: "kb", Slug: "entity/mixed", Title: "old title", Summary: "old summary", Content: "old evidence", UpdatedAt: now.Add(-time.Hour), SourceRefs: types.StringArray{"legacy", "managed|restricted"}}
	scope := WikiScope{KnowledgeBaseID: "kb"}
	check := func(expected bool) {
		t.Helper()
		ok, err := WikiPageInScope(t.Context(), p, scope, docs)
		require.NoError(t, err)
		require.Equal(t, expected, ok)
	}
	check(false)
	p.UpdatedAt = now
	check(true)
	doc.UpdatedAt = now.Add(time.Second)
	approveWikiTestSource(t, doc, now)
	check(false)
	p.UpdatedAt = doc.UpdatedAt
	check(true)
	saved := *doc.OctoLifecycle
	*doc.OctoLifecycle = "malformed"
	check(false)
	*doc.OctoLifecycle = saved
	doc.TenantID++
	check(false)
	doc.TenantID--
	doc.OctoContentRevision++
	check(false)
	doc.OctoContentRevision--
	check(true)
	legacy.KnowledgeBaseID = "other"
	check(false)
	legacy.KnowledgeBaseID = "kb"
	docs.err = errors.New("sensitive data")
	ok, err := WikiPageInScope(t.Context(), p, scope, docs)
	require.False(t, ok)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "sensitive")
}

func TestWikiAnswerSuppressesStaleSearchReadNeighborAndIndex(t *testing.T) {
	ctx := t.Context()
	legacy := &types.Knowledge{ID: "live", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled"}
	revoked := &types.Knowledge{ID: "revoked", TenantID: 7, KnowledgeBaseID: "kb", EnableStatus: "enabled"}
	docs := &wikiLiveKnowledge{readDocKnowledgeService: &readDocKnowledgeService{docs: map[string]*types.Knowledge{"live": legacy, "revoked": revoked}}}
	p := &types.WikiPage{TenantID: 7, KnowledgeBaseID: "kb", Slug: "entity/a", Title: "sensitive title", Summary: "sensitive summary", Content: "sensitive evidence", SourceRefs: types.StringArray{"live", "revoked|sensitive source"}}
	other := &types.WikiPage{TenantID: 7, KnowledgeBaseID: "kb", Slug: "entity/b", Title: "ordinary", Content: "regular evidence", SourceRefs: types.StringArray{"live"}, OutLinks: types.StringArray{p.Slug}}
	wiki := &fakeWikiPageService{
		pages:         map[string]*types.WikiPage{wikiPageKey("kb", p.Slug): p, wikiPageKey("kb", other.Slug): other},
		searchResults: map[string][]*types.WikiPage{"kb": {p, other}},
	}
	scopes := NewWikiScopesFromKBIDs([]string{"kb"})
	reader := NewWikiReadPageTool(wiki, docs, scopes, nil)
	search := NewWikiSearchTool(wiki, docs, scopes, nil)
	read := json.RawMessage(`{"slugs":["entity/a"]}`)
	hit, err := reader.Execute(ctx, read)
	require.NoError(t, err)
	require.Contains(t, hit.Output, "sensitive evidence")
	withdrawn := `{"state":"withdrawn"}`
	revoked.OctoLifecycle = &withdrawn
	hit, err = reader.Execute(ctx, read)
	require.NoError(t, err)
	require.False(t, hit.Success)
	require.NotContains(t, hit.Output, "sensitive")
	docs.calls = 0
	hit, err = search.Execute(ctx, json.RawMessage(`{"query":"evidence"}`))
	require.NoError(t, err)
	require.True(t, hit.Success)
	require.Contains(t, hit.Output, "ordinary")
	require.NotContains(t, hit.Output, "sensitive")
	require.Equal(t, 1, docs.calls)
	fresh := NewWikiReadPageTool(wiki, docs, scopes, nil)
	hit, err = fresh.Execute(ctx, json.RawMessage(`{"slugs":["entity/b"]}`))
	require.NoError(t, err)
	require.Contains(t, hit.Output, "regular evidence")
	require.NotContains(t, hit.Output, "sensitive")
	index := &types.WikiIndexResponse{IntroSource: p, Intro: "sensitive intro", Groups: []types.WikiIndexGroup{{Total: 2, Items: []types.WikiIndexEntry{
		{TenantID: 7, Slug: p.Slug, SourceRefs: p.SourceRefs, Summary: p.Summary},
		{TenantID: 7, Slug: other.Slug, SourceRefs: other.SourceRefs, Title: other.Title},
	}}}}
	docs.calls = 0
	result, err := WikiAnswerIndex(ctx, "kb", docs, index)
	require.NoError(t, err)
	require.Equal(t, 1, docs.calls)
	require.Equal(t, int64(1), result.Groups[0].Total)
	require.Len(t, index.Groups[0].Items, 2)
	raw, err := json.Marshal(result)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "sensitive")
	require.NotContains(t, string(raw), "live")
	require.Contains(t, string(raw), "ordinary")
}

type wikiSQLKnowledge struct {
	*readDocKnowledgeService
	query func(context.Context, uint64, []string) ([]*types.Knowledge, error)
}

func (s wikiSQLKnowledge) GetKnowledgeBatch(ctx context.Context, tenant uint64, ids []string) ([]*types.Knowledge, error) {
	return s.query(ctx, tenant, ids)
}

func TestWikiAnswerDirectoryReadsCurrentSQLSource(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, sqlDB.Close()) })
	require.NoError(t, db.AutoMigrate(&types.WikiPage{}, &types.Knowledge{}))
	doc := &types.Knowledge{ID: "source", TenantID: 1, KnowledgeBaseID: "kb", EnableStatus: "enabled"}
	require.NoError(t, db.Create(doc).Error)
	page := newPublishedPage("page", "kb", "concept/sensitive", "sensitive title", "body")
	page.SourceRefs = types.StringArray{"source|original"}
	require.NoError(t, db.Create(page).Error)
	wiki := repository.NewWikiPageRepository(db)
	docs := wikiSQLKnowledge{query: repository.NewKnowledgeRepository(db).GetKnowledgeBatch}
	items, total, err := wiki.ListByTypeLight(t.Context(), "kb", page.PageType, 10, 0)
	require.NoError(t, err)
	require.Len(t, items, 1)
	require.Equal(t, page.SourceRefs, items[0].SourceRefs)
	index := &types.WikiIndexResponse{Groups: []types.WikiIndexGroup{{Total: total, Items: items}}}
	allowed, err := WikiAnswerIndex(t.Context(), "kb", docs, index)
	require.NoError(t, err)
	require.Len(t, allowed.Groups[0].Items, 1)
	require.NoError(t, db.Exec("UPDATE knowledges SET octo_lifecycle=? WHERE id=?", `{"state":"withdrawn"}`, doc.ID).Error)
	denied, err := WikiAnswerIndex(t.Context(), "kb", docs, index)
	require.NoError(t, err)
	require.Empty(t, denied.Groups[0].Items)
	raw, err := json.Marshal(index)
	require.NoError(t, err)
	require.Contains(t, string(raw), "sensitive title")
	require.NotContains(t, string(raw), "original")
}

func TestWikiAnswerSharedManualSourceFreshness(t *testing.T) {
	stamp := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
	doc := &types.Knowledge{
		ID: "manual", TenantID: 1, KnowledgeBaseID: "kb", Type: types.KnowledgeTypeManual,
		EnableStatus: "enabled", UpdatedAt: stamp.Add(time.Minute),
	}
	require.NoError(t, doc.SetManualMetadata(types.NewManualKnowledgeMetadata("edited", types.ManualKnowledgeStatusPublish, 2)))
	require.NoError(t, doc.SetContentUpdatedAt(stamp))
	docs := &wikiLiveKnowledge{readDocKnowledgeService: &readDocKnowledgeService{docs: map[string]*types.Knowledge{doc.ID: doc}}}
	refs := types.StringArray{doc.ID}
	stale := &types.WikiPage{TenantID: doc.TenantID, KnowledgeBaseID: "kb", UpdatedAt: stamp.Add(-time.Second), SourceRefs: refs}
	rebuilt := &types.WikiPage{TenantID: doc.TenantID, KnowledgeBaseID: "kb", UpdatedAt: stamp, SourceRefs: refs}
	current, err := currentWikiPages(t.Context(), "kb", docs, []*types.WikiPage{stale, rebuilt})
	require.NoError(t, err)
	require.False(t, current[stale])
	require.True(t, current[rebuilt])
	require.Equal(t, 1, docs.calls)

	view := &types.WikiIndexResponse{Groups: []types.WikiIndexGroup{{Total: 2, Items: []types.WikiIndexEntry{
		{TenantID: doc.TenantID, Slug: "old", SourceRefs: refs, UpdatedAt: stale.UpdatedAt},
		{TenantID: doc.TenantID, Slug: "rebuilt", SourceRefs: refs, UpdatedAt: rebuilt.UpdatedAt},
	}}}}
	index, err := WikiAnswerIndex(t.Context(), "kb", docs, view)
	require.NoError(t, err)
	require.Equal(t, 2, docs.calls)
	require.Len(t, index.Groups[0].Items, 1)
	require.Equal(t, "rebuilt", index.Groups[0].Items[0].Slug)
}
