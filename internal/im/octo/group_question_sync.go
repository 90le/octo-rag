package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/utils"
)

const (
	groupQuestionSyncInterval = 12 * time.Second
	maxReconnectDMPeers       = 20
	reconnectDMSyncBudget     = 15 * time.Second
)

type syncedGroupMessage struct {
	ID        json.RawMessage `json:"message_id"`
	Sequence  uint32          `json:"message_seq"`
	Sender    string          `json:"from_uid"`
	Channel   string          `json:"channel_id"`
	Kind      byte            `json:"channel_type"`
	Timestamp uint32          `json:"timestamp"`
	Setting   byte            `json:"setting"`
	Deleted   json.RawMessage `json:"is_deleted"`
	Payload   json.RawMessage `json:"payload"`
}

type groupQuestionScope struct {
	octointegration.Scope
	grantedAt time.Time
}

// This is a second delivery path for fresh messages missed by the realtime
// receiver. Each process starts at the recent head and skips pre-start history.
// On WS reconnect, it wakes immediately and also catches up eligible DM peers.
// The normal inbox owns deduplication across realtime delivery and recovery.
func (a *Adapter) runGroupQuestionSync(
	ctx context.Context, account string, route func(context.Context, *im.IncomingMessage) error,
) {
	started := time.Now()
	var cursors map[string]uint32
	var dmCursors map[string]uint32
	reconnectCh := a.reconnectSyncChan()
	ticker := time.NewTicker(groupQuestionSyncInterval)
	defer ticker.Stop()
	for {
		isReconnect := false
		select {
		case <-ctx.Done():
			return
		case <-reconnectCh:
			isReconnect = true
		case <-ticker.C:
		}
		if a.RuntimeStatus().State != "online" {
			continue
		}
		scopes, err := a.groupQuestionSyncScopes(ctx, account)
		if err != nil {
			logger.Debugf(ctx, "[IM] Octo group recovery scope list unavailable")
		} else {
			cursors = a.pollGroupQuestionScopesWithAccept(ctx, scopes, cursors, started, route, a.acceptSyncedAsync(ctx))
		}
		if isReconnect {
			dmCursors = a.pollReconnectDMPeers(ctx, dmCursors, started, route)
		}
	}
}

func (a *Adapter) acceptSyncedAsync(execCtx context.Context) func(context.Context, *im.IncomingMessage, func(context.Context, *im.IncomingMessage) error) error {
	return func(ctx context.Context, msg *im.IncomingMessage, route func(context.Context, *im.IncomingMessage) error) error {
		return a.acceptDurableAsync(ctx, execCtx, msg, route)
	}
}

func (a *Adapter) eligibleDMPeers(ctx context.Context) []string {
	if a == nil || a.db == nil || a.channelID == "" || a.tenantID == 0 {
		return nil
	}
	var channel im.IMChannel
	if err := a.db.WithContext(ctx).Select("credentials", "knowledge_base_id", "enabled").
		Where("id = ? AND tenant_id = ? AND deleted_at IS NULL", a.channelID, a.tenantID).
		First(&channel).Error; err != nil || !channel.Enabled {
		return nil
	}
	cfg, err := im.ParseCredentials(channel.Credentials)
	if err != nil {
		return nil
	}
	policy, err := im.ReadOctoPrivatePolicy(&channel, cfg)
	if err != nil || policy.Mode == "disabled" {
		return nil
	}
	decryptUID := func(raw string) (string, bool) {
		uid := raw
		if strings.HasPrefix(uid, utils.EncPrefix) {
			decrypted, decErr := utils.DecryptStoredSecret(uid)
			if decErr != nil || decrypted == "" {
				return "", false
			}
			uid = decrypted
		}
		if uid == "" || uid == a.uid {
			return "", false
		}
		return uid, true
	}
	blocked := make(map[string]struct{}, len(policy.BlockedUIDs))
	for _, raw := range policy.BlockedUIDs {
		if uid, ok := decryptUID(raw); ok {
			blocked[uid] = struct{}{}
		}
	}
	seen := make(map[string]struct{})
	out := make([]string, 0, min(maxReconnectDMPeers, 8))
	add := func(raw string) {
		if len(out) >= maxReconnectDMPeers {
			return
		}
		uid, ok := decryptUID(raw)
		if !ok {
			return
		}
		if _, isBlocked := blocked[uid]; isBlocked {
			return
		}
		if _, dup := seen[uid]; dup {
			return
		}
		seen[uid] = struct{}{}
		out = append(out, uid)
	}
	switch policy.Mode {
	case "creator_only":
		add(a.verifiedOwner)
	case "allowlist":
		for _, uid := range policy.AllowedUIDs {
			add(uid)
		}
	case "creator_and_friends":
		add(a.verifiedOwner)
		for _, uid := range policy.AllowedUIDs {
			add(uid)
		}
		for _, uid := range a.snapshotRecentDMPeers() {
			add(uid)
		}
	default:
		return nil
	}
	return out
}

