package octo

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/sync/singleflight"
	"golang.org/x/text/unicode/norm"
)

const relayRoleDM = "dm"

var nextAuthBoundaryID atomic.Uint64

// relayAuthCacheFor returns a strictly turn-scoped auth cache for both group
// and DM turns. Every external write boundary still forces a fresh live check
// (including live DM friendship revalidation) before emitting any side effect.
func relayAuthCacheFor(_ *im.IncomingMessage) *turnAuthCache {
	return newTurnAuthCache()
}

// NewTurnAuthCache implements im.TurnAuthCacheProvider so ordinary QA turns
// share the same turn-scoped 15s + singleflight + write-boundary-fresh cache.
func (a *Adapter) NewTurnAuthCache(msg *im.IncomingMessage) im.RelayAuthCacheCarrier {
	return turnAuthCacheCtx{cache: relayAuthCacheFor(msg)}
}

// HasEnabledRelayTargetsForAdapter applies HasEnabledRelayTargets only when
// adapter is the concrete *Adapter itself, so test wrappers that embed
// *Adapter and override DiscoverCapabilities are never bypassed.
func (a *Adapter) HasEnabledRelayTargetsForAdapter(ctx context.Context, adapter im.Adapter) bool {
	if concrete, ok := adapter.(*Adapter); !ok || concrete != a {
		return true
	}
	return a.HasEnabledRelayTargets(ctx)
}

// HasEnabledRelayTargets reports whether the adapter's tenant currently has
// any enabled external relay targets, backed by a mutation-invalidated cache
// so tenants with 0 relay targets skip redundant DB probes on ordinary QA turns.
func (a *Adapter) HasEnabledRelayTargets(ctx context.Context) bool {
	if a == nil || a.db == nil || a.tenantID == 0 {
		return false
	}
	has, err := oi.HasEnabledRelayTargets(ctx, a.db, a.tenantID)
	if err != nil {
		return true
	}
	return has
}

const defaultTurnAuthCacheTTL = 15 * time.Second

type turnAuthCacheCtx struct {
	cache           *turnAuthCache
	forceFresh      bool
	freshTargetOnly bool
	boundaryID      uint64
}

func (turnAuthCacheCtx) IsRelayAuthCache() {}

func (c turnAuthCacheCtx) WithWriteBoundary() im.RelayAuthCacheCarrier {
	if c.cache == nil {
		return c
	}
	return turnAuthCacheCtx{cache: c.cache, boundaryID: nextAuthBoundaryID.Add(1)}
}

func (c turnAuthCacheCtx) WithFreshAuth() im.RelayAuthCacheCarrier {
	if c.cache == nil {
		return c
	}
	return turnAuthCacheCtx{cache: c.cache, forceFresh: true}
}

func (c turnAuthCacheCtx) WithoutFreshAuth() im.RelayAuthCacheCarrier {
	if c.cache == nil {
		return c
	}
	return turnAuthCacheCtx{cache: c.cache}
}

type cachedHTTPResponse struct {
	status     int
	headers    http.Header
	body       []byte
	fetchedAt  time.Time
	boundaryID uint64
}

type cachedDMFriend struct {
	allowed    bool
	fetchedAt  time.Time
	boundaryID uint64
}

// turnAuthCache is strictly turn-scoped (one qaRequest / ProductRelay call).
// It is NEVER shared across turns or stored on Adapter. Entries expire after
// a short TTL (15s), are keyed by bot credential fingerprint + method + path,
// and are evicted immediately when a forceFresh check fails. External writes
// MUST always perform a fresh pre-write verification before writing.
type turnAuthCache struct {
	sf  singleflight.Group
	mu  sync.RWMutex
	now func() time.Time
	ttl time.Duration

	responses map[string]cachedHTTPResponse
	dmFriends map[string]cachedDMFriend

	hasInspect        bool
	inspectAt         time.Time
	inspectBoundaryID uint64
	inspectQ          string
	inspectR          string
	inspectErr        error

	hasRecheck        bool
	recheckAt         time.Time
	recheckBoundaryID uint64
	recheckErr        error

	preflights map[string]preflightEntry
	grants     map[string]grantEntry
}

type preflightEntry struct {
	roster    RelayPreflight
	err       error
	fetchedAt time.Time
}

type grantEntry struct {
	err       error
	fetchedAt time.Time
}

