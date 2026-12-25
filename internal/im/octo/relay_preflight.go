package octo

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
)

// RelayPreflight describes a group snapshot, not permission to disclose data.
// The digest lets callers detect audience changes without storing a roster.
type RelayPreflight struct {
	MemberCount    int
	BotCount       int
	AudienceDigest string
}

// ProbeRelay is a read-only probe for an already verified connection. The
// caller must bind expectedUID to this exact credential revision. GET user/info
// can look up any UID, and registering again would disrupt the active receiver.
func ProbeRelay(ctx context.Context, token, expectedUID, groupID, targetUID string) (int, int, string, error) {
	a, err := NewAdapter(token, expectedUID)
	if err != nil {
		return 0, 0, "", im.ErrScopeDenied
	}
	p, err := a.PreflightRelay(ctx, expectedUID, groupID, targetUID)
	return p.MemberCount, p.BotCount, p.AudienceDigest, err
}

// ProbeRelayAudience deliberately returns only a strict roster proof. The
// native membership endpoint does not attest to an organizational boundary.
func ProbeRelayAudience(ctx context.Context, token, expectedUID, groupID, targetUID string) (int, int, oi.RelayAudience, error) {
	members, bots, digest, err := ProbeRelay(ctx, token, expectedUID, groupID, targetUID)
	return members, bots, oi.RelayAudience{Digest: digest}, err
}

type relayAudienceMember struct {
	UID      string `json:"uid"`
	Name     string `json:"name,omitempty"`
	OwnerUID string `json:"owner_uid"`
	Robot    *int   `json:"robot"`
	Role     *int   `json:"role"`
}

type relayRoster struct {
	snapshot RelayPreflight
	bots     map[string]string
}

// ListRelayBots lists other active User Bots only. Names are display labels,
// not routing keys. The caller binds expectedUID as for ProbeRelay.
func ListRelayBots(ctx context.Context, token, expectedUID, groupID string) (map[string]string, error) {
	a, err := NewAdapter(token, expectedUID)
	if err != nil {
		return nil, im.ErrScopeDenied
	}
	roster, err := a.relayRoster(ctx, expectedUID, groupID)
	return roster.bots, err
}

// PreflightRelay checks the parent group and both User Bot memberships.
// No register, thread creation, OBO or send operation is performed.
func (a *Adapter) PreflightRelay(ctx context.Context, expectedUID, groupID, targetUID string) (RelayPreflight, error) {
	if !relayBot.MatchString(targetUID) || expectedUID == targetUID {
		return RelayPreflight{}, im.ErrScopeDenied
	}
	roster, err := a.relayRoster(ctx, expectedUID, groupID)
	if err != nil {
		return RelayPreflight{}, err
	}
	if _, ok := roster.bots[targetUID]; !ok {
		return RelayPreflight{}, im.ErrScopeDenied
	}
	return roster.snapshot, nil
}

func (a *Adapter) relayRoster(ctx context.Context, expectedUID, groupID string) (relayRoster, error) {
	var empty relayRoster
	if a == nil || a.api == nil || expectedUID != a.uid || !relayBot.MatchString(expectedUID) || !relayGroup.MatchString(groupID) {
		return empty, im.ErrScopeDenied
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	path := "/v1/bot/groups/" + groupID
	var group struct {
		ID     string `json:"group_no"`
		Status int    `json:"status"`
	}
	// Group metadata is cached for the short turn TTL (15s) even when a caller
	// requests fresh membership verification; any error or fresh members failure
	// evicts the group entry immediately.
	if err := a.api.request(withoutForceFresh(ctx), http.MethodGet, path, nil, &group); err != nil {
		return empty, err
	}
	if group.ID != groupID || group.Status != 1 {
		return empty, im.ErrScopeDenied
	}
	var members []relayAudienceMember
	if err := a.api.request(ctx, http.MethodGet, path+"/members", nil, &members); err != nil {
		if cache, _ := turnAuthCacheFromContext(ctx); cache != nil {
			cache.evictGroup(a.api.cacheIdentity(), groupID)
		}
		return empty, err
	}
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	slices.SortFunc(members, func(a, b relayAudienceMember) int { return strings.Compare(a.UID, b.UID) })
	bots := make(map[string]string)
	var botCount int
	for i, m := range members {
		if !validCardIdentifier(m.UID, 128) || (i > 0 && members[i-1].UID == m.UID) ||
			m.Robot == nil || (*m.Robot != 0 && *m.Robot != 1) || m.Role == nil {
			return empty, im.ErrScopeDenied
		}
		members[i].Name = "" // Renames do not change the audience digest.
		if *m.Robot == 1 {
			botCount++
			// The native roster joins owner_uid only for active robots.
			if relayBot.MatchString(m.UID) && validCardIdentifier(m.OwnerUID, 128) {
				bots[m.UID] = safeDisplayName(m.Name)
			}
		}
	}
	if _, ok := bots[expectedUID]; !ok {
		return empty, im.ErrScopeDenied
	}
	delete(bots, expectedUID)
	h := sha256.New()
	if err := json.NewEncoder(h).Encode(members); err != nil {
		return empty, im.ErrScopeDenied
	}
	snapshot := RelayPreflight{MemberCount: len(members), BotCount: botCount, AudienceDigest: hex.EncodeToString(h.Sum(nil))}
	return relayRoster{snapshot: snapshot, bots: bots}, nil
}
