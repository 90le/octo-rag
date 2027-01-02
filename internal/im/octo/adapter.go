// Package octo adapts Octo messages to WeKnora's native IM contract.
// It deliberately has no default factory registration until scoped authorization
// is wired into the IM execution path. Transport availability is not KB access.
package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"gorm.io/gorm"
)

const Platform im.Platform = "octo"

type cachedOctoProfile struct {
	name      string
	missing   bool
	expiresAt time.Time
	lastUsed  time.Time
}

type Adapter struct {
	teamRecoveryMu         sync.RWMutex
	teamLeaseReady         func(context.Context, string) bool
	teamRecovery           func(context.Context, *im.IncomingMessage, string) error
	statusMu               sync.RWMutex
	status                 im.ChannelRuntimeStatus
	cardDiagMu             sync.Mutex
	cardDiagAt             map[string]time.Time
	progressOwners         sync.Map // platform card ID -> *progressOwner, only while a worker is alive
	profileMu              sync.Mutex
	profileCache           map[string]cachedOctoProfile
	profileNow             func() time.Time
	attachmentPoolMu       sync.Mutex
	attachmentPool         map[string]*http.Transport
	cardProfile            cardProfileCache
	scopeDocs              scopeDocCache
	relayDiscovery         relayDiscoveryPreflightCache
	redis                  atomic.Pointer[redis.Client]
	stopInboundMu          sync.Mutex
	stopInboundFn          context.CancelFunc
	db                     *gorm.DB
	channelID              string
	tenantID               uint64
	api                    *apiClient
	business               *octobusiness.Service
	productExecutor        *ProductBotExecutor
	uid                    string
	verifiedOwner          string
	policy                 func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error)
	receiptPolicy          func(context.Context, *im.IMChannel, *im.IncomingMessage) (*im.ExecutionScope, error)
	recoveryPolicy         func(context.Context) im.OctoRecoveryPolicy
	fileJournal            fileDeliveryJournal // optional test seam; production uses the database
	artifactCleanupMu      sync.RWMutex
	deliveredArtifactClean func(context.Context, string, types.MessageArtifact) error
	activeDeliveriesMu     sync.Mutex
	activeDeliveries       map[string]int
	segmentDelayOverride   *time.Duration
	groupProgressDelayCfg  *time.Duration
	wafMu                  sync.Mutex
	waf                    *WafFallbackState
	recoveryGate           sync.RWMutex
	asyncRecoveryActive    atomic.Bool
	legacyProgressDrained  atomic.Bool
	liveAccepted           sync.Map
	retryMu                sync.Mutex
	retrySchedule          map[string]time.Time
	retryWake              chan struct{}
	wsStats                wire.ConnectionStats
	restHeartbeatFailures  atomic.Int64
	dropDiagMu             sync.Mutex
	dropDiagAt             map[string]time.Time
	lastAcceptedNano       atomic.Int64
	lastDropNano           atomic.Int64
	lastDropReason         atomic.Value
	reconnectSyncMu        sync.Mutex
	reconnectSyncCh        chan struct{}
	recentDMMu             sync.Mutex
	recentDMPeers          map[string]time.Time
	execPoolMu             sync.Mutex
	execPool               *asyncDispatchPool
	testTimings            *adapterTestTimings
}

func (a *Adapter) wafFallback() *WafFallbackState {
	if a == nil {
		return nil
	}
	a.wafMu.Lock()
	defer a.wafMu.Unlock()
	if a.waf == nil {
		a.waf = NewWafFallbackState()
	}
	return a.waf
}

// SetGroupProgressDelay configures the group/subarea progress card delay.
// Instant replies faster than this threshold skip card creation altogether.
func (a *Adapter) SetGroupProgressDelay(d time.Duration) {
	if a == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	if d > 30*time.Second {
		d = 30 * time.Second
	}
	a.wafMu.Lock()
	a.groupProgressDelayCfg = &d
	a.wafMu.Unlock()
}

// warnCardDiagnostic logs throttled, body-free card diagnostic codes.
func (a *Adapter) warnCardDiagnostic(ctx context.Context, code string) {
	if a == nil || code == "" {
		return
	}
	a.cardDiagMu.Lock()
	defer a.cardDiagMu.Unlock()
	if a.cardDiagAt == nil {
		a.cardDiagAt = make(map[string]time.Time)
	}
	if time.Since(a.cardDiagAt[code]) < time.Minute {
		return
	}
	a.cardDiagAt[code] = time.Now()
	logger.Warnf(ctx, "[IM] Octo card diagnostic: code=%s channel=%s", code, a.channelID)
}

