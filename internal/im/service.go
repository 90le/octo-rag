package im

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/logger"
	mcppkg "github.com/Tencent/WeKnora/internal/mcp"
	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

const (
	imNoAnswerFallback  = types.IMNoAnswerFallback
	imErrorFallback     = types.IMErrorFallback
	imCancelledFallback = types.IMCancelledFallback

	// dedupTTL is how long processed message IDs are retained.
	dedupTTL = 5 * time.Minute
	// dedupCleanupInterval is how often the dedup map is cleaned.
	dedupCleanupInterval = 1 * time.Minute
	// maxContentLength is the maximum allowed message content length.
	maxContentLength = 4096
	// maxQuoteContentLength is the max runes to include from a quoted message.
	maxQuoteContentLength = 500
	// maxIMAttachmentBytes bounds an attachment buffered for IM Q&A.
	maxIMAttachmentBytes = 32 << 20 // 32 MiB
	// maxIMVisionAttachmentBytes prevents large images from expanding into an oversized data URI.
	maxIMVisionAttachmentBytes = 8 << 20 // 8 MiB
	// maxIMAttachmentLines matches the legacy attachment prompt limit.
	maxIMAttachmentLines = 500
	// maxIMAttachmentContentBytes bounds parsed text persisted in the IM message and injected into QA.
	maxIMAttachmentContentBytes = 32 << 10 // 32 KiB
	// imAttachmentReadTimeout bounds downloading and parsing before the QA request runs.
	imAttachmentReadTimeout = time.Minute
	// streamFlushInterval is how often buffered stream content is flushed to the IM platform.
	// This prevents API rate-limiting while keeping perceived latency low.
	streamFlushInterval = 300 * time.Millisecond
	// agentCompleteWaitTimeout bounds how long IM waits for EventAgentComplete after
	// the final answer stream finishes, preventing indefinite hangs while giving
	// complex multi-file turns enough time to finish persistence.
	agentCompleteWaitTimeout = 30 * time.Second
)

const (
	// wsLeaderTTL is the TTL for the Redis key used for WebSocket leader election.
	wsLeaderTTL = 15 * time.Second
	// wsLeaderRenewInterval is how often the leader renews its lock.
	wsLeaderRenewInterval = 5 * time.Second
	// wsLeaderFallbackDBCheckInterval bounds the durable DB reconciliation
	// cadence in wsLeaderRenewLoop while Redis channel config Pub/Sub is active.
	wsLeaderFallbackDBCheckInterval = 60 * time.Second
	// wsLeaderRetryInterval is how often non-leader instances try to acquire the lock.
	wsLeaderRetryInterval = 10 * time.Second
	// stopMarkerTTL is the TTL for cross-instance /stop markers in Redis.
	stopMarkerTTL = 30 * time.Second
	// stopPollInterval is how often in-flight workers check for remote /stop signals.
	stopPollInterval = 500 * time.Millisecond
)

// ── Redis key prefixes ──────────────────────────────────────────────────────
// All IM-related Redis keys are defined here for discoverability and to avoid
// scattered string literals across multiple files.
const (
	RedisKeyLeader     = "im:ws:leader:"    // + channelID — WebSocket leader election
	RedisKeyDedup      = "im:dedup:"        // + messageID — message deduplication
	RedisKeyStop       = "im:stop:"         // + userKey   — cross-instance /stop marker (pre-execution)
	RedisKeyInflight   = "im:inflight:"     // + userKey   — maps userKey → sessionID:messageID for cross-instance /stop
	RedisKeyQueueUser  = "im:queue:user:"   // + userKey   — global per-user queue counter
	RedisKeyRateLimit  = "im:ratelimit:"    // + key       — sliding-window rate limiting
	RedisKeyGlobalGate = "im:global:active" // global concurrent worker counter
	// RedisChannelConfig broadcasts durable im_channels mutations so every
	// application replica invalidates its local adapter/config snapshot.
	RedisChannelConfig = "im:channel:config"
	// RedisChannelOctoTaskStopPrefix broadcasts durable Octo task stop barriers
	// so workers cancel in <50ms without 200ms per-task DB polling.
	RedisChannelOctoTaskStopPrefix = "im:octo:task:stop:"
	// RedisChannelRelayWakeup bridges untrusted WS relay wakeup hints across
	// replicas so remote waiters run verified SyncReplies immediately.
	RedisChannelRelayWakeup = "im:octo:relay:wakeup"
	// RedisKeyOctoTaskRecoveryLeader elects a single recovery sweeper across
	// replicas so N instances do not stampede octo_task_refs every 15s.
	RedisKeyOctoTaskRecoveryLeader = "im:octo:task:recovery:leader"
	// RedisChannelTurnReleasePrefix notifies waiting replicas when a session
	// turn lock is released so cross-instance FIFO handoff wakes promptly.
	RedisChannelTurnReleasePrefix = "im:turn:release:"

	defaultRateLimitWindow      = 60 * time.Second
	defaultRateLimitMaxRequests = 10
)

