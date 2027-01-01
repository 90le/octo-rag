package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/redis/go-redis/v9"
)

const redisKeyOctoBotLeader = "im:ws:octo:bot:"

var (
	octoBotReservationsMu sync.Mutex
	octoBotReservations   = make(map[*Service]map[string]string)
)

func octoBotLeaderKey(ch *IMChannel) (string, bool) {
	if ch == nil || !ch.isOcto() {
		return "", false
	}
	cfg, err := ParseCredentials(ch.Credentials)
	if err != nil {
		return "", false
	}
	accountID := strings.TrimSpace(GetString(cfg, "account_id"))
	botUID := strings.TrimSpace(GetString(cfg, "bot_uid"))
	if accountID == "" || botUID == "" {
		return "", false
	}
	sum := sha256.Sum256([]byte(accountID + "\x00" + botUID))
	return hex.EncodeToString(sum[:16]), true
}

func (s *Service) octoBotLeaderToken(channelID string) string {
	return s.instanceID + ":" + channelID
}

func (s *Service) reserveOctoBotInProcess(channel *IMChannel) (string, string) {
	botHash, ok := octoBotLeaderKey(channel)
	if !ok {
		return "", ""
	}
	s.mu.RLock()
	for id, cs := range s.channels {
		if id == channel.ID || cs == nil {
			continue
		}
		if otherHash, otherOK := octoBotLeaderKey(cs.Channel); otherOK && otherHash == botHash {
			s.mu.RUnlock()
			return botHash, id
		}
	}
	s.mu.RUnlock()

	octoBotReservationsMu.Lock()
	defer octoBotReservationsMu.Unlock()
	byBot := octoBotReservations[s]
	if byBot == nil {
		byBot = make(map[string]string)
		octoBotReservations[s] = byBot
	}
	if owner, exists := byBot[botHash]; exists && owner != "" && owner != channel.ID {
		return botHash, owner
	}
	byBot[botHash] = channel.ID
	return botHash, ""
}

func (s *Service) releaseOctoBotInProcess(channelID, botHash string) {
	octoBotReservationsMu.Lock()
	defer octoBotReservationsMu.Unlock()
	byBot := octoBotReservations[s]
	if byBot == nil {
		return
	}
	if botHash != "" {
		if owner, ok := byBot[botHash]; ok && owner == channelID {
			delete(byBot, botHash)
		}
	} else {
		for k, owner := range byBot {
			if owner == channelID {
				delete(byBot, k)
			}
		}
	}
	if len(byBot) == 0 {
		delete(octoBotReservations, s)
	}
}

func (s *Service) tryAcquireOctoBotLeader(botHash, channelID string) bool {
	if s.redis == nil || botHash == "" {
		return true
	}
	key := redisKeyOctoBotLeader + botHash
	ok, err := s.redis.SetNX(context.Background(), key, s.octoBotLeaderToken(channelID), wsLeaderTTL).Result()
	if err != nil {
		logger.Warnf(context.Background(), "[IM] Redis Octo bot leader election failed for channel %s: %v", channelID, err)
		return false
	}
	return ok
}

func (s *Service) releaseOctoBotLeader(botHash, channelID string) {
	if s.redis == nil || botHash == "" {
		return
	}
	key := redisKeyOctoBotLeader + botHash
	if _, err := redislock.Release(context.Background(), s.redis, key, s.octoBotLeaderToken(channelID)); err != nil {
		logger.Warnf(context.Background(), "[IM] Octo bot leader release failed for channel %s: %v", channelID, err)
	}
}

// dedupCleanupLoop periodically cleans up expired entries from the dedup map.
func (s *Service) dedupCleanupLoop() {
	ticker := time.NewTicker(dedupCleanupInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			cutoff := time.Now().Add(-dedupTTL)
			s.processedMsgs.Range(func(key, value interface{}) bool {
				if t, ok := value.(time.Time); ok && t.Before(cutoff) {
					s.processedMsgs.Delete(key)
				}
				return true
			})
		case <-s.stopCh:
			return
		}
	}
}