func (a *Adapter) beginActiveDelivery(messageID string) func() {
	if a == nil || messageID == "" {
		return func() {}
	}
	a.activeDeliveriesMu.Lock()
	if a.activeDeliveries == nil {
		a.activeDeliveries = map[string]int{}
	}
	a.activeDeliveries[messageID]++
	a.activeDeliveriesMu.Unlock()
	return func() {
		a.activeDeliveriesMu.Lock()
		if a.activeDeliveries[messageID] <= 1 {
			delete(a.activeDeliveries, messageID)
		} else {
			a.activeDeliveries[messageID]--
		}
		a.activeDeliveriesMu.Unlock()
	}
}

func (a *Adapter) activeDeliveryIDs() []string {
	if a == nil {
		return nil
	}
	a.activeDeliveriesMu.Lock()
	defer a.activeDeliveriesMu.Unlock()
	if len(a.activeDeliveries) == 0 {
		return nil
	}
	ids := make([]string, 0, len(a.activeDeliveries))
	for id := range a.activeDeliveries {
		ids = append(ids, id)
	}
	return ids
}

func (a *Adapter) AuthorizeExecution(ctx context.Context, channel *im.IMChannel, msg *im.IncomingMessage) (*im.ExecutionScope, error) {
	if a.policy == nil {
		return nil, im.ErrScopeDenied
	}
	return a.policy(ctx, channel, msg)
}

var (
	_ im.Adapter        = (*Adapter)(nil)
	_ im.FileDownloader = (*Adapter)(nil)
)

func NewAdapter(botToken, botUID string) (*Adapter, error) {
	if botUID == "" || strings.ContainsAny(botUID, "\r\n\t ") {
		return nil, errors.New("Octo Bot UID required")
	}
	api, err := newAPI(botToken)
	if err != nil {
		return nil, err
	}
	return &Adapter{api: api, uid: botUID}, nil
}

// SetRedisClient attaches an optional Redis client for cross-failover sync
// cursor persistence. When nil, the adapter seamlessly falls back to memory.
func (a *Adapter) SetRedisClient(rdb *redis.Client) {
	if a == nil {
		return
	}
	a.redis.Store(rdb)
}

func (a *Adapter) redisClient() *redis.Client {
	if a == nil {
		return nil
	}
	return a.redis.Load()
}

func (a *Adapter) setStopInbound(fn context.CancelFunc) {
	if a == nil {
		return
	}
	a.stopInboundMu.Lock()
	a.stopInboundFn = fn
	a.stopInboundMu.Unlock()
}

// StopInbound stops accepting new WS messages and background pollers without
// cancelling runCtx so already-admitted in-flight QA turns can drain gracefully.
func (a *Adapter) StopInbound() {
	if a == nil {
		return
	}
	a.stopInboundMu.Lock()
	fn := a.stopInboundFn
	a.stopInboundMu.Unlock()
	if fn != nil {
		fn()
	}
}

func (a *Adapter) Platform() im.Platform { return Platform }

// SetDeliveredArtifactCleaner installs the shared IM artifact cleanup hook.
// Recovery uses it after clearing an unconfirmed assistant row so message-owned
// resource bindings and persisted bytes are released with the database rows.
func (a *Adapter) SetDeliveredArtifactCleaner(clean func(context.Context, string, types.MessageArtifact) error) {
	if a == nil {
		return
	}
	a.artifactCleanupMu.Lock()
	a.deliveredArtifactClean = clean
	a.artifactCleanupMu.Unlock()
}

func (a *Adapter) cleanupPersistedArtifacts(ctx context.Context, rows []types.MessageArtifactRecord) error {
	if a == nil || len(rows) == 0 {
		return nil
	}
	a.artifactCleanupMu.RLock()
	clean := a.deliveredArtifactClean
	a.artifactCleanupMu.RUnlock()
	if clean == nil {
		return nil
	}
	var errs error
	for _, row := range rows {
		if row.URL == "" || row.DeletedAt != nil {
			continue
		}
		if err := clean(ctx, row.MessageID, row.Artifact()); err != nil {
			errs = errors.Join(errs, err)
		}
	}
	return errs
}