func newTurnAuthCache() *turnAuthCache {
	return &turnAuthCache{
		now:        time.Now,
		ttl:        defaultTurnAuthCacheTTL,
		responses:  make(map[string]cachedHTTPResponse),
		dmFriends:  make(map[string]cachedDMFriend),
		preflights: make(map[string]preflightEntry),
		grants:     make(map[string]grantEntry),
	}
}

func (c *turnAuthCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *turnAuthCache) cacheTTL() time.Duration {
	if c.ttl > 0 {
		return c.ttl
	}
	return defaultTurnAuthCacheTTL
}

func (c *turnAuthCache) expired(at time.Time) bool {
	return at.IsZero() || c.clock().Sub(at) >= c.cacheTTL()
}

func httpCacheKey(botKey, method, path string) string {
	return botKey + "\x00" + method + "\x00" + path
}

func withTurnAuthCache(ctx context.Context, c *turnAuthCache, forceFresh bool) context.Context {
	if c == nil {
		return ctx
	}
	return im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: c, forceFresh: forceFresh})
}

func withFreshTargetOnly(ctx context.Context, c *turnAuthCache) context.Context {
	if c == nil {
		return ctx
	}
	return im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: c, freshTargetOnly: true})
}

func withoutForceFresh(ctx context.Context) context.Context {
	cache, _, boundaryID := turnAuthCacheFromContextWithBoundary(ctx)
	if cache == nil {
		return ctx
	}
	return im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: cache, boundaryID: boundaryID})
}

func withForceFresh(ctx context.Context) context.Context {
	cache, _ := turnAuthCacheFromContext(ctx)
	if cache == nil {
		return ctx
	}
	return withTurnAuthCache(ctx, cache, true)
}

func turnAuthCacheFromContext(ctx context.Context) (*turnAuthCache, bool) {
	cache, fresh, _ := turnAuthCacheFromContextWithBoundary(ctx)
	return cache, fresh
}

func turnAuthCacheFromContextWithBoundary(ctx context.Context) (*turnAuthCache, bool, uint64) {
	carrier, ok := im.RelayAuthCacheFromContext(ctx)
	if !ok {
		return nil, false, 0
	}
	v, ok := carrier.(turnAuthCacheCtx)
	if !ok || v.cache == nil {
		return nil, false, 0
	}
	return v.cache, v.forceFresh, v.boundaryID
}

// withNewWriteBoundary opens a brand-new single-write-boundary scope on ctx
// for both completion evidence and turn auth caching. Any existing turnAuthCache
// is preserved, or a local turnAuthCache is created if none was attached, so
// the next auth check executes live once and back-to-back checks within the
// same external write reuse that fresh response.
func withNewWriteBoundary(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	ctx = event.WithCompletionWriteBoundary(ctx)
	cache, _, _ := turnAuthCacheFromContextWithBoundary(ctx)
	if cache == nil {
		cache = newTurnAuthCache()
	}
	return im.WithRelayAuthCache(ctx, turnAuthCacheCtx{
		cache:      cache,
		boundaryID: nextAuthBoundaryID.Add(1),
	})
}

// ensureWriteBoundary ensures ctx is inside an active write boundary (both
// completion evidence and auth boundary). If the caller already opened one,
// it is preserved so the single external write does not repeat live probes.
func ensureWriteBoundary(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cache, fresh, boundaryID := turnAuthCacheFromContextWithBoundary(ctx)
	if cache != nil && (boundaryID != 0 || fresh) && event.HasCompletionWriteBoundary(ctx) {
		return ctx
	}
	if !event.HasCompletionWriteBoundary(ctx) {
		ctx = event.WithCompletionWriteBoundary(ctx)
	}
	if cache == nil {
		cache = newTurnAuthCache()
	}
	if boundaryID == 0 && !fresh {
		ctx = im.WithRelayAuthCache(ctx, turnAuthCacheCtx{
			cache:      cache,
			boundaryID: nextAuthBoundaryID.Add(1),
		})
	} else {
		ctx = im.WithRelayAuthCache(ctx, turnAuthCacheCtx{
			cache:      cache,
			forceFresh: fresh,
			boundaryID: boundaryID,
		})
	}
	return ctx
}

func isFreshTargetOnly(ctx context.Context) bool {
	carrier, ok := im.RelayAuthCacheFromContext(ctx)
	if !ok {
		return false
	}
	v, ok := carrier.(turnAuthCacheCtx)
	return ok && v.cache != nil && v.freshTargetOnly
}

func isForceFresh(ctx context.Context) bool {
	_, fresh := turnAuthCacheFromContext(ctx)
	return fresh
}

