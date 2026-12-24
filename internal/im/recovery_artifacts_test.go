package im

import (
	"context"
	"errors"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type recoveryDeliveredCollector struct {
	fakeIMArtifactCollector
	discarded []types.MessageArtifact
	messages  []string
}

func (*recoveryDeliveredCollector) PersistDeliveredText(
	context.Context, string, string, uint64, string, []byte, func(context.Context) error,
) (types.MessageArtifact, error) {
	return types.MessageArtifact{}, errors.New("unexpected persist")
}

func (c *recoveryDeliveredCollector) DiscardDeliveredText(
	_ context.Context, messageID string, artifact types.MessageArtifact,
) error {
	c.messages = append(c.messages, messageID)
	c.discarded = append(c.discarded, artifact)
	return nil
}

func TestWithholdRecoveredTeamAnswerLoadsAndDiscardsPersistedArtifacts(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/recovery-artifacts.db"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	answer := &types.Message{SessionID: "session-recovery", Role: "assistant", Content: "private answer", IsCompleted: true}
	require.NoError(t, db.Create(answer).Error)
	record := types.MessageArtifactRecord{
		ID: "artifact-recovery-db", SessionID: answer.SessionID, MessageID: answer.ID,
		Position: 0, URL: "local://private-delivered", FileName: "private.txt",
	}
	require.NoError(t, db.Create(&record).Error)

	// Resume loads Message with GORM, which necessarily ignores the gorm:"-"
	// Artifacts field. The artifact rows must still be discovered and released.
	var loaded types.Message
	require.NoError(t, db.Where("id = ? AND session_id = ?", answer.ID, answer.SessionID).First(&loaded).Error)
	require.Empty(t, loaded.Artifacts)
	collector := &recoveryDeliveredCollector{}
	service := &Service{db: db, artifactCollector: collector}
	service.withholdRecoveredTeamAnswer(t.Context(), &loaded)

	require.Equal(t, []string{answer.ID}, collector.messages)
	require.Len(t, collector.discarded, 1)
	require.Equal(t, record.URL, collector.discarded[0].URL)
	require.Equal(t, record.FileName, collector.discarded[0].FileName)
	var stored types.Message
	require.NoError(t, db.Where("id = ? AND session_id = ?", answer.ID, answer.SessionID).First(&stored).Error)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.IsFallback)
	require.NotContains(t, stored.Content, "private")
	var rows int64
	require.NoError(t, db.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", answer.ID).Count(&rows).Error)
	require.Zero(t, rows)
}

func TestWithholdRecoveredTeamAnswerPersistsMessageWhenArtifactDeleteFails(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(t.TempDir()+"/recovery-artifacts-failure.db"), &gorm.Config{})
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })
	require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}))
	answer := &types.Message{SessionID: "session-recovery-failure", Role: "assistant", Content: "private answer", IsCompleted: true}
	require.NoError(t, db.Create(answer).Error)
	record := types.MessageArtifactRecord{
		ID: "artifact-recovery-delete-failure", SessionID: answer.SessionID, MessageID: answer.ID,
		Position: 0, URL: "local://private-delete-failure", FileName: "private.txt",
	}
	require.NoError(t, db.Create(&record).Error)
	require.NoError(t, db.Exec(
		`CREATE TRIGGER reject_recovery_artifact_delete BEFORE DELETE ON message_artifacts BEGIN SELECT RAISE(ABORT, 'blocked'); END`,
	).Error)
	var loaded types.Message
	require.NoError(t, db.Where("id = ? AND session_id = ?", answer.ID, answer.SessionID).First(&loaded).Error)
	collector := &recoveryDeliveredCollector{}
	service := &Service{db: db, artifactCollector: collector}
	service.withholdRecoveredTeamAnswer(t.Context(), &loaded)

	require.Equal(t, []string{answer.ID}, collector.messages)
	require.Len(t, collector.discarded, 1)
	require.Equal(t, record.URL, collector.discarded[0].URL)
	var stored types.Message
	require.NoError(t, db.Where("id = ? AND session_id = ?", answer.ID, answer.SessionID).First(&stored).Error)
	require.False(t, stored.IsCompleted)
	require.True(t, stored.IsFallback)
	require.NotContains(t, stored.Content, "private")
	var rows int64
	require.NoError(t, db.Model(&types.MessageArtifactRecord{}).Where("message_id = ?", answer.ID).Count(&rows).Error)
	require.Equal(t, int64(1), rows, "the injected DB failure should leave the row while object cleanup still runs")
}