// The normalizer derives the mention from the current native message. The
// only group input exempt from it is a server-created confirmation action,
// which the confirmation handler verifies against its stored card binding.
func (a *Adapter) ignoresGroupMessage(msg *im.IncomingMessage) bool {
	if msg == nil || msg.ChatType != im.ChatTypeGroup || msg.Extra["octo_addressed"] == "true" {
		return false
	}
	key := msg.Extra["octo_card_event_key"]
	return len(key) != 64 || msg.MessageID != "octo:"+a.uid+":card:"+key
}

// DurableIntake tells the native dispatcher that the authenticated receiver has
// already persisted and claimed this input; a volatile dedup cache must not
// discard recovery after a process restart.
func (a *Adapter) DurableIntake() bool { return a.db != nil }

// Octo input is authenticated on the WebSocket. Never expose an unsigned HTTP fallback.
func (a *Adapter) VerifyCallback(*gin.Context) error {
	return errors.New("Octo uses authenticated WebSocket input")
}

func (a *Adapter) ParseCallback(*gin.Context) (*im.IncomingMessage, error) {
	return nil, errors.New("Octo HTTP callback unsupported")
}
func (a *Adapter) HandleURLVerification(*gin.Context) bool { return false }

// Normalize does not authorize a user. Its result must pass a trusted scope and
// sender policy before being submitted to im.Service.HandleMessage.
func (a *Adapter) Normalize(raw *wire.Message) (*im.IncomingMessage, error) {
	if raw == nil {
		return nil, errors.New("invalid Octo message")
	}
	// Transient/system packets and other Agents' stream fragments are not user
	// questions. Acknowledge and ignore them instead of stopping the receiver.
	if raw.Stream || !wire.DecimalID(raw.ID) || raw.Sender == "" {
		return nil, nil
	}
	if raw.Sender == a.uid {
		return nil, nil
	}
	scope, err := wire.ParseScope(raw.Channel, raw.ChannelType)
	if err != nil {
		return nil, err
	}
	var p wire.Payload
	if json.Unmarshal(raw.Payload, &p) != nil {
		return nil, errors.New("invalid Octo payload")
	}
	m := &im.IncomingMessage{
		Platform: Platform, UserID: raw.Sender, UserName: raw.Sender,
		MessageID: "octo:" + a.uid + ":" + raw.ID, Content: p.Text(),
		ChatType: im.ChatTypeGroup, ChatID: raw.Channel, MessageType: im.MessageTypeText,
		Extra: map[string]string{
			"octo_message_id": raw.ID, "octo_channel_id": raw.Channel,
			"octo_channel_type": strconv.Itoa(int(raw.ChannelType)),
			"octo_group_id":     scope.Group, "octo_subarea_id": scope.Subarea,
			"octo_original_payload": string(raw.Payload), "octo_addressed": "false",
		},
	}
	if raw.ChannelType == 1 {
		m.ChatType = im.ChatTypeDirect
		m.ChatID = ""
	}
	if p.AddressedTo(a.uid) {
		m.Extra["octo_addressed"] = "true"
		if p.Type == 1 || p.Type == 2 || p.Type == 3 || p.Type == 8 || p.Type == 14 {
			if text, changed := questionWithoutBotMention(m.Content, p.Mention.Entities, a.uid); changed {
				m.Extra[im.OctoQuestionTextKey] = text
			}
			if command, ok := leadingNativeCommandText(m.Content, p.Mention.Entities, a.uid); ok {
				m.Extra["octo_command_text"] = command
			}
		}
	}
	switch p.Type {
	case 1, 14:
		if strings.TrimSpace(m.Content) == "" {
			return nil, nil
		}
	case 2, 3, 8:
		m.MessageType = im.MessageTypeFile
		if p.Type != 8 {
			m.MessageType = im.MessageTypeImage
		}
		resolved, err := resolveOctoCDNURL(p.URL)
		if err != nil {
			resolved = p.URL
		}
		m.FileKey = resolved
		m.FileSize = p.Size
		if m.FileKey == "" {
			return nil, errors.New("missing Octo attachment URL")
		}
		m.FileName = attachmentFileName(&p)
	case 4, 5:
		// A direct user or an explicitly addressed group message deserves an
		// honest capability response rather than being silently discarded.
		if a.ignoresGroupMessage(m) {
			return nil, nil
		}
		m.Content = ""
		m.Extra["raw_msgtype"] = "audio"
		if p.Type == 4 {
			if resolved, err := resolveOctoCDNURL(p.URL); err == nil && resolved != "" {
				m.Extra["octo_voice_url"] = resolved
			}
			if p.Size > 0 {
				m.Extra["octo_voice_size"] = strconv.FormatInt(p.Size, 10)
			}
		}
		if p.Type == 5 {
			m.Extra["raw_msgtype"] = "video"
		}
	default:
		return nil, nil // structured platform events are not user questions
	}
	if p.Reply != nil {
		m.Quote = &im.QuotedMessage{
			MessageID:    wire.ReadID(p.Reply.ID),
			Content:      p.Reply.Payload.Text(),
			SenderID:     p.Reply.Sender,
			IsBotMessage: p.Reply.Sender == a.uid,
		}
		if p.Reply.Payload != nil {
			describeQuotedAttachment(m.Quote, p.Reply.Payload)
			if p.Reply.Payload.Type == 4 {
				if resolved, err := resolveOctoCDNURL(p.Reply.Payload.URL); err == nil && resolved != "" {
					m.Extra["octo_quoted_voice_url"] = resolved
				}
				if p.Reply.Payload.Size > 0 {
					m.Extra["octo_quoted_voice_size"] = strconv.FormatInt(p.Reply.Payload.Size, 10)
				}
			}
			if m.Quote.Content == "" && m.Quote.NonTextType == "" {
				m.Quote.NonTextType = "attachment"
			}
		}
	}
	return m, nil
}