// imImageConfigWarning returns an operator warning when IM channels are active
// but APP_EXTERNAL_URL is unset. resource:// images then render only if the
// storage backend is itself publicly reachable (e.g. a cloud bucket with a
// public endpoint); on the default MinIO (internal minio:9000) or local
// deployment it is not, so images silently break. Advisory only; returns ""
// when there is nothing to warn about. Pure (no receiver/closures) so it is
// unit-testable.
func imImageConfigWarning(activeChannels int, externalURL string) string {
	if activeChannels == 0 || strings.TrimSpace(externalURL) != "" {
		return ""
	}
	return fmt.Sprintf("[IM] %d IM channel(s) active but APP_EXTERNAL_URL is unset; "+
		"resource:// images render only if the storage backend is publicly reachable — "+
		"otherwise set APP_EXTERNAL_URL so they route through nginx /r/",
		activeChannels)
}

// LoadAndStartChannels loads all enabled channels from the database and starts them.
func (s *Service) LoadAndStartChannels() error {
	s.startChannelConfigSubscriber()

	ctx := context.Background()
	var channels []IMChannel
	if err := s.db.Where("enabled = ? AND deleted_at IS NULL", true).Find(&channels).Error; err != nil {
		return fmt.Errorf("load im channels: %w", err)
	}

	if msg := imImageConfigWarning(len(channels), os.Getenv("APP_EXTERNAL_URL")); msg != "" {
		logger.Warnf(ctx, "%s", msg)
	}

	for i := range channels {
		ch := channels[i]
		if err := s.StartChannel(&ch); err != nil {
			logger.Warnf(ctx, "[IM] Failed to start channel %s (%s/%s): %v", ch.ID, ch.Platform, ch.Name, err)
		} else if _, _, active := s.GetChannelAdapter(ch.ID); active {
			// Adapter initialization can launch an asynchronous connection attempt.
			// Do not claim network readiness here; platform connection logs report it.
			logger.Infof(ctx, "[IM] Initialized channel runtime: id=%s platform=%s name=%s mode=%s agent=%s",
				ch.ID, ch.Platform, ch.Name, ch.Mode, ch.AgentID)
		} else {
			logger.Infof(ctx, "[IM] Channel runtime is on standby: id=%s platform=%s name=%s mode=%s agent=%s",
				ch.ID, ch.Platform, ch.Name, ch.Mode, ch.AgentID)
		}
	}

	logger.Infof(ctx, "[IM] Loaded %d enabled channels", len(channels))
	return nil
}

// startChannelConfigSubscriber listens for durable channel mutations made by
// other application replicas. Redis Pub/Sub provides the fast path; callback
// freshness checks and the leader renewal DB check remain the durable fallback
// if an event is missed while a replica is disconnected.
type relayWakeupEvent struct {
	Key            string `json:"key"`
	SourceInstance string `json:"source_instance"`
}