func (c *turnAuthCache) getHTTPResponse(botKey, method, path string) (cachedHTTPResponse, bool) {
	key := httpCacheKey(botKey, method, path)
	c.mu.RLock()
	entry, ok := c.responses[key]
	expired := !ok || c.expired(entry.fetchedAt)
	if !ok || expired {
		c.mu.RUnlock()
		if ok && expired {
			c.mu.Lock()
			if cur, exists := c.responses[key]; exists && c.expired(cur.fetchedAt) {
				delete(c.responses, key)
			}
			c.mu.Unlock()
		}
		return cachedHTTPResponse{}, false
	}
	out := cachedHTTPResponse{
		status:    entry.status,
		headers:   entry.headers.Clone(),
		body:      slices.Clone(entry.body),
		fetchedAt: entry.fetchedAt,
	}
	c.mu.RUnlock()
	return out, true
}

func (c *turnAuthCache) getHTTPResponseForBoundary(botKey, method, path string, boundaryID uint64) (cachedHTTPResponse, bool) {
	if boundaryID == 0 {
		return cachedHTTPResponse{}, false
	}
	key := httpCacheKey(botKey, method, path)
	c.mu.RLock()
	entry, ok := c.responses[key]
	if !ok || entry.boundaryID != boundaryID || c.expired(entry.fetchedAt) {
		c.mu.RUnlock()
		return cachedHTTPResponse{}, false
	}
	out := cachedHTTPResponse{
		status:     entry.status,
		headers:    entry.headers.Clone(),
		body:       slices.Clone(entry.body),
		fetchedAt:  entry.fetchedAt,
		boundaryID: entry.boundaryID,
	}
	c.mu.RUnlock()
	return out, true
}

func (c *turnAuthCache) setHTTPResponse(botKey, method, path string, status int, headers http.Header, body []byte, boundaryID uint64) {
	key := httpCacheKey(botKey, method, path)
	entry := cachedHTTPResponse{
		status:     status,
		headers:    headers.Clone(),
		body:       slices.Clone(body),
		fetchedAt:  c.clock(),
		boundaryID: boundaryID,
	}
	c.mu.Lock()
	c.responses[key] = entry
	c.mu.Unlock()
}

func dmFriendCacheKey(botKey, uid string) string {
	return botKey + "\x00dm_friend\x00" + uid
}

func (c *turnAuthCache) getDMFriend(botKey, uid string) (bool, bool) {
	key := dmFriendCacheKey(botKey, uid)
	c.mu.RLock()
	entry, ok := c.dmFriends[key]
	expired := !ok || c.expired(entry.fetchedAt)
	c.mu.RUnlock()
	if !ok {
		return false, false
	}
	if expired {
		c.mu.Lock()
		if cur, exists := c.dmFriends[key]; exists && c.expired(cur.fetchedAt) {
			delete(c.dmFriends, key)
		}
		c.mu.Unlock()
		return false, false
	}
	return entry.allowed, true
}

func (c *turnAuthCache) getDMFriendForBoundary(botKey, uid string, boundaryID uint64) (bool, bool) {
	if boundaryID == 0 {
		return false, false
	}
	key := dmFriendCacheKey(botKey, uid)
	c.mu.RLock()
	entry, ok := c.dmFriends[key]
	c.mu.RUnlock()
	if !ok || entry.boundaryID != boundaryID || c.expired(entry.fetchedAt) {
		return false, false
	}
	return entry.allowed, true
}

func (c *turnAuthCache) setDMFriend(botKey, uid string, allowed bool, boundaryID uint64) {
	key := dmFriendCacheKey(botKey, uid)
	c.mu.Lock()
	c.dmFriends[key] = cachedDMFriend{allowed: allowed, fetchedAt: c.clock(), boundaryID: boundaryID}
	c.mu.Unlock()
}

func (c *turnAuthCache) evictDMFriend(botKey, uid string) {
	key := dmFriendCacheKey(botKey, uid)
	c.mu.Lock()
	delete(c.dmFriends, key)
	c.mu.Unlock()
}

func (c *turnAuthCache) evictHTTPResponse(botKey, method, path string) {
	key := httpCacheKey(botKey, method, path)
	c.mu.Lock()
	delete(c.responses, key)
	c.mu.Unlock()
}

