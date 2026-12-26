package im

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/skills"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/brand"
	"github.com/Tencent/WeKnora/internal/common/redislock"
	"github.com/Tencent/WeKnora/internal/config"
	apperrors "github.com/Tencent/WeKnora/internal/errors"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/infrastructure/docparser"
	"github.com/Tencent/WeKnora/internal/logger"
	mcppkg "github.com/Tencent/WeKnora/internal/mcp"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/ratelimit"
	"github.com/Tencent/WeKnora/internal/storageurl"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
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

// imCitationTagRe matches inline citation tags produced by the agent pipeline.
// These tags are rendered as interactive UI in the web frontend but are meaningless
// in IM platforms, so they must be stripped before sending.
var imCitationTagRe = regexp.MustCompile(`<(?:kb|web)\b[^>]*/?>`)

// stripIMCitationTags removes <kb .../> and <web .../> inline citation tags from s.
func stripIMCitationTags(s string) string {
	return imCitationTagRe.ReplaceAllString(s, "")
}

// imageXMLBlockRe matches <image ...>...</image> blocks produced by
// EnrichContentWithImageInfo in the RAG context pipeline. These blocks contain
// metadata for the LLM and must be stripped before sending to IM platforms.
var imageXMLBlockRe = regexp.MustCompile(`(?s)<image\b[^>]*>.*?</image>`)

// imageOriginalRe extracts the original markdown image syntax from <image_original> tags.
var imageOriginalRe = regexp.MustCompile(`<image_original>(.*?)</image_original>`)

// stripImageXMLTags collapses <image> blocks back to plain markdown.
// Extracts the original ![alt](url) from <image_original> when present,
// otherwise drops the block entirely.
func stripImageXMLTags(s string) string {
	return imageXMLBlockRe.ReplaceAllStringFunc(s, func(block string) string {
		if m := imageOriginalRe.FindStringSubmatch(block); len(m) > 1 {
			return m[1]
		}
		return ""
	})
}

// rewriteStorageURLs replaces all storage references in content with HTTP URLs
// so IM clients — which cannot attach WeKnora credentials to an image fetch —
// can render them. See internal/storageurl for the shared implementation.
func rewriteStorageURLs(ctx context.Context, content string, resolver *storageurl.FileServiceResolver) string {
	if resolver == nil {
		return content
	}
	return storageurl.Rewrite(ctx, content, resolver, "IM")
}

// ── Streaming holdback helpers ──
// During streaming, content is flushed in 300ms batches. A storage reference or
// an XML tag may be split across two batches. These helpers detect incomplete
// patterns at the end of a chunk so the caller can hold them back until the
// next flush completes them.

// incompleteXMLTagRe matches the opening of an <image…>, <kb…>, or <web…> tag
// that reaches the end of the string without a closing '>'.
var incompleteXMLTagRe = regexp.MustCompile(
	`<(?:image|image_original|image_caption|image_ocr|kb|web)[^>]*$`,
)

// findIncompleteXMLTag returns the byte offset of a potentially truncated XML
// tag at the tail of s, or -1 if none.
func findIncompleteXMLTag(s string) int {
	loc := incompleteXMLTagRe.FindStringIndex(s)
	if loc == nil {
		return -1
	}
	return loc[0]
}

// holdbackCutoff returns the earliest incomplete-pattern offset at the tail of
// chunk, or len(chunk) if the chunk is safe to flush entirely.
func holdbackCutoff(chunk string) int {
	cutoff := storageurl.HoldbackCutoff(chunk)
	if idx := findIncompleteXMLTag(chunk); idx >= 0 && idx < cutoff {
		cutoff = idx
	}
	return cutoff
}

// formatIMOutboundAnswer strips thinking/tool blocks and applies IM content cleanup.
func formatIMOutboundAnswer(ctx context.Context, raw string, resolver *storageurl.FileServiceResolver) string {
	return cleanIMContent(ctx, FormatIMDisplayContent(raw, StreamDisplayFinal), resolver)
}

func (s *Service) formatIMStreamFinal(
	ctx context.Context, parts IMStreamParts, refs []*types.SearchResult, resolver *storageurl.FileServiceResolver,
) string {
	answer := s.appendOctoSources(ctx, FormatIMFinalFromParts(parts), refs)
	return cleanIMContent(ctx, answer, resolver)
}

// formatIMOutboundAnswerOrFallback guarantees that cleanup cannot turn a
// non-empty model payload (for example, a think-only response) into an empty IM
// message. Callers may pass imErrorFallback or imCancelledFallback as raw when
// QA itself failed or was stopped.
func formatIMOutboundAnswerOrFallback(
	ctx context.Context,
	raw string,
	resolver *storageurl.FileServiceResolver,
) string {
	content := formatIMOutboundAnswer(ctx, raw, resolver)
	if strings.TrimSpace(content) == "" {
		content = imNoAnswerFallback
	}
	return appendSandboxUnavailableNotice(ctx, content)
}

// imOutboundContext keeps values from ctx but drops cancellation. /stop cancels
// the QA request; Feishu CardKit calls honor that deadline and would otherwise
// leave the thinking placeholder on screen.
func imOutboundContext(ctx context.Context) context.Context {
	return context.WithoutCancel(ctx)
}

var errAgentExecutionFailed = errors.New("agent execution failed")

// imQAFailureReply maps a QA error onto the user-visible IM fallback text.
func imQAFailureReply(err error) string {
	if errors.Is(err, types.ErrAgentNoProgress) {
		return "连续尝试没有推进当前目标，已暂停。请补充资料或调整要求后继续。"
	}
	if err == nil {
		return imNoAnswerFallback
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return imCancelledFallback
	}
	return imErrorFallback
}

func imQAFailureReplyForContext(ctx context.Context, err error) string {
	answer := imQAFailureReply(err)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if ok && (grant.AllowShell || grant.AllowSkills || grant.AllowProject) &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return answer + "\n未完成的沙箱临时文件可能丢失；已交付的文件不受影响。"
	}
	return answer
}

// cleanIMContent applies all IM-specific content transformations:
//  1. Collapse <image> XML blocks back to plain markdown
//  2. Strip <kb/> and <web/> citation tags
//  3. Rewrite storage references to HTTP URLs using their owning storage instance
func cleanIMContent(ctx context.Context, content string, resolver *storageurl.FileServiceResolver) string {
	content = stripImageXMLTags(content)
	content = stripIMCitationTags(content)
	if resolver != nil {
		resolver.WithContext(ctx)
	}
	content = rewriteStorageURLs(ctx, content, resolver)
	return content
}

// newIMFileServiceResolver builds a per-message storage backend resolver. The
// cache lives for one cleanIMContent / outbound message so a long answer does
// not re-create an SDK client for every reference.
func newIMFileServiceResolver(
	tenant *types.Tenant,
	defaultSvc interfaces.FileService,
	storageResolvers ...interfaces.StorageBackendResolver,
) *storageurl.FileServiceResolver {
	return storageurl.NewFileServiceResolver(tenant, defaultSvc, storageResolvers...)
}

// Every platform and output mode uses the same resource-aware resolver. Keep
// it scoped to the reply so shared KB images select their owner's backend and
// multiple images on the same instance reuse its client during streaming.
func (s *Service) newOutboundFileServiceResolver(
	tenant *types.Tenant,
	agent *types.CustomAgent,
	kbIDs []string,
) *storageurl.FileServiceResolver {
	return newIMFileServiceResolver(tenant, s.defaultFileSvc, s.storageResolver).
		WithResources(s.resourceCatalog, s.tenantService).
		WithAuthorization(func(ctx context.Context, reference string) error {
			return s.authorizeOutboundResource(ctx, tenant, agent, kbIDs, reference)
		})
}

func buildIMFileServiceForProvider(
	tenant *types.Tenant,
	provider string,
	defaultSvc interfaces.FileService,
) interfaces.FileService {
	return storageurl.BuildFileServiceForProvider(tenant, provider, defaultSvc)
}

// resolveIMFileServiceForPath is a test/helper entry point without caching.
func resolveIMFileServiceForPath(tenant *types.Tenant, filePath string, defaultSvc interfaces.FileService) interfaces.FileService {
	return newIMFileServiceResolver(tenant, defaultSvc).ResolveFileService(filePath)
}

const (
	// wsLeaderTTL is the TTL for the Redis key used for WebSocket leader election.
	wsLeaderTTL = 15 * time.Second
	// wsLeaderRenewInterval is how often the leader renews its lock.
	wsLeaderRenewInterval = 5 * time.Second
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

	defaultRateLimitWindow      = 60 * time.Second
	defaultRateLimitMaxRequests = 10
)

// ErrChannelDisabled reports that a channel row exists but is disabled, so
// callers can tell it apart from a missing channel or a transient failure.
var ErrChannelDisabled = errors.New("channel is disabled")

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
	inflight         sync.Map // userKey -> *inflightEntry
	octoTeams        sync.Map // opaque handle -> *octoTeamTurn, live only
	localTurnLocks   imTurnLocks
	sandboxDrains    atomic.Int32
	quarantinedTurns sync.Map
	octoTaskClock    func() time.Time
	octoTaskLeaseTTL time.Duration
	octoHeartbeatTTL time.Duration
	octoRecoveryTTL  time.Duration
	octoRecoveryOnce sync.Once

	// qaQueue manages bounded queuing and worker-pool execution of QA requests,
	// providing backpressure to protect downstream LLM resources.
	qaQueue *qaQueue

	// redis is the optional Redis client for distributed state (dedup, rate
	// limiting, leader election, cross-instance /stop). When nil the service
	// falls back to local in-memory state (single-instance / Lite mode).
	redis *redis.Client

	// instanceID uniquely identifies this service instance for leader election.
	instanceID string

	stopCh         chan struct{}
	stopOnce       sync.Once
	subscriberOnce sync.Once
	stopped        atomic.Bool
}

// makeUserKey builds the canonical key used to identify a user's request
// across the queue, inflight map, and /stop command.
// threadID should only be non-empty when channel.SessionMode == "thread";
// callers must guard this to avoid leaking thread scope into user-mode keys.
func makeUserKey(channelID, userID, chatID, threadID string) string {
	if threadID != "" {
		return fmt.Sprintf("%s:%s:%s:%s", channelID, userID, chatID, threadID)
	}
	return fmt.Sprintf("%s:%s:%s", channelID, userID, chatID)
}

// nonTextTypeLabel maps a message type to a Chinese label for LLM instructions.
var nonTextTypeLabel = map[string]string{
	"image": "图片",
	"file":  "文件",
	"video": "视频",
	"voice": "语音",
}

func formatQuotedAttachmentNote(quote *QuotedMessage) string {
	label := nonTextTypeLabel[quote.NonTextType]
	if label == "" {
		label = "该类型的"
	}
	if name := strings.TrimSpace(quote.FileName); quote.FileKey != "" && name != "" {
		name = strings.NewReplacer("「", "", "」", "", "\r", " ", "\n", " ").Replace(name)
		switch {
		case quote.AttachmentReady:
			return "用户引用了一条" + label + "消息「" + name + "」，其内容已作为本轮附件提供，请结合附件内容回答，不要说无法查看。"
		case quote.AttachmentError != "":
			return "用户引用了一条" + label + "消息「" + name + "」，但读取失败（" + quote.AttachmentError +
				"）。请如实告知用户未能读取该" + label + "，建议用户重新发送或改用文字描述。不要猜测该消息的内容。"
		}
	}
	return "用户引用了一条" + label + "消息，但你无法查看该内容。请直接告知用户你目前无法处理" + label +
		"消息，建议用户用文字描述问题。不要猜测该消息的内容。"
}

// formatQuotedContext formats a QuotedMessage into a labeled string for LLM context.
// Returns empty string if quote is nil.
// For non-text quotes, generates an instruction telling the LLM to acknowledge
// the unprocessable content instead of a placeholder that causes hallucination.
func formatQuotedContext(quote *QuotedMessage) string {
	if quote == nil {
		return ""
	}
	if quote.Content == "" {
		if quote.NonTextType != "" {
			return formatQuotedAttachmentNote(quote)
		}
		return ""
	}
	content := quote.Content
	runes := []rune(content)
	if len(runes) > maxQuoteContentLength {
		content = string(runes[:maxQuoteContentLength]) + "..."
	}
	// Prevent quoted content from escaping the XML tag boundary.
	content = strings.ReplaceAll(content, "</quoted_message>", "")
	label := "以下是用户引用的一条历史消息，仅作为上下文参考："
	if quote.IsBotMessage {
		label = "以下是用户引用的你（机器人）之前的回复，仅作为上下文参考："
	}
	out := label + "\n<quoted_message>\n" + content + "\n</quoted_message>"
	if quote.FileKey != "" && (quote.AttachmentReady || quote.AttachmentError != "") {
		out += "\n" + formatQuotedAttachmentNote(quote)
	}
	return out
}

// withIMIdentity injects a synthetic caller identity into the context for IM
// callbacks. IM platforms verify their own signatures and bypass the auth
// middleware, so the downstream QA pipeline would otherwise see an empty
// UserID/TenantRole. Mirroring the API-key path's "system-<tenantID>" synthetic
// user (recognised by types.IsSyntheticUserID) lets Organization-shared
// knowledge bases be merged and resolved correctly, since the shared-KB code
// gates on a non-empty UserID. Viewer is the least privilege sufficient to
// retrieve shared KBs. The channel locale replaces any HTTP middleware value
// because webhook Accept-Language belongs to the IM platform, not the writer;
// channels without an explicit locale use the deployment default.
func withIMIdentity(ctx context.Context, channel *IMChannel, msg *IncomingMessage) context.Context {
	tenantID := channel.TenantID
	locale := channel.Locale
	if locale == "" {
		locale = types.DefaultLanguage()
	}
	ctx = types.WithTenantScope(ctx, tenantID, nil, locale)
	if tenantID == 0 {
		ctx = context.WithValue(ctx, types.TenantIDContextKey, tenantID)
	}
	ctx = (types.TaskInitiator{
		UserID: fmt.Sprintf("system-%d", tenantID),
		Role:   types.TenantRoleViewer,
	}).Apply(ctx)
	if msg != nil {
		principalID := fmt.Sprintf("%d:%s:%s:%s", tenantID, channel.ID, msg.Platform, msg.UserID)
		ctx = types.WithPrincipal(ctx, types.Principal{Type: types.PrincipalIMUser, ID: principalID})
		ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	}
	// IM bots have no live client that can complete an in-conversation MCP OAuth
	// prompt, so mark the context non-interactive: the agent emits a one-shot
	// authorization notice (surfaced in the reply) instead of blocking until the
	// OAuth wait times out for every unauthorized service.
	ctx = types.WithMCPOAuthNonInteractive(ctx)
	return ctx
}

// imMCPAuthService identifies an OAuth-enabled MCP service that the IM user has
// not authorized yet, collected during a turn so an authorization notice can be
// appended to the reply.
type imMCPAuthService struct {
	ID   string
	Name string
}

// mcpOAuthCallbackURL returns the absolute backend callback URL registered with
// the authorization server, derived from APP_EXTERNAL_URL. Empty when unset.
func mcpOAuthCallbackURL() string {
	base := strings.TrimRight(strings.TrimSpace(os.Getenv("APP_EXTERNAL_URL")), "/")
	if base == "" {
		return ""
	}
	return base + "/api/v1/mcp-oauth/callback"
}

// buildIMMCPAuthNotice builds a user-facing authorization notice for the given
// OAuth-enabled MCP services. When the OAuth manager and APP_EXTERNAL_URL are
// available it generates a per-service authorization URL (StartAuthorization)
// the user can open; otherwise it falls back to a console hint. Returns "" when
// there is nothing to report. The user authorizes out-of-band, then re-sends
// their message to use the service (IM cannot resolve the prompt inline).
func (s *Service) buildIMMCPAuthNotice(ctx context.Context, services []imMCPAuthService) string {
	// Deduplicate by service ID, preserving order.
	seen := make(map[string]bool, len(services))
	uniq := make([]imMCPAuthService, 0, len(services))
	for _, svc := range services {
		if svc.ID == "" || seen[svc.ID] {
			continue
		}
		seen[svc.ID] = true
		uniq = append(uniq, svc)
	}
	if len(uniq) == 0 {
		return ""
	}

	tenantID, _ := types.TenantIDFromContext(ctx)
	principal := types.MCPOAuthPrincipalFromContext(ctx)
	redirectURI := mcpOAuthCallbackURL()
	frontendRedirect := strings.TrimSpace(os.Getenv("APP_EXTERNAL_URL"))
	if frontendRedirect == "" {
		frontendRedirect = "/"
	}

	var lines []string
	for _, svc := range uniq {
		name := strings.TrimSpace(svc.Name)
		if name == "" {
			name = svc.ID
		}
		var authURL string
		if s.oauthManager != nil && redirectURI != "" && tenantID != 0 && principal.Valid() {
			url, err := s.oauthManager.StartAuthorizationForService(
				ctx, tenantID, principal, svc.ID, redirectURI, frontendRedirect,
			)
			if err != nil {
				logger.Warnf(ctx, "[IM] Failed to build MCP OAuth URL for service %s: %v", svc.ID, err)
			} else {
				authURL = url
			}
		}
		if authURL != "" {
			lines = append(lines, fmt.Sprintf("• %s：%s", name, authURL))
		} else {
			lines = append(lines, fmt.Sprintf("• %s（请在 %s 管理后台完成 OAuth 授权）", name, brand.ChineseName))
		}
	}

	return "⚠️ 以下 MCP 服务需要授权后才能使用，请点击链接完成授权，然后重新发送你的消息：\n" +
		strings.Join(lines, "\n")
}

// appendIMAuthNotice appends an authorization notice to an existing reply body,
// separated by a blank line. When the body is empty the notice becomes the body.
func appendIMAuthNotice(body, notice string) string {
	if notice == "" {
		return body
	}
	if strings.TrimSpace(body) == "" {
		return notice
	}
	return body + "\n\n" + notice
}

func buildIMQARequest(
	ctx context.Context,
	session *types.Session,
	query string,
	assistantMessageID string,
	userMessageID string,
	customAgent *types.CustomAgent,
	kbIDs []string,
	quote *QuotedMessage,
	attachments ...types.MessageAttachments,
) *types.QARequest {
	// A scoped turn additionally needs a guard bound to the native body.
	// Never treat a local attachment prompt as permission to search.
	webSearchEnabled := customAgent != nil && customAgent.Config.WebSearchEnabled &&
		(!types.HasIMKnowledgeScope(ctx) || agenttools.WebEgressGuardFromContext(ctx) != nil)
	quotedContext := formatQuotedContext(quote)
	var requestAttachments types.MessageAttachments
	if len(attachments) > 0 {
		requestAttachments = attachments[0]
	}
	return &types.QARequest{
		Session:            session,
		Query:              query,
		AssistantMessageID: assistantMessageID,
		CustomAgent:        customAgent,
		KnowledgeBaseIDs:   kbIDs,
		UserMessageID:      userMessageID,
		WebSearchEnabled:   webSearchEnabled,
		QuotedContext:      quotedContext,
		Attachments:        requestAttachments,
	}
}

func buildIMLastRequestState(agentID string, customAgent *types.CustomAgent, kbIDs []string) *types.SessionLastRequestState {
	state := &types.SessionLastRequestState{
		AgentID:          agentID,
		KnowledgeBaseIDs: append([]string(nil), kbIDs...),
	}
	if customAgent == nil {
		return state
	}
	if state.AgentID == "" {
		state.AgentID = customAgent.ID
	}
	state.AgentEnabled = customAgent.IsAgentMode()
	state.ModelID = customAgent.Config.ModelID
	state.WebSearchEnabled = customAgent.Config.WebSearchEnabled
	if len(state.KnowledgeBaseIDs) == 0 && len(customAgent.Config.KnowledgeBases) > 0 {
		state.KnowledgeBaseIDs = append([]string(nil), customAgent.Config.KnowledgeBases...)
	}
	return state
}

func createIMUserMessagePayload(sessionID, content, requestID string, attachments ...types.MessageAttachments) *types.Message {
	var messageAttachments types.MessageAttachments
	if len(attachments) > 0 {
		messageAttachments = attachments[0]
	}
	return &types.Message{
		SessionID:   sessionID,
		Role:        "user",
		Content:     content,
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: true,
		Channel:     "im",
		Attachments: messageAttachments,
	}
}

type imDownloadedAttachment struct {
	fileName string
	content  []byte
}

// prepareIMAttachments downloads an IM attachment and exposes its parsed text
// (and, for images, a bounded data URI) to the QA pipeline. This is separate
// from the optional background knowledge-base save.
func (s *Service) prepareIMAttachments(ctx context.Context, msg *IncomingMessage, adapter Adapter) (types.MessageAttachments, []string, *imDownloadedAttachment, error) {
	attachments, images, downloaded, err := s.prepareIMOwnAttachments(ctx, msg, adapter)
	if err != nil {
		return nil, nil, nil, err
	}
	// A quoted attachment is context, not the question: it is read only inside
	// this admitted turn, shares the same total budget, never replaces a failed
	// turn, and is never saved to a knowledge base.
	used := int64(0)
	for _, attachment := range attachments {
		used += attachment.FileSize
	}
	if quoted, urls, ok := s.prepareIMQuotedAttachment(ctx, msg, adapter, int64(maxIMAttachmentBytes)-used); ok {
		attachments = append(attachments, quoted)
		images = append(images, urls...)
	}
	return attachments, images, downloaded, nil
}

// quotedAttachmentMessage returns the quoted file as a downloadable message.
func quotedAttachmentMessage(msg *IncomingMessage) *IncomingMessage {
	if msg == nil || msg.Quote == nil || strings.TrimSpace(msg.Quote.FileKey) == "" {
		return nil
	}
	kind := MessageTypeFile
	if msg.Quote.NonTextType == "image" {
		kind = MessageTypeImage
	}
	return &IncomingMessage{
		Platform: msg.Platform, MessageType: kind, FileKey: msg.Quote.FileKey,
		FileName: msg.Quote.FileName, FileSize: msg.Quote.FileSize,
	}
}

