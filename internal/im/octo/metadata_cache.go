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
	"golang.org/x/sync/singleflight"
)

const (
	cardProfileCacheTTL             = 5 * time.Minute
	scopeDocCacheTTL                = 10 * time.Second
	scopeDocCacheMaxEntries         = 256
	admissionTicketTTL              = 5 * time.Second
	admissionTicketProgressTickOnly = "progress_tick_only"
)

type cardProfileCache struct {
	mu        sync.RWMutex
	sf        singleflight.Group
	raw       []byte
	status    int
	headers   http.Header
	fetchedAt time.Time
	now       func() time.Time
}

func (c *cardProfileCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *cardProfileCache) get() (status int, headers http.Header, raw []byte, ok bool) {
	c.mu.RLock()
	if len(c.raw) == 0 || c.fetchedAt.IsZero() || c.clock().Sub(c.fetchedAt) >= cardProfileCacheTTL {
		c.mu.RUnlock()
		return 0, nil, nil, false
	}
	status = c.status
	headers = c.headers.Clone()
	raw = slices.Clone(c.raw)
	c.mu.RUnlock()
	return status, headers, raw, true
}

func (c *cardProfileCache) set(status int, headers http.Header, raw []byte) {
	c.mu.Lock()
	c.status = status
	c.headers = headers.Clone()
	c.raw = slices.Clone(raw)
	c.fetchedAt = c.clock()
	c.mu.Unlock()
}

func (c *cardProfileCache) invalidate() {
	c.mu.Lock()
	c.raw = nil
	c.status = 0
	c.headers = nil
	c.fetchedAt = time.Time{}
	c.mu.Unlock()
}

// fetchCardProfile caches GET /v1/bot/card/profile per adapter for 5 minutes
// and immediately invalidates on HTTP 400 or 403 responses.
func (a *Adapter) fetchCardProfile(ctx context.Context, out any) error {
	if a == nil || a.api == nil {
		return errors.New("missing Octo API client")
	}
	if status, headers, raw, ok := a.cardProfile.get(); ok {
		return decodeAPIResponse(status, headers, raw, out)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	type profilePayload struct {
		status  int
		headers http.Header
		raw     []byte
	}
	res, err, _ := a.cardProfile.sf.Do("card_profile", func() (any, error) {
		if status, headers, raw, ok := a.cardProfile.get(); ok {
			return profilePayload{status: status, headers: headers, raw: raw}, nil
		}
		raw, statusCode, headers, reqErr := a.api.requestWithRetry(ctx, http.MethodGet, "/v1/bot/card/profile", nil, true)
		if reqErr != nil {
			a.invalidateCardProfileCacheOnStatus(reqErr)
			return profilePayload{}, reqErr
		}
		a.cardProfile.set(statusCode, headers, raw)
		return profilePayload{status: statusCode, headers: headers.Clone(), raw: raw}, nil
	})
	if err != nil {
		return err
	}
	p := res.(profilePayload)
	return decodeAPIResponse(p.status, p.headers.Clone(), p.raw, out)
}

func (a *Adapter) invalidateCardProfileCache() {
	if a == nil {
		return
	}
	a.cardProfile.invalidate()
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
	content   string
	version   int64
	fetchedAt time.Time
}

type scopeDocCache struct {
	mu      sync.RWMutex
	sf      singleflight.Group
	entries map[string]cachedScopeDoc
	now     func() time.Time
}

func (c *scopeDocCache) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *scopeDocCache) get(path string) (cachedScopeDoc, bool) {
	c.mu.RLock()
	entry, ok := c.entries[path]
	expired := !ok || c.clock().Sub(entry.fetchedAt) >= scopeDocCacheTTL
	c.mu.RUnlock()
	if !ok {
		return cachedScopeDoc{}, false
	}
	if expired {
		c.mu.Lock()
		if cur, exists := c.entries[path]; exists && c.clock().Sub(cur.fetchedAt) >= scopeDocCacheTTL {
			delete(c.entries, path)
		}
		c.mu.Unlock()
		return cachedScopeDoc{}, false
	}
	return entry, true
}

func (c *scopeDocCache) set(path string, content string, version int64) {
	now := c.clock()
	c.mu.Lock()
	if c.entries == nil {
		c.entries = make(map[string]cachedScopeDoc)
	}
	if len(c.entries) >= scopeDocCacheMaxEntries {
		for k, v := range c.entries {
			if now.Sub(v.fetchedAt) >= scopeDocCacheTTL {
				delete(c.entries, k)
			}
		}
		if len(c.entries) >= scopeDocCacheMaxEntries {
			var oldestKey string
			var oldestAt time.Time
			for k, v := range c.entries {
				if oldestKey == "" || v.fetchedAt.Before(oldestAt) {
					oldestKey, oldestAt = k, v.fetchedAt
				}
			}
			if oldestKey != "" {
				delete(c.entries, oldestKey)
			}
		}
	}
	c.entries[path] = cachedScopeDoc{content: content, version: version, fetchedAt: now}
	c.mu.Unlock()
}

func (c *scopeDocCache) delete(path string) {
	c.mu.Lock()
	delete(c.entries, path)
	c.mu.Unlock()
}

func (c *scopeDocCache) clear() {
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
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
	res, err, _ := a.scopeDocs.sf.Do(path, func() (any, error) {
		if entry, ok := a.scopeDocs.get(path); ok {
			return entry, nil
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
			return cachedScopeDoc{}, errors.New("invalid Octo scope document")
		}
		a.scopeDocs.set(path, *result.Content, *result.Version)
		return cachedScopeDoc{content: *result.Content, version: *result.Version, fetchedAt: a.scopeDocs.clock()}, nil
	})
	if err != nil {
		return ScopeDocument{}, err
	}
	entry := res.(cachedScopeDoc)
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
