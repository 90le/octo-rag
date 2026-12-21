package im

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/migrations"
	"github.com/golang-migrate/migrate/v4"
	sqlitemigrate "github.com/golang-migrate/migrate/v4/database/sqlite3"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type resolutionSessionService struct {
	interfaces.SessionService
	db          *gorm.DB
	afterCreate func()
}

func (s *resolutionSessionService) CreateSession(ctx context.Context, session *types.Session) (*types.Session, error) {
	if err := s.db.WithContext(ctx).Create(session).Error; err != nil {
		return nil, err
	}
	if hook := s.afterCreate; hook != nil {
		s.afterCreate = nil
		hook()
	}
	return session, nil
}

// Use the shipped migrations: AutoMigrate does not install the partial unique
// indexes that determine whether these resolutions succeed in production.
func newResolutionService(t *testing.T) *Service {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "sessions.db")), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	driver, err := sqlitemigrate.WithInstance(sqlDB, &sqlitemigrate.Config{})
	require.NoError(t, err)
	source, err := iofs.New(migrations.SQLiteFS, "sqlite")
	require.NoError(t, err)
	m, err := migrate.NewWithInstance("iofs", source, "sqlite3", driver)
	require.NoError(t, err)
	t.Cleanup(func() { _, _ = m.Close() })
	require.NoError(t, m.Up())
	return &Service{db: db, sessionService: &resolutionSessionService{db: db}}
}

func resolveTestMessage(t *testing.T, s *Service, user, thread, agent, mode string) *ChannelSession {
	t.Helper()
	cs, err := s.resolveSession(context.Background(), &IncomingMessage{
		Platform: PlatformFeishu, UserID: user, ChatID: "group", ThreadID: thread, Content: "hello",
	}, 1, agent, "channel", mode)
	require.NoError(t, err)
	return cs
}

func TestSessionResolutionSeparatesThreadsForTheSameUser(t *testing.T) {
	s := newResolutionService(t)
	first := resolveTestMessage(t, s, "alice", "topic-1", "agent", "thread")
	second := resolveTestMessage(t, s, "alice", "topic-2", "agent", "thread")
	require.NotEqual(t, first.SessionID, second.SessionID)
	require.Equal(t, first.SessionID, resolveTestMessage(t, s, "alice", "topic-1", "agent", "thread").SessionID)
	require.Equal(t, first.SessionID, resolveTestMessage(t, s, "bob", "topic-1", "agent", "thread").SessionID)
}

func TestSessionResolutionKeepsModesSeparate(t *testing.T) {
	for _, firstMode := range []string{"user", "thread"} {
		t.Run(firstMode+" first", func(t *testing.T) {
			s := newResolutionService(t)
			resolveTestMessage(t, s, "alice", "topic", "agent", firstMode)
			user := resolveTestMessage(t, s, "alice", "topic", "agent", "user")
			thread := resolveTestMessage(t, s, "alice", "topic", "agent", "thread")
			require.Empty(t, user.ThreadID)
			require.NotEqual(t, user.SessionID, thread.SessionID)
			require.Equal(t, user.SessionID, resolveTestMessage(
				t, s, "alice", "other-topic", "agent", "user").SessionID)
			require.Equal(t, thread.SessionID, resolveTestMessage(t, s, "alice", "topic", "agent", "thread").SessionID)
			// Platforms without a thread ID retain user-mode continuity.
			require.Equal(t, user.SessionID, resolveTestMessage(t, s, "alice", "", "agent", "thread").SessionID)
		})
	}
}

func TestSessionResolutionIsolatesAgents(t *testing.T) {
	for _, mode := range []string{"user", "thread"} {
		t.Run(mode, func(t *testing.T) {
			s := newResolutionService(t)
			first := resolveTestMessage(t, s, "alice", "topic", "agent-1", mode)
			second := resolveTestMessage(t, s, "alice", "topic", "agent-2", mode)
			require.NotEqual(t, first.SessionID, second.SessionID)
		})
	}
}

