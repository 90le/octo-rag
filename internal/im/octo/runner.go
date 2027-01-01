package octo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
)

// Run receives messages but never calls the native Agent automatically. accept
// must verify sender/scope and durably enqueue admitted input. Returning nil for
// deliberately ignored input acknowledges it; returning an error leaves it
// unacknowledged. Public channels must not pass im.Service.HandleMessage directly
// until KB scope enforcement and attachment admission are implemented there.
func (a *Adapter) Run(ctx context.Context, accept func(context.Context, *im.IncomingMessage) error) error {
	return a.run(ctx, accept, func(connCtx context.Context, creds wire.Credentials, dispatch func(context.Context, *wire.Message) error, onReady ...func()) error {
		return wire.RunConnectionWithStats(connCtx, creds, &a.wsStats, dispatch, onReady...)
	}, waitReconnect)
}

type connectionRunner func(context.Context, wire.Credentials,
	func(context.Context, *wire.Message) error, ...func()) error

func waitReconnect(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay + time.Duration(rand.IntN(2000))*time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// kickRecoverBackoff matches dsh-channel-octo's reconnect schedule
// (1s -> 2s -> 4s -> 8s -> 16s -> 30s) instead of relying on fixed 8s/15s
// intervals. Rapid-kick count resets after kickHealthyResetDuration online.
func kickRecoverBackoff(consecutiveFailures int) time.Duration {
	if consecutiveFailures <= 1 {
		return kickExpBackoffBase
	}
	wait := kickExpBackoffBase
	for range consecutiveFailures - 1 {
		if wait >= kickExpBackoffMax/2 {
			return kickExpBackoffMax
		}
		wait *= 2
	}
	return wait
}

func (a *Adapter) run(
	ctx context.Context,
	accept func(context.Context, *im.IncomingMessage) error,
	connect connectionRunner,
	wait func(context.Context, time.Duration) error,
) error {
	return a.runWithClock(ctx, accept, connect, wait, time.Now)
}

func (a *Adapter) runWithClock(
	ctx context.Context,
	accept func(context.Context, *im.IncomingMessage) error,
	connect connectionRunner,
	wait func(context.Context, time.Duration) error,
	nowFn func() time.Time,
) (runErr error) {
	if nowFn == nil {
		nowFn = time.Now
	}
	a.setRuntimeStatus("starting", nil)
	defer func() { a.setRuntimeStatus("stopped", runErr) }()
	if accept == nil {
		return errors.New("Octo requires an authorized inbound dispatcher")
	}
	delay := time.Second
	consecutiveRapidKicks := 0
	everConnected := false
	var outageStartedAt time.Time
	var lastReasonCode string

	for ctx.Err() == nil {
		reg, err := a.api.register(ctx)
		if err != nil {
			if !retryRegistration(err) || ctx.Err() != nil {
				if ctx.Err() == nil {
					a.recordRuntimeEvent(ctx, im.RuntimeEventAuthFailed, "registration_rejected", "注册或鉴权失败，已停止", 0)
				}
				return err
			}
			a.setRuntimeStatus("reconnecting", err)
			logger.Warnf(ctx, "[IM] Octo registration retrying: %v", err)
			if err = wait(ctx, delay); err != nil {
				return err
			}
			delay = min(delay*2, kickExpBackoffMax)
			continue
		}
		if reg.UID != a.uid {
			return errors.New("Octo registered identity differs from configured Bot")
		}
		connectionCtx, cancel := context.WithCancel(ctx)
		var hbWG sync.WaitGroup
		hbWG.Add(1)
		go func() {
			defer hbWG.Done()
			ticker := time.NewTicker(restHeartbeatInterval)
			defer ticker.Stop()
			for {
				select {
				case <-connectionCtx.Done():
					return
				case <-ticker.C:
					hbCtx, hbCancel := context.WithTimeout(connectionCtx, restHeartbeatTimeout)
					err := a.api.post(hbCtx, "/v1/bot/heartbeat", struct{}{}, nil)
					hbCancel()
					if err != nil && connectionCtx.Err() == nil {
						a.warnHeartbeatFailure(connectionCtx)
					}
				}
			}
		}()
		started := nowFn()
		var onlineAt time.Time
		err = connect(
			connectionCtx,
			// Leave DeviceID empty so wire generates a fresh random "...W" ID per
			// connection, matching dsh-channel-octo and avoiding stale slot clashes.
			wire.Credentials{UID: reg.UID, Token: reg.Token, URL: reg.WS},
			func(callCtx context.Context, raw *wire.Message) error {
				msg, normalizeErr := a.Normalize(raw)
				if normalizeErr != nil {
					return normalizeErr
				}
				if msg == nil {
					return nil
				}
				if acceptErr := accept(callCtx, msg); acceptErr != nil {
					return acceptErr
				}
				if raw.ChannelType == 1 && raw.Sequence > 0 && a.redisClient() != nil {
					go a.recordRealtimeDMCursor(raw.Sender, raw.Sequence)
				}
				return nil
			},
			func() {
				if onlineAt.IsZero() {
					onlineAt = nowFn()
				}
				isReconnect := everConnected
				everConnected = true
				a.setRuntimeStatus("online", nil)
				if isReconnect {
					a.wsStats.ReconnectCount.Add(1)
					a.InvalidateCachesOnReconnect()
					a.triggerReconnectSync()
				} else if a.redisClient() != nil {
					// On cold start / leader takeover with Redis persistence enabled,
					// wake the sync loop immediately to catch up failover-window messages.
					a.triggerReconnectSync()
				}
				logger.Infof(ctx, "[IM] Octo WS connected: channel=%s reconnect=%t", a.channelID, isReconnect)
				if !outageStartedAt.IsZero() {
					downtime := int64(math.Round(nowFn().Sub(outageStartedAt).Seconds()))
					if downtime < 1 {
						downtime = 1
					}
					a.recordRuntimeEvent(
						ctx,
						im.RuntimeEventRecovered,
						lastReasonCode,
						fmt.Sprintf("连接已自动恢复（中断 %d 秒）", downtime),
						downtime,
					)
					outageStartedAt = time.Time{}
					lastReasonCode = ""
				}
			},
		)
		cancel()
		hbWG.Wait()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		uptime := nowFn().Sub(started)
		if !onlineAt.IsZero() {
			uptime = nowFn().Sub(onlineAt)
			if uptime >= kickHealthyResetDuration {
				consecutiveRapidKicks = 0
			}
		}
		if isKickDisconnect(err) {
			policy := a.currentRecoveryPolicy(ctx)
			if policy.AutoRecoverOnKick {
				consecutiveRapidKicks++
				waitDelay := kickRecoverBackoff(consecutiveRapidKicks)
				secs := int(waitDelay / time.Second)
				if outageStartedAt.IsZero() {
					outageStartedAt = nowFn()
				}
				lastReasonCode = "server_disconnect_12"
				a.recordRuntimeEvent(ctx, im.RuntimeEventKicked, "server_disconnect_12",
					fmt.Sprintf("服务端断开连接（原因码 12，本次在线 %d 秒），%d 秒后自动恢复", int64(uptime.Seconds()), secs), 0)
				logger.Warnf(ctx, "[IM] Octo channel %s kicked by server (reason=12, uptime=%v, attempt=%d), auto-recovering in %v",
					a.channelID, uptime.Round(time.Second), consecutiveRapidKicks, waitDelay)
				a.setKickReconnectingStatus(waitDelay)
				delay = time.Second
				if err = wait(ctx, waitDelay); err != nil {
					return err
				}
				continue
			}
			a.recordRuntimeEvent(ctx, im.RuntimeEventKicked, "server_disconnect_12", "服务端断开连接（原因码 12），已按配置停止", 0)
			return err
		}
		if terminalTransport(err) {
			eventType, reasonCode, msg := im.RuntimeEventStopped, "connection_rejected", "连接被拒绝或协议异常，已停止"
			var disconnect *wire.DisconnectError
			switch {
			case errors.As(err, &disconnect):
				reasonCode = fmt.Sprintf("server_disconnect_%d", disconnect.Reason)
				msg = fmt.Sprintf("服务端断开连接（原因码 %d），已停止", disconnect.Reason)
			case errors.Is(err, wire.ErrAuthentication):
				eventType = im.RuntimeEventAuthFailed
				reasonCode = "authentication_rejected"
				msg = "IM 鉴权失败，已停止"
			}
			a.recordRuntimeEvent(ctx, eventType, reasonCode, msg, 0)
			return err
		}
		if outageStartedAt.IsZero() {
			outageStartedAt = nowFn()
			reasonCode, msg := "transport_unavailable", "连接中断，正在自动重连"
			var disconnect *wire.DisconnectError
			switch {
			case errors.Is(err, wire.ErrHeartbeatTimeout):
				reasonCode, msg = "heartbeat_timeout", "心跳超时，正在自动重连"
			case errors.Is(err, wire.ErrIntakeTimeout):
				reasonCode, msg = "intake_timeout", "入站处理超时，正在自动重连"
			case errors.As(err, &disconnect):
				reasonCode = fmt.Sprintf("server_disconnect_%d", disconnect.Reason)
				msg = fmt.Sprintf("服务端临时断开（原因码 %d），正在自动重连", disconnect.Reason)
			}
			lastReasonCode = reasonCode
			a.recordRuntimeEvent(ctx, im.RuntimeEventDisconnected, reasonCode, msg, 0)
		}
		logger.Warnf(ctx, "[IM] Octo transport reconnecting (channel=%s): %v", a.channelID, err)
		a.setRuntimeStatus("reconnecting", err)
		if uptime >= kickHealthyResetDuration {
			delay = time.Second
		}
		if err = wait(ctx, delay); err != nil {
			return err
		}
		if delay < kickExpBackoffMax {
			delay *= 2
			if delay > kickExpBackoffMax {
				delay = kickExpBackoffMax
			}
		}
	}
	return ctx.Err()
}
