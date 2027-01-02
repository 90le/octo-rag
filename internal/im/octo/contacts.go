package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
)

const (
	profileCacheTTL         = 5 * time.Minute
	profileCacheNegativeTTL = 2 * time.Minute
	profileCacheMaxEntries  = 512
)

type octoUserProfile struct {
	UID  string `json:"uid"`
	Name string `json:"name"`
}

func (a *Adapter) profileClock() time.Time {
	if a != nil && a.profileNow != nil {
		return a.profileNow()
	}
	return time.Now()
}

func (a *Adapter) getCachedProfileEntry(uid string) (string, bool, bool) {
	if a == nil || uid == "" {
		return "", false, false
	}
	now := a.profileClock()
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	entry, ok := a.profileCache[uid]
	if !ok {
		return "", false, false
	}
	if !now.Before(entry.expiresAt) {
		delete(a.profileCache, uid)
		return "", false, false
	}
	entry.lastUsed = now
	a.profileCache[uid] = entry
	return entry.name, entry.missing, true
}

func (a *Adapter) getCachedProfile(uid string) (string, bool) {
	name, _, ok := a.getCachedProfileEntry(uid)
	return name, ok
}

func (a *Adapter) setCachedProfile(uid, name string) {
	a.setCachedProfileEntry(uid, safeDisplayName(name), false, profileCacheTTL)
}

func (a *Adapter) setCachedProfileMissing(uid string, ttl time.Duration) {
	if ttl <= 0 {
		ttl = profileCacheNegativeTTL
	}
	a.setCachedProfileEntry(uid, "", true, ttl)
}

func (a *Adapter) setCachedProfileEntry(uid, name string, missing bool, ttl time.Duration) {
	if a == nil || uid == "" {
		return
	}
	if ttl <= 0 {
		ttl = profileCacheTTL
	}
	now := a.profileClock()
	a.profileMu.Lock()
	defer a.profileMu.Unlock()
	if a.profileCache == nil {
		a.profileCache = make(map[string]cachedOctoProfile)
	}
	if _, exists := a.profileCache[uid]; !exists && len(a.profileCache) >= profileCacheMaxEntries {
		for k, v := range a.profileCache {
			if !now.Before(v.expiresAt) {
				delete(a.profileCache, k)
			}
		}
		if len(a.profileCache) >= profileCacheMaxEntries {
			var oldestKey string
			var oldestUsed time.Time
			for k, v := range a.profileCache {
				if oldestKey == "" || v.lastUsed.Before(oldestUsed) {
					oldestKey, oldestUsed = k, v.lastUsed
				}
			}
			if oldestKey != "" {
				delete(a.profileCache, oldestKey)
			}
		}
	}
	a.profileCache[uid] = cachedOctoProfile{
		name:      name,
		missing:   missing,
		expiresAt: now.Add(ttl),
		lastUsed:  now,
	}
}

func decodeBatchUserProfiles(raw json.RawMessage) ([]octoUserProfile, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, false
	}
	if trimmed[0] == '[' {
		var users []octoUserProfile
		if json.Unmarshal(trimmed, &users) == nil {
			return users, true
		}
		return nil, false
	}
	var wrapper struct {
		Users []octoUserProfile `json:"users"`
		List  []octoUserProfile `json:"list"`
		Items []octoUserProfile `json:"items"`
	}
	if json.Unmarshal(trimmed, &wrapper) != nil {
		return nil, false
	}
	switch {
	case wrapper.Users != nil:
		return wrapper.Users, true
	case wrapper.List != nil:
		return wrapper.List, true
	case wrapper.Items != nil:
		return wrapper.Items, true
	}
	return nil, false
}

// resolveOctoUsers resolves a set of UIDs using the 5m bounded LRU/TTL
// profileCache and POST /v1/bot/users/batch, falling back cleanly to
// GET /v1/bot/user/info?uid=... when a server does not implement batch lookup.
func (a *Adapter) resolveOctoUsers(ctx context.Context, uids []string) map[string]string {
	resolved := make(map[string]string, len(uids))
	if a == nil || a.api == nil || len(uids) == 0 {
		return resolved
	}
	missing := make([]string, 0, len(uids))
	seenMissing := make(map[string]bool, len(uids))
	for _, uid := range uids {
		if uid == "" {
			continue
		}
		if name, isMissing, ok := a.getCachedProfileEntry(uid); ok {
			if !isMissing {
				resolved[uid] = name
			}
			continue
		}
		if !seenMissing[uid] {
			seenMissing[uid] = true
			missing = append(missing, uid)
		}
	}
	if len(missing) == 0 {
		return resolved
	}
	var raw json.RawMessage
	if err := a.api.post(ctx, "/v1/bot/users/batch", map[string]any{"uids": missing}, &raw); err == nil {
		if users, ok := decodeBatchUserProfiles(raw); ok {
			for _, u := range users {
				if u.UID == "" || !seenMissing[u.UID] {
					continue
				}
				name := safeDisplayName(u.Name)
				a.setCachedProfile(u.UID, name)
				resolved[u.UID] = name
			}
			return resolved
		}
	}
	if ctx.Err() != nil {
		return resolved
	}
	if len(missing) == 1 {
		uid := missing[0]
		var user octoUserProfile
		if a.api.request(ctx, http.MethodGet, "/v1/bot/user/info?uid="+url.QueryEscape(uid), nil, &user) == nil && user.UID == uid {
			name := safeDisplayName(user.Name)
			a.setCachedProfile(uid, name)
			resolved[uid] = name
		}
		return resolved
	}
	type singleResult struct {
		uid   string
		name  string
		found bool
	}
	results := make([]singleResult, len(missing))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
fallbackLoop:
	for i, uid := range missing {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break fallbackLoop
		}
		wg.Add(1)
		go func(idx int, targetUID string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			var user octoUserProfile
			if a.api.request(ctx, http.MethodGet, "/v1/bot/user/info?uid="+url.QueryEscape(targetUID), nil, &user) == nil && user.UID == targetUID {
				name := safeDisplayName(user.Name)
				a.setCachedProfile(targetUID, name)
				results[idx] = singleResult{uid: targetUID, name: name, found: true}
			}
		}(i, uid)
	}
	wg.Wait()
	for _, r := range results {
		if r.found {
			resolved[r.uid] = r.name
		}
	}
	return resolved
}