func TestSessionResolutionRecoversConcurrentCreation(t *testing.T) {
	for _, mode := range []string{"user", "thread"} {
		t.Run(mode, func(t *testing.T) {
			s := newResolutionService(t)
			wantLive := int64(1)
			if mode == "user" {
				thread := resolveTestMessage(t, s, "alice", "old-topic", "agent", "thread")
				// GORM's First orders by primary key. Make the thread the first
				// candidate so an unscoped fallback cannot pass by chance.
				require.NoError(t, s.db.Model(&ChannelSession{}).Where("id = ?", thread.ID).
					Update("id", "000-thread").Error)
				wantLive++
			}
			var winner *ChannelSession
			// Force another request to win between the first request's miss and
			// mapping insert, without depending on goroutine/SQLite lock timing.
			s.sessionService.(*resolutionSessionService).afterCreate = func() {
				winner = resolveTestMessage(t, s, "alice", "topic", "agent", mode)
			}
			got := resolveTestMessage(t, s, "alice", "topic", "agent", mode)
			require.Equal(t, winner.ID, got.ID)
			var liveSessions, liveMappings int64
			require.NoError(t, s.db.Model(&types.Session{}).Count(&liveSessions).Error)
			require.NoError(t, s.db.Model(&ChannelSession{}).Count(&liveMappings).Error)
			require.Equal(t, wantLive, liveSessions, "losing creation must clean up its session")
			require.Equal(t, wantLive, liveMappings)
		})
	}
}

func TestThreadSessionScopeAndChannelFences(t *testing.T) {
	for _, thread := range []string{"topic", ""} {
		t.Run("id="+thread, func(t *testing.T) {
			svc := newResolutionService(t)
			msg := &IncomingMessage{Platform: PlatformFeishu, UserID: "alice", ChatID: "group", ThreadID: thread, Content: "hello"}
			resolve := func(channel string) (*ChannelSession, error) {
				return svc.resolveThreadSession(t.Context(), msg, 1, "agent", channel)
			}
			msg.executionScope = &ExecutionScope{KnowledgeBaseIDs: []string{"kb-a"}, Revision: "1"}
			first, err := resolve("bot-a")
			require.NoError(t, err)
			require.Equal(t, thread, first.ThreadID)
			require.True(t, sessionScopeMatches(first, msg.executionScope))
			again, err := resolve("bot-a")
			require.NoError(t, err)
			require.Equal(t, first.SessionID, again.SessionID)
			_, err = resolve("bot-b")
			require.ErrorIs(t, err, ErrScopeDenied)
			msg.executionScope = nil
			_, err = resolve("bot-a")
			require.ErrorIs(t, err, ErrScopeDenied, "loss of the authorizer must never open scoped history")
			msg.executionScope = &ExecutionScope{KnowledgeBaseIDs: []string{"kb-b"}, Revision: "2"}
			changed, err := resolve("bot-a")
			require.NoError(t, err)
			require.NotEqual(t, first.SessionID, changed.SessionID)
			require.True(t, sessionScopeMatches(changed, msg.executionScope))
			var archived ChannelSession
			require.NoError(t, svc.db.Unscoped().First(&archived, "id = ?", first.ID).Error)
			require.True(t, archived.DeletedAt.Valid)
			var count int64
			require.NoError(t, svc.db.Model(&types.Session{}).Count(&count).Error)
			require.Equal(t, int64(2), count, "authorization changes retain historical sessions")
		})
	}
}

func TestThreadSessionInsertConflictRechecksWinner(t *testing.T) {
	for _, differentBot := range []bool{false, true} {
		svc := newResolutionService(t)
		msg := &IncomingMessage{Platform: PlatformSlack, UserID: "alice", ChatID: "group", ThreadID: "topic", executionScope: &ExecutionScope{Revision: "first"}}
		winner := *msg
		bot := "bot-a"
		if differentBot {
			bot = "bot-b"
		} else {
			winner.executionScope = &ExecutionScope{Revision: "second"}
		}
		svc.sessionService.(*resolutionSessionService).afterCreate = func() {
			_, err := svc.resolveThreadSession(t.Context(), &winner, 1, "agent", bot)
			require.NoError(t, err)
		}
		got, err := svc.resolveThreadSession(t.Context(), msg, 1, "agent", "bot-a")
		require.ErrorIs(t, err, ErrScopeDenied)
		require.Nil(t, got)
		var count int64
		require.NoError(t, svc.db.Model(&types.Session{}).Count(&count).Error)
		require.Equal(t, int64(1), count)
		again, err := svc.resolveThreadSession(t.Context(), &winner, 1, "agent", bot)
		require.NoError(t, err)
		require.True(t, sessionScopeMatches(again, winner.executionScope))
	}
}
