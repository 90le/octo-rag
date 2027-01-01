package octo

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/client"
)

const (
	cardProfileCacheTTL               = 5 * time.Minute
	scopeDocCacheTTL                  = 60 * time.Second
	scopeDocCacheMaxEntries           = 256
	relayDiscoveryPreflightTTL        = 60 * time.Second
	relayDiscoveryPreflightMaxEntries = 256
	admissionTicketTTL                = 5 * time.Second
	admissionTicketProgressTickOnly   = "progress_tick_only"
	cardProfileCacheKey               = "card_profile"
)

type cachedCardProfile struct {
	status  int
	headers http.Header
	raw     []byte
}

type cardProfileCache struct {
	mu    sync.Mutex
	cache *client.TTLCache[string, cachedCardProfile]
	sf    client.Singleflight[cachedCardProfile]
	now   func() time.Time
}

func (c *cardProfileCache) store() *client.TTLCache[string, cachedCardProfile] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = client.NewTTLCache[string, cachedCardProfile](cardProfileCacheTTL, 1)
	}
	if c.now != nil {
		c.cache.SetClock(c.now)
	}
	return c.cache
}

func (c *cardProfileCache) get() (status int, headers http.Header, raw []byte, ok bool) {
	entry, ok := c.store().Get(cardProfileCacheKey)
	if !ok || len(entry.raw) == 0 {
		return 0, nil, nil, false
	}
	return entry.status, entry.headers.Clone(), slices.Clone(entry.raw), true
}

func (c *cardProfileCache) set(status int, headers http.Header, raw []byte) {
	c.store().Set(cardProfileCacheKey, cachedCardProfile{
		status:  status,
		headers: headers.Clone(),
		raw:     slices.Clone(raw),
	})
}

func (c *cardProfileCache) invalidate() {
	c.store().Delete(cardProfileCacheKey)
}

// fetchCardProfile caches GET /v1/bot/card/profile per adapter for 5 minutes
// and immediately invalidates on HTTP 400 or 403 responses.
func (a *Adapter) fetchCardProfile(ctx context.Context, out any) error {
	if a == nil || a.api == nil {
		return errors.New("missing octo API client")
	}
	if status, headers, raw, ok := a.cardProfile.get(); ok {
		return decodeAPIResponse(status, headers, raw, out)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	p, _, err := a.cardProfile.sf.Do(cardProfileCacheKey, func() (cachedCardProfile, error) {
		if status, headers, raw, ok := a.cardProfile.get(); ok {
			return cachedCardProfile{status: status, headers: headers, raw: raw}, nil
		}
		raw, statusCode, headers, reqErr := a.api.requestWithRetry(ctx, http.MethodGet, "/v1/bot/card/profile", nil, true)
		if reqErr != nil {
			a.invalidateCardProfileCacheOnStatus(reqErr)
			return cachedCardProfile{}, reqErr
		}
		a.cardProfile.set(statusCode, headers, raw)
		return cachedCardProfile{status: statusCode, headers: headers.Clone(), raw: raw}, nil
	})
	if err != nil {
		return err
	}
	return decodeAPIResponse(p.status, p.headers.Clone(), p.raw, out)
}

func (a *Adapter) invalidateCardProfileCacheOnStatus(err error) {
	if a == nil || err == nil {
		return
	}
	var status *apiStatusError
	if errors.As(err, &status) && (status.Status == http.StatusBadRequest || status.Status == http.StatusForbidden) {
		a.cardProfile.invalidate()
	}
}

type cachedScopeDoc struct {
	content string
	version int64
}

type scopeDocCache struct {
	mu    sync.Mutex
	cache *client.TTLCache[string, cachedScopeDoc]
	sf    client.Singleflight[cachedScopeDoc]
	now   func() time.Time
}

func (c *scopeDocCache) store() *client.TTLCache[string, cachedScopeDoc] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = client.NewTTLCache[string, cachedScopeDoc](scopeDocCacheTTL, scopeDocCacheMaxEntries)
	}
	if c.now != nil {
		c.cache.SetClock(c.now)
	}
	return c.cache
}

func (c *scopeDocCache) get(path string) (cachedScopeDoc, bool) {
	return c.store().Get(path)
}

func (c *scopeDocCache) set(path, content string, version int64) {
	c.store().Set(path, cachedScopeDoc{content: content, version: version})
}

func (c *scopeDocCache) delete(path string) {
	c.store().Delete(path)
}

func (c *scopeDocCache) clear() {
	c.store().Clear()
}

type relayDiscoveryPreflightCache struct {
	mu    sync.Mutex
	cache *client.TTLCache[string, RelayPreflight]
	sf    client.Singleflight[RelayPreflight]
	now   func() time.Time
}