// attachmentFileName returns a safe base name for an Octo file, image or GIF payload.
func attachmentFileName(p *wire.Payload) string {
	name := path.Base(strings.ReplaceAll(p.Name, "\\", "/"))
	if p.Name == "" || name == "." || name == "/" {
		name = "attachment"
		if p.Type == 2 {
			name += ".png"
		}
		if p.Type == 3 {
			name += ".gif"
		}
	}
	return name
}

// describeQuotedAttachment records what the quoted payload is. A quoted file or
// image keeps its CDN URL so the native service can read it for this turn; it
// is never downloaded here, and the adapter's CDN allow-list still applies.
func describeQuotedAttachment(q *im.QuotedMessage, p *wire.Payload) {
	switch p.Type {
	case 2, 3, 8:
		q.NonTextType = "file"
		if p.Type != 8 {
			q.NonTextType = "image"
		}
		if resolved, err := resolveOctoCDNURL(p.URL); err == nil && resolved != "" {
			q.FileKey, q.FileName, q.FileSize = resolved, attachmentFileName(p), p.Size
		}
	case 4:
		q.NonTextType = "voice"
	case 5:
		q.NonTextType = "video"
	case 14:
		images, err := parseRichTextImages(*p)
		if err != nil || len(images) == 0 {
			return
		}
		q.NonTextType = "image"
		q.FileKey, q.FileName, q.FileSize = images[0].url, images[0].name, images[0].size
		q.Attachments = make([]im.QuotedAttachment, 0, len(images))
		for _, img := range images {
			q.Attachments = append(q.Attachments, im.QuotedAttachment{
				NonTextType: "image",
				FileKey:     img.url,
				FileName:    img.name,
				FileSize:    img.size,
			})
		}
		if strings.TrimSpace(strings.ReplaceAll(q.Content, "[图片]", "")) == "" {
			q.Content = ""
		}
	}
}

