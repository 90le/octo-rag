package im

import (
	"context"
	"time"
)

// ChannelRuntimeDiagnostics exposes a read-only, body-free, credential-free
// transport and queue health snapshot for workspace administrators.
type ChannelRuntimeDiagnostics struct {
	LastFrameAt           *time.Time `json:"last_frame_at,omitempty"`
	LastPongAt            *time.Time `json:"last_pong_at,omitempty"`
	LastAckAt             *time.Time `json:"last_ack_at,omitempty"`
	LastAcceptedAt        *time.Time `json:"last_accepted_at,omitempty"`
	LastDropAt            *time.Time `json:"last_drop_at,omitempty"`
	LastDropReason        string     `json:"last_drop_reason,omitempty"`
	HeartbeatFailures     int64      `json:"heartbeat_failures"`
	RESTHeartbeatFailures int64      `json:"rest_heartbeat_failures"`
	IntakeTimeouts        int64      `json:"intake_timeouts"`
	IntakeQueueDepth      int64      `json:"intake_queue_depth"`
	IntakeOldestWaitMs    int64      `json:"intake_oldest_wait_ms"`
	ExecQueueDepth        int64      `json:"exec_queue_depth"`
	ReconnectCount        int64      `json:"reconnect_count"`
}

// Configuration being enabled does not prove an authenticated live transport.
// This optional interface leaves other platform runtimes unchanged.
type ChannelRuntimeStatus struct {
	State           string                     `json:"state"`
	ErrorCode       string                     `json:"error_code,omitempty"`
	Message         string                     `json:"message,omitempty"`
	UpdatedAt       time.Time                  `json:"updated_at"`
	RecoverCount24h int                        `json:"recover_count_24h,omitempty"`
	RecentKickCount int                        `json:"recent_kick_count,omitempty"`
	RecentEvents    []ChannelRuntimeEvent      `json:"recent_events,omitempty"`
	Diagnostics     *ChannelRuntimeDiagnostics `json:"diagnostics,omitempty"`
}

// RuntimeStatusProvider is an optional adapter interface reporting live
// transport connectivity state without revealing credentials or payloads.
type RuntimeStatusProvider interface {
	RuntimeStatus() ChannelRuntimeStatus
}

// RuntimeDiagnosticsProvider is an optional adapter interface reporting
// read-only transport and queue diagnostics for workspace administrators.
type RuntimeDiagnosticsProvider interface {
	ChannelRuntimeDiagnostics() *ChannelRuntimeDiagnostics
}

func cloneRuntimeStatusWithoutDiagnostics(status *ChannelRuntimeStatus) *ChannelRuntimeStatus {
	if status == nil {
		return nil
	}
	copied := *status
	copied.Diagnostics = nil
	return &copied
}

func (s *Service) channelRuntimeStatus(id string, enabled bool) *ChannelRuntimeStatus {
	if !enabled {
		return &ChannelRuntimeStatus{State: "disabled"}
	}
	a, _, active := s.GetChannelAdapter(id)
	if !active {
		return &ChannelRuntimeStatus{State: "unavailable", Message: "此实例未运行该渠道；请检查启动日志或其他实例"}
	}
	var status ChannelRuntimeStatus
	if provider, ok := a.(RuntimeStatusProvider); ok {
		status = provider.RuntimeStatus()
	} else {
		status = ChannelRuntimeStatus{State: "initialized", Message: "渠道已初始化，尚无实时连接状态"}
	}
	if diagProvider, ok := a.(RuntimeDiagnosticsProvider); ok {
		status.Diagnostics = diagProvider.ChannelRuntimeDiagnostics()
	}
	return &status
}

func (s *Service) attachRuntimeEventCounts(
	ctx context.Context,
	tenantID uint64,
	statuses map[string]*ChannelRuntimeStatus,
) {
	if s.db == nil || tenantID == 0 || len(statuses) == 0 {
		return
	}
	ids := make([]string, 0, len(statuses))
	for id := range statuses {
		if id != "" {
			ids = append(ids, id)
		}
	}
	countsByChannel := summarizeChannelRuntimeEventCounts(ctx, s.db, tenantID, ids)
	for id, status := range statuses {
		if status == nil {
			continue
		}
		if counts, ok := countsByChannel[id]; ok {
			status.RecoverCount24h = counts.RecoverCount24h
			status.RecentKickCount = counts.RecentKickCount
		}
	}
}

// ListChannelRuntimeEvents returns persisted connection anomaly and recovery
// events for a channel owned by the given tenant.
func (s *Service) ListChannelRuntimeEvents(
	ctx context.Context,
	tenantID uint64,
	channelID string,
	limit int,
) ([]ChannelRuntimeEvent, error) {
	if _, err := s.GetChannelByIDAndTenant(channelID, tenantID); err != nil {
		return nil, err
	}
	return ListChannelRuntimeEvents(ctx, s.db, tenantID, channelID, limit)
}