// ErrChannelDisabled reports that a channel row exists but is disabled, so
// callers can tell it apart from a missing channel or a transient failure.
var ErrChannelDisabled = errors.New("channel is disabled")

// ErrUnsupportedPlatform marks a permanent callback failure for a historical channel.
var ErrUnsupportedPlatform = errors.New("channel platform is no longer supported")

// SupportedPlatforms lists the platform IDs accepted for new channels and callbacks.
func SupportedPlatforms() map[string]bool {
	return map[string]bool{"octo": true, "wecom": true, "feishu": true, "lark": true}
}

// EnsureCallbackAdapter rejects retired platforms before lazy startup. Read only
// the platform here. EnsureChannelAdapter still verifies the full durable row
// and invalidates stale runtimes, including after a concurrent deletion.
func (s *Service) EnsureCallbackAdapter(channelID string) (Adapter, *IMChannel, error) {
	var row IMChannel
	err := s.db.Select("platform").Where("id = ? AND deleted_at IS NULL", channelID).First(&row).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			s.StopChannel(channelID)
		}
		return nil, nil, err
	}
	if !SupportedPlatforms()[row.Platform] {
		return nil, nil, ErrUnsupportedPlatform
	}
	return s.EnsureChannelAdapter(channelID)
}

// channelState holds runtime state for a running IM channel.
type channelState struct {
	Channel      *IMChannel
	Adapter      Adapter
	Cancel       context.CancelFunc // for stopping websocket goroutines
	leaderCancel context.CancelFunc // stops the leader renewal goroutine (nil if not leader)
}

type leaderRetryState struct {
	cancel context.CancelFunc
}

type channelConfigEvent struct {
	ChannelID      string `json:"channel_id"`
	SourceInstance string `json:"source_instance"`
}

// AdapterFactory creates an Adapter from an IMChannel configuration.
// The second return value is an optional cleanup function (e.g., for stopping websocket connections).
type AdapterFactory func(ctx context.Context, channel *IMChannel, msgHandler func(ctx context.Context, msg *IncomingMessage) error) (Adapter, context.CancelFunc, error)

// inflightEntry tracks a running QA request, keyed by userKey in the inflight map.
type inflightEntry struct {
	native    *nativeRun
	sessionID string
	cancel    context.CancelFunc
	target    atomic.Pointer[inflightTarget]
}

type inflightTarget struct {
	sessionID, assistantMessageID string
	endRenewal                    context.CancelFunc
}

