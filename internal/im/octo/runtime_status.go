package octo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/client"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

var errAPIUnavailable = client.ErrAPIUnavailable

type apiStatusError = client.StatusError

func retryRegistration(err error) bool {
	if errors.Is(err, errAPIUnavailable) {
		return true
	}
	var status *apiStatusError
	return errors.As(err, &status) && (status.Status == 408 || status.Status == 429 || status.Status >= 500)
}

func terminalTransport(err error) bool {
	var disconnect *wire.DisconnectError
	if errors.As(err, &disconnect) {
		return !disconnect.Retryable()
	}
	return errors.Is(err, wire.ErrAuthentication) || errors.Is(err, wire.ErrDisconnected) ||
		errors.Is(err, wire.ErrProtocol)
}

func isKickDisconnect(err error) bool {
	var disconnect *wire.DisconnectError
	return errors.As(err, &disconnect) && disconnect.Reason == 12
}

func (a *Adapter) currentRecoveryPolicy(ctx context.Context) im.OctoRecoveryPolicy {
	if a.recoveryPolicy != nil {
		return a.recoveryPolicy(ctx)
	}
	return im.DefaultOctoRecoveryPolicy()
}

func (a *Adapter) recordRuntimeEvent(
	ctx context.Context,
	eventType, reasonCode, message string,
	downtimeSeconds int64,
) {
	if a.db == nil || a.tenantID == 0 || a.channelID == "" {
		return
	}
	saveCtx := context.WithoutCancel(ctx)
	saveCtx, cancel := context.WithTimeout(saveCtx, 3*time.Second)
	defer cancel()
	_ = im.RecordChannelRuntimeEvent(saveCtx, a.db, im.ChannelRuntimeEvent{
		TenantID:        a.tenantID,
		ChannelID:       a.channelID,
		Platform:        string(Platform),
		EventType:       eventType,
		ReasonCode:      reasonCode,
		Message:         message,
		DowntimeSeconds: downtimeSeconds,
		CreatedAt:       time.Now(),
	})
}

func (a *Adapter) setKickReconnectingStatus(interval time.Duration) {
	secs := int(interval / time.Second)
	if secs < 1 {
		secs = 1
	}
	status := im.ChannelRuntimeStatus{
		State:     "reconnecting",
		ErrorCode: "server_disconnect_12",
		Message:   fmt.Sprintf("服务端断开连接（原因码 12）；正在按退避策略自动恢复连接（下次重试 %d 秒后）", secs),
		UpdatedAt: time.Now(),
	}
	a.statusMu.Lock()
	a.status = status
	a.statusMu.Unlock()
}

func (a *Adapter) RuntimeStatus() im.ChannelRuntimeStatus {
	a.statusMu.RLock()
	defer a.statusMu.RUnlock()
	if a.status.State == "" {
		return im.ChannelRuntimeStatus{State: "starting"}
	}
	return a.status
}

func optionalTimePtr(ts time.Time) *time.Time {
	if ts.IsZero() {
		return nil
	}
	t := ts.UTC()
	return &t
}

// ChannelRuntimeDiagnostics implements im.RuntimeDiagnosticsProvider with a
// body-free, credential-free health snapshot for administrator visibility.
func (a *Adapter) ChannelRuntimeDiagnostics() *im.ChannelRuntimeDiagnostics {
	if a == nil {
		return nil
	}
	d := a.RuntimeDiagnostics()
	return &im.ChannelRuntimeDiagnostics{
		LastFrameAt:           optionalTimePtr(d.LastFrameAt),
		LastPongAt:            optionalTimePtr(d.LastPongAt),
		LastAckAt:             optionalTimePtr(d.LastAckAt),
		LastAcceptedAt:        optionalTimePtr(d.LastAcceptedAt),
		LastDropAt:            optionalTimePtr(d.LastDropAt),
		LastDropReason:        d.LastDropReason,
		HeartbeatFailures:     d.HeartbeatFailures,
		RESTHeartbeatFailures: d.RESTHeartbeatFailures,
		IntakeTimeouts:        d.IntakeTimeouts,
		IntakeQueueDepth:      d.IntakeQueueDepth,
		IntakeOldestWaitMs:    d.IntakeOldestWaitMs,
		ExecQueueDepth:        d.ExecQueueDepth,
		ReconnectCount:        d.ReconnectCount,
	}
}

func (a *Adapter) setRuntimeStatus(state string, err error) {
	status := im.ChannelRuntimeStatus{State: state, UpdatedAt: time.Now()}
	if err != nil {
		status.ErrorCode, status.Message = "transport_unavailable", "连接暂时不可用，正在重连"
		var disconnect *wire.DisconnectError
		switch {
		case errors.As(err, &disconnect):
			status.ErrorCode = fmt.Sprintf("server_disconnect_%d", disconnect.Reason)
			status.Message = fmt.Sprintf("服务端断开连接（原因码 %d）", disconnect.Reason)
			if disconnect.Reason == 12 {
				status.Message += "；可能存在另一接收端，为避免互踢已停止，请核对后重新启用"
			} else if !disconnect.Retryable() {
				status.Message += "；已停止，请核对服务端诊断后重新启用"
			}
		case errors.Is(err, wire.ErrAuthentication):
			status.ErrorCode, status.Message = "authentication_rejected", "IM 鉴权失败，已停止，请检查 Bot 连接"
		case errors.Is(err, context.Canceled):
			status.ErrorCode, status.Message = "", "渠道已停止"
		case state == "stopped":
			status.ErrorCode, status.Message = "connection_rejected", "连接被拒绝或协议无效，已停止，请检查服务日志后重新启用"
		}
	}
	a.statusMu.Lock()
	a.status = status
	a.statusMu.Unlock()
}