func (a *Adapter) pollReconnectDMPeers(
	ctx context.Context,
	previous map[string]uint32,
	started time.Time,
	route func(context.Context, *im.IncomingMessage) error,
) map[string]uint32 {
	peers := a.eligibleDMPeers(ctx)
	if len(peers) == 0 {
		return previous
	}
	budgetCtx, cancel := context.WithTimeout(ctx, reconnectDMSyncBudget)
	defer cancel()
	next := make(map[string]uint32, len(peers))
	for k, v := range previous {
		next[k] = v
	}
	acceptFn := a.acceptSyncedAsync(ctx)
	for _, peer := range peers {
		if budgetCtx.Err() != nil {
			break
		}
		seq, err := a.syncDMQuestionsWithAccept(budgetCtx, peer, previous[peer], started, route, acceptFn)
		next[peer] = seq
		if err != nil {
			logger.Debugf(ctx, "[IM] Octo reconnect DM recovery incomplete (channel=%s)", a.channelID)
		}
	}
	return next
}

func (a *Adapter) syncDMQuestions(
	ctx context.Context, peerUID string, cursor uint32, cutoff time.Time,
	route func(context.Context, *im.IncomingMessage) error,
) (uint32, error) {
	return a.syncDMQuestionsWithAccept(ctx, peerUID, cursor, cutoff, route, a.accept)
}

func (a *Adapter) syncDMQuestionsWithAccept(
	ctx context.Context, peerUID string, cursor uint32, cutoff time.Time,
	route func(context.Context, *im.IncomingMessage) error,
	acceptFn func(context.Context, *im.IncomingMessage, func(context.Context, *im.IncomingMessage) error) error,
) (uint32, error) {
	if peerUID == "" || peerUID == a.uid || cursor == math.MaxUint32 {
		return cursor, nil
	}
	var page struct {
		Messages []syncedGroupMessage `json:"messages"`
	}
	start := uint32(0)
	if cursor > 0 {
		start = cursor + 1
	}
	request := map[string]any{
		"channel_id": peerUID, "channel_type": 1, "start_message_seq": start,
		"end_message_seq": 0, "limit": 25, "pull_mode": 1,
	}
	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := a.api.request(pollCtx, http.MethodPost, "/v1/bot/messages/sync", request, &page)
	cancel()
	if err != nil {
		return cursor, err
	}
	slices.SortFunc(page.Messages, func(x, y syncedGroupMessage) int {
		switch {
		case x.Sequence < y.Sequence:
			return -1
		case x.Sequence > y.Sequence:
			return 1
		default:
			return 0
		}
	})
	for _, entry := range page.Messages {
		if entry.Sequence <= cursor {
			continue
		}
		// Only recover incoming human/peer messages sent to this Bot on the DM lane.
		if entry.Sender == peerUID && entry.Sender != a.uid && (entry.Kind == 0 || entry.Kind == 1) &&
			(entry.Channel == "" || entry.Channel == peerUID || entry.Channel == a.uid) {
			entry.Channel = peerUID
			entry.Kind = 1
			if err := a.acceptSyncedMessageWithAccept(ctx, entry, cutoff, "octo_dm_sync_recovered", route, acceptFn); err != nil {
				return cursor, err
			}
		}
		cursor = entry.Sequence
	}
	return cursor, nil
}

// Derive the cutoff from durable grants each tick. A grant can be made
// between two polls, or revoked and re-enabled without a poll in between.
func (a *Adapter) pollGroupQuestionScopes(ctx context.Context, scopes []groupQuestionScope,
	previous map[string]uint32, started time.Time, route func(context.Context, *im.IncomingMessage) error,
) map[string]uint32 {
	return a.pollGroupQuestionScopesWithAccept(ctx, scopes, previous, started, route, a.accept)
}

func (a *Adapter) pollGroupQuestionScopesWithAccept(ctx context.Context, scopes []groupQuestionScope,
	previous map[string]uint32, started time.Time, route func(context.Context, *im.IncomingMessage) error,
	acceptFn func(context.Context, *im.IncomingMessage, func(context.Context, *im.IncomingMessage) error) error,
) map[string]uint32 {
	next := make(map[string]uint32, len(scopes))
	for _, scope := range scopes {
		cutoff := started
		if scope.UpdatedAt.After(cutoff) {
			cutoff = scope.UpdatedAt
		}
		if scope.grantedAt.After(cutoff) {
			cutoff = scope.grantedAt
		}
		seq, err := a.syncGroupQuestionsWithAccept(ctx, scope.Scope, previous[scope.ID], cutoff, route, acceptFn)
		next[scope.ID] = seq
		if err != nil {
			logger.Debugf(ctx, "[IM] Octo group recovery poll incomplete for scope %s", scope.ID)
		}
	}
	return next
}