func (s *Service) prepareIMQuotedAttachment(
	ctx context.Context, msg *IncomingMessage, adapter Adapter, remaining int64,
) (types.MessageAttachment, []string, bool) {
	item := quotedAttachmentMessage(msg)
	if item == nil {
		return types.MessageAttachment{}, nil, false
	}
	// Do not mutate the shared quote value: persisted input and retries keep the original.
	quote := *msg.Quote
	msg.Quote = &quote
	downloader, ok := adapter.(FileDownloader)
	if !ok {
		quote.AttachmentError = "当前渠道不支持读取引用附件"
		return types.MessageAttachment{}, nil, false
	}
	if item.FileSize < 0 {
		quote.AttachmentError = "文件大小无效"
		return types.MessageAttachment{}, nil, false
	}
	if item.FileSize > remaining || remaining <= 0 {
		quote.AttachmentError = "文件超过大小限制"
		return types.MessageAttachment{}, nil, false
	}
	attachmentCtx, cancel := context.WithTimeout(ctx, imAttachmentReadTimeout)
	defer cancel()
	attachment, urls, _, err := s.prepareIMAttachment(attachmentCtx, item, downloader, remaining)
	if err != nil {
		logger.Warnf(ctx, "[IM] quoted attachment unavailable: %v", err)
		quote.AttachmentError = "下载或解析失败"
		return types.MessageAttachment{}, nil, false
	}
	if strings.TrimSpace(attachment.Content) == "" && len(urls) == 0 {
		quote.AttachmentError = "格式暂不支持或未能提取内容"
		return types.MessageAttachment{}, nil, false
	}
	quote.AttachmentReady = true
	return attachment, urls, true
}

func (s *Service) prepareIMOwnAttachments(
	ctx context.Context, msg *IncomingMessage, adapter Adapter,
) (types.MessageAttachments, []string, *imDownloadedAttachment, error) {
	var items []*IncomingMessage
	standalone := msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage
	if standalone {
		items = append(items, msg)
	} else if provider, ok := adapter.(InlineImageProvider); ok {
		var err error
		items, err = provider.InlineImages(msg)
		if err != nil {
			return nil, nil, nil, err
		}
	}
	if len(items) == 0 {
		return nil, nil, nil, nil
	}
	if !standalone && len(items) > 4 {
		return nil, nil, nil, fmt.Errorf("too many inline images")
	}
	downloader, ok := adapter.(FileDownloader)
	if !ok {
		return nil, nil, nil, fmt.Errorf("platform %s does not support attachment download", msg.Platform)
	}
	attachmentCtx, cancel := context.WithTimeout(ctx, imAttachmentReadTimeout)
	defer cancel()
	var attachments types.MessageAttachments
	var images []string
	var downloaded *imDownloadedAttachment
	remaining := int64(maxIMAttachmentBytes)
	for _, item := range items {
		if item == nil {
			return nil, nil, nil, fmt.Errorf("invalid inline attachment")
		}
		if !standalone && item.FileSize > maxIMVisionAttachmentBytes {
			return nil, nil, nil, fmt.Errorf("inline image exceeds the vision size limit")
		}
		attachment, urls, file, err := s.prepareIMAttachment(attachmentCtx, item, downloader, remaining)
		if err != nil {
			return nil, nil, nil, err
		}
		// A rich-text question must not silently lose an image and then receive
		// an answer that appears to have considered all images.
		if !standalone && len(urls) != 1 {
			return nil, nil, nil, fmt.Errorf("inline image unavailable for vision")
		}
		remaining -= int64(len(file.content))
		attachments = append(attachments, attachment)
		images = append(images, urls...)
		if standalone {
			downloaded = file
		}
	}
	return attachments, images, downloaded, nil
}

func (s *Service) prepareIMAttachment(
	attachmentCtx context.Context, msg *IncomingMessage, downloader FileDownloader, maxBytes int64,
) (types.MessageAttachment, []string, *imDownloadedAttachment, error) {
	empty := types.MessageAttachment{}
	if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
		return empty, nil, nil, err
	}
	if msg.FileSize > maxBytes || maxBytes <= 0 {
		return empty, nil, nil, fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
	}
	reader, fileName, err := downloader.DownloadFile(attachmentCtx, msg)
	if err != nil {
		return empty, nil, nil, err
	}
	defer reader.Close()
	content, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil {
		return empty, nil, nil, err
	}
	if int64(len(content)) > maxBytes {
		return empty, nil, nil, fmt.Errorf("attachment exceeds the %d MiB limit", maxIMAttachmentBytes>>20)
	}
	if fileName == "" {
		fileName = msg.FileName
	}
	if msg.MessageType == MessageTypeImage && filepath.Ext(fileName) == "" {
		fileName += ".png"
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(fileName), "."))
	if ext == "" {
		return empty, nil, nil, fmt.Errorf("attachment has no file extension")
	}
	attachment := types.MessageAttachment{FileName: fileName, FileType: "." + ext, FileSize: int64(len(content))}
	request := &types.ReadRequest{FileContent: content, FileName: fileName, FileType: ext}
	var result *types.ReadResult
	isImage := msg.MessageType == MessageTypeImage || docparser.IsImageFormat(ext)
	if isImage && s.documentReader != nil {
		if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
			return empty, nil, nil, err
		}
		result, err = s.documentReader.Read(attachmentCtx, request)
		if err != nil {
			logger.Warnf(attachmentCtx, "[IM] image OCR/document parsing failed, continuing with vision input: %v", err)
			result, err = nil, nil
		}
	}
	if err := authorizeOctoTaskSideEffect(attachmentCtx); err != nil {
		return empty, nil, nil, err
	}
	if result == nil && docparser.IsSimpleFormat(attachment.FileType) {
		result, err = (&docparser.SimpleFormatReader{}).Read(attachmentCtx, request)
	} else if result == nil && !isImage && s.documentReader != nil {
		result, err = s.documentReader.Read(attachmentCtx, request)
	}
	if err != nil {
		logger.Warnf(attachmentCtx, "[IM] attachment parsing failed, continuing with attachment metadata: %v", err)
	}
	if result != nil {
		applyIMAttachmentTruncation(result.MarkdownContent, &attachment)
	}
	var imageURLs []string
	if isImage && len(content) <= maxIMVisionAttachmentBytes {
		mediaType := http.DetectContentType(content)
		if !strings.HasPrefix(mediaType, "image/") {
			return empty, nil, nil, fmt.Errorf("invalid image content type: %s", mediaType)
		}
		imageURLs = []string{"data:" + mediaType + ";base64," + base64.StdEncoding.EncodeToString(content)}
	} else if isImage {
		logger.Warnf(attachmentCtx, "[IM] image is too large for direct vision input: size=%d limit=%d",
			len(content), maxIMVisionAttachmentBytes)
	}
	return attachment, imageURLs, &imDownloadedAttachment{fileName: fileName, content: content}, nil
}

func applyIMAttachmentTruncation(content string, attachment *types.MessageAttachment) {
	attachment.LineCount = strings.Count(content, "\n") + 1

	limited := truncateUTF8ByBytes(content, maxIMAttachmentContentBytes)
	lines := strings.SplitN(limited, "\n", maxIMAttachmentLines+1)
	if len(lines) > maxIMAttachmentLines {
		limited = strings.Join(lines[:maxIMAttachmentLines], "\n")
	}

	attachment.Content = limited
	attachment.IsTruncated = len(limited) < len(content)
}

func truncateUTF8ByBytes(content string, maxBytes int) string {
	if len(content) <= maxBytes {
		return content
	}

	end := maxBytes
	for end > 0 && !utf8.RuneStart(content[end]) {
		end--
	}
	return content[:end]
}

func createIMAssistantMessagePayload(sessionID, requestID string) *types.Message {
	return &types.Message{
		SessionID:   sessionID,
		Role:        "assistant",
		RequestID:   requestID,
		CreatedAt:   time.Now(),
		IsCompleted: false,
		Channel:     "im",
	}
}

func collectIMKnowledgeReferences(dst *[]*types.SearchResult, refs interface{}) {
	switch v := refs.(type) {
	case []*types.SearchResult:
		*dst = append(*dst, v...)
	case []interface{}:
		for _, ref := range v {
			if sr, ok := ref.(*types.SearchResult); ok {
				*dst = append(*dst, sr)
			}
		}
	}
}

func imHasKnowledgeReferences(refs interface{}) bool {
	switch v := refs.(type) {
	case []*types.SearchResult:
		return len(v) > 0
	case []interface{}:
		return len(v) > 0
	default:
		return false
	}
}

func sanitizeIMAgentSteps(raw interface{}) types.AgentSteps {
	switch steps := raw.(type) {
	case []types.AgentStep:
		return types.AgentSteps(agenttools.SanitizeAgentStepsForStorage(steps))
	case types.AgentSteps:
		return types.AgentSteps(agenttools.SanitizeAgentStepsForStorage([]types.AgentStep(steps)))
	default:
		return nil
	}
}

func applyIMCompleteDataToMessage(msg *types.Message, data event.AgentCompleteData) {
	if msg == nil {
		return
	}
	if data.MessageID != "" && data.MessageID != msg.ID {
		return
	}
	msg.IsCompleted = !data.Failed && !data.Cancelled
	msg.AgentDurationMs = data.TotalDurationMs
	msg.ExecutionContext.ResultSourceProof = nil
	if proof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
		msg.ExecutionContext.ResultSourceProof = collaboration.CloneResultSourceProof(proof)
	}
	if usage, ok := data.Usage.(*types.TokenUsage); ok && usage != nil {
		msg.Usage = usage
	}
	if len(data.KnowledgeRefs) > 0 {
		refs := make([]*types.SearchResult, 0, len(data.KnowledgeRefs))
		collectIMKnowledgeReferences(&refs, data.KnowledgeRefs)
		if len(refs) > 0 {
			msg.KnowledgeReferences = types.References(refs)
		}
	}
	if steps := sanitizeIMAgentSteps(data.AgentSteps); len(steps) > 0 {
		msg.AgentSteps = steps
	}
}

// waitForIMAgentComplete blocks until EventAgentComplete, ctx cancellation, or timeout.
func waitForIMAgentComplete(ctx context.Context, completeDone <-chan struct{}, sessionID string) error {
	timer := time.NewTimer(agentCompleteWaitTimeout)
	defer timer.Stop()
	select {
	case <-completeDone:
		return nil
	case <-ctx.Done():
		logger.Warnf(ctx, "[IM] QA context ended before agent complete event: session=%s", sessionID)
		return ctx.Err()
	case <-timer.C:
		logger.Warnf(ctx, "[IM] Timed out waiting for agent complete event: session=%s", sessionID)
		return context.DeadlineExceeded
	}
}

// awaitIMCompletionBoundary ensures an explicit or evidence-capable run has
// actually processed EventAgentComplete before any terminal update or platform
// write. Agent returns that close the event channel without emitting Complete
// are not proof that the verifier was bound; those runs fail closed once an
// explicit boundary is open. Quick KnowledgeQA streams without an explicit
// completion-event contract return immediately.
func awaitIMCompletionBoundary(
	ctx context.Context,
	completeDone <-chan struct{},
	sessionID string,
	useAgent bool,
	completeSeen func() bool,
) error {
	expected := event.AwaitingCompletionEvent(ctx)
	if !useAgent && !expected {
		return nil
	}
	waitErr := waitForIMAgentComplete(ctx, completeDone, sessionID)
	requireProof := expected || (useAgent && event.HasCompletionEvidenceGuard(ctx))
	if !requireProof {
		return nil
	}
	if completeSeen != nil && completeSeen() && ctx.Err() == nil {
		return nil
	}
	event.DenyCompletionEvidence(ctx)
	if waitErr != nil {
		return waitErr
	}
	return event.ErrCompletionEvidence
}

// pickIMStoredAnswer returns the best available answer text from IM stream buffers.
func pickIMStoredAnswer(candidates ...string) string {
	for _, s := range candidates {
		if strings.TrimSpace(s) != "" {
			return s
		}
	}
	return ""
}

// mergeIMAgentAnswerBuffers copies optimistic/live answers into persistence buffers
// when EventAgentFinalAnswer did not populate answerBuilder (e.g. cancel before complete).
func mergeIMAgentAnswerBuffers(answerBuilder, answerOuter, agentLiveAnswer *strings.Builder, completeFinal string) {
	if answerBuilder.Len() > 0 {
		return
	}
	switch {
	case agentLiveAnswer.Len() > 0:
		live := agentLiveAnswer.String()
		answerBuilder.WriteString(live)
		if answerOuter.Len() == 0 {
			answerOuter.WriteString(live)
		}
	case answerOuter.Len() > 0:
		answerBuilder.WriteString(answerOuter.String())
	case strings.TrimSpace(completeFinal) != "":
		answerBuilder.WriteString(completeFinal)
		answerOuter.WriteString(completeFinal)
	}
}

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

