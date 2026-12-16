package octointegration

import (
	"bytes"
	"context"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/gin-gonic/gin"
)

// RelayBotDirectory returns only eligible user bots in a verified parent group.
type RelayBotDirectory func(ctx context.Context, token, expectedUID, groupID string) (map[string]string, error)

// WithRelayBots installs the read-only member directory.
func (h *Handler) WithRelayBots(list RelayBotDirectory) *Handler {
	h.relayBots = list
	return h
}

func (h *Handler) checkProbeConnection(ctx context.Context, conn *Connection) error {
	var current Connection
	err := h.store.db.WithContext(ctx).Where("tenant_id = ? AND account_id = ?", conn.TenantID, conn.AccountID).Take(&current).Error
	if err != nil {
		return err
	}
	if current.Token != conn.Token || !current.UpdatedAt.Equal(conn.UpdatedAt) || !bytes.Equal(current.VerifiedIdentity, conn.VerifiedIdentity) {
		return errStalePreview
	}
	return nil
}

// RelayBots lists eligible bots without disclosing other group members.
func (h *Handler) RelayBots(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	account, group := c.Query("account_id"), c.Query("group_id")
	if !validID(account) || !relayEndpointID(group) {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	conn, token, err := h.store.connection(ctx, tenant(c), account)
	if err != nil {
		respond(c, 0, nil, err)
		return
	}
	identity := conn.trustedIdentity()
	if identity == nil || conn.UpdatedAt.IsZero() {
		respond(c, 0, nil, ErrIdentityUnverified)
		return
	}
	if h.relayBots == nil {
		respond(c, 0, nil, ErrPlatform)
		return
	}
	bots, err := h.relayBots(ctx, token, identity.BotUID, group)
	if err != nil {
		respond(c, 0, nil, ErrPlatform)
		return
	}
	rows := make([]gin.H, 0, len(bots))
	for _, uid := range slices.Sorted(maps.Keys(bots)) {
		if uid != identity.BotUID && relayEndpointID(uid) {
			rows = append(rows, gin.H{"bot_uid": uid, "name": bots[uid]})
		}
	}
	respond(c, http.StatusOK, rows, h.checkProbeConnection(ctx, conn))
}

// RelayProbe is restricted to inspecting membership. It cannot authorize a turn.
// Its arguments come exclusively from tenant records, never from the HTTP body.
type RelayProbe func(ctx context.Context, token, expectedUID, groupID, targetUID string) (members, bots int, digest string, err error)

// RelayAudience is produced by a trusted directory, never an HTTP parameter.
// GroupDigest is set only after verifying every member against a trusted
// admission and visibility policy. It must bind that policy, privileged roles,
// group and bot identities, but not transient approved ordinary membership.
type RelayAudience struct {
	Digest      string
	GroupDigest string
}

// RelayAudienceProbe obtains the verified audience for one target without sending messages.
type RelayAudienceProbe func(ctx context.Context, token, expectedUID, groupID, targetUID string) (members, bots int, audience RelayAudience, err error)

// WithRelayAudienceProbe installs the membership check for product activation.
func (h *Handler) WithRelayAudienceProbe(probe RelayAudienceProbe) *Handler {
	h.relayAudienceProbe = probe
	return h
}

// WithRelayProbe installs the read-only membership check.
func (h *Handler) WithRelayProbe(probe RelayProbe) *Handler {
	h.relayProbe = probe
	return h
}

// PreflightRelayTarget is an explicit read-only platform check. Never register,
// create a thread, start a listener or use the target's own credentials.
func (h *Handler) PreflightRelayTarget(c *gin.Context) {
	var req struct {
		Revision int64 `json:"revision"`
	}
	if !relayBody(c, &req) {
		return
	}
	id, workspace := c.Param("target_id"), tenant(c)
	if workspace == 0 || !validID(id) || req.Revision <= 0 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	ctx, cancel := context.WithTimeout(c.Request.Context(), 20*time.Second)
	defer cancel()
	result, err := h.probeTarget(ctx, workspace, id, req.Revision, "")
	c.Header("Cache-Control", "no-store")
	respond(c, http.StatusOK, result, err)
}

func (h *Handler) probeTarget(ctx context.Context, workspace uint64, id string, revision int64, confirmation string) (gin.H, error) {
	store := h.store.Relay(nil)
	target, err := store.Target(ctx, workspace, id)
	if err != nil {
		return nil, err
	}
	view, err := store.editableRule(ctx, workspace, id)
	if err != nil {
		return nil, err
	}
	if view.Revision != revision || (confirmation != "" && target.Enabled && !view.Pending) {
		return nil, errStalePreview
	}
	if view.Rule == nil {
		return nil, ErrInvalid
	}
	db := store.db.WithContext(ctx)
	if err := validateRelayScopes(db, target, view.Rule.ScopeIDs); err != nil {
		return nil, err
	}
	if h.relayProbe == nil && h.relayAudienceProbe == nil {
		return nil, ErrPlatform
	}
	conn, token, err := h.store.connection(ctx, workspace, target.AccountID)
	if err != nil {
		return nil, err
	}
	identity := conn.trustedIdentity()
	if identity == nil || identity.BotUID == target.BotUID || conn.UpdatedAt.IsZero() {
		return nil, ErrIdentityUnverified
	}
	var members, bots int
	var audience RelayAudience
	if h.relayAudienceProbe != nil {
		members, bots, audience, err = h.relayAudienceProbe(ctx, token, identity.BotUID, target.GroupID, target.BotUID)
	} else {
		members, bots, audience.Digest, err = h.relayProbe(ctx, token, identity.BotUID, target.GroupID, target.BotUID)
	}
	if err != nil || bots < 2 || members < bots || audience.Digest == "" {
		return nil, ErrPlatform
	}
	result := gin.H{
		"revision": revision, "membership": "verified", "member_count": members, "bot_count": bots,
		"delegation": "not_checked", "delivery": "not_checked", "enabled": target.Enabled,
	}
	return h.finishRelayProbe(ctx, target, conn, audience, revision, confirmation, result)
}