func (c *turnAuthCache) evictGroup(botKey, groupID string) {
	if groupID == "" {
		return
	}
	prefix := httpCacheKey(botKey, http.MethodGet, "/v1/bot/groups/"+groupID)
	c.mu.Lock()
	for k := range c.responses {
		if k == prefix || strings.HasPrefix(k, prefix+"/") {
			delete(c.responses, k)
		}
	}
	needle := "\x00" + groupID + "\x00"
	for k := range c.preflights {
		if strings.Contains(k, needle) {
			delete(c.preflights, k)
		}
	}
	for k := range c.grants {
		if strings.Contains(k, needle) {
			delete(c.grants, k)
		}
	}
	c.mu.Unlock()
}

func (c *turnAuthCache) evictPreflightAndGrants(preflightKey string) {
	prefix := preflightKey + "\x00"
	c.mu.Lock()
	delete(c.preflights, preflightKey)
	for k := range c.grants {
		if strings.HasPrefix(k, prefix) {
			delete(c.grants, k)
		}
	}
	c.mu.Unlock()
}

func (c *turnAuthCache) evictGrant(grantKey string) {
	c.mu.Lock()
	delete(c.grants, grantKey)
	c.mu.Unlock()
}

func (c *turnAuthCache) invalidate() {
	c.mu.Lock()
	clear(c.responses)
	clear(c.dmFriends)
	c.hasInspect, c.inspectAt, c.inspectBoundaryID, c.inspectQ, c.inspectR, c.inspectErr = false, time.Time{}, 0, "", "", nil
	c.hasRecheck, c.recheckAt, c.recheckBoundaryID, c.recheckErr = false, time.Time{}, 0, nil
	clear(c.preflights)
	clear(c.grants)
	c.mu.Unlock()
}

func (c *turnAuthCache) getPreflight(key string) (RelayPreflight, bool, error) {
	c.mu.RLock()
	entry, ok := c.preflights[key]
	expired := !ok || c.expired(entry.fetchedAt)
	c.mu.RUnlock()
	if !ok {
		return RelayPreflight{}, false, nil
	}
	if expired {
		c.mu.Lock()
		if cur, exists := c.preflights[key]; exists && c.expired(cur.fetchedAt) {
			delete(c.preflights, key)
		}
		c.mu.Unlock()
		return RelayPreflight{}, false, nil
	}
	return entry.roster, true, entry.err
}

func (c *turnAuthCache) setPreflight(key string, roster RelayPreflight, err error) {
	c.mu.Lock()
	c.preflights[key] = preflightEntry{roster: roster, err: err, fetchedAt: c.clock()}
	c.mu.Unlock()
}

func (c *turnAuthCache) getGrant(key string) (bool, error) {
	c.mu.RLock()
	entry, ok := c.grants[key]
	expired := !ok || c.expired(entry.fetchedAt)
	c.mu.RUnlock()
	if !ok {
		return false, nil
	}
	if expired {
		c.mu.Lock()
		if cur, exists := c.grants[key]; exists && c.expired(cur.fetchedAt) {
			delete(c.grants, key)
		}
		c.mu.Unlock()
		return false, nil
	}
	return true, entry.err
}

func (c *turnAuthCache) setGrant(key string, err error) {
	c.mu.Lock()
	c.grants[key] = grantEntry{err: err, fetchedAt: c.clock()}
	c.mu.Unlock()
}

// relaySource binds one authenticated inbound receipt. Never use the mutable
// QA prompt (which may include quoted messages or documents) as relay input.
type relaySource struct {
	source    *Adapter
	channel   *im.IMChannel
	msg       *im.IncomingMessage
	scope     *im.ExecutionScope
	origin    oi.RelayOrigin
	original  string
	authCache *turnAuthCache
}

func (s *relaySource) load(ctx context.Context) (oi.RelayRouteInput, error) {
	question, _, err := s.inspect(ctx)
	if err != nil {
		return oi.RelayRouteInput{}, err
	}
	return oi.RelayRouteInput{Origin: s.origin, AgentID: s.channel.AgentID, Question: question}, nil
}

func (s *relaySource) role(ctx context.Context) (string, error) {
	_, role, err := s.inspect(ctx)
	return role, err
}

