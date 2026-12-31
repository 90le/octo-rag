package octo

import (
	"path/filepath"
	"strings"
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

func snapshotTeamTaskDB(t *testing.T, source *gorm.DB) *gorm.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "task-recovery.db")
	require.NoError(t, source.Exec("VACUUM INTO ?", path).Error)
	db, err := gorm.Open(sqlite.Open(path+"?_busy_timeout=5000&_journal_mode=WAL&_txlock=immediate"),
		&gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, sqlDB.Close())
		require.Eventually(t, func() bool { return sqlDB.Stats().OpenConnections == 0 }, 5*time.Second, 10*time.Millisecond)
	})
	return db
}

func prepareTeamTaskRecoverySource(t *testing.T) (*teamBot, teamScenario, im.OctoTaskRef, collaboration.Group) {
	t.Helper()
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
	var task im.OctoTaskRef
	require.Eventually(t, func() bool {
		return source.adapter.db.Where("source_message_id = ?", "octo:bot:101").First(&task).Error == nil
	}, 5*time.Second, 10*time.Millisecond)
	return source, tc, task, original
}

func appendRecoveryControls(t *testing.T, db *gorm.DB, task im.OctoTaskRef, state string) {
	t.Helper()
	now := time.Now().UTC()
	control := im.OctoTaskControl{
		TenantID: task.TenantID, ChannelID: task.ChannelID, BotID: task.BotID,
		RequestMessageID: "octo:bot:recovery-supplement", TaskID: task.TaskID,
		Platform: task.Platform, AgentID: task.AgentID, SessionID: task.SessionID,
		ChannelSessionID: task.ChannelSessionID, AccountID: task.AccountID, ScopeID: task.ScopeID,
		ActorUserID: task.OwnerUserID, ActorDigest: task.OwnerDigest,
		IdentityGeneration: task.IdentityGeneration, ChatType: task.ChatType, ChatID: task.ChatID,
		GroupID: task.GroupID, SubareaID: task.SubareaID, SourceKind: "explicit",
		Action: "supplement", Content: "补充恢复口径", RequestDigest: strings.Repeat("a", 64),
		State: "accepted", Outcome: "accepted", Sequence: 1, ResultVersion: 1,
		ReceivedAt: now, AcceptedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	require.NoError(t, db.Create(&control).Error)
	require.NoError(t, db.Model(&im.OctoTaskRef{}).
		Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
			task.TenantID, task.ChannelID, task.BotID, task.TaskID).
		Updates(map[string]any{
			"state": state, "stage": "executing", "control_version": 1, "applied_control_version": 0,
			"lease_owner": "dead-instance", "lease_token": 2, "lease_expires_at": now.Add(-time.Minute),
			"execution_started_at": now.Add(-time.Minute),
			"updated_at":           now.Add(-time.Minute),
		}).Error)
}