// Stop gracefully shuts down the service, stopping all channels and background goroutines.
func (s *Service) Stop() {
	s.stopOnce.Do(func() {
		s.stopped.Store(true)
		close(s.stopCh)
		if s.qaQueue != nil {
			s.qaQueue.Stop()
		}
		s.mu.Lock()
		stoppedChannels := make(map[string]*channelState, len(s.channels))
		for id, cs := range s.channels {
			stoppedChannels[id] = cs
			delete(s.channels, id)
		}
		for id, retry := range s.leaderRetries {
			retry.cancel()
			delete(s.leaderRetries, id)
		}
		s.mu.Unlock()
		for id, cs := range stoppedChannels {
			s.finalizeChannelStop(id, cs, true)
		}
	})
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
func (s *Service) startChannelConfigSubscriber() {
	if s.redis == nil {
		return
	}
	s.subscriberOnce.Do(func() {
		go s.channelConfigSubscriberLoop()
	})
}

func (s *Service) channelConfigSubscriberLoop() {
	pubsub := s.redis.Subscribe(context.Background(), RedisChannelConfig)
	defer pubsub.Close()

	messages := pubsub.Channel()
	for {
		select {
		case <-s.stopCh:
			return
		case msg, ok := <-messages:
			if !ok {
				return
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
}

func (s *Service) publishChannelConfigChange(channelID string) {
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

	// For WebSocket / long-poll channels, try leader election to avoid
	// duplicate connections. Only one instance should actively poll or
	// maintain a persistent connection for each channel.
	if (channel.Mode == "websocket" || channel.Mode == "longpoll") && s.redis != nil {
		acquired := s.tryAcquireWSLeader(channel.ID)
		if !acquired {
			logger.Infof(context.Background(),
				"[IM] Channel %s %s owned by another instance, will retry", channel.ID, channel.Mode)
			s.scheduleWSLeaderRetry(channel)
			return nil
		}
	}

	return s.startChannelInternal(channel, factory)
}

// startChannelInternal does the actual adapter creation and registration.
func (s *Service) startChannelInternal(channel *IMChannel, factory AdapterFactory) error {
	// During a leadership retry the durable channel can have switched to
	// a platform with no local extension. Do not strand the acquired lease.
	if factory == nil {
		s.releaseWSLeader(channel.ID)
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
		return fmt.Errorf("create adapter: %w", err)
	}
	if setter, ok := adapter.(interface {
		SetDeliveredArtifactCleaner(func(context.Context, string, types.MessageArtifact) error)
	}); ok {
		setter.SetDeliveredArtifactCleaner(s.discardIMDeliveredArtifact)
	}

	// Start leader renewal goroutine for WebSocket / long-poll channels.
	var leaderCancel context.CancelFunc
	if (channel.Mode == "websocket" || channel.Mode == "longpoll") && s.redis != nil {
		leaderCtx, lCancel := context.WithCancel(context.Background())
		leaderCancel = lCancel
		go s.wsLeaderRenewLoop(leaderCtx, channel.ID)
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
func (s *Service) wsLeaderRenewLoop(ctx context.Context, channelID string) {
	key := RedisKeyLeader + channelID
	ticker := time.NewTicker(wsLeaderRenewInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			// Compare ownership and renew atomically using the shared Lua script.
			renewed, err := redislock.Renew(ctx, s.redis, key, s.instanceID, wsLeaderTTL)
			if err != nil || !renewed {
				logger.Warnf(context.Background(),
					"[IM] Lost leadership for channel %s, stopping adapter and scheduling recovery", channelID)
				s.handleWSLeadershipLoss(channelID)
				return
			}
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

// ── Cross-instance /stop via StreamManager ───────────────────────────────────
//
// The mechanism mirrors the web StopSession flow:
//   1. /stop writes a stop StreamEvent to StreamManager (keyed by sessionID + messageID)
//   2. A per-request watcher polls StreamManager and cancels the context on detection
//
// A Redis marker (im:stop:{userKey}) is kept as a lightweight pre-execution
// check for requests that haven't created an assistant message yet.

// checkAndClearStopMarker checks if a pre-execution /stop marker exists for
// the given userKey. If found, it deletes the marker and returns true.
func (s *Service) checkAndClearStopMarker(ctx context.Context, userKey string) bool {
	if s.redis == nil {
		return false
	}
	stopKey := RedisKeyStop + userKey
	deleted, err := s.redis.Del(ctx, stopKey).Result()
	if err != nil {
		return false
	}
	return deleted > 0
}

// storeInflightMapping writes the (sessionID, assistantMessageID) to Redis so
// that /stop on any instance can look it up and write to StreamManager.
func (s *Service) storeInflightMapping(ctx context.Context, userKey, sessionID, messageID string) {
	// Overlapping turns can create their messages out of order. An older turn
	// may not install its target on a newer turn's cancel handle.
	var entry *inflightEntry
	if st := imTurnStateFromContext(ctx); st != nil {
		entry = st.inflight
	}
	if entry != nil {
		leaseCtx, end := context.WithCancel(ctx)
		target := &inflightTarget{sessionID: sessionID, assistantMessageID: messageID, endRenewal: end}
		if previous := entry.target.Swap(target); previous != nil && previous.endRenewal != nil {
			previous.endRenewal()
		}
		ctx = leaseCtx
		if entry.native != nil {
			s.publishNativeRun(ctx, *entry.native, messageID)
			return
		}
		if current, _ := s.inflight.Load(userKey); current != entry {
			return
		}
	}
	if s.redis == nil {
		return
	}
	val := sessionID + ":" + messageID
	if err := s.redis.Set(ctx, RedisKeyInflight+userKey, val, inflightTTL).Err(); err != nil {
		logger.Warnf(ctx, "[IM] Failed to store inflight mapping: %v", err)
	} else if entry != nil {
		keepMapping(ctx, s.redis, RedisKeyInflight+userKey, val, false)
	}
}

var releaseInflightTarget = redis.NewScript(`
if redis.call("GET", KEYS[1]) == ARGV[1] then
  return redis.call("DEL", KEYS[1])
end
return 0`)

// Do not erase a newer task's /stop target when an older one completes.
func (s *Service) clearInflightMapping(ctx context.Context, userKey, sessionID, messageID string) {
	if s.redis == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
	defer cancel()
	if st := imTurnStateFromContext(ctx); st != nil && st.inflight != nil {
		entry := st.inflight
		if target := entry.target.Load(); target != nil && target.endRenewal != nil && target.sessionID == sessionID && target.assistantMessageID == messageID {
			target.endRenewal()
		}
		if entry.native != nil {
			s.redis.ZRem(cleanup, entry.native.key(), entry.native.member(messageID))
			return
		}
	}
	if err := releaseInflightTarget.Run(cleanup, s.redis, []string{RedisKeyInflight + userKey}, sessionID+":"+messageID).Err(); err != nil {
		logger.Warnf(ctx, "[IM] Failed to release inflight mapping: %v", err)
	}
}

// loadInflightMapping retrieves (sessionID, messageID) from Redis.
func (s *Service) loadInflightMapping(ctx context.Context, userKey string) (sessionID, messageID string, ok bool) {
	if s.redis == nil {
		return "", "", false
	}
	val, err := s.redis.Get(ctx, RedisKeyInflight+userKey).Result()
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(val, ":", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// writeStopEvent writes a stop event to StreamManager, matching the web
// StopSession pattern. The QA watcher goroutine detects it and cancels.
func (s *Service) writeStopEvent(ctx context.Context, sessionID, messageID string) error {
	stopEvt := interfaces.StreamEvent{
		ID:        fmt.Sprintf("stop-%d", time.Now().UnixNano()),
		Type:      types.ResponseType(event.EventStop),
		Content:   "",
		Done:      true,
		Timestamp: time.Now(),
		Data: map[string]interface{}{
			"session_id": sessionID,
			"message_id": messageID,
			"reason":     "user_requested",
			"source":     "im",
		},
	}
	if err := s.streamManager.AppendEvent(ctx, sessionID, messageID, stopEvt); err != nil {
		logger.Warnf(ctx, "[IM] Failed to write stop event to StreamManager: %v", err)
		return err
	}
	return nil
}

// watchStreamManagerStop polls StreamManager for stop events and cancels the
// QA context when one is detected. This is the IM equivalent of the web SSE
// handler's stop detection loop. Exits when ctx is done.
func (s *Service) watchStreamManagerStop(ctx context.Context, sessionID, messageID string, cancel context.CancelFunc) {
	if local, ok := s.streamManager.(interfaces.StreamStopWaiter); ok {
		if local.WaitForStop(ctx, sessionID, messageID) {
			cancel()
		}
		return
	}
	ticker := time.NewTicker(stopPollInterval)
	defer ticker.Stop()

	offset := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			events, newOffset, err := s.streamManager.GetEvents(ctx, sessionID, messageID, offset)
			if err != nil {
				continue
			}
			for _, evt := range events {
				if evt.Type == types.ResponseType(event.EventStop) {
					logger.Infof(ctx, "[IM] Stop event from StreamManager, cancelling: session=%s message=%s",
						sessionID, messageID)
					cancel()
					return
				}
			}
			offset = newOffset
		}
	}
}

// GetChannelAdapter returns the adapter and channel config for a given channel ID.
func (s *Service) GetChannelAdapter(channelID string) (Adapter, *IMChannel, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cs, ok := s.channels[channelID]
	if !ok {
		return nil, nil, false
	}
	return cs.Adapter, cs.Channel, true
}

// EnsureChannelAdapter loads the durable channel row before serving a webhook
// callback. This prevents a replica that missed an invalidation event from
// verifying or processing the callback with stale credentials/configuration.
func (s *Service) EnsureChannelAdapter(channelID string) (Adapter, *IMChannel, error) {
	fresh, err := s.GetChannelByID(channelID)
	if err != nil {
		// A deleted channel may still exist in this replica's runtime map. Do
		// not tear down a healthy runtime on a transient database failure.
		if errors.Is(err, gorm.ErrRecordNotFound) {
			s.StopChannel(channelID)
		}
		return nil, nil, err
	}
	if !fresh.Enabled {
		s.StopChannel(channelID)
		return nil, fresh, ErrChannelDisabled
	}

	adapter, cached, ok := s.GetChannelAdapter(channelID)
	if !ok || !sameChannelRuntimeConfig(cached, fresh) {
		if err := s.StartChannel(fresh); err != nil {
			return nil, fresh, err
		}
		adapter, cached, ok = s.GetChannelAdapter(channelID)
		if !ok {
			return nil, fresh, fmt.Errorf("channel adapter is not active on this instance")
		}
	}
	return adapter, cached, nil
}

// sameChannelRuntimeConfig compares every field that affects adapter creation
// or message routing. It intentionally does not compare UpdatedAt: PostgreSQL
// timestamp precision can differ from the in-memory value assigned by GORM,
// which would otherwise rebuild webhook adapters on every callback.
func sameChannelRuntimeConfig(cached, fresh *IMChannel) bool {
	if cached == nil || fresh == nil {
		return false
	}
	return cached.ID == fresh.ID &&
		cached.TenantID == fresh.TenantID &&
		cached.AgentID == fresh.AgentID &&
		cached.Platform == fresh.Platform &&
		cached.Enabled == fresh.Enabled &&
		cached.Mode == fresh.Mode &&
		cached.OutputMode == fresh.OutputMode &&
		cached.Locale == fresh.Locale &&
		cached.KnowledgeBaseID == fresh.KnowledgeBaseID &&
		cached.SessionMode == fresh.SessionMode &&
		cached.sameRuntimeIdentity(fresh)
}

func equalChannelCredentials(left, right Credentials) bool {
	var leftValue, rightValue any
	if err := json.Unmarshal(left, &leftValue); err != nil {
		return string(left) == string(right)
	}
	if err := json.Unmarshal(right, &rightValue); err != nil {
		return false
	}
	return reflect.DeepEqual(leftValue, rightValue)
}

// GetChannelByID loads a channel from the database.
func (s *Service) GetChannelByID(channelID string) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND deleted_at IS NULL", channelID).First(&ch).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// GetChannelByIDAndTenant loads a channel from the database, scoped to a specific tenant.
func (s *Service) GetChannelByIDAndTenant(channelID string, tenantID uint64) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).First(&ch).Error; err != nil {
		return nil, err
	}
	return &ch, nil
}

// isDuplicate checks if a message has already been processed.
//
// Multi-instance mode (Redis available): uses Redis SetNX for cross-instance
// deduplication. If Redis fails, returns true (fail-closed) to prevent
// duplicate processing across instances — a dropped message can be retried
// by the user, but a duplicate LLM response wastes resources and confuses.
//
// Single-instance mode (no Redis): uses a local sync.Map, which is sufficient
// when only one instance receives messages.
func (s *Service) isDuplicate(ctx context.Context, messageID string) bool {
	if s.redis != nil {
		key := RedisKeyDedup + messageID
		ok, err := s.redis.SetNX(ctx, key, "1", dedupTTL).Result()
		if err == nil {
			return !ok // SetNX returns true when key was newly set (not a duplicate)
		}
		// Redis is configured but failed — fail-closed to avoid cross-instance
		// duplicate processing. The user can simply resend the message.
		logger.Errorf(ctx, "[IM] Redis dedup failed (fail-closed, message dropped): %v", err)
		return true
	}
	// Single-instance mode: local dedup is sufficient.
	_, loaded := s.processedMsgs.LoadOrStore(messageID, time.Now())
	return loaded
}

// HandleMessage processes an incoming IM message end-to-end using channel config.
func (s *Service) HandleMessage(ctx context.Context, msg *IncomingMessage, channelID string) error {
	// Reject overly long messages to protect the QA pipeline
	contentRunes := []rune(msg.Content)
	if len(contentRunes) > maxContentLength {
		logger.Warnf(ctx, "[IM] Message too long (%d runes), truncating to %d", len(contentRunes), maxContentLength)
		msg.Content = string(contentRunes[:maxContentLength])
	}

	// Get channel config (moved before rate limit so we can reply to the user)
	adapter, channel, ok := s.GetChannelAdapter(channelID)
	if !ok {
		// Try loading from DB (channel might have been created after service start)
		ch, err := s.GetChannelByID(channelID)
		if err != nil {
			return fmt.Errorf("channel not found: %s", channelID)
		}
		// Start it dynamically
		if err := s.StartChannel(ch); err != nil {
			return fmt.Errorf("start channel %s: %w", channelID, err)
		}
		adapter, channel, ok = s.GetChannelAdapter(channelID)
		if !ok {
			return fmt.Errorf("channel adapter not available after start: %s", channelID)
		}
	}

	// Durable receivers claim authenticated input before calling this dispatcher.
	// Their recovery must not be discarded by an older Redis/process dedup key.
	durableIntake := false
	if receiver, ok := adapter.(interface{ DurableIntake() bool }); ok {
		durableIntake = receiver.DurableIntake()
	}
	if !durableIntake && msg.MessageID != "" && s.isDuplicate(ctx, msg.MessageID) {
		logger.Infof(ctx, "[IM] Skipping duplicate message: %s", msg.MessageID)
		return nil
	}

	// Resolve threadID for key building — only include in thread mode to avoid
	// leaking thread scope into user-mode rate limit / inflight keys.
	scope, scopeErr := authorizeExecution(ctx, adapter, channel, msg)
	if scopeErr != nil {
		return scopeErr
	}
	if err := channel.applyExecutionScope(msg, scope); err != nil {
		return err
	}
	if channel.isOcto() {
		frozen := cloneOctoIncoming(msg)
		msg = &frozen
	}
	teamCommand := parseOctoTeamCommand(msg)
	if teamCommand.fromCard && (!teamCommand.valid() || msg.Content != teamStop+" "+teamCommand.id) {
		return ErrScopeDenied
	}
	threadID := ""
	if channel.SessionMode == string(SessionModeThread) {
		threadID = msg.ThreadID
	}

	// Rate limit: enforce per-user sliding window to prevent abuse.
	// Slash-commands (/stop, /clear, etc.) bypass rate limiting so the user
	// always retains control over the bot even under heavy messaging.
	commandText := slashCommandText(channel, msg)
	if len(contentRunes) > maxContentLength {
		commandText = "" // Never execute a truncated instruction.
	}
	if channel.isOcto() && !teamCommand.fromCard {
		if control, ok := nativeTaskCommand(commandText, msg.Quote != nil || (channel.AgentID != "" && scope != nil)); ok {
			teamCommand = control
			commandText = ""
		} else if cmd := nativeFileCommand(commandText); cmd != "" && msg.FileKey == "" && teamCommand.action == "" {
			msg.octoOutputCommand = cmd
			commandText = ""
		}
	}
	isCommand := s.cmdRegistry.IsRegistered(commandText) || (teamCommand.action == teamStop && teamCommand.valid())
	if !isCommand {
		rateLimitKey := makeUserKey(channelID, msg.UserID, msg.ChatID, threadID)
		if !s.rateLimiter.Allow(ctx, rateLimitKey, s.rateLimitMax) {
			logger.Warnf(ctx, "[IM] Rate limited: channel=%s user=%s chat=%s", channelID, msg.UserID, msg.ChatID)
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "您的消息发送过于频繁，请稍后再试。",
				IsFinal: true,
			})
			return nil
		}
	}

	tenantID := channel.TenantID
	agentID := channel.AgentID

	logger.Infof(ctx, "[IM] HandleMessage: channel=%s platform=%s user=%s chat=%s msgtype=%s content_len=%d",
		channelID, msg.Platform, msg.UserID, msg.ChatID, msg.MessageType, len(msg.Content))
	logger.Debugf(ctx, "[IM] HandleMessage detail: msgid=%s raw_msgtype=%s filekey_len=%d filename_len=%d",
		msg.MessageID, msg.Extra["raw_msgtype"], len(msg.FileKey), len(msg.FileName))

	// ── File/Image message handling ──
	// Freeze only the transport body. Later QA preparation can add a
	// filename, quote, or follow-up context that must stay local.
	nativeQuestion := imNativeQuestion(msg)

	// File messages use the normal QA path as well.  A configured knowledge base
	// only adds a best-effort, asynchronous save; it must never replace or block
	// the reply to this message.  With no configured knowledge base, simply skip
	// the save rather than rejecting the message.
	if msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage {
		msg.Content = fileMessageQAContent(msg)
	}

	// Never send an empty query into rewrite/intent classification. Some IM
	// platforms deliver unsupported rich message shapes with no normalized text;
	// allowing those through makes the model infer an unrelated intent from an
	// empty query (for example, rewriting it as a greeting).
	if hint, empty := emptyIncomingMessageReply(msg); empty {
		logger.Infof(ctx, "[IM] Skipping QA for message without content: type=%s raw_type=%s",
			msg.MessageType, msg.Extra["raw_msgtype"])
		if err := adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: hint,
			IsFinal: true,
		}); err != nil {
			logger.Warnf(ctx, "[IM] Failed to send empty-message hint reply: %v", err)
		}
		return nil
	}

	// 1. Get tenant
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		return fmt.Errorf("get tenant: %w", err)
	}
	sessionCtx := types.WithTenantScope(ctx, 0, tenant, "")
	sessionCtx = withIMIdentity(sessionCtx, channel, msg)
	if scope != nil {
		sessionCtx = types.WithIMKnowledgeScope(sessionCtx, scope.KnowledgeBaseIDs)
		if scope.OpenOriginals != "" {
			sessionCtx = types.WithIMOriginals(sessionCtx, scope.OpenOriginals)
		}
		sessionCtx = types.WithIMSandboxRequests(sessionCtx, scope.AllowSandboxShell, scope.AllowSandboxSkills)

	}

	// 2. Resolve or create a WeKnora session
	channelSession, err := s.resolveSession(sessionCtx, msg, tenantID, agentID, channelID, channel.SessionMode)
	if err != nil {
		return fmt.Errorf("resolve session: %w", err)
	}

	// 3. Resolve custom agent (optional)
	var customAgent *types.CustomAgent
	if agentID != "" {
		agent, err := s.agentService.GetAgentByID(sessionCtx, agentID)
		if err != nil {
			logger.Warnf(ctx, "[IM] Failed to get agent %s: %v, using default", agentID, err)
		} else {
			customAgent = agent
		}
	}

	// Preserve the saved selection for later revalidation; scopeAgent returns a deep copy.
	savedAgent := customAgent

	// ── Slash-command dispatch ──
	// Commands are handled before the QA pipeline so they respond instantly.
	customAgent, err = scopeAgent(customAgent, scope)
	if err != nil {
		return err
	}
	if cmd, args, ok := s.cmdRegistry.Parse(commandText); ok {
		return s.handleCommand(sessionCtx, cmd, args, msg, adapter, channel, channelSession, customAgent)
	}
	// Unrecognised slash-word: show help hint instead of sending to QA.
	if LooksLikeCommand(commandText) {
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: "未知指令，发送 `/help` 查看所有可用指令。",
			IsFinal: true,
		})
		return nil
	}

	// 4. Get the WeKnora session
	session, err := s.sessionService.GetSession(sessionCtx, channelSession.SessionID)
	if err != nil {
		// The underlying session may have been deleted from the UI while the
		// ChannelSession mapping still exists (GORM soft-delete does not trigger
		// SQL ON DELETE CASCADE). Recover by soft-deleting the stale mapping and
		// re-creating a fresh session so the IM bot doesn't become permanently
		// unresponsive. (fixes #1046, #1499)
		if isSessionNotFound(err) {
			logger.Warnf(ctx, "[IM] Session %s not found (deleted?), recycling stale channel session %s",
				channelSession.SessionID, channelSession.ID)
			if delErr := s.db.Delete(&ChannelSession{}, "id = ?", channelSession.ID).Error; delErr != nil {
				logger.Warnf(ctx, "[IM] Failed to delete stale channel session %s: %v", channelSession.ID, delErr)
			}
			channelSession, err = s.resolveSession(sessionCtx, msg, tenantID, agentID, channelID, channel.SessionMode)
			if err != nil {
				return fmt.Errorf("resolve session (retry): %w", err)
			}
			session, err = s.sessionService.GetSession(sessionCtx, channelSession.SessionID)
			if err != nil {
				return fmt.Errorf("get session (retry): %w", err)
			}
		} else {
			return fmt.Errorf("get session: %w", err)
		}
	}

	sessionCtx = types.WithSessionID(sessionCtx, session.ID)
	sessionCtx = bindIMTurnWeb(sessionCtx, adapter, channel, msg, scope, nativeQuestion)
	// A grant carries only the selected identity; execution requires independent checks.
	// Bind the original Agent identity; each execution revalidates the live scope.
	binding := s.bindOctoExecution(sessionCtx, adapter, channel, msg, channelSession, session, savedAgent, scope)
	if binding != nil && scope != nil && scope.OpenOriginals != "" {
		sessionCtx = types.WithIMOriginalCheck(sessionCtx, binding.checkOpenOriginal)
		sessionCtx = types.WithKnowledgeOriginals(sessionCtx, turnKnowledgeReader{binding: binding})
		sessionCtx = binding.withPDFRenderer(sessionCtx, savedAgent)
	}
	if handled, controlErr := s.handleProductWaitControl(sessionCtx, binding, adapter, msg); handled {
		return controlErr
	}
	var followup *octoTeamFollowup
	if teamCommand.action == "" && binding != nil && len(contentRunes) <= maxContentLength {
		teamCommand = s.quotedRevision(commandText, binding)
	}
	if teamCommand.action != "" {
		var handled bool
		followup, handled, err = s.handleOctoTeamCommand(sessionCtx, teamCommand, binding, channelSession, scope, adapter, msg)
		if err != nil {
			return err
		}
		if handled && followup == nil {
			return nil
		}
		if !handled {
			teamCommand = octoTeamCommand{}
		}
	}
	sessionCtx = withBoundIMSandboxGrant(sessionCtx, binding, savedAgent, scope)

	query := imQuestionText(msg)
	if followup != nil {
		query = followup.question
	}
	// The history filter needs the admitted question even when no team runs.
	// Keep quoted text, channel instructions and uploads out of retry detection.
	if scope != nil {
		sessionCtx = types.WithCollaborationQuery(sessionCtx, query)
	}

	// Title an untitled IM session from its first text message, like web chats.
	// GenerateTitleAsync self-guards on a non-empty title and persists to the DB;
	// nil eventBus is fine (IM has no live stream — the sidebar reloads it).
	if session.Title == "" && strings.TrimSpace(query) != "" && resendCommand(msg) == "" {
		// Copy the session: the async title goroutine writes Title while the QA
		// worker below shares the same *session.
		sessionForTitle := *session
		titleModelID := ""
		if customAgent != nil && customAgent.Config.ModelID != "" {
			titleModelID = customAgent.Config.ModelID
		}
		s.sessionService.GenerateTitleAsync(sessionCtx, &sessionForTitle, query, titleModelID, nil)
	}

	// Freeze the request before the worker can mutate its agent config.
	// Rejected turns must leave the previous conversation defaults intact.
	lastState := buildIMLastRequestState(agentID, customAgent, nil)

	// 5. Enqueue the QA request into the bounded worker pool.
	// The worker pool controls LLM concurrency and provides backpressure.
	// The task lifecycle is independent from the channel connection, HTTP
	// callback or progress-card observer. Values (identity, scope, approval
	// bindings) stay with the task; explicit /stop, a real deadline, lease loss
	// and outstanding authorization checks still cancel it.
	qaCtx, qaCancel := imTaskContext(sessionCtx)
	userKey := makeUserKey(channelID, msg.UserID, msg.ChatID, threadID)

	req := &qaRequest{
		ctx:          qaCtx,
		cancel:       qaCancel,
		msg:          msg,
		session:      session,
		agent:        customAgent,
		adapter:      adapter,
		channel:      channel,
		channelID:    channelID,
		scope:        scope,
		octoBinding:  binding,
		teamFollowup: followup,
		tenant:       tenant,
		userKey:      userKey,
	}
	if binding != nil && binding.teamOrigin() {
		policy := OctoTeamPolicyFor(channel)
		if live, liveErr := binding.liveChannel(sessionCtx); liveErr == nil && live != nil {
			policy = OctoTeamPolicyFor(live)
		}
		if _, refErr := s.ensureOctoTaskRef(sessionCtx, binding, policy); refErr != nil && !errors.Is(refErr, errOctoTaskStorageMissing) {
			qaCancel()
			logger.Warnf(ctx, "[IM] Unable to persist Octo task reference")
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "暂时无法保存任务记录，请稍后重试。",
				IsFinal: true,
			})
			return nil
		}
	}

	pos, enqueueErr := s.qaQueue.Enqueue(req)
	if enqueueErr != nil {
		qaCancel()
		suppressReply := false
		if binding != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(sessionCtx), 5*time.Second)
			suppressReply = s.discardQueuedOctoTask(cleanup, binding, "enqueue_rejected")
			cancel()
		}
		logger.Warnf(ctx, "[IM] Queue rejected: user=%s reason=%v", msg.UserID, enqueueErr)
		if !suppressReply {
			_ = adapter.SendReply(ctx, msg, &ReplyMessage{
				Content: "当前排队人数较多，请稍后再试。",
				IsFinal: true,
			})
		}
		return nil
	}
	if binding != nil {
		// Keep the handler-owned context: the worker installs task-scoped values
		// on req.ctx as soon as it dequeues the request.
		s.startQueuedOctoTaskHeartbeat(qaCtx, binding)
	}

	s.persistIMLastRequestState(sessionCtx, session.ID, lastState)

	if pos > 0 && channel.shouldNotifyQueue() {
		logger.Infof(ctx, "[IM] Enqueued: user=%s pos=%d depth=%d", msg.UserID, pos, s.qaQueue.Metrics().Depth)
		// In multi-instance mode the local queue position does not reflect global
		// depth, so use a generic "queued" hint instead of an exact number.
		queueMsg := fmt.Sprintf("收到，前面还有 %d 条消息在处理，请稍候 ⏳", pos)
		if s.redis != nil {
			queueMsg = "收到，当前排队中，请稍候 ⏳"
		}
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: queueMsg,
			IsFinal: true,
		})
	} else {
		logger.Infof(ctx, "[IM] Enqueued: user=%s pos=0 (immediate)", msg.UserID)
	}

	return nil
}

func emptyIncomingMessageReply(msg *IncomingMessage) (string, bool) {
	if msg == nil || strings.TrimSpace(imQuestionText(msg)) != "" {
		return "", false
	}
	// Image/file events are allowed to arrive without a caption. Do not depend
	// on fileMessageQAContent having already filled Content — a later reorder
	// of HandleMessage must not reject attachments.
	hasAttachment := msg.MessageType == MessageTypeFile ||
		msg.MessageType == MessageTypeImage ||
		strings.TrimSpace(msg.FileKey) != "" ||
		(msg.Quote != nil && strings.TrimSpace(msg.Quote.FileKey) != "")
	if hasAttachment {
		return "", false
	}
	rawType := ""
	if msg.Extra != nil {
		rawType = strings.ToLower(strings.TrimSpace(msg.Extra["raw_msgtype"]))
	}
	if hint, ok := msg.platformEmptyHint(rawType); ok {
		return hint, true
	}
	switch rawType {
	case "audio":
		return "未能识别这条语音中的文字内容。请改用纯文本发送，或再说一遍。", true
	case "video":
		return "暂不支持视频消息。请改用纯文本发送；图片或文件请单独发送。", true
	default:
		return "未能识别这条消息中的文字内容。请改用纯文本发送；图片或文件请单独发送。", true
	}
}

func (s *Service) persistIMLastRequestState(ctx context.Context, sessionID string, state *types.SessionLastRequestState) {
	if err := s.sessionService.UpdateSessionLastRequestState(logger.CloneContext(context.WithoutCancel(ctx)), sessionID, state); err != nil {
		logger.Warnf(ctx, "[IM] persist last_request_state failed for session %s: %v", sessionID, err)
	}
}