// Compare grants as sets. The IM dispatcher sorts knowledge IDs after intake.
func relayScopeKey(scope im.ExecutionScope) string {
	canonical := func(ids []string) []string {
		if len(ids) == 0 {
			return nil
		}
		out := slices.Clone(ids)
		slices.Sort(out)
		return slices.Compact(out)
	}
	scope.KnowledgeBaseIDs = canonical(scope.KnowledgeBaseIDs)
	scope.ManageKnowledgeBaseIDs = canonical(scope.ManageKnowledgeBaseIDs)
	scope.ReadIssueScopeIDs = canonical(scope.ReadIssueScopeIDs)
	scope.ReadIssueKnowledgeBaseIDs = canonical(scope.ReadIssueKnowledgeBaseIDs)
	return im.ExecutionScopeFingerprint(&scope)
}

func (s *relaySource) inspect(ctx context.Context) (string, string, error) {
	if s == nil || ctx.Err() != nil {
		return "", "", oi.ErrRelayDenied
	}
	cache := s.authCache
	_, fresh, boundaryID := turnAuthCacheFromContextWithBoundary(ctx)
	// A DM relay claim token (dmRelayClaimKey) is strictly per-caller-context;
	// never serve or populate a shared inspect cache entry across a claimed
	// DM receipt boundary so unrelated callers always fail closed.
	dmClaimed := s.msg != nil && s.msg.ChatType == im.ChatTypeDirect &&
		ctx.Value(dmRelayClaimKey{s.source, s.original}) != nil
	if cache != nil && !fresh && !dmClaimed {
		cache.mu.RLock()
		hit := cache.hasInspect && !cache.expired(cache.inspectAt) &&
			(boundaryID == 0 || cache.inspectBoundaryID == boundaryID)
		if hit {
			q, r, err := cache.inspectQ, cache.inspectR, cache.inspectErr
			cache.mu.RUnlock()
			return q, r, err
		}
		cache.mu.RUnlock()

		type inspectResult struct {
			q, r string
		}
		sfKey := "inspect"
		if boundaryID != 0 {
			sfKey = "inspect-b:" + strconv.FormatUint(boundaryID, 10)
		}
		res, err, _ := cache.sf.Do(sfKey, func() (any, error) {
			callCtx := im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: cache, boundaryID: boundaryID})
			q, r, e := s.inspectLive(callCtx)
			if ctx.Err() == nil && (s.msg == nil || s.msg.ChatType != im.ChatTypeDirect || e == nil) {
				cache.mu.Lock()
				cache.hasInspect = true
				cache.inspectAt = cache.clock()
				cache.inspectBoundaryID = boundaryID
				cache.inspectQ, cache.inspectR, cache.inspectErr = q, r, e
				cache.mu.Unlock()
			}
			return inspectResult{q: q, r: r}, e
		})
		if err != nil {
			return "", "", err
		}
		ir := res.(inspectResult)
		return ir.q, ir.r, nil
	}
	callCtx := ctx
	if cache != nil {
		if dmClaimed {
			callCtx = im.WithRelayAuthCache(ctx, turnAuthCacheCtx{cache: cache, forceFresh: fresh, boundaryID: boundaryID})
		} else {
			callCtx = withTurnAuthCache(ctx, cache, true)
		}
	}
	q, r, err := s.inspectLive(callCtx)
	if cache != nil && !dmClaimed {
		if err == nil {
			cache.mu.Lock()
			cache.hasInspect = true
			cache.inspectAt = cache.clock()
			cache.inspectBoundaryID = boundaryID
			cache.inspectQ, cache.inspectR, cache.inspectErr = q, r, nil
			cache.mu.Unlock()
		} else if fresh || boundaryID != 0 {
			cache.invalidate()
		}
	}
	return q, r, err
}