func TestOctoTeamRecoveryTaskControlRealAdapter(t *testing.T) {
	t.Parallel()
	t.Run("pending supplement is applied by real resume and delivery callback", func(t *testing.T) {
		t.Parallel()
		source, tc, task, original := prepareTeamTaskRecoverySource(t)
		db := snapshotTeamTaskDB(t, source.adapter.db)
		appendRecoveryControls(t, db, task, "running")
		require.NoError(t, collaboration.NewStore(db).Change(t.Context(), original.Scope, func(g *collaboration.Group) error {
			g.ParentLease = time.Now().UTC().Add(-time.Minute)
			return nil
		}))

		next := newTeamBot(t, teamScenario{mode: tc.mode, members: tc.members, restored: db})
		close(next.model.releaseChildren)
		close(next.model.releaseParent)
		expireTeamHeartbeat(t, next.adapter, "octo:bot:101")
		next.adapter.expireTeamClaims(next.ctx)
		next.await("real recovery delivery", func() bool {
			state := next.inputState("101")
			return state == "delivered" || state == "failed"
		})
		require.Equal(t, "delivered", next.inputState("101"))
		next.await("supplement control applied", func() bool {
			var control im.OctoTaskControl
			if err := db.Where("request_message_id = ?", "octo:bot:recovery-supplement").First(&control).Error; err != nil {
				return false
			}
			return (control.State == "applied" || control.State == "released") &&
				control.Outcome == "applied" && control.AppliedAt != nil
		})
		next.await("task completed after real delivery", func() bool {
			var ref im.OctoTaskRef
			if err := db.Where("task_id = ? AND task_id <> ''", task.TaskID).First(&ref).Error; err != nil {
				return false
			}
			return ref.State == "completed" && ref.IsolationReleasedAt != nil
		})
		var applied im.OctoTaskControl
		require.NoError(t, db.Where("request_message_id = ?", "octo:bot:recovery-supplement").First(&applied).Error)
		require.NotNil(t, applied.AppliedAt)
		appliedAt := *applied.AppliedAt
		replies := func() int {
			n := 0
			for _, frame := range next.platform.snapshot() {
				if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "101" {
					n++
				}
			}
			return n
		}
		require.Equal(t, 1, replies(), "the resumed task must deliver exactly once through the real Octo adapter")
		// A repeated inbox/team recovery scan must not replay the applied
		// control, rerun the model, or send a duplicate platform reply.
		next.adapter.recoverInbox(next.ctx, next.handle)
		next.adapter.expireTeamClaims(next.ctx)
		time.Sleep(100 * time.Millisecond)
		require.Equal(t, 1, replies())
		var controlCount int64
		require.NoError(t, db.Model(&im.OctoTaskControl{}).
			Where("request_message_id = ?", "octo:bot:recovery-supplement").Count(&controlCount).Error)
		require.EqualValues(t, 1, controlCount)
		var after im.OctoTaskControl
		require.NoError(t, db.Where("request_message_id = ?", "octo:bot:recovery-supplement").First(&after).Error)
		require.NotNil(t, after.AppliedAt)
		require.Equal(t, appliedAt, *after.AppliedAt)
		var messages []types.Message
		require.NoError(t, db.Where("session_id = ?", original.Scope.SessionID).Find(&messages).Error)
		require.Len(t, messages, 2)
		assistants := 0
		for _, message := range messages {
			if message.Role == "assistant" {
				assistants++
				require.True(t, message.IsCompleted)
			}
		}
		require.Equal(t, 1, assistants)
	})

	t.Run("durable stop prevents real recovery delivery and claims no isolation", func(t *testing.T) {
		t.Parallel()
		source, tc, task, original := prepareTeamTaskRecoverySource(t)
		db := snapshotTeamTaskDB(t, source.adapter.db)
		stopAt := time.Now().UTC().Add(-time.Minute)
		require.NoError(t, collaboration.NewStore(db).Change(t.Context(), original.Scope, func(g *collaboration.Group) error {
			g.ParentLease = stopAt
			return nil
		}))
		require.NoError(t, db.Model(&im.OctoTaskRef{}).
			Where("tenant_id = ? AND channel_id = ? AND bot_id = ? AND task_id = ?",
				task.TenantID, task.ChannelID, task.BotID, task.TaskID).
			Updates(map[string]any{
				"state": "stopping", "stage": "stopping", "stop_requested_at": stopAt,
				"lease_owner": "dead-instance", "lease_token": 2, "lease_expires_at": stopAt,
				"execution_started_at": stopAt,
				"updated_at":           stopAt,
			}).Error)

		next := newTeamBot(t, teamScenario{mode: tc.mode, members: tc.members, restored: db})
		close(next.model.releaseChildren)
		close(next.model.releaseParent)
		expireTeamHeartbeat(t, next.adapter, "octo:bot:101")
		next.adapter.expireTeamClaims(next.ctx)
		next.await("stopped inbox outcome", func() bool {
			state := next.inputState("101")
			return state == "delivered" || state == "failed" || state == "finished"
		})
		next.adapter.recoverInbox(next.ctx, next.handle)
		next.adapter.expireTeamClaims(next.ctx)
		time.Sleep(100 * time.Millisecond)
		var replies int
		for _, frame := range next.platform.snapshot() {
			if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "101" {
				replies++
			}
		}
		require.Zero(t, replies, "a durable stop must not deliver from the recovery path")
		var ref im.OctoTaskRef
		require.NoError(t, db.Where("task_id = ?", task.TaskID).First(&ref).Error)
		require.Equal(t, "stopping", ref.State)
		require.NotNil(t, ref.StopRequestedAt)
		require.Nil(t, ref.QuiescentAt, "no worker acknowledgement was received")
		require.Nil(t, ref.IsolationReleasedAt, "no isolation confirmation was received")
		require.Equal(t, "isolation_unconfirmed", ref.BlockedReason)
	})

	t.Run("recovery lease loss preserves its first failure cause", func(t *testing.T) {
		t.Parallel()
		source, tc, task, original := prepareTeamTaskRecoverySource(t)
		db := snapshotTeamTaskDB(t, source.adapter.db)
		appendRecoveryControls(t, db, task, "running")
		require.NoError(t, collaboration.NewStore(db).Change(t.Context(), original.Scope, func(g *collaboration.Group) error {
			g.ParentLease = time.Now().UTC().Add(-time.Minute)
			return nil
		}))

		next := newTeamBot(t, teamScenario{mode: tc.mode, members: tc.members, restored: db})
		expireTeamHeartbeat(t, next.adapter, "octo:bot:101")
		next.adapter.expireTeamClaims(next.ctx)
		next.await("recovered worker enters model", func() bool {
			next.model.mu.Lock()
			defer next.model.mu.Unlock()
			return next.model.active > 0
		})
		require.Eventually(t, func() bool {
			var ref im.OctoTaskRef
			return db.Where("task_id = ? AND task_id <> ''", task.TaskID).First(&ref).Error == nil &&
				ref.LeaseToken > 2 && ref.LeaseOwner != "dead-instance"
		}, 5*time.Second, 10*time.Millisecond)
		past := time.Now().UTC().Add(-time.Minute)
		require.NoError(t, db.Model(&im.OctoTaskRef{}).
			Where("task_id = ? AND task_id <> ''", task.TaskID).
			Updates(map[string]any{"lease_expires_at": past, "updated_at": past}).Error)

		next.await("lease loss settles recovery", func() bool {
			state := next.inputState("101")
			return state == "failed" || state == "finished" || state == "delivered"
		})
		var ref im.OctoTaskRef
		require.NoError(t, db.Where("task_id = ? AND task_id <> ''", task.TaskID).First(&ref).Error)
		require.Contains(t, []string{"failed", "interrupted"}, ref.State)
		require.Equal(t, "lease_lost", ref.BlockedReason,
			"the recovery finish path must retain the execution state's first cause")
		require.Nil(t, ref.IsolationReleasedAt, "no worker isolation confirmation was received")
		var replies int
		for _, frame := range next.platform.snapshot() {
			if frame.Payload.Type == 1 && frame.Payload.Reply.ID == "101" {
				replies++
			}
		}
		require.Zero(t, replies)
	})
}