// Service orchestrates IM message handling:
// 1. Receives a unified IncomingMessage from an Adapter
// 2. Resolves or creates a WeKnora session for the IM channel
// 3. Dispatches slash-commands (/help, /kb, /clear, etc.) without entering QA
// 4. Calls the WeKnora QA pipeline for normal messages
// 5. Collects the streaming answer and sends it back via the Adapter
type Service struct {
	db             *gorm.DB
	sessionService interfaces.SessionService
	messageService interfaces.MessageService
	tenantService  interfaces.TenantService
	agentService   interfaces.CustomAgentService
	relayModels    interfaces.ModelService

	// knowledgeService is used for saving IM file messages to knowledge bases.
	knowledgeService interfaces.KnowledgeService

	// kbService is used by slash-commands (/info) to list and inspect knowledge bases.
	kbService      interfaces.KnowledgeBaseService
	kbShareService interfaces.KBShareService

	// oauthManager builds MCP OAuth authorization URLs so IM users can authorize
	// OAuth-enabled MCP services out-of-band (IM cannot resolve the in-conversation
	// prompt). May be nil, in which case a generic console hint is shown instead.
	oauthManager *mcppkg.OAuthManager

	// streamManager writes/reads QA events for distributed stop detection,
	// consistent with the web StopSession mechanism. May be nil in Lite mode
	// (but NewStreamManager always returns at least a memory implementation).
	streamManager interfaces.StreamManager

	// defaultFileSvc is the process-wide storage backend (STORAGE_TYPE / env).
	// Used when tenant StorageEngineConfig cannot build a service for the URL scheme.
	defaultFileSvc       interfaces.FileService
	artifactCollector    imArtifactCollector
	projectTurns         imProjectTurnRuntime
	octoBusiness         OctoBusinessPort
	octoIntegration      OctoIntegrationPort
	selectIMEnvironment  func(context.Context, []string) (context.Context, error)
	previewIMEnvironment func(context.Context, *types.CustomAgent, []string, bool) bool
	officePDF            officePDFRenderer
	documentReader       interfaces.DocumentReader
	storageResolver      interfaces.StorageBackendResolver
	resourceCatalog      interfaces.ResourceCatalog

	// cmdRegistry holds all registered slash-commands.
	cmdRegistry *CommandRegistry

	// channels maps channel ID -> running channel state
	channels      map[string]*channelState
	leaderRetries map[string]*leaderRetryState
	mu            sync.RWMutex

	// adapterFactories maps platform name -> factory function
	adapterFactories map[string]AdapterFactory

	// processedMsgs tracks recently processed message IDs to prevent duplicate handling.
	processedMsgs sync.Map

	// rateLimiter enforces per-user sliding window rate limiting.
	// Uses Redis ZSET when available, falls back to local sliding window.
	rateLimiter  *ratelimit.Limiter
	rateLimitMax int

	// inflight tracks in-progress QA requests, keyed by userKey
	// ("channelID:userID:chatID"). Allows /stop to abort a running request
	// on this instance and look up (sessionID, messageID) for StreamManager.
	inflight          sync.Map // userKey -> *inflightEntry
	octoTeams         sync.Map // opaque handle -> *octoTeamTurn, live only
	localTurnLocks    imTurnLocks
	steerMu           sync.Mutex
	activeSteers      map[string]*activeSteerTurn
	sessionProgressMu sync.RWMutex
	sessionProgress   map[string]SessionQueueProgress
	sandboxDrains     atomic.Int32
	quarantinedTurns  sync.Map
	octoTaskClock     func() time.Time
	octoTaskLeaseTTL  time.Duration
	octoHeartbeatTTL  time.Duration
	octoRecoveryTTL   time.Duration
	octoStopPollTTL   time.Duration
	octoRecoveryOnce  sync.Once
	octoTaskStopMu    sync.Mutex
	octoTaskStopSubs  map[string]map[chan struct{}]struct{}
	octoStopSubOnce   sync.Once
	relayWakeOnce     sync.Once
	unregisterWakeMu  sync.Mutex
	unregisterWake    func()

	// qaQueue manages bounded queuing and worker-pool execution of QA requests,
	// providing backpressure to protect downstream LLM resources.
	qaQueue *qaQueue
	// drainTimeout bounds how long Service.Stop waits for in-flight QA tasks
	// to finish before cancelling runCtx and releasing WS leader locks.
	drainTimeout time.Duration

	// redis is the optional Redis client for distributed state (dedup, rate
	// limiting, leader election, cross-instance /stop). When nil the service
	// falls back to local in-memory state (single-instance / Lite mode).
	redis *redis.Client

	// instanceID uniquely identifies this service instance for leader election.
	instanceID string

	stopCh          chan struct{}
	stopOnce        sync.Once
	subscriberOnce  sync.Once
	configSubActive atomic.Bool
	stopped         atomic.Bool
}