func (s *relaySource) inspectLive(ctx context.Context) (string, string, error) {
	if s == nil || ctx.Err() != nil || s.source == nil || s.channel == nil || s.msg == nil || s.scope == nil {
		return "", "", oi.ErrRelayDenied
	}
	a, ch, o := s.source, s.channel, s.origin
	if a.db == nil || a.api == nil || a.tenantID == 0 || a.tenantID != ch.TenantID || a.uid == "" ||
		ch.ID == "" || a.channelID != ch.ID || ch.ID != o.ChannelID || !ch.Enabled || ch.Platform != string(Platform) || ch.AgentID == "" ||
		o.SessionID == "" || o.ScopeID == "" || s.scope.ScopeID != o.ScopeID || s.scope.AccountID == "" || s.scope.Revision == "" ||
		len(s.scope.KnowledgeBaseIDs) == 0 || o.UserID == "" || o.UserID != s.msg.UserID || o.UserID == a.uid ||
		s.original == "" || s.original != s.msg.MessageID {
		return "", "", oi.ErrRelayDenied
	}
	var row Inbox
	if a.inboxQuery(ctx, s.original).Take(&row).Error != nil ||
		(row.State != "processing" && (s.msg.ChatType != im.ChatTypeDirect || !a.claimedDMReceipt(ctx, row))) {
		return "", "", oi.ErrRelayDenied
	}
	var in im.IncomingMessage
	var admitted im.ExecutionScope
	if json.Unmarshal([]byte(row.Input), &in) != nil || json.Unmarshal([]byte(row.Authority), &admitted) != nil ||
		relayScopeKey(admitted) != relayScopeKey(*s.scope) || in.MessageID != s.original || in.UserID != o.UserID ||
		!a.sameTeamConversation(&in, s.msg) ||
		in.MessageType != s.msg.MessageType || in.FileKey != s.msg.FileKey || in.FileName != s.msg.FileName || in.FileSize != s.msg.FileSize ||
		in.Extra["octo_card_event_key"] != "" || in.Extra["raw_msgtype"] != "" {
		return "", "", oi.ErrRelayDenied
	}
	hasAttachment := im.OctoMessageHasAttachment(&in)
	hasExplicitText := im.OctoMessageHasExplicitText(&in)
	if (in.MessageType != im.MessageTypeText && in.MessageType != im.MessageTypeFile && in.MessageType != im.MessageTypeImage) ||
		(hasAttachment && !hasExplicitText) {
		return "", "", oi.ErrRelayDenied
	}
	id, group := in.Extra["octo_message_id"], in.Extra["octo_group_id"]
	if !wire.DecimalID(id) || s.original != "octo:"+a.uid+":"+id || s.msg.Extra["octo_message_id"] != id || group == "." || group == ".." {
		return "", "", oi.ErrRelayDenied
	}
	switch in.ChatType {
	case im.ChatTypeDirect:
		if !validDMRelaySource(&in, o.ScopeID) {
			return "", "", oi.ErrRelayDenied
		}
	case im.ChatTypeGroup:
		if in.Extra["octo_addressed"] != "true" || strings.HasPrefix(o.ScopeID, "dm:") {
			return "", "", oi.ErrRelayDenied
		}
		kind := byte(2)
		if in.Extra["octo_subarea_id"] != "" {
			kind = 5
		}
		if in.Extra["octo_channel_type"] != strconv.Itoa(int(kind)) {
			return "", "", oi.ErrRelayDenied
		}
		location, err := wire.ParseScope(in.ChatID, kind)
		if err != nil || location.Group != group || location.Subarea != in.Extra["octo_subarea_id"] || in.Extra["octo_channel_id"] != in.ChatID {
			return "", "", oi.ErrRelayDenied
		}
	default:
		return "", "", oi.ErrRelayDenied
	}
	question, ok := types.OctoAddressedQuestion(in.Extra)
	if !ok {
		question = in.Content
	}
	// For unmentioned DMs, in.Content is the authenticated inbox caption,
	// before QA prompt synthesis. Never borrow a quote or file metadata.
	if hasAttachment && !ok && (in.ChatType != im.ChatTypeDirect || in.Extra["octo_addressed"] == "true") {
		return "", "", oi.ErrRelayDenied
	}
	// Recheck the original employee instruction before selection and sending.
	if _, err := oi.RelayQuestionIntentWithError(question); err != nil {
		if errors.Is(err, oi.ErrRelayUnsafeText) {
			return "", "", err
		}
		return "", "", oi.ErrRelayDenied
	}

	current, err := a.AuthorizeExecution(ctx, ch, &in)
	if err != nil || current == nil || relayScopeKey(*current) != relayScopeKey(admitted) {
		logger.Warnf(ctx, "[Relay] source authorization denied for channel %s", ch.ID)
		return "", "", oi.ErrRelayDenied
	}
	if in.ChatType == im.ChatTypeDirect {
		if !a.dmRelayAllowed(ctx, ch.AgentID, o.ScopeID) {
			return "", "", oi.ErrRelayDenied
		}
		return question, relayRoleDM, nil
	}
	// The native execution policy may also admit trusted bots. Relay only
	// accepts a single unambiguous human row, never a Bot administrator.
	// Reuse the member GET response just fetched by AuthorizeExecution in this
	// same operation (even when forceFresh=true) instead of refetching it.
	var members []struct {
		UID   string `json:"uid"`
		Robot *int   `json:"robot"`
		Role  *int   `json:"role"`
	}
	membersCtx := ctx
	if cache := s.authCache; cache != nil {
		membersCtx = withTurnAuthCache(ctx, cache, false)
	} else if cache, _ := turnAuthCacheFromContext(ctx); cache != nil {
		membersCtx = withTurnAuthCache(ctx, cache, false)
	}
	if a.api.request(membersCtx, http.MethodGet, "/v1/bot/groups/"+group+"/members", nil, &members) != nil {
		return "", "", oi.ErrRelayDenied
	}
	role := ""
	for _, m := range members {
		if m.UID != o.UserID {
			continue
		}
		if role != "" || m.Robot == nil || *m.Robot != 0 || m.Role == nil || *m.Role < 0 || *m.Role > 2 {
			return "", "", oi.ErrRelayDenied
		}
		role = [...]string{"member", "owner", "admin"}[*m.Role]
	}
	var count int64
	if role == "" || a.db.WithContext(ctx).Model(&im.IMChannel{}).
		Where("id = ? AND tenant_id = ? AND enabled = ? AND platform = ? AND agent_id = ?", ch.ID, ch.TenantID, true, ch.Platform, ch.AgentID).
		Count(&count).Error != nil || count != 1 {
		return "", "", oi.ErrRelayDenied
	}
	return question, role, nil
}