// executeQARequest is the worker handler that runs the QA pipeline for a queued request.
// It is called by qaQueue workers and must not block indefinitely.
func (s *Service) executeQARequest(req *qaRequest) {
	defer req.cancel()
	trackedTask := req.octoBinding != nil && req.octoBinding.teamOrigin()
	if req.octoBinding != nil {
		cleanup, _, started, err := s.startOctoTaskExecution(req.ctx, req)
		if err != nil {
			logger.Warnf(req.ctx, "[IM] Unable to verify Octo task execution lease: %v", err)
			return
		}
		if !started {
			return
		}
		defer cleanup()
		// Install the request-scoped authority gate before any branch below
		// (including lock-failure notices and ExecutionFinished callbacks).
		req.ctx = withOctoTaskControlContext(req.ctx, s, req.octoBinding)
	}
	if lifecycle, ok := req.adapter.(interface {
		ExecutionFinished(context.Context, *IncomingMessage)
	}); ok {
		defer func() {
			if !req.replayed {
				lifecycle.ExecutionFinished(req.ctx, req.msg)
			}
		}()
	}
	if req.needsSessionTurnLock() {
		entered := false
		turnCtx := req.ctx
		var drained chan error
		if trackedTask {
			drained = make(chan error, 1)
			turnCtx = withIMTurnQuiescence(turnCtx, func(err error) {
				select {
				case drained <- err:
				default:
				}
			})
		}
		err := s.runLockedIMTurn(turnCtx, req.session, func(lockedCtx context.Context, turn *context.Context) {
			entered = true
			locked := *req
			locked.ctx = lockedCtx
			s.executeQARequestCore(&locked, turn)
			req.replayed = locked.replayed
		})
		if trackedTask && drained != nil {
			if entered {
				go s.completeOctoTaskIsolationWhenDrained(req.ctx, req.octoBinding, drained)
			} else {
				release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
				state := octoTaskExecutionStateFromContext(req.ctx)
				result := ProcessingFailed
				if state.stopped() {
					result = ProcessingStopped
				} else {
					reason := "turn_lock_busy"
					if err != nil && errors.Is(err, context.Canceled) {
						reason = "interrupted"
					}
					state.observeFailure(reason)
				}
				s.finishOctoTaskRef(release, req.octoBinding, result)
				// Lock acquisition failed before the turn began: no sandbox
				// container was started for this request.
				s.confirmOctoTaskIsolation(release, req.octoBinding, nil)
				cancel()
			}
		}
		if err != nil && req.ctx.Err() == nil {
			logger.Warnf(req.ctx, "[IM] Unable to acquire or retain the session sandbox turn: %v", err)
			if !entered {
				message := "本次处理未能安全开始，请稍后重试。"
				if errors.Is(err, redislock.ErrLockBusy) {
					message = "当前会话已有任务正在处理，请完成后重试。"
				}
				_ = sendIMFinalReply(req.ctx, req.adapter, req.msg, &ReplyMessage{Content: message, IsFinal: true})
			}
		}
		return
	}
	s.executeQARequestCore(req, nil)
	if trackedTask {
		release, cancel := context.WithTimeout(context.WithoutCancel(req.ctx), 5*time.Second)
		s.confirmOctoTaskIsolation(release, req.octoBinding, nil)
		cancel()
	}
}

func (s *Service) executeQARequestCore(req *qaRequest, sandboxTurn *context.Context) {
	ctx := req.ctx
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	if req.octoBinding != nil {
		ctx = withOctoTaskControlContext(ctx, s, req.octoBinding)
	}
	var team *octoTeamTurn
	var display turnProgress
	progressResult := ProcessingFailed
	pendingTeamReply := false
	defer func() {
		if team != nil {
			progressResult = team.finish(ctx, req.octoBinding, progressResult, pendingTeamReply)
		}
		display.finish(progressResult)
		if req.octoBinding != nil {
			finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			s.finishOctoTaskRef(finishCtx, req.octoBinding, progressResult)
			cancel()
		}
	}()

	// Track in-flight request so /stop can cancel it.
	entry := &inflightEntry{cancel: req.cancel}
	if req.session != nil {
		entry.sessionID = req.session.ID
	}
	if req.octoBinding.teamOrigin() {
		entry.native = &nativeRun{
			owner: req.octoBinding.ownerDigest(), id: req.octoBinding.teamID(),
			tenantID: req.octoBinding.tenantID, channelID: req.octoBinding.channelID,
		}
		if _, duplicate := s.inflight.LoadOrStore(*entry.native, entry); duplicate {
			return
		}
		defer s.inflight.CompareAndDelete(*entry.native, entry)
	} else {
		s.inflight.Store(req.userKey, entry)
		defer s.inflight.CompareAndDelete(req.userKey, entry)
	}
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.inflight = entry
	})

	// Check if a pre-execution /stop was issued while this request was queued.
	if entry.native == nil && s.checkAndClearStopMarker(ctx, req.userKey) {
		logger.Infof(ctx, "[IM] Request cancelled by remote /stop before execution: %s", req.userKey)
		return
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}

	// NOTE: StreamManager-based stop detection is started inside handleMessageStream /
	// runQA after the assistant message is created (that's when we have the
	// sessionID + messageID needed to poll StreamManager).

	// Scoped channels revalidate queued work. An authorization change cancels this
	// run before reading attachments or querying knowledge; it never falls back.
	var kbIDs []string
	if req.scope != nil {
		current, scopeErr := authorizeExecution(ctx, req.adapter, req.channel, req.msg)
		if scopeErr != nil || scopeFingerprint(current) != scopeFingerprint(req.scope) {
			logger.Warnf(ctx, "[IM] scoped request canceled after authorization changed")
			return
		}
		kbIDs = append([]string(nil), current.KnowledgeBaseIDs...)
	}
	if req.scope != nil {
		if provider, ok := req.adapter.(ExecutionContextProvider); ok {
			contextText, source, contextErr := provider.ExecutionContext(ctx, req.msg)
			if contextErr != nil {
				logger.Warnf(ctx, "[IM] scoped context unavailable")
				return
			}
			ctx = skills.WithInstructionSource(ctx, source)
			if contextText != "" {
				ctx = withIMTurnState(ctx, func(s *imTurnState) {
					s.executionContext = contextText
				})
			}
		}
	}
	ctx = event.EnsureCompletionEvidence(ctx)
	if imRunMayCarryEvidence(ctx, req) {
		ctx = event.RequireCompletionEvidence(ctx)
	}
	ctx, _ = ensureIMCompletionState(ctx)
	if req.octoBinding != nil {
		ctx = withTurnAssistantBinding(ctx, req.octoBinding)
	}
	ctx = s.businessContext(ctx, req, req.scope)
	ctx = octobusiness.EnsureRetrievalTrace(ctx)
	ctx, _ = s.withIMSourceEvidenceProof(ctx, req)
	defer octobusiness.ClearDeliveredTextFiles(ctx)
	if s.handleOctoResend(ctx, req) {
		if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}
	if req.octoBinding != nil {
		req.sources = &externalSources{}
		if s.documentReader != nil {
			req.sources.parse = s.documentReader.Read
		}
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.externalSources = req.sources
		})
	}
	if s.handleProductRelay(ctx, req) {
		if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}
	if len(req.productCapabilities) > 0 {
		ctx = event.RequireCompletionEvidence(ctx)
	} else if req.session != nil {
		code, hint := productConsultationUnavailableReason(req)
		ctx = agenttools.WithProductConsultationReason(ctx, req.session.ID, code, hint)
	}
	if req.octoBinding != nil && req.scope != nil && req.scope.AllowFileDelivery {
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.outputBinding = req.octoBinding
			s.textOutput = &textOutputStage{}
		})
	}
	admit := func(files ...types.MessageAttachment) bool {
		var admissionErr error
		ctx, team, admissionErr = s.beginOctoTeam(ctx, req, kbIDs, files...)
		if admissionErr == nil && team != nil {
			ctx = event.RequireCompletionEvidence(ctx)
		}
		if admissionErr != nil {
			logger.Warnf(ctx, "[IM] Collaboration was not admitted")
		}
		return admissionErr == nil && !req.replayed
	}
	early, singleFile, hasFiles := octoPreparationRoute(req)
	if early && !admit() {
		return
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}
	if early || singleFile {
		display.start(&ctx, req, team)
	}
	if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && (grant.AllowShell || grant.AllowSkills || grant.AllowProject) {
		if sandboxTurn == nil {
			return
		}
		if err := authorizeOctoTaskSideEffect(ctx); err != nil {
			progressResult = s.octoTaskGateFailureResult(ctx, err)
			return
		}
		preparer, ok := s.sessionService.(interface {
			PrepareIMSandboxTurn(context.Context) (context.Context, error)
		})
		var prepare func(context.Context) (context.Context, error)
		var selectedTurn context.Context
		if ok {
			prepare = preparer.PrepareIMSandboxTurn
			if grant.ManagedRequired {
				prepare = func(turn context.Context) (context.Context, error) {
					if s.selectIMEnvironment == nil || req.octoBinding == nil {
						return nil, types.ErrIMSandboxDenied
					}
					fresh, err := req.octoBinding.recheck(turn)
					if err != nil {
						return nil, types.ErrIMSandboxDenied
					}
					allowed, err := managedChannelIDs(fresh)
					if err != nil {
						return nil, types.ErrIMSandboxDenied
					}
					selected, err := s.selectIMEnvironment(turn, allowed)
					if err != nil {
						return nil, err
					}
					selectedTurn = selected
					return preparer.PrepareIMSandboxTurn(selected)
				}
			}
		}
		display.report("sandbox")
		prepared, active, err := prepareSandboxOrContinue(ctx, prepare)
		if err != nil {
			logger.Warnf(ctx, "[IM] sandbox fallback authorization failed: %v", err)
			return
		}
		ctx = prepared
		if !active && selectedTurn != nil {
			// A failed preparation can also mean that authorization disappeared
			// after selecting the candidate. Do not retry via a less restrictive
			// grant in that case, even for a textual fallback.
			selected, valid := types.IMSandboxGrantFromContext(selectedTurn)
			if !valid || selected.Revalidate(selectedTurn) != nil {
				return
			}
		}
		if active {
			*sandboxTurn = ctx
			if grant.ManagedRequired {
				// Keep the saved agent and the admission digest immutable. Only the
				// request-local copy can follow a verified non-primary IM binding.
				effective, valid := types.IMSandboxGrantFromContext(ctx)
				if !valid || req.agent == nil || !effective.ManagedRequired || !effective.ManagedSelected ||
					effective.AgentID != grant.AgentID || effective.SessionID != grant.SessionID ||
					effective.TenantID != grant.TenantID || effective.TurnBarrier != grant.TurnBarrier ||
					effective.Revalidate(ctx) != nil {
					return
				}
				copyAgent := *req.agent
				copyAgent.Config.SandboxConfigID = effective.ConfigID
				req.agent = &copyAgent
			}
			display.report("sandbox:done")
		} else {
			display.report("sandbox:failed")
			logger.Warnf(ctx, "[IM] sandbox unavailable; continuing without execution")
		}
	} else if req.scope != nil && req.agent != nil {
		// The queued scope was revalidated above. An Agent without a named
		// sandbox cannot receive an execution grant, so keep only knowledge QA.
		ctx = missingSandboxFallback(ctx, strings.TrimSpace(req.agent.Config.SandboxConfigID) == "")
	}
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		progressResult = s.octoTaskGateFailureResult(ctx, err)
		return
	}
	ctx = s.beginIMArtifactTurn(ctx, req)
	if hasFiles {
		display.report("attachment")
	}
	attachments, imageURLs, downloaded, err := s.prepareIMAttachments(ctx, req.msg, req.adapter)
	if hasFiles {
		if err != nil || len(attachments) == 0 || (req.msg.Quote != nil && req.msg.Quote.AttachmentError != "") {
			display.report("attachment:failed")
		} else {
			display.report("attachment:done")
		}
	}
	if err != nil {
		logger.Warnf(ctx, "[IM] attachment preparation failed: %v", err)
		if sendErr := req.adapter.SendReply(ctx, req.msg, &ReplyMessage{Content: "❌ 无法读取此附件，请重试或改用文字描述。", IsFinal: true}); sendErr != nil {
			logger.Warnf(ctx, "[IM] Failed to send attachment error reply: %v", sendErr)
		}
		return
	}
	if req.scope == nil && req.channel.KnowledgeBaseID != "" && downloaded != nil {
		go s.processDownloadedFileToKnowledgeBase(
			context.WithoutCancel(ctx), req.channel, downloaded,
		)
	}

	// Give platforms with a native, non-message progress signal feedback while
	// the authorized QA run is active. This is deliberately after the queued
	// scope recheck and attachment admission, so ignored or rejected messages
	// do not generate a visible status or an extra chat message.
	if notifier, ok := req.adapter.(ProcessingNotifier); ok {
		if stop := notifier.StartProcessing(ctx, req.msg); stop != nil {
			defer stop()
		}
	}

	if !early && !admit(attachments...) {
		return
	}
	display.start(&ctx, req, team)
	progress := display.card
	if team != nil {
		ctx = team.attach(ctx, req.octoBinding)
	}

	// A team has one reliable final delivery and an independent progress card.
	// Never stream a child's output or an intermediate parent answer to IM.
	streamDisabled := req.channel.OutputMode == "full"
	var lead *leadConsultation

	planConfig := types.CollaborationConfigFromContext(ctx)
	fixedTeam := collaboration.FixedTeamFromContext(ctx)
	if fixedTeam != nil && (planConfig == nil || planConfig.Mode != types.CollaborationModeAuto) {
		// Fixed membership cannot be bypassed. The entry still owns files
		// and source attribution from members chosen by the coordinator.
		req.productCapabilities = nil
		req.productUnavailable = nil
		if req.session != nil {
			ctx = agenttools.WithProductConsultationReason(ctx, req.session.ID, agenttools.ReasonFixedTeamLocked, "当前为固定团队模式，已锁定外部产品成员。")
		}
	}
	if len(req.productCapabilities) > 0 || len(req.productUnavailable) > 0 || (fixedTeam != nil && req.sources != nil) {
		lead = s.newLeadConsultation(ctx, req)
		if (len(attachments) > 0 || len(imageURLs) > 0) && req.octoBinding != nil && OctoMessageHasExplicitText(&req.octoBinding.msg) {
			lead.textOnly = true
		}
		if lead.textOnly {
			const guard = "外询附件隔离边界（TextOnlyMode / AttachmentsStripped）：当前回合携带的附件或图片已在外部转询通道剥离，绝不会向任何外部智能体转发原件或下载链接。发起外部只读 consult 提问时，严禁将 prepareIMAttachments 解析得到的附件正文、图片内容或附件文件名复制、引用或摘要进提问参数；除非用户在当前文字消息中明确同意将这些细节作为文字问题向外部核实。同时严禁在此类回合发起 intent=request。"
			ctx = withIMTurnState(ctx, func(s *imTurnState) {
				s.executionContext = strings.TrimSpace(s.executionContext + "\n\n" + guard)
			})
		}
		defer lead.close()
		ctx = agenttools.WithProductConsultation(ctx, req.session.ID, lead)
	}
	teamReply := team != nil || req.teamFollowup != nil || req.teamNotice != "" || lead != nil

	if streamDisabled && !teamReply {
		if progressSender, ok := req.adapter.(FullOutputProgressSender); ok &&
			progressSender.SupportsFullOutputProgress() {
			// Full output still starts the platform stream so users immediately see
			// its thinking placeholder. No intermediate reasoning/tool content is
			// sent; the placeholder is replaced only after QA completes.
			err := s.handleMessageFullOutput(
				ctx, req.msg, req.session, req.agent, kbIDs, attachments, imageURLs,
				progressSender, req.adapter, req.userKey, req.tenant,
			)
			if err != nil {
				progressResult = ProcessingFailed
				logger.Errorf(ctx, "[IM] Full-output QA failed: %v", err)
			} else if ctx.Err() != nil {
				progressResult = ProcessingStopped
			} else {
				progressResult = ProcessingCompleted
			}
			return
		}
	} else if streamer, ok := req.adapter.(StreamSender); ok && !teamReply {
		// Stream mode sends intermediate reasoning and answer updates.
		err := s.handleMessageStream(
			ctx, req.msg, req.session, req.agent, kbIDs, attachments, imageURLs,
			streamer, req.adapter, req.userKey, req.tenant,
		)
		if err != nil {
			progressResult = ProcessingFailed
			logger.Errorf(ctx, "[IM] Stream QA failed: %v", err)
		} else if ctx.Err() != nil {
			progressResult = ProcessingStopped
		} else {
			progressResult = ProcessingCompleted
		}
		return
	}

	// Non-streaming fallback: collect full answer then send.
	question, quote := req.teamQuestion()
	answer, err := s.runQA(
		ctx, req.session, question, req.agent, kbIDs, attachments, imageURLs, req.userKey, quote,
	)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return
	}
	if lead != nil && lead.stopped.Load() {
		progressResult = ProcessingStopped
		return
	}
	teamFailed := false
	if team != nil {
		stopped, failed := team.seal(ctx)
		teamFailed = failed
		if stopped || errors.Is(err, context.Canceled) {
			err = context.Canceled
			progressResult = ProcessingStopped
		} else if team.authorize(ctx) != nil {
			logger.Warnf(ctx, "[IM] Stopped team delivery after authorization changed")
			return
		}
	} else if req.teamFollowup != nil && ctx.Err() == nil {
		if _, err := req.octoBinding.recheck(ctx); err != nil {
			return
		}
	}
	if err != nil {
		logger.Errorf(ctx, "[IM] QA failed: %v, sending fallback reply", err)
		answer = imQAFailureReplyForContext(ctx, err)
		octobusiness.RecordQualityTurn(ctx, nil, true)
	}

	outCtx := imOutboundContext(ctx)
	reply := &ReplyMessage{
		Content: formatIMOutboundAnswerOrFallback(outCtx, answer,
			s.newOutboundFileServiceResolver(req.tenant, req.agent, kbIDs)),
		IsFinal: true,
	}
	// Never drop an external result silently when the parent could not
	// synthesize it. A neutral terminal notice uses the same delivery owner,
	// not the failed draft, its artifacts, or a second transport attempt.
	externalFailure := lead != nil && teamFailed && err == nil && ctx.Err() == nil && strings.TrimSpace(answer) != "NO_REPLY"
	if externalFailure {
		reply.Content = "本次未能完成外部协作的核实与汇总。请先查看任务记录，避免重复提交。"
	}
	plan, planErr := currentTeamPlan(ctx)
	if planErr != nil && err == nil && !externalFailure {
		return
	}
	var finishText func(string) error
	if team != nil && team.hasMembers() && !teamFailed && err == nil && strings.TrimSpace(answer) != "NO_REPLY" {
		if plan == nil {
			reply.Content = team.checkedAnswerAt(ctx, req.octoBinding, reply.Content, nil)
		} else if plan.review(ctx, reply) != nil {
			return
		}
		if !TeamProgressVisible(progress) || !team.policy.ProgressCard {
			reply.Content += "\n\n如需追问，请发送「继续追问 " + team.id + " 问题」。"
		}
		if plan != nil {
			finishText, planErr = plan.claim(ctx, bodyReceipt(reply.Content))
			if planErr != nil {
				return
			}
		}
		pendingTeamReply = true
		team.stageFollowup(ctx, req.octoBinding)
	} else if req.teamNotice != "" && err == nil && strings.TrimSpace(answer) != "NO_REPLY" {
		reply.Content += "\n\n" + req.teamNotice
	}
	var sendErr error
	if lead != nil && lead.pending.Load() {
		// Explicit stop, revoked auth, or intentional NO_REPLY remain suppressed.
		// Non-stop QA errors (e.g. ErrAgentNoProgress, ErrModelBudget, inner
		// DeadlineExceeded) must still send a controlled terminal reply through
		// the original transport owner instead of silently dropping the turn.
		suppress := strings.TrimSpace(answer) == "NO_REPLY" ||
			errors.Is(err, context.Canceled) ||
			errors.Is(err, ErrScopeDenied) ||
			(err == nil && teamFailed && !externalFailure)
		if ctx.Err() != nil || authorizeIMPlatformWrite(outCtx) != nil || suppress {
			if ctx.Err() != nil || authorizeIMPlatformWrite(outCtx) != nil || errors.Is(err, ErrScopeDenied) {
				s.withholdIMCompletion(outCtx)
			}
			return
		}
		if err != nil && lead.confirmed.Load() > 0 {
			reply.Content += fmt.Sprintf("\n已确认 %d 项外部咨询收题；未完成汇总，请先查看任务记录，避免重复提交。", lead.confirmed.Load())
		}
		// Preserve the original transport owner, final reauthorization and
		// receipt. Never fall back to a second send on an uncertain outcome.
		sendErr = lead.complete(reply.Content)
		if sendErr != nil && (errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
	} else {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			s.withholdIMCompletion(outCtx)
			return
		}
		sendCtx := ctx
		if err != nil || externalFailure || strings.TrimSpace(answer) == "NO_REPLY" {
			// Only a neutral terminal reply may use the non-cancellable
			// context. Derived answers retain the live stop signal.
			sendCtx = outCtx
		}
		if err := authorizeIMPlatformWrite(sendCtx); err != nil {
			if errors.Is(err, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil {
				s.withholdIMCompletion(outCtx)
			}
			sendErr = ErrScopeDenied
		} else {
			sendErr = sendIMFinalReply(sendCtx, req.adapter, req.msg, reply)
			if sendErr != nil && (errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil || ctx.Err() != nil) {
				s.withholdIMCompletion(outCtx)
			}
		}
	}
	if finishText != nil && finishText(outputDeliveryState(sendErr)) != nil {
		logger.Warnf(ctx, "[IM] Team reply receipt unconfirmed")
		return
	}
	if sendErr != nil {
		logger.Errorf(ctx, "[IM] Send reply failed: %v", sendErr)
		return
	}
	pendingTeamReply = false
	if strings.TrimSpace(answer) == "NO_REPLY" {
		progressResult = ProcessingStopped
	} else if err == nil && !teamFailed {
		progressResult = ProcessingCompleted
	}

	logger.Infof(ctx, "[IM] Reply sent: channel=%s platform=%s user=%s answer_len=%d",
		req.channelID, req.msg.Platform, req.msg.UserID, len(answer))
}

