package im

import (
	"context"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// IM channel runtime lifecycle event types persisted in ChannelRuntimeEvent,
// followed by the per-channel retention and listing limits.
const (
	RuntimeEventKicked       = "kicked"
	RuntimeEventDisconnected = "disconnected"
	RuntimeEventRecovered    = "recovered"
	RuntimeEventAuthFailed   = "auth_failed"
	RuntimeEventStopped      = "stopped"

	maxStoredRuntimeEventsPerChannel = 100
	defaultListedRuntimeEvents       = 30
)

// ChannelRuntimeEvent persists significant transport lifecycle transitions
// (kicks, disconnects, automatic recoveries, auth failures) per IM channel
// so operators can inspect outage and self-healing history across restarts.
type ChannelRuntimeEvent struct {
	ID              string    `json:"id" gorm:"primaryKey;type:varchar(64)"`
	TenantID        uint64    `json:"tenant_id" gorm:"not null"`
	ChannelID       string    `json:"channel_id" gorm:"type:varchar(64);not null"`
	Platform        string    `json:"platform" gorm:"type:varchar(32);not null;default:''"`
	EventType       string    `json:"event_type" gorm:"type:varchar(32);not null"`
	ReasonCode      string    `json:"reason_code,omitempty" gorm:"type:varchar(64);not null;default:''"`
	Message         string    `json:"message,omitempty" gorm:"type:text;not null;default:''"`
	DowntimeSeconds int64     `json:"downtime_seconds,omitempty" gorm:"not null;default:0"`
	CreatedAt       time.Time `json:"created_at" gorm:"not null"`
}

// TableName returns the table that stores channel runtime events.
func (ChannelRuntimeEvent) TableName() string { return "im_channel_runtime_events" }

// SQLite clocks can return the same timestamp across a disconnect and its
// recovery. Use the insertion order for ties in both listing and retention.
func runtimeEventOrder(db *gorm.DB) string {
	if db.Dialector.Name() == "sqlite" {
		return "created_at DESC, rowid DESC"
	}
	return "created_at DESC"
}

// RecordChannelRuntimeEvent appends a runtime lifecycle event and trims older
// entries beyond maxStoredRuntimeEventsPerChannel for that channel.
func RecordChannelRuntimeEvent(ctx context.Context, db *gorm.DB, ev ChannelRuntimeEvent) error {
	if db == nil || ev.TenantID == 0 || ev.ChannelID == "" || ev.EventType == "" {
		return nil
	}
	if ev.ID == "" {
		ev.ID = uuid.New().String()
	}
	if ev.CreatedAt.IsZero() {
		ev.CreatedAt = time.Now()
	}
	if err := db.WithContext(ctx).Create(&ev).Error; err != nil {
		return err
	}
	// Best-effort bounded retention per channel.
	var staleIDs []string
	if err := db.WithContext(ctx).Model(&ChannelRuntimeEvent{}).
		Select("id").
		Where("tenant_id = ? AND channel_id = ?", ev.TenantID, ev.ChannelID).
		Order(runtimeEventOrder(db)).
		Offset(maxStoredRuntimeEventsPerChannel).
		Pluck("id", &staleIDs).Error; err == nil && len(staleIDs) > 0 {
		_ = db.WithContext(ctx).Where("id IN ?", staleIDs).Delete(&ChannelRuntimeEvent{}).Error
	}
	return nil
}

// ListChannelRuntimeEvents returns recent runtime events for a channel in
// reverse chronological order.
func ListChannelRuntimeEvents(
	ctx context.Context,
	db *gorm.DB,
	tenantID uint64,
	channelID string,
	limit int,
) ([]ChannelRuntimeEvent, error) {
	if db == nil || tenantID == 0 || channelID == "" {
		return nil, nil
	}
	if limit <= 0 {
		limit = defaultListedRuntimeEvents
	}
	if limit > maxStoredRuntimeEventsPerChannel {
		limit = maxStoredRuntimeEventsPerChannel
	}
	rows := []ChannelRuntimeEvent{}
	err := db.WithContext(ctx).
		Where("tenant_id = ? AND channel_id = ?", tenantID, channelID).
		Order(runtimeEventOrder(db)).
		Limit(limit).
		Find(&rows).Error
	return rows, err
}

type channelRuntimeEventCounts struct {
	RecoverCount24h int
	RecentKickCount int
}

// summarizeChannelRuntimeEventCounts computes 24h recovery and 10m kick counts
// for a batch of channels in a single query. Missing tables or DB hiccups are
// ignored so status reads never fail.
func summarizeChannelRuntimeEventCounts(
	ctx context.Context,
	db *gorm.DB,
	tenantID uint64,
	channelIDs []string,
) map[string]channelRuntimeEventCounts {
	out := make(map[string]channelRuntimeEventCounts)
	if db == nil || tenantID == 0 || len(channelIDs) == 0 {
		return out
	}
	now := time.Now()
	dayAgo := now.Add(-24 * time.Hour)
	tenMinAgo := now.Add(-10 * time.Minute)
	var rows []struct {
		ChannelID string
		EventType string
		CreatedAt time.Time
	}
	if err := db.WithContext(ctx).Model(&ChannelRuntimeEvent{}).
		Select("channel_id, event_type, created_at").
		Where("tenant_id = ? AND channel_id IN ? AND created_at >= ? AND event_type IN ?",
			tenantID, channelIDs, dayAgo, []string{RuntimeEventRecovered, RuntimeEventKicked}).
		Find(&rows).Error; err != nil {
		return out
	}
	for _, ev := range rows {
		counts := out[ev.ChannelID]
		if ev.EventType == RuntimeEventRecovered {
			counts.RecoverCount24h++
		} else if ev.EventType == RuntimeEventKicked && !ev.CreatedAt.Before(tenMinAgo) {
			counts.RecentKickCount++
		}
		out[ev.ChannelID] = counts
	}
	return out
}