func validDMRelaySource(in *im.IncomingMessage, scope string) bool {
	return in.ChatType == im.ChatTypeDirect && in.Extra["octo_channel_type"] == "1" && in.ChatID == "" && in.ThreadID == "" &&
		in.Extra["octo_group_id"] == "" && in.Extra["octo_subarea_id"] == "" && in.Extra["octo_card_event_key"] == "" && in.Extra["raw_msgtype"] == "" &&
		in.UserID != "" && !strings.HasSuffix(in.UserID, "_bot") && scope == "dm:"+in.UserID
}

func (a *Adapter) dmRelayAllowed(ctx context.Context, agent, scope string) bool {
	decision, err := oi.NewStore(a.db).ResolveExternalAccess(ctx, oi.ExternalAccessRequest{
		TenantID: a.tenantID, ChannelID: a.channelID, AgentID: agent, ScopeID: scope,
		DM: true, AllowDM: true, Role: relayRoleDM, SkipTargetScan: true,
		ChannelPolicyCheck: func(cfg map[string]any) bool {
			p, err := im.ReadOctoTeamPolicy(cfg)
			return err == nil && p.AllowsDMExternalRelay()
		},
	})
	return err == nil && decision.Enabled
}

func relayDisclosureSafe(raw string, question bool) bool {
	return oi.RelayDisclosureSafe(raw, question)
}

// Recheck authority in both directions. Only outgoing questions use
// the disclosure policy. A reply is evidence, never an instruction.
func (s *relaySource) CheckRelayText(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, original, direction, text string) error {
	return s.checkRelayText(ctx, t, o, original, direction, text, false)
}

func (s *relaySource) checkRelayText(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, original, direction, text string, natural bool, assignments ...im.ProductAssignment) error {
	if s == nil || s.source == nil || o != s.origin || original != s.original || t.TenantID != s.source.tenantID || !t.Enabled ||
		(direction != "question" && direction != "answer") ||
		(direction == "answer" && !oi.ValidRelayAnswerText(text)) ||
		(direction == "question" && !relayDisclosureSafe(text, !natural)) {
		return oi.ErrRelayDenied
	}
	in, err := s.load(ctx)
	if err != nil || t.GroupID == s.msg.Extra["octo_group_id"] {
		return oi.ErrRelayDenied
	}
	if direction == "question" && len(assignments) > 0 {
		if _, ok := assignedRelayQuestion(in.Question, text, t, assignments); !ok {
			return oi.ErrRelayDenied
		}
		return nil
	}
	if direction == "question" && natural {
		if _, ok := naturalRelayQuestion(in.Question, text); !ok {
			return oi.ErrRelayDenied
		}
		return nil
	}
	if direction == "question" && !strings.Contains(strings.Join(strings.Fields(norm.NFKC.String(in.Question)), " "), text) {
		for _, part := range oi.ExpertComparison(in.Question) {
			if text == norm.NFKC.String(part.Question) {
				return nil
			}
		}
		return oi.ErrRelayDenied
	}
	return nil
}