func (a *Adapter) loadScopeContacts(ctx context.Context, scope *im.ExecutionScope) []octobusiness.Contact {
	if a == nil || a.db == nil || scope == nil || len(scope.KnowledgeBaseIDs) == 0 {
		return nil
	}
	var contacts []octobusiness.Contact
	if a.db.WithContext(ctx).Select("uid,name").
		Where("tenant_id = ? AND knowledge_base_id IN ?", a.tenantID, scope.KnowledgeBaseIDs).
		Limit(100).Find(&contacts).Error != nil {
		return nil
	}
	return contacts
}

// Contact entities are clickable native identities, not outbound notifications.
// Only the original questioner remains in mention.uids. Contacts must both
// belong to a currently authorized KB and resolve through Octo's user API.
func (a *Adapter) contactEntities(ctx context.Context, in *im.IncomingMessage, text string, payload map[string]any) {
	a.contactEntitiesWithPreloaded(ctx, in, text, payload, nil, nil, false)
}

func (a *Adapter) contactEntitiesWithPreloaded(
	ctx context.Context,
	in *im.IncomingMessage,
	text string,
	payload map[string]any,
	verifiedScope *im.ExecutionScope,
	preloaded []octobusiness.Contact,
	hasPreloaded bool,
) {
	if a.db == nil {
		return
	}
	var contacts []octobusiness.Contact
	if hasPreloaded {
		contacts = preloaded
	} else {
		scope := verifiedScope
		if scope == nil {
			var err error
			scope, err = a.AuthorizeExecution(ctx, nil, in)
			if err != nil {
				return
			}
		}
		if scope == nil || len(scope.KnowledgeBaseIDs) == 0 {
			return
		}
		contacts = a.loadScopeContacts(ctx, scope)
	}
	if len(contacts) == 0 {
		return
	}
	type contactCandidate struct {
		uid   string
		label string
		at    int
	}
	candidates := make([]contactCandidate, 0, min(len(contacts), 8))
	candidateUIDs := make([]string, 0, min(len(contacts), 8))
	seenCandidate := make(map[string]bool, min(len(contacts), 8))
	for _, c := range contacts {
		if c.UID == "" || c.Name == "" || len(c.Name) > 128 || strings.ContainsAny(c.Name, "\r\n\t") || seenCandidate[c.UID] {
			continue
		}
		label := "@" + c.Name
		at := strings.Index(text, label)
		if at < 0 {
			continue
		}
		seenCandidate[c.UID] = true
		candidates = append(candidates, contactCandidate{uid: c.UID, label: label, at: at})
		candidateUIDs = append(candidateUIDs, c.UID)
	}
	if len(candidates) == 0 {
		return
	}
	resolved := a.resolveOctoUsers(ctx, candidateUIDs)
	if len(resolved) == 0 {
		return
	}
	mention, ok := payload["mention"].(map[string]any)
	if !ok {
		mention = map[string]any{"uids": []string{}, "entities": []wire.Entity{}}
	}
	entities, _ := mention["entities"].([]wire.Entity)
	seen := map[string]bool{}
	for _, cand := range candidates {
		if _, found := resolved[cand.uid]; !found || seen[cand.uid] {
			continue
		}
		seen[cand.uid] = true
		candidate := wire.Entity{
			UID:    cand.uid,
			Offset: len(utf16.Encode([]rune(text[:cand.at]))),
			Length: len(utf16.Encode([]rune(cand.label))),
		}
		nextEntities := append(append([]wire.Entity(nil), entities...), candidate)
		mention["entities"] = nextEntities
		payload["mention"] = mention
		// Never allow optional contact entities to push a segment over Octo's safe payload cap.
		if encodedPayloadBytes(payload) > octoHardMaxPayloadBytes {
			if len(entities) > 0 {
				mention["entities"] = entities
				payload["mention"] = mention
			} else if !ok {
				delete(payload, "mention")
			} else {
				mention["entities"] = entities
			}
			break
		}
		entities = nextEntities
		if len(seen) >= 5 {
			break
		}
	}
	if len(entities) > 0 {
		mention["entities"] = entities
		payload["mention"] = mention
	}
}