// Octo entity offsets are UTF-16 code units. A renamed local channel is not
// evidence of the Bot's visible mention label, so normalize only the native
// leading entity for this exact Bot UID and leave the retrieval text intact.
func leadingNativeCommandText(text string, entities []wire.Entity, uid string) (string, bool) {
	units := utf16.Encode([]rune(text))
	for i, entity := range entities {
		if entity.UID != uid || entity.Offset < 0 || entity.Offset >= len(units) || entity.Length < 2 || entity.Length > len(units)-entity.Offset {
			continue
		}
		end := entity.Offset + entity.Length
		if units[entity.Offset] != '@' || splitsUTF16(units, end) {
			continue
		}
		if entity.Offset > 0 {
			prefix := string(utf16.Decode(units[:entity.Offset]))
			if strings.TrimSpace(prefix) != "" {
				continue
			}
		}
		if hasOverlappingEntity(entities, i, entity.Offset, end, len(units)) {
			continue
		}
		label := string(utf16.Decode(units[entity.Offset:end]))
		name := strings.TrimPrefix(label, "@")
		trimmedRight := strings.TrimRightFunc(name, isHorizontalSpaceRune)
		if trimmedRight == "" || strings.TrimSpace(trimmedRight) != trimmedRight ||
			strings.ContainsRune(trimmedRight, '@') ||
			strings.ContainsFunc(trimmedRight, unicode.IsControl) {
			continue
		}
		hasTrailingSpace := len(trimmedRight) < len(name)
		rest := []rune(string(utf16.Decode(units[end:])))
		if !hasTrailingSpace && len(rest) > 0 && !unicode.IsSpace(rest[0]) {
			continue
		}
		return strings.TrimSpace(string(rest)), true
	}
	return "", false
}

func hasOverlappingEntity(entities []wire.Entity, selfIdx, start, end, unitLen int) bool {
	self := entities[selfIdx]
	for i, other := range entities {
		if i == selfIdx {
			continue
		}
		if other.Offset < 0 || other.Length <= 0 || other.Offset >= unitLen || other.Length > unitLen-other.Offset {
			continue
		}
		otherEnd := other.Offset + other.Length
		if other.Offset < end && start < otherEnd {
			if other.UID == self.UID && other.Offset == start && otherEnd == end {
				continue
			}
			return true
		}
	}
	return false
}

func (a *Adapter) SendReply(ctx context.Context, in *im.IncomingMessage, reply *im.ReplyMessage) error {
	return a.sendReply(ctx, in, reply, 0)
}