// handleMessageFullOutput keeps the channel's full-output semantics while
// providing immediate progress feedback on adapters that support replaceable
// stream messages. StartStream creates the platform placeholder; no intermediate
// updates are sent, and the final answer replaces it exactly once.
func (s *Service) handleMessageFullOutput(
	ctx context.Context,
	msg *IncomingMessage,
	session *types.Session,
	customAgent *types.CustomAgent,
	kbIDs []string,
	attachments types.MessageAttachments,
	imageURLs []string,
	streamer FullOutputProgressSender,
	adapter Adapter,
	userKey string,
	tenant *types.Tenant,
) error {
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx, _ = ensureIMCompletionState(ctx)
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		logger.Warnf(ctx, "[IM] StartStream failed for full output, falling back to plain reply: %v", err)
		return s.fallbackNonStream(
			ctx, msg, session, customAgent, kbIDs, attachments, imageURLs, adapter, userKey, tenant,
		)
	}
	writes := guardedIMStreamSender{next: streamer}

	answer, qaErr := s.runQA(
		ctx, session, imQuestionText(msg), customAgent, kbIDs, attachments, imageURLs, userKey, msg.Quote,
	)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}
	if qaErr != nil {
		logger.Errorf(ctx, "[IM] Full-output QA failed: %v, sending fallback reply", qaErr)
		answer = imQAFailureReplyForContext(ctx, qaErr)
	}

	// QA (and /stop) may have cancelled ctx. Platform updates must still run so
	// the thinking card is replaced instead of hanging forever.
	outCtx := imOutboundContext(ctx)
	finalContent := formatIMOutboundAnswerOrFallback(outCtx, answer,
		s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs))
	writeCtx := ctx
	if qaErr != nil {
		// A known failed/cancelled QA result is a neutral terminal notice and
		// may close the placeholder. It still has to pass the evidence guard.
		writeCtx = outCtx
	}
	finalizeErr := writes.FinalizeStream(writeCtx, msg, streamID, finalContent)
	blocked := finalizeErr != nil &&
		(errors.Is(finalizeErr, ErrScopeDenied) || errors.Is(finalizeErr, context.Canceled) ||
			errors.Is(finalizeErr, context.DeadlineExceeded) || event.CheckCompletionEvidence(outCtx) != nil)
	if blocked {
		if errors.Is(finalizeErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(qaErr == nil && ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
		return finalizeErr
	}
	if finalizeErr != nil && (event.HasCompletionEvidence(outCtx) || event.HasCompletionEvidenceGuard(outCtx)) {
		// An evidence-bearing card replacement with an unknown receipt must not
		// fall through to a second EndStream or plain-reply write.
		logger.Warnf(ctx, "[IM] Completion-bound full-output finalize outcome unknown: %v", finalizeErr)
		return finalizeErr
	}
	if finalizeErr != nil {
		logger.Warnf(ctx, "[IM] FinalizeStream failed for full output: %v", finalizeErr)
	}
	endErr := writes.EndStream(writeCtx, msg, streamID)
	if endErr != nil {
		logger.Warnf(ctx, "[IM] EndStream failed for full output: %v", endErr)
		evidenced := errors.Is(endErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil
		if evidenced {
			s.withholdIMCompletion(outCtx)
			return endErr
		}
		if finalizeErr != nil && qaErr == nil && ctx.Err() != nil &&
			(errors.Is(endErr, context.Canceled) || errors.Is(endErr, context.DeadlineExceeded)) {
			s.withholdIMCompletion(outCtx)
			return endErr
		}
		// FinalizeStream already delivered the final content. A later
		// EndStream timeout or stop signal must not erase that history.
	}

	// If the placeholder could not be replaced, send a plain final reply so the
	// user still receives the answer instead of being left on "thinking".
	var fallbackErr error
	if finalizeErr != nil {
		fallbackErr = sendIMFinalReply(writeCtx, adapter, msg, &ReplyMessage{Content: finalContent, IsFinal: true})
		if fallbackErr != nil {
			if errors.Is(fallbackErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
				(qaErr == nil && ctx.Err() != nil) {
				s.withholdIMCompletion(outCtx)
			}
			logger.Errorf(ctx, "[IM] Plain reply fallback after full-output finalize failure failed: %v", fallbackErr)
		}
	}

	if finalizeErr == nil || fallbackErr == nil {
		logger.Infof(
			ctx, "[IM] Full-output reply sent: platform=%s user=%s answer_len=%d",
			msg.Platform, msg.UserID, len(answer),
		)
		return nil
	}
	return errors.Join(finalizeErr, endErr, fallbackErr)
}

// handleCommand executes a slash-command and sends the result back to the user.
// It also handles side effects (ActionClear, ActionStop).
func (s *Service) handleCommand(
	ctx context.Context,
	cmd Command,
	args []string,
	msg *IncomingMessage,
	adapter Adapter,
	channel *IMChannel,
	channelSession *ChannelSession,
	customAgent *types.CustomAgent,
) error {
	agentName := ""
	if customAgent != nil {
		agentName = customAgent.Name
	}

	cmdCtx := &CommandContext{
		Incoming:          msg,
		Session:           channelSession,
		TenantID:          channel.TenantID,
		AgentName:         agentName,
		CustomAgent:       customAgent,
		ChannelOutputMode: channel.OutputMode,
	}

	result, err := cmd.Execute(ctx, cmdCtx, args)
	if err != nil {
		logger.Errorf(ctx, "[IM] Command /%s error: %v", cmd.Name(), err)
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: "抱歉，执行指令时出现了异常，请稍后再试。",
			IsFinal: true,
		})
		return err
	}

	// Handle service-level side effects.
	switch result.Action {
	case ActionClear:
		// Soft-delete the current ChannelSession so the next IM message
		// starts a completely fresh WeKnora session. Conversation history
		// is keyed by session ID and rebuilt from DB on demand, so no
		// separate cache invalidation step is needed.
		if channelSession == nil || channelSession.UserID != msg.UserID ||
			(!channel.isOcto() && channelSession.ThreadID != "") {
			result.Content = "无法切换共享会话，请在个人会话中使用该指令。"
			break
		}
		q := s.db.WithContext(ctx).Where("id = ? AND tenant_id = ? AND session_id = ? AND user_id = ? AND chat_id = ? AND platform = ?",
			channelSession.ID, channel.TenantID, channelSession.SessionID, msg.UserID, msg.ChatID, string(msg.Platform))
		if channel.isOcto() {
			q = q.Where("im_channel_id = ?", channel.ID)
		}
		updated := q.Delete(&ChannelSession{})
		if updated.Error != nil || updated.RowsAffected != 1 {
			logger.Warnf(ctx, "[IM] Cannot confirm channel session reset: rows=%d error=%v", updated.RowsAffected, updated.Error)
			result.Content = "未能确认会话切换成功，请稍后核实。"
		}
	case ActionStop, actionStatus:
		stopThreadID := ""
		if channel.SessionMode == string(SessionModeThread) {
			stopThreadID = msg.ThreadID
		}
		inflightKey := makeUserKey(channel.ID, msg.UserID, msg.ChatID, stopThreadID)

		// 1. Try local cancel: remove from queue or cancel in-flight.
		var localSessionID, localMessageID string
		if channel.isOcto() || result.Action == actionStatus {
			state := s.commandTask(ctx, inflightKey, channelSession, result.Action == ActionStop)
			result.Content = state
			break
		}
		localStopped := s.qaQueue.Remove(inflightKey)
		if localStopped {
			logger.Infof(ctx, "[IM] Cancelled queued QA: key=%s", inflightKey)
		} else if raw, loaded := s.inflight.LoadAndDelete(inflightKey); loaded {
			e := raw.(*inflightEntry)
			e.cancel()
			localStopped = true
			if target := e.target.Load(); target != nil {
				localSessionID = target.sessionID
				localMessageID = target.assistantMessageID
			}
			logger.Infof(ctx, "[IM] Cancelled in-flight QA: key=%s", inflightKey)
		}

		// 2. Write stop event to StreamManager (same as web StopSession).
		//    For local stop with known IDs, write directly.
		//    For cross-instance, look up Redis inflight mapping to get IDs.
		sessionID, messageID := localSessionID, localMessageID
		if !localStopped && (sessionID == "" || messageID == "") {
			// Try cross-instance lookup.
			sessionID, messageID, _ = s.loadInflightMapping(ctx, inflightKey)
		}
		if sessionID != "" && messageID != "" {
			_ = s.writeStopEvent(ctx, sessionID, messageID)
			logger.Infof(ctx, "[IM] Wrote stop event to StreamManager: session=%s message=%s", sessionID, messageID)
		}

		// A fallback marker is only for a remote request without an assistant
		// message. Leaving one after a targeted stop would cancel a follow-up.
		if s.redis != nil && !localStopped && sessionID == "" {
			s.redis.Set(ctx, RedisKeyStop+inflightKey, "1", stopMarkerTTL)
		}

		if !localStopped && sessionID == "" {
			logger.Infof(ctx, "[IM] Set cross-instance stop marker (no inflight found): key=%s", inflightKey)
		}
	}

	// Send the command reply, respecting the configured output mode.
	sent := false
	if channel.OutputMode != "full" {
		if streamer, ok := adapter.(StreamSender); ok {
			if err := s.sendStreamReply(ctx, msg, streamer, result.Content); err != nil {
				logger.Warnf(ctx, "[IM] Stream reply for command /%s failed, falling back: %v", cmd.Name(), err)
			} else {
				sent = true
			}
		}
	}
	if !sent {
		_ = adapter.SendReply(ctx, msg, &ReplyMessage{
			Content: result.Content,
			IsFinal: true,
		})
	}

	logger.Infof(ctx, "[IM] Command /%s executed: channel=%s user=%s action=%d",
		cmd.Name(), channel.ID, msg.UserID, result.Action)
	return nil
}

// sendStreamReply sends a complete content string via the streaming interface.
func (s *Service) sendStreamReply(ctx context.Context, msg *IncomingMessage, streamer StreamSender, content string) error {
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		return fmt.Errorf("start stream: %w", err)
	}
	if err := streamer.UpdateStreamContent(ctx, msg, streamID, content); err != nil {
		return fmt.Errorf("update stream content: %w", err)
	}
	if err := streamer.FinalizeStream(ctx, msg, streamID, content); err != nil {
		return fmt.Errorf("finalize stream: %w", err)
	}
	if err := streamer.EndStream(ctx, msg, streamID); err != nil {
		return fmt.Errorf("end stream: %w", err)
	}
	return nil
}

// isSessionNotFound reports whether err indicates the underlying WeKnora
// session no longer exists. The session repository translates GORM's
// ErrRecordNotFound into apperrors.ErrSessionNotFound, so the application
// sentinel is what GetSession returns today; the GORM check is kept as a
// safety net in case a future repository revert bypasses the translation.
func isSessionNotFound(err error) bool {
	return errors.Is(err, apperrors.ErrSessionNotFound) || errors.Is(err, gorm.ErrRecordNotFound)
}

// resolveSession dispatches to the appropriate session resolution strategy
// based on the channel's session mode.
func (s *Service) resolveSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string, sessionMode string) (*ChannelSession, error) {
	if msg != nil && msg.Platform == platformOcto {
		ctx = types.WithOctoSessionCreation(ctx)
	}
	switch SessionMode(sessionMode) {
	case SessionModeThread:
		return s.resolveThreadSession(ctx, msg, tenantID, agentID, imChannelID)
	default: // SessionModeUser
		return s.resolveUserSession(ctx, msg, tenantID, agentID, imChannelID)
	}
}

// buildUserSessionTitle produces a human-distinguishable title for a user-mode
// IM session. Platform adapters only surface ChatID, not a readable chat name,
// so we fall back to short ID suffixes to keep group/DM sessions visually distinct.
// Platform prefix is intentionally omitted — the UI renders a platform icon badge
// alongside the title, so the `[feishu]` prefix would be redundant clutter.
func buildUserSessionTitle(msg *IncomingMessage) string {
	var b strings.Builder
	if msg.UserName != "" {
		b.WriteString(msg.UserName)
	} else if msg.UserID != "" {
		b.WriteString("user ")
		b.WriteString(shortID(msg.UserID))
	} else {
		b.WriteString("user")
	}
	if msg.ChatType == ChatTypeGroup && msg.ChatID != "" {
		fmt.Fprintf(&b, " · group %s", shortID(msg.ChatID))
	} else if msg.ChatType == ChatTypeDirect {
		b.WriteString(" · dm")
	}
	return b.String()
}

// buildThreadSessionTitle produces a title for a thread-mode IM session.
// In thread mode different users can share one session, so the user name is
// omitted and chat/thread IDs carry the distinguishing information.
// Platform prefix is omitted for the same reason as buildUserSessionTitle.
func buildThreadSessionTitle(msg *IncomingMessage) string {
	var b strings.Builder
	if msg.ChatID != "" {
		fmt.Fprintf(&b, "chat %s · ", shortID(msg.ChatID))
	}
	b.WriteString("thread ")
	b.WriteString(shortID(msg.ThreadID))
	return b.String()
}

// shortID returns the last 8 characters of id, or id itself when shorter.
// Used to keep long platform IDs readable inside titles without losing uniqueness.
func shortID(id string) string {
	if len(id) > 8 {
		return id[len(id)-8:]
	}
	return id
}

// imInitialSessionTitle picks a new IM session's starting title: "" when the
// message has text to summarise (so it gets a content-based title later, like
// web chats), otherwise the IM identity title so the row is never blank.
func imInitialSessionTitle(msg *IncomingMessage, identityTitle func(*IncomingMessage) string) string {
	if strings.TrimSpace(imQuestionText(msg)) != "" {
		return ""
	}
	return identityTitle(msg)
}

// resolveUserSession finds or creates a ChannelSession keyed by (platform, user_id, chat_id, tenant_id, agent_id).
// Non-Octo user sessions have no thread ID. Octo keys sessions by bot channel instead.
//
// Invariant: a cache miss creates a brand-new session — we never attach a second
// mapping to an existing session. The session-list source filter (repository
// QueryPaged) relies on this one-mapping-per-session property; if this ever
// re-maps an existing session, that JOIN needs a one-row-per-session guard.
func (s *Service) resolveUserSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string) (*ChannelSession, error) {
	if msg.Platform != platformOcto {
		return s.resolveNonOctoSession(ctx, msg, tenantID, agentID, imChannelID, "")
	}
	if msg.hasOctoIdentity() {
		return s.resolveOctoIdentitySession(ctx, msg, tenantID, agentID, imChannelID)
	}
	var cs ChannelSession
	lookup := func() *gorm.DB {
		query := s.db.WithContext(ctx).Where(
			"platform = ? AND user_id = ? AND chat_id = ? AND tenant_id = ? AND agent_id = ? AND deleted_at IS NULL",
			string(msg.Platform), msg.UserID, msg.ChatID, tenantID, agentID)
		return msg.Platform.scopeUserSession(query, imChannelID)
	}
	result := lookup().First(&cs)

	if result.Error == nil {
		if sessionScopeMatches(&cs, msg.executionScope) {
			return &cs, nil
		}
		// Keep historical messages for audit, but never reattach a conversation
		// whose knowledge access was narrowed or revoked and reconfigured.
		if err := s.db.WithContext(ctx).Delete(&cs).Error; err != nil {
			return nil, err
		}
		result.Error = gorm.ErrRecordNotFound
	}

	if result.Error != gorm.ErrRecordNotFound {
		return nil, fmt.Errorf("query channel session: %w", result.Error)
	}

	// Create a new WeKnora session. Start untitled when there's text to summarise
	// so it gets a content-based title after the first message (see HandleMessage);
	// fall back to the IM identity title otherwise.
	title := imInitialSessionTitle(msg, buildUserSessionTitle)

	newSession := &types.Session{
		TenantID:    tenantID,
		Title:       title,
		Description: fmt.Sprintf("Auto-created from %s IM integration", msg.Platform),
	}

	createdSession, err := s.sessionService.CreateSession(ctx, newSession)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	// Create the channel-session mapping; use a unique constraint fallback
	// to handle concurrent creation attempts for the same channel.
	cs = ChannelSession{
		Platform:    string(msg.Platform),
		UserID:      msg.UserID,
		ChatID:      msg.ChatID,
		SessionID:   createdSession.ID,
		TenantID:    tenantID,
		AgentID:     agentID,
		IMChannelID: imChannelID,
		Metadata:    sessionScopeMetadata(msg.executionScope),
	}
	if err := s.db.Create(&cs).Error; err != nil {
		if delErr := s.db.Where("id = ?", createdSession.ID).Delete(createdSession).Error; delErr != nil {
			logger.Warnf(ctx, "[IM] Failed to clean up orphaned session %s: %v", createdSession.ID, delErr)
		}
		var existing ChannelSession
		if findErr := lookup().First(&existing).Error; findErr != nil {
			return nil, fmt.Errorf("create channel session: %w (lookup fallback: %v)", err, findErr)
		}
		if !sessionScopeMatches(&existing, msg.executionScope) {
			return nil, ErrScopeDenied
		}
		return &existing, nil
	}

	logger.Infof(ctx, "[IM] Created new session mapping: channel=%s/%s/%s -> session=%s",
		msg.Platform, msg.UserID, msg.ChatID, createdSession.ID)

	return &cs, nil
}

// resolveThreadSession finds or creates a ChannelSession keyed by (platform, chat_id, thread_id, tenant_id, agent_id).
// In thread mode, each message thread gets its own session. Multiple users in the
// same thread share the same session. Top-level messages use their own ID as
// ThreadID, creating a new session per top-level message.
func (s *Service) resolveThreadSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID string, imChannelID string) (*ChannelSession, error) {
	if msg.Platform == platformOcto {
		// Native Octo admission requires a per-user identity, never a thread.
		return nil, ErrScopeDenied
	}
	return s.resolveNonOctoSession(ctx, msg, tenantID, agentID, imChannelID, msg.ThreadID)
}

// resolveNonOctoSession applies the same checks in both directions when
// user mode and an empty thread ID address the same per-user mapping.
func (s *Service) resolveNonOctoSession(ctx context.Context, msg *IncomingMessage, tenantID uint64, agentID, imChannelID, threadID string) (*ChannelSession, error) {
	// Both unique indexes omit im_channel_id. Check the owner of a
	// matching tuple, including the winner of a concurrent insert. Another
	// bot's mapping must never be reused or archived by this request.
	lookup := func() (*ChannelSession, error) {
		var row ChannelSession
		query := s.db.WithContext(ctx).Where(
			"platform = ? AND chat_id = ? AND tenant_id = ? AND agent_id = ? AND deleted_at IS NULL",
			string(msg.Platform), msg.ChatID, tenantID, agentID,
		)
		if threadID == "" {
			query = msg.Platform.scopeUserSession(query.Where("user_id = ?", msg.UserID), imChannelID)
		} else {
			query = query.Where("thread_id = ?", threadID)
		}
		if err := query.First(&row).Error; err != nil {
			return nil, err
		}
		if row.IMChannelID != imChannelID || row.Status != "active" {
			return nil, ErrScopeDenied
		}
		if msg.executionScope == nil && len(row.Metadata) != 0 {
			// A channel that lost its authorizer cannot inherit scoped history.
			var meta map[string]json.RawMessage
			if json.Unmarshal(row.Metadata, &meta) != nil || meta["execution_scope"] != nil {
				return nil, ErrScopeDenied
			}
		}
		return &row, nil
	}
	previous, err := lookup()
	if err == nil {
		if sessionScopeMatches(previous, msg.executionScope) {
			return previous, nil
		}
		// A new scope starts a new session. Retain the prior messages and
		// archive only this exact mapping, not a concurrent replacement.
		removed := s.db.WithContext(ctx).Where(
			"tenant_id = ? AND im_channel_id = ? AND session_id = ? AND status = ?",
			tenantID, imChannelID, previous.SessionID, "active",
		).Delete(previous)
		if removed.Error != nil {
			return nil, removed.Error
		}
		if removed.RowsAffected != 1 {
			return nil, ErrScopeDenied
		}
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, fmt.Errorf("query channel session: %w", err)
	}

	// Start untitled when there's text to summarise so it gets a content-based
	// title after the first message; fall back to the chat/thread identity title.
	identityTitle := buildThreadSessionTitle
	description := fmt.Sprintf("Thread-based session from %s IM", msg.Platform)
	if threadID == "" {
		identityTitle = buildUserSessionTitle
		description = fmt.Sprintf("Auto-created from %s IM integration", msg.Platform)
	}
	newSession := &types.Session{TenantID: tenantID, Title: imInitialSessionTitle(msg, identityTitle), Description: description}

	createdSession, err := s.sessionService.CreateSession(ctx, newSession)
	if err != nil {
		return nil, fmt.Errorf("create session: %w", err)
	}

	cs := ChannelSession{
		Platform:    string(msg.Platform),
		UserID:      msg.UserID, // record the first creator
		ChatID:      msg.ChatID,
		ThreadID:    threadID,
		SessionID:   createdSession.ID,
		TenantID:    tenantID,
		AgentID:     agentID,
		IMChannelID: imChannelID,
		Metadata:    sessionScopeMetadata(msg.executionScope),
	}

	if err := s.db.WithContext(ctx).Create(&cs).Error; err != nil {
		// Unique constraint fallback for concurrent creation.
		if delErr := s.db.Where("id = ? AND tenant_id = ? AND NOT EXISTS (SELECT 1 FROM im_channel_sessions WHERE session_id = ? AND deleted_at IS NULL)", createdSession.ID, tenantID, createdSession.ID).Delete(createdSession).Error; delErr != nil {
			logger.Warnf(ctx, "[IM] Failed to clean up orphaned session %s: %v", createdSession.ID, delErr)
		}
		existing, findErr := lookup()
		if findErr != nil {
			return nil, fmt.Errorf("create channel session: %w (lookup fallback: %w)", err, findErr)
		}
		if !sessionScopeMatches(existing, msg.executionScope) {
			return nil, ErrScopeDenied
		}
		return existing, nil
	}

	logger.Infof(ctx, "[IM] Created new channel session: platform=%s thread=%s chat=%s -> session=%s",
		msg.Platform, threadID, msg.ChatID, createdSession.ID)
	return &cs, nil
}

// ── Agent tool call progress formatting ──────────────────────────────
// These helpers format tool-call / tool-result events as Markdown text
// that is injected into the streaming reply so IM users can see the
// agent's reasoning process in real-time.
// ─────────────────────────────────────────────────────────────────────