// makeUserKey builds the canonical key used to identify a user's request
// across the queue, inflight map, and /stop command.
// threadID should only be non-empty when channel.SessionMode == "thread";
// callers must guard this to avoid leaking thread scope into user-mode keys.

// resolveIMConfig extracts IM tuning parameters from the application config,
// falling back to built-in defaults for any zero/nil values.
func resolveIMConfig(appCfg *config.Config) (workers, maxQueue, maxPerUser, globalMaxWorkers int, rlWindow time.Duration, rlMax int) {
	workers = defaultWorkers
	maxQueue = defaultMaxQueueSize
	maxPerUser = defaultMaxPerUser
	rlWindow = defaultRateLimitWindow
	rlMax = defaultRateLimitMaxRequests

	if appCfg == nil || appCfg.IM == nil {
		return
	}
	im := appCfg.IM
	if im.Workers > 0 {
		workers = im.Workers
	}
	if im.MaxQueueSize > 0 {
		maxQueue = im.MaxQueueSize
	}
	if im.MaxPerUser > 0 {
		maxPerUser = im.MaxPerUser
	}
	if im.GlobalMaxWorkers > 0 {
		globalMaxWorkers = im.GlobalMaxWorkers
	}
	if im.RateLimitWindow > 0 {
		rlWindow = im.RateLimitWindow
	}
	if im.RateLimitMax > 0 {
		rlMax = im.RateLimitMax
	}
	return
}

// RuntimeQueueSnapshot reports this process only; it contains no request identities.
func (s *Service) RuntimeQueueSnapshot() (QueueMetrics, int, int, bool) {
	if s == nil || s.qaQueue == nil {
		return QueueMetrics{}, 0, 0, false
	}
	return s.qaQueue.Metrics(), s.qaQueue.workers, s.qaQueue.maxSize, true
}

// NewService creates a new IM service.
// redisClient may be nil — in that case the service falls back to local
// in-memory state (Lite / single-instance mode).
// cfg may be nil — in that case built-in defaults are used.
func NewService(
	db *gorm.DB,
	sessionService interfaces.SessionService,
	messageService interfaces.MessageService,
	tenantService interfaces.TenantService,
	agentService interfaces.CustomAgentService,
	knowledgeService interfaces.KnowledgeService,
	kbService interfaces.KnowledgeBaseService,
	streamManager interfaces.StreamManager,
	defaultFileSvc interfaces.FileService,
	documentReader interfaces.DocumentReader,
	oauthManager *mcppkg.OAuthManager,
	redisClient *redis.Client,
	appCfg *config.Config,
	storageResolver interfaces.StorageBackendResolver,
	resourceCatalog interfaces.ResourceCatalog,
	kbShareService interfaces.KBShareService,
) *Service {
	// Resolve IM configuration with defaults.
	workers, maxQueue, maxPerUser, globalMaxWorkers, rlWindow, rlMax := resolveIMConfig(appCfg)

	// Build command registry.
	registry := NewCommandRegistry()
	registry.Register(newHelpCommand(registry))
	registry.Register(newInfoCommand(kbService))
	registry.Register(newSearchCommand(sessionService, kbService))
	registry.Register(newStopCommand())
	registry.Register(statusCommand{})
	registry.Register(newClearCommand())
	registry.Register(&NewSessionCommand{})

	instanceID := uuid.New().String()
	s := &Service{
		db:               db,
		sessionService:   sessionService,
		messageService:   messageService,
		tenantService:    tenantService,
		agentService:     agentService,
		knowledgeService: knowledgeService,
		kbService:        kbService,
		streamManager:    streamManager,
		defaultFileSvc:   defaultFileSvc,
		documentReader:   documentReader,
		storageResolver:  storageResolver,
		resourceCatalog:  resourceCatalog,
		kbShareService:   kbShareService,
		oauthManager:     oauthManager,
		cmdRegistry:      registry,
		channels:         make(map[string]*channelState),
		leaderRetries:    make(map[string]*leaderRetryState),
		adapterFactories: make(map[string]AdapterFactory),
		rateLimiter:      ratelimit.New(redisClient, RedisKeyRateLimit, rlWindow, instanceID),
		rateLimitMax:     rlMax,
		redis:            redisClient,
		instanceID:       instanceID,
		stopCh:           make(chan struct{}),
	}

	// Initialize the QA worker pool and bounded queue.
	s.qaQueue = newQAQueue(workers, maxQueue, maxPerUser, globalMaxWorkers, s.executeQARequest, redisClient)
	s.qaQueue.Start(s.stopCh)

	// Start periodic cleanup loops.
	// Dedup cleanup is only needed in single-instance mode (local sync.Map);
	// when Redis handles dedup, the TTL on Redis keys handles expiry automatically.
	if redisClient == nil {
		go s.dedupCleanupLoop()
	}
	go s.rateLimiter.StartCleanup(s.stopCh)

	if redisClient != nil {
		s.startRelayWakeupBridge()
		s.ensureOctoTaskStopSubscriber()
		globalInfo := "unlimited"
		if globalMaxWorkers > 0 {
			globalInfo = fmt.Sprintf("%d", globalMaxWorkers)
		}
		logger.Infof(context.Background(), "[IM] Multi-instance mode enabled (instance=%s, workers=%d, queue=%d, global_max=%s)",
			s.instanceID[:8], workers, maxQueue, globalInfo)
	} else {
		logger.Infof(context.Background(), "[IM] Single-instance mode (no Redis, workers=%d, queue=%d)",
			workers, maxQueue)
	}

	return s
}