// Poll eligibility only. Recovered messages still pass native live admission.
func (a *Adapter) groupQuestionSyncScopes(ctx context.Context, account string) ([]groupQuestionScope, error) {
	store := octointegration.NewStore(a.db)
	publicSince, err := store.FirstPublicIMGrant(ctx, a.tenantID)
	if err != nil {
		return nil, err
	}
	var scopes []octointegration.Scope
	err = a.db.WithContext(ctx).Where(
		"tenant_id = ? AND account_id = ? AND member_questions_enabled AND sync_status = ? "+
			"AND name_source = ? AND verified_at IS NOT NULL", a.tenantID, account, "verified", "octo",
	).Order("id").Find(&scopes).Error
	if err != nil {
		return nil, err
	}
	eligible := make([]groupQuestionScope, 0, len(scopes))
	for i := range scopes {
		first, err := store.FirstScopeQueryGrant(ctx, &scopes[i], publicSince)
		if err != nil || first.IsZero() {
			continue
		}
		eligible = append(eligible, groupQuestionScope{Scope: scopes[i], grantedAt: first})
	}
	return eligible, nil
}

func (a *Adapter) syncGroupQuestions(
	ctx context.Context, scope octointegration.Scope, cursor uint32, cutoff time.Time,
	route func(context.Context, *im.IncomingMessage) error,
) (uint32, error) {
	return a.syncGroupQuestionsWithAccept(ctx, scope, cursor, cutoff, route, a.accept)
}

func (a *Adapter) syncGroupQuestionsWithAccept(
	ctx context.Context, scope octointegration.Scope, cursor uint32, cutoff time.Time,
	route func(context.Context, *im.IncomingMessage) error,
	acceptFn func(context.Context, *im.IncomingMessage, func(context.Context, *im.IncomingMessage) error) error,
) (uint32, error) {
	target, kind := scope.GroupID, byte(2)
	if scope.SubareaID != "" {
		target, kind = target+"____"+scope.SubareaID, 5
	}
	if _, err := wire.ParseScope(target, kind); err != nil || cursor == math.MaxUint32 {
		return cursor, err
	}
	var page struct {
		Messages []syncedGroupMessage `json:"messages"`
	}
	start := uint32(0) // Octo returns the latest page for a zero start.
	if cursor > 0 {
		start = cursor + 1
	}
	request := map[string]any{
		"channel_id": target, "channel_type": kind, "start_message_seq": start,
		"end_message_seq": 0, "limit": 25, "pull_mode": 1,
	}
	pollCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	err := a.api.request(pollCtx, http.MethodPost, "/v1/bot/messages/sync", request, &page)
	cancel()
	if err != nil {
		return cursor, err
	}
	slices.SortFunc(page.Messages, func(a, b syncedGroupMessage) int {
		switch {
		case a.Sequence < b.Sequence:
			return -1
		case a.Sequence > b.Sequence:
			return 1
		default:
			return 0
		}
	})
	for _, entry := range page.Messages {
		if entry.Sequence <= cursor || entry.Channel != target || entry.Kind != kind {
			continue
		}
		if err := a.acceptSyncedMessageWithAccept(ctx, entry, cutoff, "octo_group_sync_recovered", route, acceptFn); err != nil {
			return cursor, err
		}
		cursor = entry.Sequence
	}
	return cursor, nil
}

func (a *Adapter) acceptSyncedMessageWithAccept(
	ctx context.Context, entry syncedGroupMessage, cutoff time.Time, markerKey string,
	route func(context.Context, *im.IncomingMessage) error,
	acceptFn func(context.Context, *im.IncomingMessage, func(context.Context, *im.IncomingMessage) error) error,
) error {
	id := wire.ReadID(entry.ID)
	if id == "" || flag(entry.Deleted) || int64(entry.Timestamp) <= cutoff.Unix() ||
		entry.Sender == a.uid || entry.Setting&2 != 0 || len(entry.Payload) == 0 {
		return nil
	}
	payload := entry.Payload
	if payload[0] == '"' {
		var encoded string
		if json.Unmarshal(payload, &encoded) != nil {
			return nil
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return nil
		}
		payload = decoded
	}
	msg, err := a.Normalize(&wire.Message{
		ID: id, Sender: entry.Sender, Channel: entry.Channel, ChannelType: entry.Kind,
		Payload: payload, Sequence: entry.Sequence, Timestamp: entry.Timestamp,
	})
	if err != nil || msg == nil || a.ignoresGroupMessage(msg) {
		return nil
	}
	var retained int64
	if err := a.inboxQuery(ctx, msg.MessageID).Count(&retained).Error; err != nil || retained != 0 {
		return err
	}
	if markerKey != "" {
		msg.Extra[markerKey] = "true"
	}
	return acceptFn(ctx, msg, route)
}