// The route comparison form may fold punctuation, whitespace and superscript
// digits. Transmit the native spelling, not that lossy matching key.
func naturalRelayQuestion(original, proposed string) (string, bool) {
	normalized := func(s string) string { return strings.Join(strings.Fields(norm.NFKC.String(s)), " ") }
	if normalized(original) == proposed && proposed != "" {
		return strings.TrimSpace(original), true
	}
	// An arbitrary substring could drop a negation, date or scope. Only
	// complete product clauses or the server's comparison split are eligible.
	if oi.RelayQuestionIntent(original) != oi.RelayConsult || oi.RelayQuestionIntent(proposed) != oi.RelayConsult {
		return "", false
	}
	var match string
	for _, part := range strings.FieldsFunc(original, func(r rune) bool { return r == ';' || r == '；' || r == '\n' }) {
		if normalized(part) != proposed {
			continue
		}
		if match != "" {
			return "", false
		}
		match = strings.TrimSpace(part)
	}
	if match != "" {
		return match, true
	}
	for _, part := range oi.ExpertComparison(original) {
		if normalized(part.Question) == proposed {
			return part.Question, true
		}
	}
	return "", false
}

// Bind the transport's normalized text to the exact task and recipient
// selected by the Lead. Legacy receipts keep their original checks.
func assignedRelayQuestion(original, folded string, t oi.RelayTarget, assignments []im.ProductAssignment) (string, bool) {
	if len(assignments) == 0 {
		return naturalRelayQuestion(original, folded)
	}
	for _, a := range assignments {
		if toOIRelayTarget(a.Target) != t {
			continue
		}
		native, ok := oi.AuthorizeLeadRelay(original, a.Question, a.Intent, a.Authorization)
		if ok && strings.Join(strings.Fields(norm.NFKC.String(native)), " ") == folded {
			return native, true
		}
	}
	return "", false
}

// leadEvidenceForTargets strictly pairs each non-local RelaySummarySource 1:1
// with its exact authorized RelayTarget so concurrent multi-target results can
// never swap source display names or source_ref tokens.
func (f *relayChannel) leadEvidenceForTargets(ctx context.Context, targets []oi.RelayTarget, sources []oi.RelaySummarySource) (string, error) {
	type evidence struct {
		Source    string `json:"source,omitempty"`
		SourceRef string `json:"source_ref,omitempty"`
		oi.RelaySummarySource
		FilesOffered []attachmentOffer `json:"attachments,omitempty"`
	}
	data := make([]evidence, 0, len(sources))
	targetRefs := make(map[string]string, len(targets))
	showNames := im.OctoTeamPolicyFor(f.channel).ShowNames
	index := 0
	for _, source := range sources {
		item := evidence{RelaySummarySource: source}
		if !source.Local {
			if index >= len(targets) {
				return "", oi.ErrRelayDenied
			}
			target := targets[index]
			if target.ID == "" || !target.Enabled {
				return "", oi.ErrRelayDenied
			}
			index++
			name, e := f.store.RelaySourceName(ctx, target)
			if e != nil {
				return "", e
			}
			if !showNames {
				name = "外部智能体"
			}
			if source.External && source.DisplayName != "" && source.DisplayName != name {
				return "", oi.ErrRelayDenied
			}
			item.Source = name
			source.Intent = f.intentFor(target)
			item.Intent = source.Intent
			item.FilesOffered = f.attachmentOffers(ctx, target, source.Attachments)
			if f.in.Track != nil {
				f.in.Track(target.ID, func(c context.Context) error { return f.CheckRelayOrigin(c, target, f.origin) })
			}
			if f.in.Cite != nil && (source.Text != "" || len(item.FilesOffered) > 0) && (!source.Clarify || source.Intent == oi.RelayRequest) && !source.Insufficient {
				// The transport does not assert delivery. The authorized output
				// journal reports each selected file after the Lead finishes.
				if len(item.FilesOffered) > 0 {
					source.Files = 0
					if source.Text == "" {
						source.Text = "已收到外部原件：" + item.FilesOffered[0].Name
					}
				}
				marker, e := f.citation(ctx, target, source)
				if e != nil {
					return "", e
				}
				if marker != "" {
					if prevRef, dup := targetRefs[target.ID]; dup && prevRef != marker {
						return "", oi.ErrRelayDenied
					}
					targetRefs[target.ID] = marker
				}
				item.SourceRef = marker
			}
		}
		data = append(data, item)
	}
	if index != len(targets) {
		return "", oi.ErrRelayDenied
	}
	raw, marshalErr := json.Marshal(data)
	if marshalErr != nil {
		return "", oi.ErrRelayDenied
	}
	return string(raw), nil
}