// startRelayWakeupBridge connects collaboration.NotifyRemoteWakeup to Redis
// Pub/Sub when Redis is available so WS wakeups received by the leader replica
// wake relay waiters running on peer replicas. Wakeups remain strictly
// untrusted hints — woken waiters still perform verified /messages/sync reads.
func (s *Service) startRelayWakeupBridge() {
	if s == nil || s.redis == nil || s.stopped.Load() {
		return
	}
	s.relayWakeOnce.Do(func() {
		unregister := collaboration.RegisterRemoteWakeupBroadcaster(func(key string) {
			if s.stopped.Load() || s.redis == nil || key == "" {
				return
			}
			payload, err := json.Marshal(relayWakeupEvent{
				Key:            key,
				SourceInstance: s.instanceID,
			})
			if err != nil {
				return
			}
			pubCtx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := s.redis.Publish(pubCtx, RedisChannelRelayWakeup, payload).Err(); err != nil {
				logger.Warnf(context.Background(), "[IM] Publish relay wakeup hint failed: %v", err)
			}
		})
		s.unregisterWakeMu.Lock()
		s.unregisterWake = unregister
		s.unregisterWakeMu.Unlock()

		pubsub := s.redis.Subscribe(context.Background(), RedisChannelRelayWakeup)
		subCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		_, _ = pubsub.Receive(subCtx)
		cancel()

		go func() {
			defer func() { _ = pubsub.Close() }()
			msgCh := pubsub.Channel()
			for {
				select {
				case <-s.stopCh:
					return
				case msg, ok := <-msgCh:
					if !ok {
						return
					}
					var evt relayWakeupEvent
					if err := json.Unmarshal([]byte(msg.Payload), &evt); err != nil {
						continue
					}
					if evt.Key == "" || evt.SourceInstance == s.instanceID {
						continue
					}
					collaboration.NotifyRemoteWakeupLocal(evt.Key)
				}
			}
		}()
	})
}

func (s *Service) stopRelayWakeupBridge() {
	if s == nil {
		return
	}
	s.unregisterWakeMu.Lock()
	unreg := s.unregisterWake
	s.unregisterWake = nil
	s.unregisterWakeMu.Unlock()
	if unreg != nil {
		unreg()
	}
}

func (s *Service) startChannelConfigSubscriber() {
	if s.redis == nil {
		return
	}
	s.subscriberOnce.Do(func() {
		go s.channelConfigSubscriberLoop()
	})
}