// RegisterAdapterFactory registers a factory for creating adapters for a given platform.
func (s *Service) RegisterAdapterFactory(platform string, factory AdapterFactory) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adapterFactories[platform] = factory
}

type inboundStopper interface {
	StopInbound()
}

func (s *Service) effectiveDrainTimeout() time.Duration {
	if s != nil && s.drainTimeout > 0 {
		return s.drainTimeout
	}
	return defaultDrainTimeout
}

// SetDrainTimeout overrides the graceful shutdown drain timeout (primarily for tests).
func (s *Service) SetDrainTimeout(d time.Duration) {
	if s != nil {
		s.drainTimeout = d
	}
}

// Stop gracefully shuts down the service:
// 1. Stop new inbound message intake and leader retries without cancelling runCtx.
// 2. Close the QA queue and wait for in-flight QA turns to drain gracefully.
// 3. Only after drain completes (or times out), cancel runCtx and release WS leader locks.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		s.stopped.Store(true)
		s.mu.Lock()
		for id, retry := range s.leaderRetries {
			retry.cancel()
			delete(s.leaderRetries, id)
		}
		activeChannels := make([]*channelState, 0, len(s.channels))
		for _, cs := range s.channels {
			activeChannels = append(activeChannels, cs)
		}
		s.mu.Unlock()
		for _, cs := range activeChannels {
			if cs != nil && cs.Adapter != nil {
				if stopper, ok := cs.Adapter.(inboundStopper); ok {
					stopper.StopInbound()
				}
			}
		}
		if s.qaQueue != nil {
			drained := s.qaQueue.StopWithTimeout(s.effectiveDrainTimeout())
			if !drained {
				logger.Warnf(context.Background(), "[IM] QA queue graceful drain timed out after %s; cancelling remaining in-flight tasks", s.effectiveDrainTimeout())
				s.qaQueue.cancelQueued()
				s.inflight.Range(func(_, val any) bool {
					if entry, ok := val.(*inflightEntry); ok && entry.cancel != nil {
						entry.cancel()
					}
					return true
				})
			}
		}
		close(s.stopCh)
		s.stopRelayWakeupBridge()
		s.mu.Lock()
		stoppedChannels := make(map[string]*channelState, len(s.channels))
		for id, cs := range s.channels {
			stoppedChannels[id] = cs
			delete(s.channels, id)
		}
		s.mu.Unlock()
		for id, cs := range stoppedChannels {
			s.finalizeChannelStop(id, cs, true)
		}
	})
}