func (a *Adapter) sendReply(ctx context.Context, in *im.IncomingMessage, reply *im.ReplyMessage, cut int) error {
	if st := octoTurnStateFromContext(ctx); st != nil && st.relayReceipt != nil {
		if err := im.CheckPlatformWrite(ctx); err != nil {
			return err
		}
		return a.sendRelayReceipt(ctx, in, reply, cut, st.relayReceipt)
	}
	ctx = ensureWriteBoundary(ctx)
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return err
	}
	private := in.PrivateOriginalReply()
	if private {
		if reply != nil && reply.IsStreaming && !reply.IsFinal {
			return nil
		}
		reply = &im.ReplyMessage{Content: im.PrivateOriginalNotice, IsFinal: true}
		cut = 0
	}
	if a.ignoresGroupMessage(in) {
		return a.ignoreUnmentionedInbox(ctx, in)
	}
	receiptScope := a.deletionReceipt(ctx, in)
	if receiptScope != nil {
		reply = &im.ReplyMessage{Content: deletionReceiptText, IsFinal: true}
		cut = 0
	}
	if reply != nil && strings.TrimSpace(reply.Content) == "NO_REPLY" {
		a.finishNoReply(ctx, in)
		return nil
	}
	if in == nil || reply == nil || strings.TrimSpace(reply.Content) == "" {
		return errors.New("empty Octo reply")
	}
	// No partial/thinking output: streaming capability is added separately.
	if reply.IsStreaming && !reply.IsFinal {
		return nil
	}
	var parts replyParts
	var segPlan segmentPlan
	var useSegPlan bool
	var saved Inbox
	var savedErr error
	var verifiedScope *im.ExecutionScope
	var preloadedContacts []octobusiness.Contact
	hasPreloadedContacts := false
	if a.db != nil {
		savedErr = a.inboxQuery(ctx, in.MessageID).First(&saved).Error
		if savedErr == nil && saved.State == "reply_pending" {
			var source im.IncomingMessage
			if json.Unmarshal([]byte(saved.Input), &source) == nil {
				if ack, valid := inboxAckDigest(saved, &source); !valid || ack != "" {
					if _, err := a.reconcileAcknowledgedReply(ctx, saved, &source); err != nil {
						return err
					}
					return nil
				}
			}
		}
		scope := receiptScope
		var scopeErr error
		if scope == nil {
			scope, scopeErr = a.AuthorizeExecution(ctx, nil, in)
		}
		if scopeErr != nil || savedErr != nil || (receiptScope == nil && !permitsReply(saved.Authority, scope)) {
			if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
				return errors.Join(im.ErrScopeDenied, withholdErr)
			}
			return im.ErrScopeDenied
		}
		verifiedScope = scope
		if receiptScope == nil && !private {
			preloadedContacts = a.loadScopeContacts(ctx, scope)
			hasPreloadedContacts = true
		}
		var err error
		segPlan, useSegPlan, err = a.buildSegmentPlan(ctx, in, saved, scope, reply.Content, cut, receiptScope == nil, private || receiptScope != nil, preloadedContacts, hasPreloadedContacts)
		if err != nil {
			return err
		}
		if !useSegPlan {
			parts, err = a.replyPlan(in, saved, reply.Content, cut)
			if err != nil {
				return err
			}
		}
		var quality string
		if !private {
			quality = octobusiness.EncodedQualityTurn(ctx)
		}
		planCut := parts.cut
		planJSON := ""
		if useSegPlan {
			planCut = 0
			planJSON = segPlan.planJSON
		}
		// Register in-flight delivery BEFORE incrementing attempts in the DB so
		// markExhaustedReplies() can never race with and fail an active 3rd attempt.
		endActive := a.beginActiveDelivery(in.MessageID)
		defer endActive()
		send, err := a.preparePlannedReply(ctx, in, saved, reply.Content, quality, planCut, planJSON)
		if err != nil || !send {
			if err != nil && saved.State == "processing" &&
				(errors.Is(err, im.ErrScopeDenied) || event.CheckCompletionEvidence(ctx) != nil) {
				if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
					return errors.Join(err, withholdErr)
				}
			}
			return err
		}
	}
	if useSegPlan {
		if err := a.deliverSegmentPlan(ctx, &segPlan, reply.Content); err != nil {
			return err
		}
	} else if parts.cut > 0 {
		if err := a.deliverParts(ctx, parts, reply.Content); err != nil {
			return err
		}
	} else if a.db == nil {
		if err := a.sendStatelessSegments(ctx, in, reply.Content, receiptScope == nil); err != nil {
			return err
		}
	} else if _, err := a.sendTextReceiptFull(ctx, in, reply.Content, ":reply", receiptScope == nil, true, true, verifiedScope, preloadedContacts, hasPreloadedContacts); err != nil {
		if errors.Is(err, im.ErrScopeDenied) || event.CheckCompletionEvidence(ctx) != nil {
			if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
				return errors.Join(err, withholdErr)
			}
		}
		return err
	}
	if a.db != nil {
		if err := a.markPlatformAcknowledged(ctx, in.MessageID, reply.Content); err != nil {
			a.wakeDeliveryRetry(in.MessageID, 1)
			return err
		}
	}
	if err := im.CommitPlatformDelivery(ctx); err != nil {
		if a.db != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			_ = a.inboxQuery(stop, in.MessageID).Where("state = ?", "reply_pending").Updates(map[string]any{
				"state": "failed", "error_code": "local_commit_failed", "reply": "", "updated_at": time.Now(),
			}).Error
		}
		return err
	}
	if a.db != nil {
		if err := a.inboxQuery(ctx, in.MessageID).Updates(
			map[string]any{"state": "delivered", "error_code": "", "updated_at": time.Now()},
		).Error; err != nil {
			return err
		}
		a.clearDeliveryRetry(in.MessageID)
		if a.business != nil && !private {
			copyMsg := *in
			copyMsg.Extra = make(map[string]string, len(in.Extra))
			for key, value := range in.Extra {
				copyMsg.Extra[key] = value
			}
			if in.Quote != nil {
				copyQuote := *in.Quote
				copyMsg.Quote = &copyQuote
			}
			go a.sendConfirmationCards(ctx, &copyMsg)
		}
	}
	return nil
}

func (a *Adapter) sendStatelessSegments(ctx context.Context, in *im.IncomingMessage, text string, contacts bool) error {
	kind, err := strconv.Atoi(in.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return errors.New("missing Octo reply target")
	}
	_, err = a.deliverSegmentedText(ctx, segmentedDeliverySpec{
		Text:          text,
		SplitOptions:  a.replySplitOptions(in, kind, nil),
		WriteBoundary: boundaryAfterFirst,
		SendSegment: func(segCtx context.Context, segIdx, total int, seg string, _ bool) (string, error) {
			if total == 1 {
				return "", a.sendText(segCtx, in, seg, ":reply", contacts)
			}
			suffix := fmt.Sprintf(":reply:p%d", segIdx+1)
			return a.sendTextReceiptWithOptions(segCtx, in, seg, suffix, contacts, segIdx == 0, true)
		},
	})
	return err
}