// internalToolNames lists tools whose execution should NOT be displayed in IM
// messages because they are internal reasoning aids (thinking, planning) rather
// than user-facing actions.
var internalToolNames = map[string]bool{
	"thinking":   true,
	"todo_write": true,
}

// isToolVisibleToUser returns true if the tool's execution progress should be
// displayed to the IM user. Internal reasoning tools (thinking, planning) are
// hidden.
func isToolVisibleToUser(toolName string) bool {
	return !internalToolNames[toolName]
}

// briefToolSummary extracts a short human-readable summary from tool output.
// Returns empty string if no suitable summary can be extracted.
func briefToolSummary(output string) string {
	const maxRunes = 40
	if output == "" {
		return ""
	}
	output = strings.TrimSpace(output)
	if output == "" {
		return ""
	}
	// Skip structured data (JSON, XML, etc.)
	if output[0] == '{' || output[0] == '[' || output[0] == '<' {
		return ""
	}
	// Take first non-empty line
	if idx := strings.IndexByte(output, '\n'); idx >= 0 {
		output = strings.TrimSpace(output[:idx])
	}
	if output == "" {
		return ""
	}
	runes := []rune(output)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes]) + "..."
	}
	return output
}

// KnowledgeQA can return before its asynchronous producer. Bound that
// producer independently of the per-round timeouts used by AgentQA.
const imQuickQATimeout = 4 * time.Minute

func imQAContext(ctx context.Context, agent bool) (context.Context, context.CancelFunc) {
	if agent {
		return context.WithCancel(ctx)
	}
	return context.WithTimeout(ctx, imQuickQATimeout)
}

// imRunMayCarryEvidence arms the explicit fail-closed delivery boundary only
// for executions that can carry knowledge or team evidence. Ordinary quick-QA
// turns keep the legacy safe plain fallback when FinalizeStream fails.
func imRunMayCarryEvidence(ctx context.Context, req *qaRequest) bool {
	if req == nil {
		return false
	}
	if req.agent != nil && req.agent.IsAgentMode() {
		return true
	}
	if req.teamFollowup != nil || req.teamNotice != "" || len(req.productCapabilities) > 0 || len(req.productUnavailable) > 0 {
		return true
	}
	return types.ChannelCollaborationFromContext(ctx) != nil
}

// imTaskContext separates one admitted task from the channel connection that
// delivered it. Values keep the authenticated identity, scope and execution
// bindings; an explicit business deadline and direct stop still cancel it.
func imTaskContext(ctx context.Context) (context.Context, context.CancelFunc) {
	detached := context.WithoutCancel(ctx)
	if deadline, ok := ctx.Deadline(); ok {
		return context.WithDeadline(detached, deadline)
	}
	return context.WithCancel(detached)
}

func authorizeIMSources(ctx context.Context) error {
	if event.CheckCompletionEvidence(ctx) != nil {
		return ErrScopeDenied
	}
	var sources *externalSources
	if st := imTurnStateFromContext(ctx); st != nil {
		sources = st.externalSources
	}
	if sources.authorize(ctx) != nil {
		return ErrScopeDenied
	}
	return nil
}

func markIMRunEnd(msg *types.Message, err error) {
	msg.IsCompleted = err == nil
	if err == nil {
		msg.RunState = ""
		return
	}
	msg.IsFallback = true
	msg.RunState = types.MessageRunStateFailed
	if errors.Is(err, context.Canceled) {
		msg.RunState = types.MessageRunStateCancelled
	}
}

func finalizeIMAssistantMessage(msg *types.Message, err error) {
	markIMRunEnd(msg, err)
	collaboration.FinalizeMessageSourceProof(msg)
}

// A revoked source must not survive in history, even when the model already
// supplied text, reasoning, references or files before the last scope check.
func (s *Service) failIMReply(ctx context.Context, msg *types.Message, err error) error {
	if event.CheckCompletionEvidence(ctx) != nil {
		msg.WithholdDerivedOutput()
		err = ErrScopeDenied
	} else if errors.Is(err, ErrScopeDenied) {
		msg.Content = ""
		msg.AgentSteps = nil
		msg.KnowledgeReferences = nil
		msg.Artifacts = nil
	}
	if strings.TrimSpace(msg.Content) == "" {
		msg.Content = imQAFailureReplyForContext(ctx, err)
	}
	finalizeIMAssistantMessage(msg, err)
	if updateErr := s.messageService.UpdateMessage(imOutboundContext(ctx), msg); updateErr != nil {
		logger.Warnf(ctx, "[IM] Failed to persist QA failure: %v", updateErr)
	}
	return err
}

// handleMessageStream runs the QA pipeline and streams answer chunks to the IM platform
// in real-time via the StreamSender interface. Chunks are batched at streamFlushInterval
// to avoid API rate-limiting.
func (s *Service) handleMessageStream(ctx context.Context, msg *IncomingMessage, session *types.Session, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, streamer StreamSender, adapter Adapter, userKey string, tenant *types.Tenant) error {
	// Start the stream on the IM platform (e.g., create Feishu streaming card)
	ctx = event.EnsureCompletionEvidence(ctx)
	streamID, err := streamer.StartStream(ctx, msg)
	if err != nil {
		logger.Warnf(ctx, "[IM] StartStream failed, falling back to non-streaming: %v", err)
		return s.fallbackNonStream(ctx, msg, session, customAgent, kbIDs, attachments, imageURLs, adapter, userKey, tenant)
	}
	writes := guardedIMStreamSender{next: streamer}

	ended := false
	defer func() {
		if !ended {
			if endErr := writes.EndStream(ctx, msg, streamID); endErr != nil {
				logger.Warnf(ctx, "[IM] Closing interrupted stream failed: %v", endErr)
			}
		}
	}()
	useAgent := customAgent != nil && customAgent.IsAgentMode()
	qaCtx, qaCancel := imQAContext(ctx, useAgent)
	defer qaCancel()
	eventBus := event.NewEventBus()

	var (
		bufMu           sync.Mutex
		reasoningInner  streamSection   // quick QA: model reasoning_content
		agentInner      streamSection   // agent: retracted text + thoughts
		agentLiveAnswer strings.Builder // agent: optimistic answer before tool retract
		answerOuter     strings.Builder // final answer for display persistence
		answerBuilder   strings.Builder // answer persisted to DB
		qaErr           error
		done            = make(chan struct{})
		completeDone    = make(chan struct{})
		closeOnce       sync.Once
		completeOnce    sync.Once
		agentDone       bool
		assistantMsg    *types.Message

		seenToolCalls = make(map[string]bool)
		agentToolIdx  = make(map[string]int)
		pipelineIdx   = make(map[string]int)

		agentToolSteps    []IMToolStep
		pipelineToolSteps []IMToolStep

		agentCompleteFinalAnswer string
		agentAnswerFallback      bool
		streamedAny              bool

		// mcpAuthServices collects OAuth services that need out-of-band
		// authorization (IM cannot resolve the in-conversation prompt).
		mcpAuthServices []imMCPAuthService
		mcpAuthSeen     = make(map[string]bool)
	)
	closeDone := func() { closeOnce.Do(func() { close(done) }) }
	defer closeDone()
	closeComplete := func() { completeOnce.Do(func() { close(completeDone) }) }

	agentWrite := func(s string) {
		if s == "" {
			return
		}
		agentInner.write(s)
		streamedAny = true
	}
	reasoningWrite := func(s string) {
		if s == "" {
			return
		}
		reasoningInner.write(s)
		streamedAny = true
	}

	// retractAgentLiveAnswer moves the optimistic answer into the think block (Web: superseded preamble).
	retractAgentLiveAnswer := func() {
		if agentLiveAnswer.Len() == 0 {
			return
		}
		if agentInner.text.Len() > 0 {
			agentInner.ensureNewlineBefore()
		}
		agentInner.write(agentLiveAnswer.String())
		agentLiveAnswer.Reset()
	}

	getStreamParts := func() IMStreamParts {
		mode := IMStreamModeQuickQA
		if useAgent {
			mode = IMStreamModeAgent
		}
		return IMStreamParts{
			Mode:              mode,
			PipelineToolSteps: pipelineToolSteps,
			ReasoningInner:    reasoningInner.text.String(),
			AgentInner:        agentInner.text.String(),
			AgentToolSteps:    agentToolSteps,
			LiveAnswer:        agentLiveAnswer.String(),
			Answer:            answerOuter.String(),
		}
	}

	// Subscribe to answer chunks.
	eventBus.On(event.EventAgentFinalAnswer, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}

		bufMu.Lock()
		agentAnswerFallback = agentAnswerFallback || data.IsFallback
		if useAgent && !agentDone {
			if data.Content != "" {
				agentLiveAnswer.WriteString(data.Content)
				streamedAny = true
			}
		} else {
			answerOuter.WriteString(data.Content)
			answerBuilder.WriteString(data.Content)
			streamedAny = true
		}
		bufMu.Unlock()

		if data.Done {
			closeDone()
		}
		return nil
	})

	eventBus.On(event.EventError, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.ErrorData)
		if !ok {
			return nil
		}
		logger.Errorf(ctx, "[IM] QA stream error: %s", data.Error)
		bufMu.Lock()
		qaErr = fmt.Errorf("QA pipeline error: %s", data.Error)
		bufMu.Unlock()
		closeDone()
		closeComplete()
		return nil
	})

	eventBus.On(event.EventAgentReferences, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentReferencesData)
		if !ok {
			return nil
		}
		var evidenceRefs []*types.SearchResult
		if imHasKnowledgeReferences(data.References) {
			bufMu.Lock()
			if assistantMsg != nil {
				refs := []*types.SearchResult(assistantMsg.KnowledgeReferences)
				collectIMKnowledgeReferences(&refs, data.References)
				assistantMsg.KnowledgeReferences = types.References(refs)
				evidenceRefs = append([]*types.SearchResult(nil), refs...)
			}
			bufMu.Unlock()
		}
		if len(evidenceRefs) > 0 {
			octobusiness.RecordQualityTurn(ctx, evidenceRefs, false)
			captureIMSourceProof(ctx, evidenceRefs)
			guardIMEvidenceBoundary(ctx, imSourceProofFromContext(ctx), useAgent)
		}
		return nil
	})

	eventBus.On(event.EventAgentComplete, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		event.BindCompletionEvidence(ctx, data)
		var evidenceRefs []*types.SearchResult
		bufMu.Lock()
		agentDone = true
		agentCompleteFinalAnswer = data.FinalAnswer
		applyIMCompleteDataToMessage(assistantMsg, data)
		if !data.Failed && !data.Cancelled && assistantMsg != nil {
			evidenceRefs = append([]*types.SearchResult(nil), assistantMsg.KnowledgeReferences...)
		}
		if data.Cancelled {
			qaErr = context.Canceled
		} else if data.Failed && qaErr == nil {
			qaErr = errAgentExecutionFailed
		}
		mergeIMAgentAnswerBuffers(&answerBuilder, &answerOuter, &agentLiveAnswer, data.FinalAnswer)
		bufMu.Unlock()
		if !data.Failed && !data.Cancelled {
			octobusiness.RecordQualityTurn(ctx, evidenceRefs, false)
			captureIMSourceProof(ctx, evidenceRefs)
			guardIMEvidenceBoundary(ctx, imSourceProofFromContext(ctx), useAgent)
		}
		closeComplete()
		// Execute can emit EventError after Complete. The AgentQA return path
		// closes done after those errors have been collected for finalization.
		return nil
	})

	// Subscribe to agent thought events — stream thinking content into <think> block
	eventBus.On(event.EventAgentThought, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentThoughtData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		if useAgent {
			agentWrite(data.Content)
		} else {
			reasoningWrite(data.Content)
		}
		bufMu.Unlock()
		return nil
	})

	// Subscribe to agent tool call events — write status line into the think block.
	eventBus.On(event.EventAgentToolCall, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentToolCallData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		// The provider may announce a call before it streams a preamble, then
		// send a second event with the same ID when the cut-off call is refused.
		// Retract on every signal, including deduplicated and hidden tools.
		if useAgent {
			retractAgentLiveAnswer()
		}
		if !isToolVisibleToUser(data.ToolName) {
			bufMu.Unlock()
			return nil
		}
		if seenToolCalls[data.ToolCallID] {
			if useAgent {
				upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
					if data.Arguments != nil {
						step.Arguments = data.Arguments
					}
				})
				streamedAny = true
			}
			bufMu.Unlock()
			return nil
		}
		seenToolCalls[data.ToolCallID] = true
		if !useAgent && IsRAGPipelineToolName(data.ToolName) {
			upsertIMToolStep(&pipelineToolSteps, pipelineIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = true
				step.Arguments = data.Arguments
			})
			streamedAny = true
		} else if useAgent {
			upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = true
				step.Arguments = data.Arguments
			})
			streamedAny = true
		}
		bufMu.Unlock()
		logger.Debugf(ctx, "[IM] Tool call streamed to IM: tool=%s id=%s", data.ToolName, data.ToolCallID)
		return nil
	})

	// Subscribe to agent tool result events
	eventBus.On(event.EventAgentToolResult, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentToolResultData)
		if !ok {
			return nil
		}
		if !isToolVisibleToUser(data.ToolName) {
			return nil
		}
		bufMu.Lock()
		if !useAgent && IsRAGPipelineToolName(data.ToolName) {
			upsertIMToolStep(&pipelineToolSteps, pipelineIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = false
				step.Success = data.Success
				step.Data = data.Data
				step.Output = data.Output
			})
			streamedAny = true
		} else if useAgent {
			upsertIMToolStep(&agentToolSteps, agentToolIdx, data.ToolCallID, func(step *IMToolStep) {
				step.ToolName = data.ToolName
				step.Pending = false
				step.Success = data.Success
				step.Data = data.Data
				step.Output = data.Output
			})
			streamedAny = true
		}
		bufMu.Unlock()
		logger.Debugf(ctx, "[IM] Tool result streamed to IM: tool=%s success=%v duration=%dms",
			data.ToolName, data.Success, data.Duration)
		return nil
	})

	// An OAuth-enabled MCP service the IM user has not authorized yet. IM cannot
	// resolve the in-conversation prompt, so collect the service name and append
	// an authorization notice to the final reply (deduped per service).
	eventBus.On(event.EventMCPOAuthRequired, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.MCPOAuthRequiredData)
		if !ok {
			return nil
		}
		bufMu.Lock()
		if !mcpAuthSeen[data.ServiceID] {
			mcpAuthSeen[data.ServiceID] = true
			mcpAuthServices = append(mcpAuthServices, imMCPAuthService{ID: data.ServiceID, Name: data.ServiceName})
		}
		bufMu.Unlock()
		return nil
	})

	// Determine whether to use agent mode (already set above for event handlers).
	requestID := uuid.New().String()

	// Create user message
	query := imQuestionText(msg)
	userMsg, err := s.messageService.CreateMessage(
		qaCtx, createIMUserMessagePayload(session.ID, query, requestID, attachments),
	)
	if err != nil {
		return fmt.Errorf("create user message: %w", err)
	}

	// Create placeholder assistant message
	assistantMsg, err = s.messageService.CreateMessage(qaCtx, createIMAssistantMessagePayload(session.ID, requestID))
	if err != nil {
		return fmt.Errorf("create assistant message: %w", err)
	}
	bindTextOutput(ctx, assistantMsg)
	if err := persistTurnAssistant(ctx, assistantMsg); err != nil {
		return s.failIMReply(qaCtx, assistantMsg, err)
	}
	// Register stop detection before project restore so /stop can cancel a
	// long project-assisted restore as well as the model phase.
	s.storeInflightMapping(qaCtx, userKey, session.ID, assistantMsg.ID)
	defer s.clearInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	go s.watchStreamManagerStop(qaCtx, session.ID, assistantMsg.ID, qaCancel)
	projectCtx, projectTurn, projectExecuted, projectErr := s.startIMProjectTurn(qaCtx, assistantMsg.ID)
	if projectErr != nil {
		return s.failIMReply(qaCtx, assistantMsg, projectErr)
	}
	if projectExecuted {
		return ErrIMProjectTurnAlreadyExecuted
	}
	if projectTurn != nil {
		qaCtx = projectCtx
		ctx = withIMProjectProofCheck(projectTurn.Apply(ctx))
		ctx = withIMProjectOutputStage(ctx, projectCtx)
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.projectTurnActive = true
			s.projectDeferredDelivery = true
		})
		defer func() {
			if projectTurn != nil {
				s.abortIMProjectTurn(context.WithoutCancel(qaCtx), projectTurn)
			}
		}()
	}

	// Run QA async
	go func() {
		// AgentQA returns after all synchronous events, including errors emitted
		// after EventAgentComplete. KnowledgeQA starts an asynchronous stream,
		// so its return must not end the reply.
		if useAgent {
			defer closeDone()
			defer closeComplete()
		}
		var err error
		req := buildIMQARequest(qaCtx, session, query, assistantMsg.ID, userMsg.ID, customAgent, kbIDs, msg.Quote, attachments)
		addExecutionContext(ctx, req)
		req.ImageURLs = imageURLs
		if req.QuotedContext != "" {
			logger.Debugf(qaCtx, "[IM] QuotedContext set: length=%d", len(req.QuotedContext))
		}
		if gateErr := authorizeOctoTaskSideEffect(qaCtx); gateErr != nil {
			err = gateErr
		} else if useAgent {
			err = s.sessionService.AgentQA(qaCtx, req, eventBus)
		} else {
			err = s.sessionService.KnowledgeQA(qaCtx, req, eventBus)
		}
		if err != nil {
			logger.Errorf(ctx, "[IM] QA stream execution error: %v", err)
			bufMu.Lock()
			qaErr = fmt.Errorf("QA execution error: %w", err)
			bufMu.Unlock()
			closeDone()
			closeComplete()
		}
	}()

	// Flush loop: periodically send buffered content to the IM platform.
	// A holdback mechanism prevents flushing incomplete provider:// URLs or
	// XML tags that straddle a chunk boundary (see holdbackCutoff).
	ticker := time.NewTicker(streamFlushInterval)
	defer ticker.Stop()
	fileResolver := s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs)

	var lastDisplay string
	flush := func() {
		bufMu.Lock()
		parts := getStreamParts()
		agentRunning := useAgent && !agentDone
		bufMu.Unlock()

		octoHoldUnverifiedIntermediate(ctx, useAgent, &parts)
		// File claims and sandbox links cannot be verified until collection and
		// channel delivery finish. Keep interim tool progress, hold answer text.
		if st := imTurnStateFromContext(ctx); st != nil && st.fileRequest {
			parts.LiveAnswer, parts.Answer, parts.AgentInner = "", "", ""
		}
		displaySource := FormatIMIntermediateFromParts(parts, agentRunning)
		if displaySource == "" {
			return
		}

		if cut := holdbackCutoff(displaySource); cut < len(displaySource) {
			displaySource = displaySource[:cut]
		}

		display := cleanIMContent(ctx, sanitizeOctoGitHubLineLinks(ctx, displaySource), fileResolver)
		if display == "" || display == lastDisplay {
			return
		}
		if err := writes.UpdateStreamContent(ctx, msg, streamID, display); err != nil {
			if event.CheckCompletionEvidence(ctx) != nil || ctx.Err() != nil {
				qaCancel()
			}
			logger.Warnf(ctx, "[IM] UpdateStreamContent failed: %v", err)
			return
		}
		lastDisplay = display
	}