func (s *Service) channelConfigSubscriberLoop() {
	defer s.configSubActive.Store(false)

	backoff := 200 * time.Millisecond
	const maxBackoff = 5 * time.Second
	for {
		select {
		case <-s.stopCh:
			return
		default:
		}

		subCtx, cancel := context.WithCancel(context.Background())
		stopWatch := make(chan struct{})
		go func() {
			select {
			case <-s.stopCh:
				cancel()
			case <-stopWatch:
			}
		}()

		pubsub := s.redis.Subscribe(subCtx, RedisChannelConfig)
		recvCtx, recvCancel := context.WithTimeout(subCtx, 5*time.Second)
		_, subErr := pubsub.Receive(recvCtx)
		recvCancel()
		if subErr != nil {
			_ = pubsub.Close()
			close(stopWatch)
			cancel()
			s.configSubActive.Store(false)
			if s.stopped.Load() {
				return
			}
			logger.Warnf(context.Background(), "[IM] Channel config Pub/Sub confirmation failed, retrying with periodic DB fallback: %v", subErr)
			timer := time.NewTimer(backoff)
			select {
			case <-s.stopCh:
				timer.Stop()
				return
			case <-timer.C:
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}

		backoff = 200 * time.Millisecond
		s.configSubActive.Store(true)
		messages := pubsub.Channel()
		closed := false
		for !closed {
			select {
			case <-s.stopCh:
				_ = pubsub.Close()
				close(stopWatch)
				cancel()
				return
			case msg, ok := <-messages:
				if !ok {
					closed = true
					break
				}
				var event channelConfigEvent
				if err := json.Unmarshal([]byte(msg.Payload), &event); err != nil {
					logger.Warnf(context.Background(), "[IM] Ignore invalid channel config event: %v", err)
					continue
				}
				if event.ChannelID == "" || event.SourceInstance == s.instanceID {
					continue
				}
				s.reloadChannelFromDB(event.ChannelID, "config event")
			}
		}
		s.configSubActive.Store(false)
		_ = pubsub.Close()
		close(stopWatch)
		cancel()

		timer := time.NewTimer(backoff)
		select {
		case <-s.stopCh:
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (s *Service) invalidateChannelDiscoveryCache(channelID string) {
	if s == nil || channelID == "" {
		return
	}
	if adapter, _, ok := s.GetChannelAdapter(channelID); ok && adapter != nil {
		if invalidator, ok := adapter.(interface{ InvalidateRelayDiscoveryCache() }); ok {
			invalidator.InvalidateRelayDiscoveryCache()
		}
	}
}

func (s *Service) publishChannelConfigChange(channelID string) {
	s.invalidateChannelDiscoveryCache(channelID)
	if s.redis == nil || channelID == "" || s.stopped.Load() {
		return
	}
	payload, err := json.Marshal(channelConfigEvent{
		ChannelID:      channelID,
		SourceInstance: s.instanceID,
	})
	if err != nil {
		return
	}
	if err := s.redis.Publish(context.Background(), RedisChannelConfig, payload).Err(); err != nil {
		// The database is the source of truth. Subscribers also verify freshness
		// on webhook callbacks / leader renewal, so publication is best-effort.
		logger.Warnf(context.Background(), "[IM] Publish channel config event failed for %s: %v", channelID, err)
	}
}

func (s *Service) reloadChannelFromDB(channelID, reason string) {
	fresh, err := s.GetChannelByID(channelID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		s.StopChannel(channelID)
		return
	}
	if err != nil {
		logger.Warnf(context.Background(), "[IM] Reload channel %s after %s failed: %v", channelID, reason, err)
		return
	}
	if !fresh.Enabled {
		s.StopChannel(channelID)
		return
	}
	s.invalidateChannelDiscoveryCache(channelID)
	if _, cached, running := s.GetChannelAdapter(channelID); running && sameChannelRuntimeConfig(cached, fresh) {
		return
	}

	logger.Infof(context.Background(), "[IM] Reloading channel %s after %s", channelID, reason)
	if err := s.StartChannel(fresh); err != nil && !s.stopped.Load() {
		logger.Warnf(context.Background(), "[IM] Reload channel %s after %s failed: %v", channelID, reason, err)
	}
}

// StartChannel creates and registers an adapter for the given channel.
// For WebSocket channels with Redis available, only one instance acquires
// the leader lock and opens the connection; other instances periodically
// retry so they can take over if the leader dies.
func (s *Service) StartChannel(channel *IMChannel) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if s.stopped.Load() {
		return fmt.Errorf("im service is stopped")
	}

	s.mu.Lock()
	s.stopLeaderRetryLocked(channel.ID)
	factory := s.adapterFactories[channel.Platform]
	if factory == nil {
		s.mu.Unlock()
		return fmt.Errorf("no adapter factory for platform: %s", channel.Platform)
	}
	// Detach existing channel if running, then stop it outside s.mu so
	// synchronous socket close / Redis leader release never blocks other channels.
	var existing *channelState
	if cs, ok := s.channels[channel.ID]; ok {
		existing = cs
		delete(s.channels, channel.ID)
	}
	s.mu.Unlock()
	if existing != nil {
		s.finalizeChannelStop(channel.ID, existing, true)
	}

	// Reserve per-(account_id, bot_uid) in-process ownership so two enabled
	// Octo channel rows sharing the same bot cannot start simultaneous
	// Wukong connections and trigger server_disconnect_12 kick loops.
	botHash, conflictChannelID := s.reserveOctoBotInProcess(channel)
	if conflictChannelID != "" {
		logger.Warnf(context.Background(),
			"[IM] Octo channel %s blocked: (account_id, bot_uid) already active on channel %s",
			channel.ID, conflictChannelID)
		return fmt.Errorf("octo channel %s blocked: (account_id, bot_uid) already active on channel %s",
			channel.ID, conflictChannelID)
	}

	// For WebSocket / long-poll channels, try leader election to avoid
	// duplicate connections. Only one instance should actively poll or
	// maintain a persistent connection for each channel.
	if (channel.Mode == "websocket" || channel.Mode == "longpoll") && s.redis != nil {
		acquired := s.tryAcquireWSLeader(channel.ID)
		if !acquired {
			s.releaseOctoBotInProcess(channel.ID, botHash)
			logger.Infof(context.Background(),
				"[IM] Channel %s %s owned by another instance, will retry", channel.ID, channel.Mode)
			s.scheduleWSLeaderRetry(channel)
			return nil
		}
		if botHash != "" && !s.tryAcquireOctoBotLeader(botHash, channel.ID) {
			s.releaseWSLeader(channel.ID)
			s.releaseOctoBotInProcess(channel.ID, botHash)
			logger.Infof(context.Background(),
				"[IM] Octo channel %s (account_id, bot_uid) owned by another active channel/instance, will retry", channel.ID)
			s.scheduleWSLeaderRetry(channel)
			return nil
		}
	}

	return s.startChannelInternal(channel, factory)
}

// startChannelInternal does the actual adapter creation and registration.
func (s *Service) startChannelInternal(channel *IMChannel, factory AdapterFactory) error {
	botHash, _ := octoBotLeaderKey(channel)
	// During a leadership retry the durable channel can have switched to
	// a platform with no local extension. Do not strand the acquired lease.
	if factory == nil {
		s.releaseWSLeader(channel.ID)
		s.releaseOctoBotLeader(botHash, channel.ID)
		s.releaseOctoBotInProcess(channel.ID, botHash)
		return fmt.Errorf("no adapter factory for platform: %s", channel.Platform)
	}
	// Build the message handler that delegates to HandleMessage with this channel's config
	msgHandler := func(msgCtx context.Context, msg *IncomingMessage) error {
		channel.snapshotAdapterIdentity(msg)
		return s.HandleMessage(msgCtx, msg, channel.ID)
	}

	ctx := context.Background()
	adapter, cancelFn, err := factory(ctx, channel, msgHandler)
	// An interface holding a nil pointer must not become a running channel.
	value := reflect.ValueOf(adapter)
	if err == nil && (adapter == nil || (value.Kind() == reflect.Pointer && value.IsNil())) {
		if cancelFn != nil {
			cancelFn()
		}
		err = errors.New("factory returned no adapter")
	}
	if err != nil {
		s.releaseWSLeader(channel.ID) // release lock on failure
		s.releaseOctoBotLeader(botHash, channel.ID)
		s.releaseOctoBotInProcess(channel.ID, botHash)
		return fmt.Errorf("create adapter: %w", err)
	}
	if setter, ok := adapter.(interface {
		SetDeliveredArtifactCleaner(func(context.Context, string, types.MessageArtifact) error)
	}); ok {
		setter.SetDeliveredArtifactCleaner(s.discardIMDeliveredArtifact)
	}
	if setter, ok := adapter.(interface{ SetRedisClient(*redis.Client) }); ok && s.redis != nil {
		setter.SetRedisClient(s.redis)
	}

	// Start leader renewal goroutine for WebSocket / long-poll channels.
	var leaderCancel context.CancelFunc
	if (channel.Mode == "websocket" || channel.Mode == "longpoll") && s.redis != nil {
		leaderCtx, lCancel := context.WithCancel(context.Background())
		leaderCancel = lCancel
		go s.wsLeaderRenewLoop(leaderCtx, channel.ID, botHash)
	}

	s.mu.Lock()
	// Stop() may have drained the channel map while the factory was connecting
	// above, since the factory runs unlocked. Re-check under the lock, otherwise
	// this adapter's long connection would outlive process shutdown.
	if s.stopped.Load() {
		s.mu.Unlock()
		if leaderCancel != nil {
			leaderCancel()
		}
		if cancelFn != nil {
			cancelFn()
		}
		s.releaseWSLeader(channel.ID)
		s.releaseOctoBotLeader(botHash, channel.ID)
		s.releaseOctoBotInProcess(channel.ID, botHash)
		return fmt.Errorf("im service is stopped")
	}
	// Idempotency: another goroutine may have started this channel while
	// factory was running above (factory is called unlocked). Detach the old
	// state before overwriting so its adapter / long connection doesn't leak,
	// without releasing the Redis leader lock owned by the replacement state.
	var replaced *channelState
	if existing, ok := s.channels[channel.ID]; ok {
		replaced = existing
	}
	s.channels[channel.ID] = &channelState{
		Channel:      channel,
		Adapter:      adapter,
		Cancel:       cancelFn,
		leaderCancel: leaderCancel,
	}
	s.mu.Unlock()
	if replaced != nil {
		s.finalizeChannelStop(channel.ID, replaced, false)
	}
	if r, ok := adapter.(teamRecoveryReceiver); ok && channel.isOcto() {
		r.SetTeamRecoveryHandler(func(ctx context.Context, msg *IncomingMessage, id string) error {
			return s.resumeOctoTeam(ctx, adapter, channel.ID, msg, id)
		}, func(ctx context.Context, id string) bool { return s.teamLeaseReady(ctx, channel.TenantID, id) })
	}
	if channel.isOcto() {
		s.octoRecoveryOnce.Do(func() { go s.octoTaskRecoveryLoop() })
	}

	return nil
}

// StopChannel stops and removes a running channel.
func (s *Service) StopChannel(channelID string) {
	s.mu.Lock()
	s.stopLeaderRetryLocked(channelID)
	var cs *channelState
	if existing, ok := s.channels[channelID]; ok {
		cs = existing
		delete(s.channels, channelID)
	}
	s.mu.Unlock()
	if cs != nil {
		s.finalizeChannelStop(channelID, cs, true)
	}
}

func (s *Service) stopLeaderRetryLocked(channelID string) {
	if retry, ok := s.leaderRetries[channelID]; ok {
		retry.cancel()
		delete(s.leaderRetries, channelID)
	}
}

// finalizeChannelStop cancels a detached channel's runtime and optionally
// releases its Redis leader lock. Must be called without holding s.mu because
// WebSocket stop functions may wait briefly for the underlying socket to close.
func (s *Service) finalizeChannelStop(channelID string, cs *channelState, releaseLeader bool) {
	if cs == nil {
		return
	}
	if cs.leaderCancel != nil {
		cs.leaderCancel()
	}
	if cs.Cancel != nil {
		cs.Cancel()
	}
	if !releaseLeader {
		return
	}
	botHash, _ := octoBotLeaderKey(cs.Channel)
	s.releaseOctoBotInProcess(channelID, botHash)
	// For long-poll channels, do NOT release the leader lock immediately.
	// Let it expire naturally via TTL so the old poll goroutine has time to
	// fully drain before another instance takes over. This prevents a brief
	// dual-writer window where both old and new instances process messages.
	// For websocket channels, the connection closes synchronously above, so
	// immediate release is safe.
	if cs.Channel != nil && cs.Channel.Mode == "longpoll" {
		logger.Infof(context.Background(), "[IM] Stopped longpoll channel: id=%s (leader lock will expire via TTL)", channelID)
	} else {
		s.releaseWSLeader(channelID)
		s.releaseOctoBotLeader(botHash, channelID)
		logger.Infof(context.Background(), "[IM] Stopped channel: id=%s", channelID)
	}
}

// ── WebSocket leader election ───────────────────────────────────────────────

// tryAcquireWSLeader attempts to acquire the Redis lock for a WebSocket channel.
// Returns true if this instance is now the leader.
func (s *Service) tryAcquireWSLeader(channelID string) bool {
	if s.redis == nil {
		return true // single-instance mode: always leader
	}
	key := RedisKeyLeader + channelID
	ok, err := s.redis.SetNX(context.Background(), key, s.instanceID, wsLeaderTTL).Result()
	if err != nil {
		logger.Warnf(context.Background(), "[IM] Redis leader election failed for %s: %v; connection will retry without taking leadership", channelID, err)
		return false
	}
	return ok
}

// releaseWSLeader releases the Redis leader lock for a WebSocket channel,
// but only if this instance owns it.
func (s *Service) releaseWSLeader(channelID string) {
	if s.redis == nil {
		return
	}
	key := RedisKeyLeader + channelID
	// The shared Redis helper owns a package-level compare-and-delete script.
	if _, err := redislock.Release(context.Background(), s.redis, key, s.instanceID); err != nil {
		logger.Warnf(context.Background(), "[IM] Leader release failed for %s: %v", channelID, err)
	}
}

// wsLeaderRenewLoop periodically refreshes the leader lock TTL.
// Stops when ctx is cancelled (channel stopped) or if the lock is lost.
func (s *Service) wsLeaderRenewLoop(ctx context.Context, channelID, botHash string) {
	key := RedisKeyLeader + channelID
	ticker := time.NewTicker(wsLeaderRenewInterval)
	defer ticker.Stop()
	lastDBCheck := time.Now()

	for {
		select {
		case <-ticker.C:
			// Compare ownership and renew atomically using the shared Lua script.
			renewed, err := redislock.Renew(ctx, s.redis, key, s.instanceID, wsLeaderTTL)
			if err == nil && renewed && botHash != "" {
				renewed, err = redislock.Renew(ctx, s.redis, redisKeyOctoBotLeader+botHash, s.octoBotLeaderToken(channelID), wsLeaderTTL)
			}
			if err != nil || !renewed {
				logger.Warnf(context.Background(),
					"[IM] Lost leadership for channel %s, stopping adapter and scheduling recovery", channelID)
				s.handleWSLeadershipLoss(channelID)
				return
			}
			// When Redis channel config Pub/Sub is actively subscribed, durable
			// mutations are pushed immediately across replicas; relax the
			// periodic DB fallback check to wsLeaderFallbackDBCheckInterval
			// instead of polling im_channels every 5 seconds.
			if s.configSubActive.Load() && time.Since(lastDBCheck) < wsLeaderFallbackDBCheckInterval {
				continue
			}
			lastDBCheck = time.Now()
			// Still the leader — verify the channel is still active. A
			// delete/disable is served by whichever instance got the HTTP
			// request; without this check the leader would keep the long
			// connection open until process restart. The renew interval
			// bounds the worst-case lag.
			ch, err := s.GetChannelByID(channelID)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				logger.Infof(context.Background(),
					"[IM] Channel %s deleted; leader stepping down", channelID)
				s.StopChannel(channelID)
				return
			}
			if err != nil {
				// Transient DB error — don't stop a possibly-healthy channel
				// on a DB hiccup. Skip this round; the next renewal re-checks.
				logger.Warnf(context.Background(),
					"[IM] DB check failed for channel %s during leader renewal: %v (skipping this round)", channelID, err)
				continue
			}
			if !ch.Enabled {
				logger.Infof(context.Background(),
					"[IM] Channel %s disabled; leader stepping down", channelID)
				s.StopChannel(channelID)
				return
			}
			_, cached, running := s.GetChannelAdapter(channelID)
			if !running {
				return
			}
			if !sameChannelRuntimeConfig(cached, ch) {
				logger.Infof(context.Background(),
					"[IM] Channel %s config changed; rebuilding runtime", channelID)
				// StartChannel synchronously stops the old runtime, releases its
				// lease, and then competes to start the fresh configuration. Return
				// because the old renewal context has been cancelled.
				if err := s.StartChannel(ch); err != nil && !s.stopped.Load() {
					logger.Warnf(context.Background(),
						"[IM] Rebuild changed channel %s failed: %v", channelID, err)
				}
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// handleWSLeadershipLoss tears down the adapter that no longer owns its lease
// and puts the enabled channel back into the existing takeover loop. The retry
// loop re-reads the durable channel row before reconnecting, so a concurrent
// delete, disable, or config update cannot resurrect a stale runtime.
func (s *Service) handleWSLeadershipLoss(channelID string) {
	_, channel, running := s.GetChannelAdapter(channelID)
	if !running || channel == nil {
		return
	}

	s.StopChannel(channelID)
	if s.stopped.Load() {
		return
	}
	s.scheduleWSLeaderRetry(channel)
}

func (s *Service) scheduleWSLeaderRetry(channel *IMChannel) {
	retryCtx, cancel := context.WithCancel(context.Background())
	state := &leaderRetryState{cancel: cancel}
	s.mu.Lock()
	if existing, ok := s.leaderRetries[channel.ID]; ok {
		existing.cancel()
	}
	if s.stopped.Load() {
		s.mu.Unlock()
		cancel()
		return
	}
	s.leaderRetries[channel.ID] = state
	s.mu.Unlock()
	go s.wsLeaderRetryLoop(retryCtx, channel, state)
}

// wsLeaderRetryLoop periodically tries to acquire the WebSocket leader lock.
// When it succeeds, it starts the channel adapter. A per-channel retry state
// ensures repeated config events cannot accumulate duplicate retry goroutines.
func (s *Service) wsLeaderRetryLoop(ctx context.Context, channel *IMChannel, state *leaderRetryState) {
	ticker := time.NewTicker(wsLeaderRetryInterval)
	defer ticker.Stop()
	defer func() {
		s.mu.Lock()
		if s.leaderRetries[channel.ID] == state {
			delete(s.leaderRetries, channel.ID)
		}
		s.mu.Unlock()
	}()

	for {
		select {
		case <-ticker.C:
			// Check if channel is already running (another goroutine may have started it).
			if _, _, ok := s.GetChannelAdapter(channel.ID); ok {
				return
			}
			if s.tryAcquireWSLeader(channel.ID) {
				// Re-check the DB before starting: the channel may have been
				// deleted or disabled on another instance while we waited for
				// leadership. The in-memory `channel` is a startup snapshot and
				// won't reflect that, so without this guard we'd resurrect a
				// stopped channel (and reopen its long connection).
				fresh, err := s.GetChannelByID(channel.ID)
				if errors.Is(err, gorm.ErrRecordNotFound) {
					// Channel was actually deleted — give up for good.
					s.releaseWSLeader(channel.ID)
					logger.Infof(context.Background(),
						"[IM] Channel %s deleted while waiting for leadership; aborting leader takeover", channel.ID)
					return
				}
				if err != nil {
					// Transient DB error — don't make a destructive decision.
					// Release the lock for this round and retry on the next tick.
					s.releaseWSLeader(channel.ID)
					logger.Warnf(context.Background(),
						"[IM] DB check failed for channel %s during leader takeover: %v (will retry)", channel.ID, err)
					continue
				}
				if !fresh.Enabled {
					s.releaseWSLeader(channel.ID)
					logger.Infof(context.Background(),
						"[IM] Channel %s disabled while waiting for leadership; aborting leader takeover", channel.ID)
					return
				}
				channel = fresh // use latest config (credentials/mode may have changed)
				botHash, conflictChannelID := s.reserveOctoBotInProcess(channel)
				if conflictChannelID != "" {
					s.releaseWSLeader(channel.ID)
					logger.Warnf(context.Background(),
						"[IM] Octo channel %s retry skipped: (account_id, bot_uid) already active on channel %s",
						channel.ID, conflictChannelID)
					continue
				}
				if botHash != "" && !s.tryAcquireOctoBotLeader(botHash, channel.ID) {
					s.releaseWSLeader(channel.ID)
					s.releaseOctoBotInProcess(channel.ID, botHash)
					continue
				}
				logger.Infof(context.Background(),
					"[IM] Acquired leadership for channel %s, starting adapter", channel.ID)
				s.mu.RLock()
				factory := s.adapterFactories[channel.Platform]
				s.mu.RUnlock()
				if err := s.startChannelInternal(channel, factory); err != nil {
					logger.Warnf(context.Background(),
						"[IM] Failed to start channel %s after acquiring leadership: %v", channel.ID, err)
				}
				return
			}
		case <-ctx.Done():
			return
		case <-s.stopCh:
			return
		}
	}
}