func (a *Adapter) sendText(ctx context.Context, in *im.IncomingMessage, text, suffix string, contacts bool) error {
	_, err := a.sendTextReceiptWithOptions(ctx, in, text, suffix, contacts, true, true)
	return err
}

func (a *Adapter) sendTextReceipt(ctx context.Context, in *im.IncomingMessage, text, suffix string, contacts bool) (string, error) {
	return a.sendTextReceiptWithOptions(ctx, in, text, suffix, contacts, true, true)
}

func (a *Adapter) sendTextReceiptWithMention(ctx context.Context, in *im.IncomingMessage, text, suffix string, contacts, includeMention bool) (string, error) {
	return a.sendTextReceiptWithOptions(ctx, in, text, suffix, contacts, includeMention, true)
}

func (a *Adapter) sendTextReceiptWithOptions(ctx context.Context, in *im.IncomingMessage, text, suffix string, contacts, includeMention, recordFailure bool) (string, error) {
	return a.sendTextReceiptFull(ctx, in, text, suffix, contacts, includeMention, recordFailure, nil, nil, false)
}

func (a *Adapter) sendTextReceiptFull(
	ctx context.Context,
	in *im.IncomingMessage,
	text, suffix string,
	contacts, includeMention, recordFailure bool,
	verifiedScope *im.ExecutionScope,
	preloadedContacts []octobusiness.Contact,
	hasPreloadedContacts bool,
) (string, error) {
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return "", err
	}
	kind, err := strconv.Atoi(in.Extra["octo_channel_type"])
	if err != nil || (kind != 1 && kind != 2 && kind != 5) {
		return "", errors.New("missing Octo reply target")
	}
	target := in.Extra["octo_channel_id"]
	if kind == 1 {
		target = in.UserID
	}
	if _, err = wire.ParseScope(target, byte(kind)); err != nil {
		return "", err
	}
	id := in.Extra["octo_message_id"]
	if !wire.DecimalID(id) {
		return "", errors.New("missing original Octo message ID")
	}

	payload, text := nativeReplyPayloadWithOptions(in, kind, text, includeMention)
	if contacts && !in.PrivateOriginalReply() {
		a.contactEntitiesWithPreloaded(ctx, in, text, payload, verifiedScope, preloadedContacts, hasPreloadedContacts)
	}
	if event.CheckCompletionEvidence(ctx) != nil {
		if withholdErr := a.failRevokedInbox(ctx, in.MessageID); withholdErr != nil {
			return "", errors.Join(im.ErrScopeDenied, withholdErr)
		}
		return "", im.ErrScopeDenied
	}
	if err := im.CheckPlatformWrite(ctx); err != nil {
		return "", err
	}
	// Models cannot redirect replies or inject mention-all through ReplyMessage.Extra.
	var result struct {
		ID json.RawMessage `json:"message_id"`
	}
	if err = a.api.post(ctx, "/v1/bot/sendMessage", map[string]any{"channel_id": target, "channel_type": kind, "client_msg_no": uuid.NewSHA1(uuid.NameSpaceOID, []byte(in.MessageID+suffix)).String(), "payload": payload}, &result); err != nil {
		if a.db != nil && recordFailure {
			a.recordReplyFailure(ctx, in.MessageID, replyFailureCode(err))
		}
		return "", err
	}
	receipt := wire.ReadID(result.ID)
	if receipt == "" {
		if a.db != nil && recordFailure {
			a.recordReplyFailure(ctx, in.MessageID, "delivery_not_acknowledged")
		}
		return "", errors.New("missing Octo delivery acknowledgement")
	}
	return receipt, nil
}

// replyFailureCode separates a definite non-delivery response from an
// ambiguous transport outcome. Only a definitely rejected write may later be
// freshly reauthorized; an unknown receipt must never mint a retry ticket.
func replyFailureCode(err error) string {
	var status *apiStatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden,
			http.StatusRequestEntityTooLarge, http.StatusUnsupportedMediaType,
			http.StatusUnprocessableEntity, http.StatusTooManyRequests:
			return replySendRejected
		}
	}
	return "send_failed"
}