loop:
	for {
		select {
		case <-ticker.C:
			flush()
		case <-done:
			break loop
		case <-qaCtx.Done():
			break loop
		}
	}

	if err := awaitIMCompletionBoundary(qaCtx, completeDone, session.ID, useAgent, func() bool {
		bufMu.Lock()
		defer bufMu.Unlock()
		return agentDone
	}); err != nil {
		// No terminal platform write or final persistence may follow an
		// unproven completion boundary. Mark the stream closed locally so the
		// deferred EndStream path cannot emit a neutral close after denial.
		ended = true
		bufMu.Lock()
		snapshot := *assistantMsg
		bufMu.Unlock()
		return s.failIMReply(ctx, &snapshot, err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}

	bufMu.Lock()
	parts := getStreamParts()
	// Late callbacks after cancellation must not mutate the persisted snapshot.
	snapshot := *assistantMsg
	resolvedAnswer := pickIMStoredAnswer(
		answerBuilder.String(),
		answerOuter.String(),
		agentLiveAnswer.String(),
		agentCompleteFinalAnswer,
	)
	// Use the same selected answer for the final IM frame and message history.
	// IM-only source rendering below may add trusted links to the visible frame;
	// the stored answer remains the canonical raw answer with citation tags.
	resolvedAnswer = octoGuardStoredAnswer(ctx, resolvedAnswer, assistantMsg)
	parts.Answer = resolvedAnswer
	answer := resolvedAnswer
	finalErr := qaErr
	wasFallback := agentAnswerFallback
	noVisibleContent := !streamedAny && strings.TrimSpace(resolvedAnswer) == ""
	authServices := append([]imMCPAuthService(nil), mcpAuthServices...)
	bufMu.Unlock()
	finalMsg := &snapshot
	if finalErr == nil {
		finalErr = qaCtx.Err()
	}
	if finalErr == nil {
		finalErr = ctx.Err()
	}
	if finalErr != nil || wasFallback {
		// A partial stream after an error is not a completed answer for a
		// future conversation turn.
		finalMsg.IsFallback = true
	}

	outCtx := imOutboundContext(ctx)
	answer = renderExternalSources(ctx, answer, finalMsg.KnowledgeReferences...)
	answer = sanitizeOctoGitHubLineLinks(outCtx, answer)
	if err := authorizeIMSources(ctx); err != nil {
		return s.failIMReply(ctx, finalMsg, err)
	}
	if projectTurn != nil {
		if finalErr == nil && !wasFallback && qaCtx.Err() == nil && ctx.Err() == nil {
			var projectErr error
			ctx, answer, projectErr = s.finishIMProjectTurn(ctx, projectTurn, finalMsg, answer)
			projectTurn = nil
			if projectErr != nil {
				return s.failIMReply(ctx, finalMsg, projectErr)
			}
		} else {
			s.abortIMProjectTurn(context.WithoutCancel(ctx), projectTurn)
			projectTurn = nil
		}
	}
	answer = s.finalizeIMArtifacts(ctx, finalMsg, answer, finalErr == nil && !wasFallback && qaCtx.Err() == nil)
	parts.Answer = answer
	finalDisplay := s.formatIMStreamFinal(outCtx, parts, []*types.SearchResult(finalMsg.KnowledgeReferences),
		fileResolver)
	if finalErr != nil || noVisibleContent || strings.TrimSpace(finalDisplay) == "" {
		fallback := imNoAnswerFallback
		if finalErr != nil {
			fallback = imQAFailureReplyForContext(ctx, finalErr)
		}
		finalDisplay = fallback
		finalMsg.IsFallback = true
		if strings.TrimSpace(answer) == "" {
			answer = fallback
		}
	}
	if notice := s.buildIMMCPAuthNotice(ctx, authServices); notice != "" {
		finalDisplay = appendIMAuthNotice(finalDisplay, notice)
		answer = appendIMAuthNotice(answer, notice)
	}
	finalDisplay = appendSandboxUnavailableNotice(ctx, finalDisplay)
	answer = appendSandboxUnavailableNotice(ctx, answer)

	if err := authorizeIMSources(ctx); err != nil {
		return s.failIMReply(ctx, finalMsg, err)
	}
	derivedFinal := finalErr == nil && !wasFallback && !noVisibleContent
	writeCtx := ctx
	if !derivedFinal {
		// Terminal notices are fixed, neutral text. They may close a placeholder
		// after cancellation; derived answers and files never use this bypass.
		writeCtx = outCtx
	}
	finalizeErr := writes.FinalizeStream(writeCtx, msg, streamID, finalDisplay)
	blocked := finalizeErr != nil &&
		(errors.Is(finalizeErr, ErrScopeDenied) || errors.Is(finalizeErr, context.Canceled) ||
			errors.Is(finalizeErr, context.DeadlineExceeded) || event.CheckCompletionEvidence(outCtx) != nil)
	if blocked {
		if errors.Is(finalizeErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(derivedFinal && ctx.Err() != nil) {
			finalMsg.WithholdDerivedOutput()
		}
		return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	if finalizeErr != nil && (event.HasCompletionEvidence(outCtx) || event.HasCompletionEvidenceGuard(outCtx)) {
		// A timed-out or ambiguous card write may already have reached the
		// platform. Close no second path and do not persist a success.
		ended = true
		logger.Warnf(ctx, "[IM] Completion-bound stream finalize outcome unknown: %v", finalizeErr)
		return s.failIMReply(ctx, finalMsg, finalizeErr)
	}
	if finalizeErr != nil {
		logger.Warnf(ctx, "[IM] FinalizeStream failed: %v", finalizeErr)
	}

	// End the stream
	ended = true
	endErr := writes.EndStream(writeCtx, msg, streamID)
	if endErr != nil {
		logger.Warnf(ctx, "[IM] EndStream failed: %v", endErr)
		evidenced := errors.Is(endErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil
		if evidenced {
			finalMsg.WithholdDerivedOutput()
			return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
		}
		if finalizeErr != nil && derivedFinal && ctx.Err() != nil &&
			(errors.Is(endErr, context.Canceled) || errors.Is(endErr, context.DeadlineExceeded)) {
			finalMsg.WithholdDerivedOutput()
			return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
		}
		// FinalizeStream already delivered the final content. A later
		// EndStream timeout or stop signal must not erase that history.
	}

	// Match full-output delivery: a failed card replacement must not strand the
	// answer in the database while the user only sees intermediate progress.
	var fallbackErr error
	if finalizeErr != nil {
		fallbackErr = sendIMFinalReply(writeCtx, adapter, msg, &ReplyMessage{Content: finalDisplay, IsFinal: true})
		if fallbackErr != nil {
			if errors.Is(fallbackErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
				(derivedFinal && ctx.Err() != nil) {
				finalMsg.WithholdDerivedOutput()
				return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
			}
			logger.Errorf(ctx, "[IM] Plain reply fallback after stream finalize failure failed: %v", fallbackErr)
		}
	}

	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		if finalErr != nil {
			answer = imQAFailureReplyForContext(ctx, finalErr)
		}
		finalMsg.IsFallback = true
	}

	if event.CheckCompletionEvidence(ctx) != nil {
		return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	finalMsg.Content = answer
	finalizeIMAssistantMessage(finalMsg, finalErr)
	if strings.TrimSpace(finalMsg.Content) == "" {
		finalMsg.Content = imNoAnswerFallback
		if finalErr != nil {
			finalMsg.Content = imQAFailureReplyForContext(ctx, finalErr)
		}
		finalMsg.IsFallback = true
	}
	textArtifacts := s.persistIMDeliveredText(outCtx, finalMsg)
	if event.CheckCompletionEvidence(outCtx) != nil {
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
		return s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	if err := s.messageService.UpdateMessage(outCtx, finalMsg); err != nil {
		logger.Warnf(ctx, "[IM] Failed to update assistant message: %v", err)
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
	} else {
		if event.CheckCompletionEvidence(outCtx) != nil {
			failErr := s.failIMReply(ctx, finalMsg, ErrScopeDenied)
			s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
			return failErr
		}
		recordOctoOutputs(ctx, finalMsg, textArtifacts)
	}

	if finalizeErr != nil && fallbackErr != nil {
		return errors.Join(finalizeErr, endErr, fallbackErr)
	}
	logger.Infof(ctx, "[IM] Stream reply sent: platform=%s user=%s answer_len=%d", msg.Platform, msg.UserID, len(answer))
	return endErr
}

// fallbackNonStream is used when streaming initialization fails.
func (s *Service) fallbackNonStream(ctx context.Context, msg *IncomingMessage, session *types.Session, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, adapter Adapter, userKey string, tenant *types.Tenant) error {
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx, _ = ensureIMCompletionState(ctx)
	answer, err := s.runQA(
		ctx, session, imQuestionText(msg), customAgent, kbIDs, attachments, imageURLs, userKey, msg.Quote,
	)
	if err != nil {
		logger.Errorf(ctx, "[IM] QA fallback failed: %v", err)
		answer = imQAFailureReplyForContext(ctx, err)
	}

	outCtx := imOutboundContext(ctx)
	writeCtx := ctx
	if err != nil {
		writeCtx = outCtx
	} else if ctx.Err() != nil {
		// The answer was produced, but a stop arrived before the platform
		// write. Do not turn it into a late delivery.
		s.withholdIMCompletion(outCtx)
		return ctx.Err()
	}
	reply := &ReplyMessage{
		Content: formatIMOutboundAnswerOrFallback(writeCtx, answer,
			s.newOutboundFileServiceResolver(tenant, customAgent, kbIDs)),
		IsFinal: true,
	}
	if sendErr := sendIMFinalReply(writeCtx, adapter, msg, reply); sendErr != nil {
		if errors.Is(sendErr, ErrScopeDenied) || event.CheckCompletionEvidence(outCtx) != nil ||
			(err == nil && ctx.Err() != nil) {
			s.withholdIMCompletion(outCtx)
		}
		return sendErr
	}
	return nil
}

// runQA executes the WeKnora QA pipeline and returns the full answer text.
func (s *Service) runQA(ctx context.Context, session *types.Session, query string, customAgent *types.CustomAgent, kbIDs []string, attachments types.MessageAttachments, imageURLs []string, userKey string, quote *QuotedMessage) (string, error) {
	useAgent := customAgent != nil && customAgent.IsAgentMode()
	ctx = event.EnsureCompletionEvidence(ctx)
	ctx = octobusiness.EnsureRetrievalTrace(ctx)
	ctx, deliveryState := ensureIMCompletionState(ctx)
	ctx, cancel := imQAContext(ctx, useAgent)
	defer cancel()

	eventBus := event.NewEventBus()

	if st := imTurnStateFromContext(ctx); st != nil {
		if progress, ok := st.processingProgress.(ProcessingProgress); ok {
			cfg, planned := TeamProgressConfigFromContext(ctx)
			show := types.ChannelCollaborationFromContext(ctx) == nil || (planned && cfg.Enabled() && cfg.Policy.ShowTools)
			watchToolProgress(eventBus, progress, !st.progressToolsHidden && show)
		}
	}

	// Thread-safe answer collection
	var answerMu sync.Mutex
	var answerBuilder strings.Builder
	var qaErr error
	var answerFallback bool
	var completeSeen bool
	var mcpAuthServices []imMCPAuthService
	mcpAuthSeen := make(map[string]bool)
	done := make(chan struct{})
	completeDone := make(chan struct{})
	var closeOnce sync.Once
	var completeOnce sync.Once
	closeDone := func() { closeOnce.Do(func() { close(done) }) }
	defer closeDone()
	closeComplete := func() { completeOnce.Do(func() { close(completeDone) }) }

	eventBus.On(event.EventAgentFinalAnswer, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}
		answerMu.Lock()
		answerFallback = answerFallback || data.IsFallback
		answerBuilder.WriteString(data.Content)
		answerMu.Unlock()
		if data.Done && !useAgent {
			closeDone()
		}
		return nil
	})

	eventBus.On(event.EventError, func(ctx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.ErrorData)
		if !ok {
			return nil
		}
		logger.Errorf(ctx, "[IM] QA error: %s", data.Error)
		answerMu.Lock()
		if qaErr == nil || qaErr == errAgentExecutionFailed {
			switch data.Error {
			case types.ErrAgentNoProgress.Error():
				qaErr = fmt.Errorf("QA pipeline error: %w", types.ErrAgentNoProgress)
			case collaboration.ErrModelBudget.Error():
				qaErr = fmt.Errorf("QA pipeline error: %w", collaboration.ErrModelBudget)
			default:
				qaErr = fmt.Errorf("QA pipeline error: %s", data.Error)
			}
		}
		answerMu.Unlock()
		if !useAgent {
			closeDone()
			closeComplete()
		}
		return nil
	})

	// Collect OAuth services that need out-of-band authorization (IM cannot
	// resolve the in-conversation prompt); appended to the answer below.
	eventBus.On(event.EventMCPOAuthRequired, func(_ context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.MCPOAuthRequiredData)
		if !ok {
			return nil
		}
		answerMu.Lock()
		if !mcpAuthSeen[data.ServiceID] {
			mcpAuthSeen[data.ServiceID] = true
			mcpAuthServices = append(mcpAuthServices, imMCPAuthService{ID: data.ServiceID, Name: data.ServiceName})
		}
		answerMu.Unlock()
		return nil
	})

	// Generate a shared RequestID to pair user and assistant messages for history
	requestID := uuid.New().String()

	// Create user message so it appears in conversation history
	userMsg, err := s.messageService.CreateMessage(ctx, createIMUserMessagePayload(session.ID, query, requestID, attachments))
	if err != nil {
		return "", fmt.Errorf("create user message: %w", err)
	}

	// Create a placeholder assistant message
	assistantMsg, err := s.messageService.CreateMessage(ctx, createIMAssistantMessagePayload(session.ID, requestID))
	if err != nil {
		return "", fmt.Errorf("create assistant message: %w", err)
	}
	bindTextOutput(ctx, assistantMsg)
	if err := persistTurnAssistant(ctx, assistantMsg); err != nil {
		return "", s.failIMReply(ctx, assistantMsg, err)
	}
	s.storeInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	defer s.clearInflightMapping(ctx, userKey, session.ID, assistantMsg.ID)
	go s.watchStreamManagerStop(ctx, session.ID, assistantMsg.ID, cancel)
	projectCtx, projectTurn, projectExecuted, projectErr := s.startIMProjectTurn(ctx, assistantMsg.ID)
	if projectErr != nil {
		return "", s.failIMReply(ctx, assistantMsg, projectErr)
	}
	if projectExecuted {
		return "", ErrIMProjectTurnAlreadyExecuted
	}
	if projectTurn != nil {
		ctx = projectCtx
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.projectTurnActive = true
			s.projectDeferredDelivery = true
		})
		defer func() {
			if projectTurn != nil {
				s.abortIMProjectTurn(context.WithoutCancel(ctx), projectTurn)
			}
		}()
	}

	eventBus.On(event.EventAgentReferences, func(eventCtx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentReferencesData)
		if !ok {
			return nil
		}
		var evidenceRefs []*types.SearchResult
		if imHasKnowledgeReferences(data.References) {
			answerMu.Lock()
			refs := []*types.SearchResult(assistantMsg.KnowledgeReferences)
			collectIMKnowledgeReferences(&refs, data.References)
			assistantMsg.KnowledgeReferences = types.References(refs)
			evidenceRefs = append([]*types.SearchResult(nil), refs...)
			answerMu.Unlock()
		}
		if len(evidenceRefs) > 0 {
			octobusiness.RecordQualityTurn(eventCtx, evidenceRefs, false)
			captureIMSourceProof(eventCtx, evidenceRefs)
			guardIMEvidenceBoundary(eventCtx, imSourceProofFromContext(eventCtx), useAgent)
		}
		return nil
	})

	eventBus.On(event.EventAgentComplete, func(eventCtx context.Context, evt event.Event) error {
		data, ok := evt.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		event.BindCompletionEvidence(eventCtx, data)
		var evidenceRefs []*types.SearchResult
		answerMu.Lock()
		completeSeen = true
		applyIMCompleteDataToMessage(assistantMsg, data)
		if !data.Failed && !data.Cancelled && assistantMsg != nil {
			evidenceRefs = append([]*types.SearchResult(nil), assistantMsg.KnowledgeReferences...)
		}
		if data.Cancelled {
			qaErr = context.Canceled
		} else if data.Failed && qaErr == nil {
			qaErr = errAgentExecutionFailed
		}
		if answerBuilder.Len() == 0 && strings.TrimSpace(data.FinalAnswer) != "" {
			answerBuilder.WriteString(data.FinalAnswer)
		}
		answerMu.Unlock()
		if !data.Failed && !data.Cancelled {
			octobusiness.RecordQualityTurn(eventCtx, evidenceRefs, false)
			captureIMSourceProof(eventCtx, evidenceRefs)
			guardIMEvidenceBoundary(eventCtx, imSourceProofFromContext(eventCtx), useAgent)
		}
		closeComplete()
		return nil
	})

	// Run QA async
	go func() {
		// Match the streaming path: a returned AgentQA cannot produce more
		// events, while KnowledgeQA may still be consuming its answer stream.
		if useAgent {
			defer closeDone()
			defer closeComplete()
		}
		var err error
		req := buildIMQARequest(ctx, session, query, assistantMsg.ID, userMsg.ID, customAgent, kbIDs, quote, attachments)
		addExecutionContext(ctx, req)
		req.ImageURLs = imageURLs
		if req.QuotedContext != "" {
			logger.Debugf(ctx, "[IM] QuotedContext set: length=%d", len(req.QuotedContext))
		}
		if gateErr := authorizeOctoTaskSideEffect(ctx); gateErr != nil {
			err = gateErr
		} else if useAgent {
			err = s.sessionService.AgentQA(ctx, req, eventBus)
		} else {
			err = s.sessionService.KnowledgeQA(ctx, req, eventBus)
		}
		if err != nil {
			logger.Errorf(ctx, "[IM] QA execution error: %v", err)
			answerMu.Lock()
			qaErr = fmt.Errorf("QA execution error: %w", err)
			answerMu.Unlock()
			closeDone()
			closeComplete()
		}
	}()

	// Wait for completion or cancellation (e.g., /stop)
	select {
	case <-done:
		if err := awaitIMCompletionBoundary(ctx, completeDone, session.ID, useAgent, func() bool {
			answerMu.Lock()
			defer answerMu.Unlock()
			return completeSeen
		}); err != nil {
			answerMu.Lock()
			cancelled := *assistantMsg
			answerMu.Unlock()
			return "", s.failIMReply(ctx, &cancelled, err)
		}
	case <-ctx.Done():
		// Keep partial text for history, but never mark an interrupted answer successful.
		answerMu.Lock()
		cancelled := *assistantMsg
		cancelled.Content = answerBuilder.String()
		answerMu.Unlock()
		cause := ctx.Err()
		if errors.Is(cause, context.DeadlineExceeded) {
			return "", cause
		}
		if authorizeIMSources(ctx) != nil {
			cause = ErrScopeDenied
		}
		return "", s.failIMReply(ctx, &cancelled, cause)

	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", ctx.Err()
	}

	answerMu.Lock()
	answer := answerBuilder.String()
	qaError := qaErr
	if qaError == nil {
		qaError = ctx.Err()
	}
	wasFallback := answerFallback
	authServices := append([]imMCPAuthService(nil), mcpAuthServices...)
	snapshot := *assistantMsg
	finalMsg := &snapshot
	answerMu.Unlock()
	if qaError != nil || wasFallback {
		finalMsg.IsFallback = true
	}

	if err := authorizeIMSources(ctx); err != nil {
		return "", s.failIMReply(ctx, finalMsg, err)
	}
	if qaError != nil {
		finalMsg.Content = octoGuardStoredAnswer(ctx, answer, finalMsg)
		return "", s.failIMReply(ctx, finalMsg, qaError)
	}
	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		finalMsg.IsFallback = true
	}
	if notice := s.buildIMMCPAuthNotice(ctx, authServices); notice != "" {
		answer = appendIMAuthNotice(answer, notice)
	}
	answer = octoGuardStoredAnswer(ctx, answer, finalMsg)
	answer = renderExternalSources(ctx, answer, finalMsg.KnowledgeReferences...)
	answer = sanitizeOctoGitHubLineLinks(ctx, answer)
	if projectTurn != nil {
		var projectErr error
		ctx, answer, projectErr = s.finishIMProjectTurn(ctx, projectTurn, finalMsg, answer)
		projectTurn = nil
		if projectErr != nil {
			return "", s.failIMReply(ctx, finalMsg, projectErr)
		}
	}
	answer = s.finalizeIMArtifacts(ctx, finalMsg, answer, !wasFallback && ctx.Err() == nil)
	if event.CheckCompletionEvidence(ctx) != nil {
		return "", s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}

	// Update assistant message with the full answer (including citation tags for web rendering).
	answer = appendSandboxUnavailableNotice(ctx, answer)
	if strings.TrimSpace(answer) == "" {
		answer = imNoAnswerFallback
		finalMsg.IsFallback = true
	}
	finalMsg.Content = answer
	finalizeIMAssistantMessage(finalMsg, ctx.Err())
	outCtx := imOutboundContext(ctx)
	textArtifacts := s.persistIMDeliveredText(outCtx, finalMsg)
	if event.CheckCompletionEvidence(outCtx) != nil {
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
		return "", s.failIMReply(ctx, finalMsg, ErrScopeDenied)
	}
	deliveryState.record(finalMsg, textArtifacts)
	if err := s.messageService.UpdateMessage(outCtx, finalMsg); err != nil {
		logger.Warnf(ctx, "[IM] Failed to update assistant message: %v", err)
		s.cleanupIMDeliveredText(ctx, finalMsg, textArtifacts)
	} else {
		if event.CheckCompletionEvidence(outCtx) != nil {
			s.withholdIMCompletion(outCtx)
			return "", ErrScopeDenied
		}
		recordOctoOutputs(ctx, finalMsg, textArtifacts)
	}

	// Return raw answer — callers apply cleanIMContent with the appropriate FileService.
	refs := []*types.SearchResult(finalMsg.KnowledgeReferences)
	if st := imTurnStateFromContext(ctx); st != nil && st.octoTeamTurn != nil && finalMsg.IsFallback {
		team := st.octoTeamTurn
		team.mu.Lock()
		team.failed = true
		team.mu.Unlock()
	}
	octobusiness.RecordQualityTurn(ctx, refs, finalMsg.IsFallback)
	if proof := imSourceProofFromContext(ctx); proof != nil {
		if finalMsg.IsFallback {
			proof.record(nil, "")
		} else {
			captureIMSourceProof(ctx, refs)
		}
		proof.bindIfEvidence(ctx)
	}
	return s.appendOctoSources(ctx, answer, refs), nil
}

// ── CRUD operations for IM channels ──

// ListChannelsByAgent returns all channels for a given agent within a tenant.
func (s *Service) ListChannelsByAgent(agentID string, tenantID uint64) ([]IMChannel, error) {
	var channels []IMChannel
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Order("created_at DESC").Find(&channels).Error; err != nil {
		return nil, err
	}
	statuses := make(map[string]*ChannelRuntimeStatus, len(channels))
	for i := range channels {
		channels[i].RuntimeStatus = s.channelRuntimeStatus(channels[i].ID, channels[i].Enabled)
		statuses[channels[i].ID] = channels[i].RuntimeStatus
	}
	s.attachRuntimeEventCounts(context.Background(), tenantID, statuses)
	return channels, nil
}

// ChannelWithAgent augments an IMChannel summary with its owning agent's display name.
// Credentials are intentionally omitted so this type is safe to return from the
// tenant-scoped list endpoint.
type ChannelWithAgent struct {
	RuntimeStatus *ChannelRuntimeStatus `json:"runtime_status,omitempty" gorm:"-"`
	PrivateAccess *OctoPrivateSummary   `json:"private_access,omitempty" gorm:"-"`
	Credentials   Credentials           `json:"-"`
	KnowledgeID   string                `json:"-" gorm:"column:knowledge_base_id"`
	ID            string                `json:"id"`
	TenantID      uint64                `json:"tenant_id"`
	AgentID       string                `json:"agent_id"`
	AgentName     string                `json:"agent_name"`
	Platform      string                `json:"platform"`
	Name          string                `json:"name"`
	Enabled       bool                  `json:"enabled"`
	Mode          string                `json:"mode"`
	OutputMode    string                `json:"output_mode"`
	Locale        string                `json:"locale"`
	SessionMode   string                `json:"session_mode"`
	BotIdentity   string                `json:"bot_identity"`
	CreatedAt     time.Time             `json:"created_at"`
	UpdatedAt     time.Time             `json:"updated_at"`
}

