package service

import (
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// The same SQLite documents back raw index hydration, Wiki reads, cached
// references and the scheduler. External services, model responses and the
// task queue are synthetic. Replay the same hits and directory after each change.
type syncEvidenceSessions struct {
	*automationSessions
	live *sessionService
}

func (s *syncEvidenceSessions) CurrentStreamReferences(ctx context.Context, refs types.References) (types.References, bool) {
	return s.live.CurrentStreamReferences(ctx, refs)
}

func TestDataSourceWikiRevocationFlow(t *testing.T) {
	f := newDocumentWriteFixture(t)
	tasks := newAutomationFixture(t)
	ctx := tasks.ctx
	require.NoError(t, f.db.AutoMigrate(&types.WikiFolder{}, &types.WikiPage{}, &types.WikiPageRevision{}))
	seedWikiTestKnowledgeBase(t, f.db, "kb", automationTenant)
	f.kbs.values["kb"].IndexingStrategy.WikiEnabled = true
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Updates(map[string]any{
		"type": "file", "enable_status": "enabled", "parse_status": types.ParseStatusCompleted,
		"channel": "local_folder", "metadata": `{"datasource_id":"feed","external_id":"source-entry"}`,
	}).Error)
	require.NoError(t, f.db.Model(&types.Chunk{}).Where("id = ?", "chunk").Update("is_enabled", true).Error)
	require.NoError(t, f.db.Create(&types.Knowledge{ID: "survivor", TenantID: automationTenant, KnowledgeBaseID: "kb", Title: "surviving", Type: "file", ParseStatus: types.ParseStatusCompleted, EnableStatus: "enabled"}).Error)
	require.NoError(t, f.db.Create(&types.Chunk{ID: "current", TenantID: automationTenant, KnowledgeBaseID: "kb", KnowledgeID: "survivor", IsEnabled: true, IndexStatus: "ready", Content: "current", ChunkType: types.ChunkTypeText}).Error)
	f.svc.wikiRepo = repository.NewWikiPageRepository(f.db)
	f.svc.wikiService = NewWikiPageService(f.svc.wikiRepo, nil, nil, nil, nil, nil)
	pending := &moveWikiPendingRepo{}
	f.svc.taskPendingRepo = pending
	f.svc.task = &wikiGuardTaskQueue{}
	_, indexErr := f.svc.wikiService.CreatePage(ctx, &types.WikiPage{
		TenantID: automationTenant, KnowledgeBaseID: "kb", Slug: "index", Title: "Index",
		PageType: types.WikiPageTypeIndex, Status: types.WikiPageStatusPublished, Content: "Directory",
	})
	require.NoError(t, indexErr)
	for slug, refs := range map[string]types.StringArray{
		"entity/one": {"doc"}, "entity/mixed": {"doc", "survivor"}, "entity/current": {"survivor"},
	} {
		_, err := f.svc.wikiService.CreatePage(ctx, &types.WikiPage{TenantID: automationTenant, KnowledgeBaseID: "kb", Slug: slug, Title: slug, Content: "body " + slug, PageType: types.WikiPageTypeEntity, Status: types.WikiPageStatusPublished, SourceRefs: refs})
		require.NoError(t, err)
	}
	index := func() *types.WikiIndexResponse {
		page, err := f.svc.wikiService.GetIndexView(ctx, "kb", []string{types.WikiPageTypeEntity}, 20, "")
		require.NoError(t, err)
		return page
	}
	cached := index()
	kb := &knowledgeBaseService{kgRepo: f.repo, chunkRepo: f.chunkRepo}
	hits := []*types.IndexWithScore{{KnowledgeID: "doc", ChunkID: "chunk", Score: 1}, {KnowledgeID: "survivor", ChunkID: "current", Score: .7}}
	live := &sessionService{knowledgeService: f.svc, chunkService: f.chunks}
	refs := types.References{&types.SearchResult{ID: "chunk", KnowledgeID: "doc", KnowledgeBaseID: "kb", Content: "original"}}
	check := func(available bool) {
		t.Helper()
		result, err := kb.processSearchResults(ctx, hits, 1, true)
		require.NoError(t, err)
		require.Len(t, result, 1)
		_, allowed := live.CurrentStreamReferences(ctx, refs)
		require.Equal(t, available, allowed)
		for _, view := range []*types.WikiIndexResponse{cached, index()} {
			answer, err := tools.WikiAnswerIndex(ctx, "kb", f.svc, view)
			require.NoError(t, err)
			require.Len(t, answer.Groups, 1)
			if available {
				require.Equal(t, "doc", result[0].KnowledgeID)
				require.Len(t, answer.Groups[0].Items, 3)
			} else {
				require.Equal(t, "survivor", result[0].KnowledgeID)
				require.Len(t, answer.Groups[0].Items, 1)
				require.Equal(t, "entity/current", answer.Groups[0].Items[0].Slug)
			}
		}
	}
	check(true)
	// Carrying an old result must consult the original message's evidence
	// with the owner's current permissions, not trust automation_runs.answer.
	tasks.svc.sessions = &syncEvidenceSessions{automationSessions: tasks.sessions, live: live}
	tasks.sessions.run = func(ctx context.Context, _ *types.QARequest, bus *event.EventBus) error {
		return complete(ctx, bus, event.AgentCompleteData{FinalAnswer: "source excerpt", KnowledgeRefs: []any{refs[0]}})
	}
	task := tasks.create(t, types.AutomationPatch{CarryLastResult: ptr(true), NotifyOnSuccess: ptr(true)})
	run, err := tasks.svc.RunNow(ctx, task.ID)
	require.NoError(t, err)
	done := tasks.settleRun(t, run.ID)
	require.Equal(t, types.AutomationRunSucceeded, done.Status)
	answer, err := tasks.messages.GetMessage(ctx, done.SessionID, done.AssistantMessageID)
	require.NoError(t, err)
	require.Equal(t, refs, answer.KnowledgeReferences)
	next := &types.AutomationRun{ID: "next", ScheduledAt: tasks.now.Add(time.Minute)}
	require.Contains(t, tasks.svc.runQuery(ctx, task, next), "source excerpt")
	set := func(status string) {
		require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("enable_status", status).Error)
	}
	set("disabled")
	check(false)
	require.NotContains(t, tasks.svc.runQuery(ctx, task, next), "source excerpt")
	notices := NewNotificationService(tasks.db)
	page, err := notices.List(ctx, 20, false, "")
	require.NoError(t, err)
	require.Len(t, page.Items, 1)
	require.Equal(t, task.OwnerUserID, page.Items[0].UserID)
	require.NotContains(t, page.Items[0].Body, "source excerpt")
	require.Contains(t, page.Items[0].Link, done.ID)
	for _, caller := range []types.Caller{{TenantID: automationTenant, UserID: "other"}, {TenantID: automationTenant + 1, UserID: "u"}} {
		other, err := notices.List(types.WithCaller(ctx, caller), 20, false, "")
		require.NoError(t, err)
		require.Empty(t, other.Items)
	}
	set("enabled")
	check(true)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("parse_status", types.ParseStatusDeleting).Error)
	check(false)
	require.NoError(t, f.db.Model(&types.Knowledge{}).Where("id = ?", "doc").Update("parse_status", types.ParseStatusCompleted).Error)
	ds := &types.DataSource{ID: "feed", TenantID: automationTenant, KnowledgeBaseID: "kb", SyncDeletions: false}
	syncer := &DataSourceService{knowledgeService: f.svc}
	item := &types.FetchedItem{ExternalID: "source-entry", IsDeleted: true}
	result := &types.SyncResult{}
	_, err = syncer.applyFetchedItem(f.ctx, ds, item, nil, result)
	require.NoError(t, err)
	check(true)
	ds.SyncDeletions = true
	_, err = syncer.applyFetchedItem(f.ctx, ds, item, nil, result)
	require.NoError(t, err)
	require.EqualValues(t, 1, result.Deleted)
	check(false)
	require.NotContains(t, tasks.svc.runQuery(ctx, task, next), "source excerpt")
	require.Len(t, pending.ops, 1)
	require.Equal(t, WikiOpRetract, pending.ops[0].Op)
	mixed, err := f.svc.wikiService.GetPageBySlug(ctx, "kb", "entity/mixed")
	require.NoError(t, err)
	require.Equal(t, types.WikiPageStatusDraft, mixed.Status)
	require.Equal(t, types.StringArray{"survivor"}, mixed.SourceRefs)
	require.Empty(t, f.files.deleted)
}

func TestDataSourceWikiNotificationAuthority(t *testing.T) {
	f := newAutomationFixture(t)
	a := f.create(t, types.AutomationPatch{NotifyOnSuccess: ptr(true)})
	run := &types.AutomationRun{ID: "done", TenantID: a.TenantID + 1, AutomationID: a.ID, Status: types.AutomationRunSucceeded, Answer: "ignored"}
	f.svc.settle(f.ctx, run)
	require.Empty(t, f.reload(t, a.ID).LastRunStatus, "a different tenant cannot settle this task")
	run.TenantID = a.TenantID
	f.members.active = false
	f.svc.settle(f.ctx, run)
	f.members.active = true
	f.users.active = false
	f.svc.settle(f.ctx, run)
	var count int64
	require.NoError(t, f.db.Model(&types.Notification{}).Count(&count).Error)
	require.Zero(t, count)
}
