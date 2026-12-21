package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/gorm"
)

func createCleanupSession(t *testing.T, db *gorm.DB, id, kind string) {
	t.Helper()
	require.NoError(t, db.Session(&gorm.Session{SkipHooks: true}).Create(&types.Session{
		ID: id, TenantID: 7, UserID: "u", Kind: kind, CreatedAt: time.Now(), UpdatedAt: time.Now(),
	}).Error)
}

func createCleanupGroup(
	t *testing.T, s *AgentCollaboration, sessionID, id, status string, members []*collaboration.Member,
) collaboration.Scope {
	t.Helper()
	ctx := context.Background()
	scope := collaboration.Scope{TenantID: 7, UserID: "u", SessionID: sessionID, ID: id}
	require.NoError(t, s.Runtime.Store.Ensure(ctx, scope))
	require.NoError(t, s.Runtime.Store.Change(ctx, scope, func(g *collaboration.Group) error {
		g.Members = members
		for _, m := range members {
			g.NextSequence++
			g.Events = append(g.Events, collaboration.Event{
				Sequence: g.NextSequence, From: m.Name, RunID: m.Runs[0].ID, Kind: "succeeded",
				Content: `{"result":{"answer":"` + strings.Repeat("a", 8000) + `"}}`,
			})
		}
		g.Status = status
		return nil
	}))
	return scope
}

func childMember(sessionID string) *collaboration.Member {
	return &collaboration.Member{
		ID: "member-" + sessionID, Name: "child", SessionID: sessionID,
		Runs: []*collaboration.Run{{ID: "run-" + sessionID, State: "succeeded"}},
	}
}

func TestForgetSessionsDeletesChildConversationsAndRecords(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	createCleanupSession(t, s.db, "parent", "")
	createCleanupSession(t, s.db, "child", types.SessionKindAgentDelegated)
	createCleanupSession(t, s.db, "kept-child", types.SessionKindAgentDelegated)
	createCleanupGroup(t, s, "parent", "m1", "completed", []*collaboration.Member{childMember("child")})
	createCleanupGroup(t, s, "other", "m2", "completed", []*collaboration.Member{childMember("kept-child")})

	s.forgetSessions(ctx, 7, "u", []string{"parent"})

	var live []string
	require.NoError(t, s.db.Model(&types.Session{}).Where("kind = ?", types.SessionKindAgentDelegated).
		Pluck("id", &live).Error)
	require.Equal(t, []string{"kept-child"}, live)
	var groups []string
	require.NoError(t, s.db.Model(&collaboration.Record{}).Pluck("id", &groups).Error)
	require.Equal(t, []string{"m2"}, groups)
}

func TestPruneBoundsTerminalCollaborationStorage(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	createCleanupSession(t, s.db, "parent", "")
	createCleanupSession(t, s.db, "deleted", "")
	createCleanupGroup(t, s, "parent", "plain", "completed", nil)
	delegated := createCleanupGroup(t, s, "parent", "delegated", "completed",
		[]*collaboration.Member{childMember("child")})
	createCleanupGroup(t, s, "deleted", "orphan", "cancelled", []*collaboration.Member{childMember("child2")})
	createCleanupGroup(t, s, "parent", "recent", "completed", nil)
	require.NoError(t, s.db.Delete(&types.Session{ID: "deleted"}).Error)
	old := time.Now().Add(-2 * collaborationRetention).UTC()
	require.NoError(t, s.db.Model(&collaboration.Record{}).Where("id <> ?", "recent").
		Update("updated_at", old).Error)

	require.NoError(t, s.prune(ctx))

	var groups []string
	require.NoError(t, s.db.Model(&collaboration.Record{}).Order("id").Pluck("id", &groups).Error)
	require.Equal(t, []string{"delegated", "recent"}, groups,
		"undelegated and deleted-conversation records are removed; recent ones wait")
	g, err := s.Runtime.Store.Read(ctx, delegated)
	require.NoError(t, err)
	require.Equal(t, "succeeded", g.StatusView().Tasks[0].Status, "history cards survive compaction")
	require.Less(t, len(g.Events[0].Content), 1000)
}

func TestPruneTerminalGroupsOlderThanOneDayAcrossEqualTimestampPages(t *testing.T) {
	s, _, _, ctx := collaborationService(t)
	old := time.Now().Add(-72 * time.Hour).UTC()
	rows := make([]collaboration.Record, 0, 507)
	for i := 0; i < 507; i++ {
		id := fmt.Sprintf("plain-%03d", i)
		raw, err := json.Marshal(collaboration.Group{Scope: collaboration.Scope{ID: id, TenantID: 7, SessionID: "session", UserID: "u"}, Status: "completed"})
		require.NoError(t, err)
		rows = append(rows, collaboration.Record{ID: id, TenantID: 7, SessionID: "session", UserID: "u", Status: "completed", Version: 1, UpdatedAt: old, Data: string(raw)})
	}
	require.NoError(t, s.db.CreateInBatches(rows, 50).Error)
	kept := createCleanupGroup(t, s, "session", "kept", "completed", []*collaboration.Member{childMember("child")})
	require.NoError(t, s.db.Model(&collaboration.Record{}).Where("id = ?", kept.ID).Update("updated_at", old).Error)
	pages := 0
	require.NoError(t, s.db.Callback().Query().After("gorm:query").Register("test:metadata", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*[]collaboration.Record); ok && tx.Statement.RowsAffected > 1 {
			pages++
			require.NotContains(t, tx.Statement.SQL.String(), "data")
			require.NotContains(t, tx.Statement.SQL.String(), "*")
		}
	}))
	require.NoError(t, s.prune(ctx))
	require.GreaterOrEqual(t, pages, 5)
	var after []collaboration.Record
	require.NoError(t, s.db.Find(&after).Error)
	require.Len(t, after, 1)
	require.Equal(t, kept.ID, after[0].ID)
	require.True(t, after[0].Compacted)
	require.WithinDuration(t, old, after[0].UpdatedAt, time.Millisecond)
	require.NoError(t, s.prune(ctx))
	var stable collaboration.Record
	require.NoError(t, s.db.First(&stable).Error)
	require.Equal(t, after[0].Version, stable.Version)
}