func (c *relayDiscoveryPreflightCache) store() *client.TTLCache[string, RelayPreflight] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cache == nil {
		c.cache = client.NewTTLCache[string, RelayPreflight](relayDiscoveryPreflightTTL, relayDiscoveryPreflightMaxEntries)
	}
	if c.now != nil {
		c.cache.SetClock(c.now)
	}
	return c.cache
}

func (c *relayDiscoveryPreflightCache) get(key string) (RelayPreflight, bool) {
	return c.store().Get(key)
}

func (c *relayDiscoveryPreflightCache) set(key string, roster RelayPreflight) {
	c.store().Set(key, roster)
}

func (c *relayDiscoveryPreflightCache) delete(key string) {
	c.store().Delete(key)
}

func (c *relayDiscoveryPreflightCache) clear() {
	c.store().Clear()
}

// InvalidateRelayDiscoveryCache clears the 60s bounded TTL cache for read-only
// external relay capability discovery preflight checks.
func (a *Adapter) InvalidateRelayDiscoveryCache() {
	if a == nil {
		return
	}
	a.relayDiscovery.clear()
}

// InvalidateScopeDocumentCache evicts cached GROUP.md / THREAD.md entries for
// the given group or subarea (or all entries when groupID is empty).
func (a *Adapter) InvalidateScopeDocumentCache(groupID, subareaID string) {
	if a == nil {
		return
	}
	if groupID == "" {
		a.scopeDocs.clear()
		return
	}
	root := "/v1/bot/groups/" + groupID
	if subareaID != "" {
		a.scopeDocs.delete(root + "/threads/" + subareaID + "/md")
		return
	}
	a.scopeDocs.delete(root + "/md")
}

func (a *Adapter) readDocumentCached(ctx context.Context, path string, doc ScopeDocument) (ScopeDocument, error) {
	if entry, ok := a.scopeDocs.get(path); ok {
		doc.Content, doc.Version = entry.content, entry.version
		return doc, nil
	}
	if ctx.Err() != nil {
		return ScopeDocument{}, ctx.Err()
	}
	entry, _, err := a.scopeDocs.sf.Do(path, func() (cachedScopeDoc, error) {
		if cached, ok := a.scopeDocs.get(path); ok {
			return cached, nil
		}
		var result struct {
			Content *string `json:"content"`
			Version *int64  `json:"version"`
		}
		if err := a.api.request(ctx, http.MethodGet, path, nil, &result); err != nil {
			a.scopeDocs.delete(path)
			return cachedScopeDoc{}, err
		}
		if result.Content == nil || result.Version == nil || *result.Version < 0 ||
			!utf8.ValidString(*result.Content) || len(*result.Content) > 32768 {
			a.scopeDocs.delete(path)
			return cachedScopeDoc{}, errors.New("invalid octo scope document")
		}
		a.scopeDocs.set(path, *result.Content, *result.Version)
		return cachedScopeDoc{content: *result.Content, version: *result.Version}, nil
	})
	if err != nil {
		return ScopeDocument{}, err
	}
	doc.Content, doc.Version = entry.content, entry.version
	return doc, nil
}

// admissionTicket is a 5-second read-only authorization ticket strictly
// restricted to progressCard 800ms transient edits and typing ticks.
// It is explicitly marked with purpose = "progress_tick_only" and MUST NEVER
// be accepted for message admission, mutating tools, file uploads, or final
// reply delivery.
type admissionTicket struct {
	purpose   string
	messageID string
	userID    string
	channelID string
	hideTools bool
	httpCache *turnAuthCache
	expiresAt time.Time
	revoked   bool
}

func newProgressTickTicket(now time.Time, msg *im.IncomingMessage, channelID string, hideTools bool) *admissionTicket {
	if msg == nil {
		return nil
	}
	httpCache := newTurnAuthCache()
	httpCache.ttl = admissionTicketTTL
	return &admissionTicket{
		purpose:   admissionTicketProgressTickOnly,
		messageID: msg.MessageID,
		userID:    msg.UserID,
		channelID: channelID,
		hideTools: hideTools,
		httpCache: httpCache,
		expiresAt: now.Add(admissionTicketTTL),
	}
}

func (t *admissionTicket) validForProgressTick(now time.Time, msg *im.IncomingMessage, channelID string) bool {
	if t == nil || t.revoked || msg == nil {
		return false
	}
	return t.purpose == admissionTicketProgressTickOnly &&
		t.messageID == msg.MessageID &&
		t.userID == msg.UserID &&
		t.channelID == channelID &&
		now.Before(t.expiresAt)
}

func (t *admissionTicket) revoke() {
	if t != nil {
		t.revoked = true
	}
}
