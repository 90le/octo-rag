package octo

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Pause scheduling (not the parent engine) so the native parent persists its
// own safe wait. A separate SQLite snapshot at that instant models an abrupt
// process exit without running the first process's shutdown hooks against it.
func TestOctoTeamRecoveryRestart(t *testing.T) {
	t.Parallel()
	tc := teamScenario{mode: "required", members: []string{"analyst_1", "analyst_2"}, deferScheduling: true}
	source := newTeamBot(t, tc)
	source.input("101", "user", "请介绍这份材料。", true)
	var original collaboration.Group
	source.await("durable team checkpoint", func() bool {
		var record collaboration.Record
		if source.adapter.db.First(&record).Error != nil {
			return false
		}
		group, err := collaboration.NewStore(source.adapter.db).Read(t.Context(), collaboration.Scope{
			ID: record.ID, TenantID: record.TenantID, UserID: record.UserID, SessionID: record.SessionID,
		})
		if err != nil || group.ParentWait == nil {
			return false
		}
		original = *group
		return true
	})
	require.Len(t, original.Members, 2)
	require.NotEmpty(t, original.OriginDigest)
	require.NotEmpty(t, original.ParentWait.Snapshot)
	nativeID := "octo:bot:101"
	input := recoveryInput(t, inboxRow(t, source.adapter, nativeID))
	require.Equal(t, original.Scope.ID, input.Extra[teamRecoveryKey])
	require.NotEmpty(t, input.Extra[turnAssistantKey], "runQA must bind the persisted assistant before delivery")
	require.NotEmpty(t, input.Extra[turnSessionKey])
	for _, kind := range []string{"rebind", "live_parent", "revoked", "different_origin"} {
		t.Run(kind, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "restart.db")
			require.NoError(t, source.adapter.db.Exec("VACUUM INTO ?", path).Error)
			db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
			require.NoError(t, err)
			sqlDB, err := db.DB()
			require.NoError(t, err)
			t.Cleanup(func() {
				// The inbox can reach its terminal state before the lease
				// goroutine releases the last WAL connection. Close blocks
				// new acquisitions but existing queries can still be in use.
				require.NoError(t, sqlDB.Close())
				require.Eventually(t, func() bool { return sqlDB.Stats().OpenConnections == 0 }, 5*time.Second, 10*time.Millisecond)
			})
			// Expire the scheduler lease separately from the native heartbeat.
			store := collaboration.NewStore(db)
			require.NoError(t, store.Change(t.Context(), original.Scope, func(g *collaboration.Group) error {
				if kind == "live_parent" {
					g.ParentLease = time.Now().Add(time.Minute)
				} else {
					g.ParentLease = time.Now().Add(-time.Minute)
				}
				if kind == "different_origin" {
					g.OriginDigest = "bad"
				}
				return nil
			}))
			if kind == "revoked" {
				require.NoError(t, db.Model(&im.ChannelSession{}).Where("session_id = ?", original.Scope.SessionID).Update("status", "ended").Error)
			}
			next := newTeamBot(t, teamScenario{mode: tc.mode, members: tc.members, restored: db})
			close(next.model.releaseChildren)
			close(next.model.releaseParent)
			expireTeamHeartbeat(t, next.adapter, nativeID)
			next.adapter.expireTeamClaims(next.ctx)
			if kind == "live_parent" {
				row := inboxRow(t, next.adapter, nativeID)
				require.Equal(t, "processing", row.State)
				require.Empty(t, recoveryInput(t, row).Extra[teamEpochKey])
				return
			}
			next.await("adoption or safe refusal", func() bool {
				state := next.inputState("101")
				return state == "delivered" || state == "failed"
			})
			now := next.group()
			if kind != "rebind" {
				require.Equal(t, "failed", next.inputState("101"))
				require.Equal(t, original.LocalOwner, now.LocalOwner)
				require.Empty(t, next.platform.snapshot())
				next.model.mu.Lock()
				defer next.model.mu.Unlock()
				require.Empty(t, next.model.started)
				return
			}
			require.Equal(t, "delivered", next.inputState("101"))
			require.NotEqual(t, original.LocalOwner, now.LocalOwner)
			require.Equal(t, "completed", now.Status)
			require.False(t, now.Rebinding)
			require.Nil(t, now.ParentWait)
			require.Len(t, now.Members, 2)
			for i, m := range now.Members {
				require.Equal(t, original.Members[i].ID, m.ID)
				require.NotEqual(t, original.Members[i].ConfigJSON, m.ConfigJSON)
				require.Len(t, m.Runs, 1)
				require.Equal(t, 1, m.Runs[0].Attempt)
			}
			next.adapter.recoverInbox(next.ctx, next.handle)
			next.adapter.expireTeamClaims(next.ctx)
			var replies int
			for _, f := range next.platform.snapshot() {
				if f.Payload.Type == 1 {
					replies++
					require.Equal(t, "101", f.Payload.Reply.ID)
					require.Contains(t, f.Payload.Content, teamAnswer(tc.members))
				}
			}
			require.Equal(t, 1, replies)
			var messages []types.Message
			require.NoError(t, db.Where("session_id = ?", original.Scope.SessionID).Find(&messages).Error)
			require.Len(t, messages, 2)
			for _, msg := range messages {
				if msg.Role == "assistant" {
					require.Equal(t, original.Scope.ID, msg.ID)
					require.True(t, msg.IsCompleted)
				}
			}
		})
	}
}