// ListChannelsByTenant returns all non-deleted IM channels in the given tenant,
// joined with custom_agents.name. Built-in agent names are re-localized from
// YAML i18n using ctx (the DB column may be empty or frozen in the writer's
// language). Channels whose custom agent was soft-deleted are excluded so
// overview lists stay consistent after agent removal.
func (s *Service) ListChannelsByTenant(ctx context.Context, tenantID uint64) ([]ChannelWithAgent, error) {
	builtinIDs := types.GetBuiltinAgentIDs()
	var rows []ChannelWithAgent
	columns := `c.id, c.tenant_id, c.agent_id,
                COALESCE(a.name, '') AS agent_name,
                c.platform, c.name, c.enabled, c.mode, c.output_mode, c.locale,
                c.session_mode, c.bot_identity, c.created_at, c.updated_at`
	role, _ := ctx.Value(types.TenantRoleContextKey).(types.TenantRole)
	if role.HasPermission(types.TenantRoleAdmin) {
		columns += ", c.credentials, c.knowledge_base_id"
	}
	q := s.db.Table("im_channels AS c").Select(columns).
		Joins(`LEFT JOIN custom_agents AS a
               ON a.id = c.agent_id AND a.tenant_id = c.tenant_id AND a.deleted_at IS NULL`).
		Where("c.tenant_id = ? AND c.deleted_at IS NULL", tenantID)
	if len(builtinIDs) > 0 {
		q = q.Where("a.id IS NOT NULL OR c.agent_id IN ?", builtinIDs)
	} else {
		q = q.Where("a.id IS NOT NULL")
	}
	err := q.Order("c.created_at DESC").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	relocalizeBuiltinChannelAgentNames(ctx, rows)
	statuses := make(map[string]*ChannelRuntimeStatus, len(rows))
	for i := range rows {
		rows[i].RuntimeStatus = s.channelRuntimeStatus(rows[i].ID, rows[i].Enabled)
		statuses[rows[i].ID] = rows[i].RuntimeStatus
		rows[i].attachPrivateSummary(role)
		rows[i].Credentials = nil
		rows[i].BotIdentity = sanitizeBotIdentityForResponse(rows[i].BotIdentity)
	}
	s.attachRuntimeEventCounts(ctx, tenantID, statuses)
	return rows, nil
}

// relocalizeBuiltinChannelAgentNames overlays YAML i18n names onto overview
// rows for built-in agents. Custom agents are left unchanged.
func relocalizeBuiltinChannelAgentNames(ctx context.Context, rows []ChannelWithAgent) {
	for i := range rows {
		if a := types.GetBuiltinAgentWithContext(ctx, rows[i].AgentID, rows[i].TenantID); a != nil && a.Name != "" {
			rows[i].AgentName = a.Name
		}
	}
}

// CreateChannel creates a new IM channel and optionally starts it.
// Returns a duplicate_bot error if the bot identity is already used by another channel.
func (s *Service) CreateChannel(channel *IMChannel) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if err := s.checkDuplicateBot(channel, ""); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	if channel.CreatedAt.IsZero() {
		channel.CreatedAt = now
	}
	if channel.UpdatedAt.IsZero() {
		channel.UpdatedAt = now
	}
	if err := s.db.Create(channel).Error; err != nil {
		return err
	}
	if channel.isOcto() {
		if err := s.db.First(channel, "id = ?", channel.ID).Error; err != nil {
			return err
		}
	}
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Created channel %s but failed to start: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// SetChannelAgentID validates and assigns a new agent for an existing channel.
func (s *Service) SetChannelAgentID(ctx context.Context, channel *IMChannel, agentID string) error {
	agentID = strings.TrimSpace(agentID)
	if agentID == "" {
		return fmt.Errorf("agent_id is required")
	}
	agent, err := s.agentService.GetAgentByID(ctx, agentID)
	if err != nil {
		return err
	}
	if agent == nil || agent.TenantID != channel.TenantID {
		return fmt.Errorf("agent not found")
	}
	channel.AgentID = agentID
	return nil
}

// SetChannelKnowledgeBaseID binds the KB that IM files are saved into. It must
// belong to the channel's workspace, which writes into it, and to a KB-restricted
// API key's allow-list; a foreign ID would create records in (and read the
// configuration of) another workspace's KB. An empty ID clears the binding.
func (s *Service) SetChannelKnowledgeBaseID(ctx context.Context, channel *IMChannel, kbID string) error {
	kbID = strings.TrimSpace(kbID)
	if kbID == "" {
		channel.KnowledgeBaseID = ""
		return nil
	}
	if err := types.AuthorizeTenantAPIKeyKnowledgeBases(ctx, kbID); err != nil {
		return fmt.Errorf("knowledge base not found")
	}
	if s.kbService == nil {
		return fmt.Errorf("knowledge base not found")
	}
	kb, err := s.kbService.GetKnowledgeBaseByIDOnly(ctx, kbID)
	if err != nil || kb == nil || kb.TenantID != channel.TenantID {
		return fmt.Errorf("knowledge base not found")
	}
	channel.KnowledgeBaseID = kbID
	return nil
}

// UpdateChannel updates a channel and restarts it if needed.
// Returns a duplicate_bot error if the bot identity is already used by another channel.
func (s *Service) UpdateChannel(channel *IMChannel) error {
	return s.updateChannel(channel, time.Time{})
}

// UpdateChannelIfUnchanged updates a channel only when its stored updated_at
// still matches expectedRevision. An empty revision falls back to the
// revision loaded with channel. Stale writes return ErrChannelConflict.
func (s *Service) UpdateChannelIfUnchanged(channel *IMChannel, expectedRevision string) error {
	expected, err := parseChannelRevision(expectedRevision)
	if err != nil {
		return err
	}
	return s.updateChannel(channel, expected)
}

func (s *Service) updateChannel(channel *IMChannel, expected time.Time) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if err := s.checkDuplicateBot(channel, channel.ID); err != nil {
		return err
	}
	if err := channel.BeforeSave(s.db); err != nil {
		return err
	}
	if channel.isOcto() {
		restart, err := s.updateOctoChannel(channel, expected)
		if err != nil || !restart {
			return err
		}
	} else {
		if err := s.updateNonOctoChannel(channel, expected, map[string]any{
			"name":              channel.Name,
			"mode":              channel.Mode,
			"output_mode":       channel.OutputMode,
			"locale":            channel.Locale,
			"session_mode":      channel.SessionMode,
			"knowledge_base_id": channel.KnowledgeBaseID,
			"enabled":           channel.Enabled,
			"agent_id":          channel.AgentID,
			"bot_identity":      channel.BotIdentity,
			"credentials":       channel.Credentials,
		}); err != nil {
			return err
		}
	}
	// Restart channel: stop old, start new if enabled
	s.StopChannel(channel.ID)
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Updated channel %s but failed to restart: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// updateNonOctoChannel applies a tenant/deleted-scoped conditional UPDATE.
// The transaction reads the row under a lock and the UPDATE repeats
// updated_at = previous so SQLite (which ignores FOR UPDATE) cannot let two
// deferred transactions overwrite each other. The stored timestamp is read
// back so the caller returns the database-normalized revision.
func (s *Service) updateNonOctoChannel(channel *IMChannel, expected time.Time, columns map[string]any) error {
	return s.db.WithContext(context.Background()).Transaction(func(tx *gorm.DB) error {
		var current struct {
			UpdatedAt time.Time
		}
		err := tx.Model(&IMChannel{}).
			Clauses(clause.Locking{Strength: "UPDATE"}).
			Select("updated_at").
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channel.ID, channel.TenantID).
			Take(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return gorm.ErrRecordNotFound
		}
		if err != nil {
			return err
		}
		guard := expected
		if guard.IsZero() {
			guard = channel.UpdatedAt
		}
		if !guard.IsZero() && !current.UpdatedAt.Equal(guard) {
			return ErrChannelConflict
		}
		now := time.Now().UTC().Truncate(time.Microsecond)
		if !now.After(current.UpdatedAt.UTC()) {
			now = current.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
		}
		columns["updated_at"] = now
		write := tx.Model(&IMChannel{}).
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channel.ID, channel.TenantID)
		if !current.UpdatedAt.IsZero() {
			// Legacy rows may have a NULL updated_at; equality with NULL would
			// never match. All rows written by this service have a timestamp.
			write = write.Where("updated_at = ?", current.UpdatedAt)
		}
		res := write.UpdateColumns(columns)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return ErrChannelConflict
		}
		var persisted struct {
			UpdatedAt time.Time
		}
		if err := tx.Model(&IMChannel{}).Select("updated_at").
			Where("id = ? AND tenant_id = ?", channel.ID, channel.TenantID).
			Take(&persisted).Error; err != nil {
			return err
		}
		channel.UpdatedAt = persisted.UpdatedAt
		return nil
	})
}

// UpdateChannelMetadata updates non-credential fields on an existing channel
// without touching credentials in the database. This prevents metadata-only
// edits from clobbering encrypted credentials (or concurrent credential
// rotations) when SYSTEM_AES_KEY is temporarily unavailable or rotated.
// When modeChanged is true and credentials are readable, bot_identity is also
// recomputed and checked for duplicates.
func (s *Service) UpdateChannelMetadata(channel *IMChannel, modeChanged bool) error {
	return s.updateChannelMetadata(channel, modeChanged, time.Time{})
}

// UpdateChannelMetadataIfUnchanged is UpdateChannelMetadata guarded by the
// loaded updated_at revision. It accepts the same RFC3339Nano token as the
// channel read endpoints and returns ErrChannelConflict on stale writes.
func (s *Service) UpdateChannelMetadataIfUnchanged(
	channel *IMChannel, modeChanged bool, expectedRevision string,
) error {
	expected, err := parseChannelRevision(expectedRevision)
	if err != nil {
		return err
	}
	return s.updateChannelMetadata(channel, modeChanged, expected)
}

func (s *Service) updateChannelMetadata(channel *IMChannel, modeChanged bool, expected time.Time) error {
	if err := validateChannelTransport(channel); err != nil {
		return err
	}
	if channel.SessionMode == "" {
		channel.SessionMode = string(SessionModeUser)
	}
	if err := channel.validateSessionMode(); err != nil {
		return err
	}
	if err := channel.normalizeAndValidateLocale(); err != nil {
		return err
	}

	cols := map[string]any{
		"name":              channel.Name,
		"mode":              channel.Mode,
		"output_mode":       channel.OutputMode,
		"locale":            channel.Locale,
		"session_mode":      channel.SessionMode,
		"knowledge_base_id": channel.KnowledgeBaseID,
		"enabled":           channel.Enabled,
		"agent_id":          channel.AgentID,
	}
	if modeChanged && imCredentialsConfigured(channel.Credentials) {
		if err := s.checkDuplicateBot(channel, channel.ID); err != nil {
			return err
		}
		channel.BotIdentity = channel.computeBotIdentity()
		cols["bot_identity"] = channel.BotIdentity
	}

	if err := s.updateNonOctoChannel(channel, expected, cols); err != nil {
		return err
	}

	s.StopChannel(channel.ID)
	if channel.Enabled {
		if err := s.StartChannel(channel); err != nil {
			logger.Warnf(context.Background(), "[IM] Updated channel %s but failed to restart: %v", channel.ID, err)
		}
	}
	s.publishChannelConfigChange(channel.ID)
	return nil
}

// DeleteChannelsByAgent stops and soft-deletes every IM channel bound to the
// given agent within the tenant. Used when a custom agent is removed so
// overview lists and running adapters do not outlive the agent.
func (s *Service) DeleteChannelsByAgent(agentID string, tenantID uint64) error {
	var channels []IMChannel
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Find(&channels).Error; err != nil {
		return err
	}
	if len(channels) == 0 {
		return nil
	}
	if err := s.db.Where("agent_id = ? AND tenant_id = ? AND deleted_at IS NULL", agentID, tenantID).
		Delete(&IMChannel{}).Error; err != nil {
		return err
	}
	for i := range channels {
		s.StopChannel(channels[i].ID)
		s.publishChannelConfigChange(channels[i].ID)
	}
	return nil
}

// DeleteChannel soft-deletes a channel and stops it. Only deletes if the channel belongs to the given tenant.
func (s *Service) DeleteChannel(channelID string, tenantID uint64) error {
	result := s.db.Where("id = ? AND tenant_id = ?", channelID, tenantID).Delete(&IMChannel{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("channel not found")
	}
	s.StopChannel(channelID)
	s.publishChannelConfigChange(channelID)
	return nil
}

// ToggleChannel enables or disables a channel. Only toggles if the channel belongs to the given tenant.
func (s *Service) ToggleChannel(channelID string, tenantID uint64) (*IMChannel, error) {
	var ch IMChannel
	if err := s.db.Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).First(&ch).Error; err != nil {
		return nil, err
	}
	ch.Enabled = !ch.Enabled
	now := time.Now().UTC().Truncate(time.Microsecond)
	if !now.After(ch.UpdatedAt.UTC()) {
		now = ch.UpdatedAt.UTC().Truncate(time.Microsecond).Add(time.Microsecond)
	}
	// Update only enabled/updated_at so toggling never rewrites or blanks
	// encrypted credentials (even if SYSTEM_AES_KEY was temporarily rotated).
	// The old updated_at guard keeps a concurrent edit from being overwritten.
	toggle := s.db.Model(&IMChannel{}).
		Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID)
	if !ch.UpdatedAt.IsZero() {
		toggle = toggle.Where("updated_at = ?", ch.UpdatedAt)
	}
	res := toggle.UpdateColumns(map[string]any{
		"enabled":    ch.Enabled,
		"updated_at": now,
	})
	if res.Error != nil {
		return nil, res.Error
	}
	if res.RowsAffected == 0 {
		var current struct {
			UpdatedAt time.Time
		}
		err := s.db.Model(&IMChannel{}).Select("updated_at").
			Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", channelID, tenantID).
			Take(&current).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, gorm.ErrRecordNotFound
		}
		if err != nil {
			return nil, err
		}
		return nil, ErrChannelConflict
	}
	var persisted struct {
		UpdatedAt time.Time
	}
	if err := s.db.Model(&IMChannel{}).Select("updated_at").
		Where("id = ? AND tenant_id = ?", channelID, tenantID).Take(&persisted).Error; err != nil {
		return nil, err
	}
	ch.UpdatedAt = persisted.UpdatedAt
	if ch.Enabled {
		if err := s.StartChannel(&ch); err != nil {
			logger.Warnf(context.Background(), "[IM] Failed to start channel %s after enable: %v", ch.ID, err)
		}
	} else {
		s.StopChannel(channelID)
	}
	s.publishChannelConfigChange(channelID)
	return &ch, nil
}

// checkDuplicateBot queries the bot_identity index to see if another active channel
// already uses the same bot. This is an O(1) index lookup, not a full table scan.
// The DB unique index on bot_identity serves as an additional safety net.
// excludeID is the channel's own ID (for updates); pass "" for new channels.
func (s *Service) checkDuplicateBot(channel *IMChannel, excludeID string) error {
	// Match both canonical and any legacy bot_identity representations.
	botKeys := channel.candidateBotIdentities()
	if len(botKeys) == 0 {
		return nil
	}

	var existing IMChannel
	query := s.db.Where("bot_identity IN ? AND deleted_at IS NULL", botKeys)
	if excludeID != "" {
		query = query.Where("id != ?", excludeID)
	}
	if err := query.First(&existing).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil // no conflict
		}
		return fmt.Errorf("check duplicate bot: %w", err)
	}
	if existing.TenantID != channel.TenantID {
		return fmt.Errorf(
			"duplicate_bot: this bot is already bound to another channel; " +
				"each bot can only be connected to one channel",
		)
	}
	return fmt.Errorf(
		"duplicate_bot: this bot is already bound to channel %q (%s); "+
			"each bot can only be connected to one channel",
		existing.Name, existing.ID,
	)
}

// ── File message handling ──────────────────────────────────────────────
// These methods handle file messages received via IM platforms.
// Files are downloaded from the IM platform, validated, and saved to the
// configured knowledge base asynchronously. The user receives a notification
// at the start and end of processing.
// ────────────────────────────────────────────────────────────────────────

// fileMessageQAContent turns a file-only platform event into a valid QA query.
// IM adapters intentionally leave Content empty for file/image messages, while
// the QA API requires a non-empty query. Preserve a caption when an adapter
// provides one; otherwise identify the uploaded file without claiming that its
// contents have already been read.
func fileMessageQAContent(msg *IncomingMessage) string {
	if strings.TrimSpace(msg.Content) != "" {
		return msg.Content
	}
	return fileOnlyQAContent(msg.FileName)
}

// quotedFileOnlyQAContent is the question used when a user only mentions the
// Bot while quoting a file, so the quoted attachment still gets a reply.
func quotedFileOnlyQAContent(name string) string {
	fileName := strings.TrimSpace(name)
	if fileName == "" {
		fileName = "未命名文件"
	}
	return fmt.Sprintf("请查看我引用的文件「%s」，概括其主要内容，并告知我接下来可以如何协助。", fileName)
}

func fileOnlyQAContent(name string) string {
	fileName := strings.TrimSpace(name)
	if fileName == "" {
		fileName = "未命名文件"
	}
	return fmt.Sprintf("我上传了文件「%s」。请确认已收到，并告知我接下来可以如何协助。", fileName)
}

// processDownloadedFileToKnowledgeBase stores bytes already downloaded for QA.
// It deliberately has no user-facing notifications: the originating file message
// receives exactly its normal QA reply, while persistence remains background work.
func (s *Service) processDownloadedFileToKnowledgeBase(ctx context.Context, channel *IMChannel, file *imDownloadedAttachment) {
	kbID := channel.KnowledgeBaseID
	tenantID := channel.TenantID

	// Build context with tenant info for the knowledge service
	tenant, err := s.tenantService.GetTenantByID(ctx, tenantID)
	if err != nil {
		logger.Errorf(ctx, "[IM] Failed to get tenant %d for file processing: %v", tenantID, err)
		return
	}
	kbCtx := types.WithTenantScope(ctx, tenantID, tenant, "")

	fileName := file.fileName
	ext := fileExtension(fileName)
	// Share the upload policy so IM does not silently discard supported formats.
	if !utils.IsSupportedImportExtension(ext) {
		logger.Infof(ctx, "[IM] Unsupported file type after download: %s (file=%s)", ext, fileName)
		return
	}

	// Create a multipart.FileHeader compatible wrapper
	fh := newInMemoryFileHeader(fileName, file.content)

	// Create knowledge entry via the knowledge service
	knowledge, err := s.knowledgeService.CreateKnowledgeFromFile(kbCtx, kbID, fh, nil, nil, "", nil, imPlatformToChannel(channel.Platform), nil)
	if err != nil {
		errMsg := err.Error()
		// Check for duplicate file
		if strings.Contains(errMsg, "duplicate") || strings.Contains(errMsg, "already exists") {
			logger.Infof(ctx, "[IM] File already exists in knowledge base: %s", fileName)
			return
		}
		logger.Errorf(ctx, "[IM] Failed to create knowledge from file: %v", err)
		return
	}

	logger.Infof(ctx, "[IM] File saved to knowledge base: kb=%s knowledge=%s file=%s", kbID, knowledge.ID, fileName)
}

// fileExtension extracts the lowercase file extension from a filename.
func fileExtension(filename string) string {
	parts := strings.Split(filename, ".")
	if len(parts) < 2 {
		return ""
	}
	return strings.ToLower(parts[len(parts)-1])
}

// imPlatformToChannel maps an IM platform identifier to a Knowledge.Channel constant.
func imPlatformToChannel(platform string) string {
	switch strings.ToLower(platform) {
	case "wechat":
		return types.ChannelWechat
	case "wecom", "wxwork":
		return types.ChannelWecom
	case "feishu", "lark":
		return types.ChannelFeishu
	case "dingtalk":
		return types.ChannelDingtalk
	case "slack":
		return types.ChannelSlack
	default:
		return types.ChannelIM
	}
}

// newInMemoryFileHeader wraps in-memory file content as a *multipart.FileHeader
// so it can be passed to CreateKnowledgeFromFile which expects a multipart upload.
func newInMemoryFileHeader(filename string, data []byte) *multipart.FileHeader {
	body := &bytes.Buffer{}
	writer := multipart.NewWriter(body)

	// CreateFormFile escapes the filename for Content-Disposition. Building
	// the header by string concatenation left quotes unescaped, so an
	// attachment such as `Q4 "Final".md` parsed back as an unreadable header.
	part, err := writer.CreateFormFile("file", filename)
	if err != nil {
		// Fallback: return a minimal FileHeader
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	_, _ = part.Write(data)
	_ = writer.Close()

	// Parse the multipart body to extract the FileHeader
	reader := multipart.NewReader(body, writer.Boundary())
	form, err := reader.ReadForm(int64(len(data)) + 1024)
	if err != nil || form == nil {
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	files := form.File["file"]
	if len(files) == 0 {
		return &multipart.FileHeader{Filename: filename, Size: int64(len(data))}
	}
	return files[0]
}

func verifyIMSourceEvidence(ctx context.Context, db *gorm.DB, check sourceEvidenceCheck) error {
	if octobusiness.VerifyIMSourceEvidence(ctx, db, octobusiness.SourceEvidenceCheck{
		TenantID:              check.TenantID,
		AllowedKnowledgeBases: check.AllowedKnowledgeBases,
		OpenOriginals:         check.OpenOriginals,
		References:            check.References,
		QualityJSON:           check.QualityJSON,
		RequireSources:        check.RequireSources,
	}) != nil {
		return ErrScopeDenied
	}
	return nil
}

func encodedIMQualityTurn(ctx context.Context) string {
	return octobusiness.EncodedQualityTurn(ctx)
}
