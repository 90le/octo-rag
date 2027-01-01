package octo

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/utils"
	"github.com/redis/go-redis/v9"
)

const (
	groupQuestionSyncInterval = 12 * time.Second
	maxReconnectDMPeers       = 20
	reconnectDMSyncBudget     = 15 * time.Second
	syncCursorRedisTTL        = 24 * time.Hour
	syncRedisOpTimeout        = 2 * time.Second
	redisKeyOctoGroupCursors  = "im:octo:sync:group:"
	redisKeyOctoDMCursors     = "im:octo:sync:dm:"
	redisKeyOctoRecentDMs     = "im:octo:sync:dm_peers:"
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

func (a *Adapter) loadSyncCursorsFromRedis(ctx context.Context, keyPrefix string) map[string]uint32 {
	rdb := a.redisClient()
	if rdb == nil || a.channelID == "" {
		return nil
	}
	opCtx, cancel := context.WithTimeout(ctx, syncRedisOpTimeout)
	defer cancel()
	raw, err := rdb.HGetAll(opCtx, keyPrefix+a.channelID).Result()
	if err != nil || len(raw) == 0 {
		return nil
	}
	out := make(map[string]uint32, len(raw))
	for field, val := range raw {
		parsed, parseErr := strconv.ParseUint(strings.TrimSpace(val), 10, 32)
		if parseErr == nil && parsed > 0 {
			out[field] = uint32(parsed)
		}
	}
	return out
}

func (a *Adapter) persistSyncCursorToRedis(ctx context.Context, keyPrefix, field string, seq uint32) {
	rdb := a.redisClient()
	if rdb == nil || a.channelID == "" || field == "" || seq == 0 {
		return
	}
	opCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), syncRedisOpTimeout)
	defer cancel()
	key := keyPrefix + a.channelID
	pipe := rdb.Pipeline()
	pipe.HSet(opCtx, key, field, strconv.FormatUint(uint64(seq), 10))
	pipe.Expire(opCtx, key, syncCursorRedisTTL)
	_, _ = pipe.Exec(opCtx)
}

func (a *Adapter) persistRecentDMPeer(uid string, at time.Time) {
	rdb := a.redisClient()
	if rdb == nil || a.channelID == "" || uid == "" || uid == a.uid {
		return
	}
	opCtx, cancel := context.WithTimeout(context.Background(), syncRedisOpTimeout)
	defer cancel()
	key := redisKeyOctoRecentDMs + a.channelID
	pipe := rdb.Pipeline()
	pipe.ZAdd(opCtx, key, redis.Z{Score: float64(at.Unix()), Member: uid})
	pipe.ZRemRangeByRank(opCtx, key, 0, -int64(recentDMPeerMaxEntries)-1)
	pipe.Expire(opCtx, key, syncCursorRedisTTL)
	_, _ = pipe.Exec(opCtx)
}

func (a *Adapter) loadRecentDMPeersFromRedis(ctx context.Context) int {
	rdb := a.redisClient()
	if rdb == nil || a.channelID == "" {
		return 0
	}
	opCtx, cancel := context.WithTimeout(ctx, syncRedisOpTimeout)
	defer cancel()
	entries, err := rdb.ZRevRangeWithScores(opCtx, redisKeyOctoRecentDMs+a.channelID, 0, recentDMPeerMaxEntries-1).Result()
	if err != nil || len(entries) == 0 {
		return 0
	}
	a.recentDMMu.Lock()
	defer a.recentDMMu.Unlock()
	if a.recentDMPeers == nil {
		a.recentDMPeers = make(map[string]time.Time, len(entries))
	}
	loaded := 0
	for _, entry := range entries {
		uid, ok := entry.Member.(string)
		if !ok || uid == "" || uid == a.uid {
			continue
		}
		ts := time.Unix(int64(entry.Score), 0)
		if existing, exists := a.recentDMPeers[uid]; !exists || ts.After(existing) {
			a.recentDMPeers[uid] = ts
		}
		loaded++
	}
	return loaded
}

func (a *Adapter) recordRealtimeDMCursor(peerUID string, seq uint32) {
	if a == nil || peerUID == "" || peerUID == a.uid || seq == 0 {
		return
	}
	a.persistSyncCursorToRedis(context.Background(), redisKeyOctoDMCursors, peerUID, seq)
}

// This is a second delivery path for fresh messages missed by the realtime
// receiver. When Redis is available, cursors and recent DM peers are persisted
// across cold starts and leader failovers so messages arriving during the
// 10-15s handoff window are caught up seamlessly; when Redis is unavailable,
// each process falls back cleanly to in-memory cursors starting at the head.
// On WS reconnect, it wakes immediately and also catches up eligible DM peers.
// The normal inbox owns deduplication across realtime delivery and recovery.
func (a *Adapter) runGroupQuestionSync(
	ctx context.Context, account string, route func(context.Context, *im.IncomingMessage) error,
) {
	started := time.Now()
	cursors := a.loadSyncCursorsFromRedis(ctx, redisKeyOctoGroupCursors)
	dmCursors := a.loadSyncCursorsFromRedis(ctx, redisKeyOctoDMCursors)
	restoredPeers := a.loadRecentDMPeersFromRedis(ctx)
	needStartupCatchup := len(cursors) > 0 || len(dmCursors) > 0 || restoredPeers > 0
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
		if len(cursors) == 0 {
			if loaded := a.loadSyncCursorsFromRedis(ctx, redisKeyOctoGroupCursors); len(loaded) > 0 {
				cursors = loaded
			}
		}
		if len(dmCursors) == 0 {
			if loaded := a.loadSyncCursorsFromRedis(ctx, redisKeyOctoDMCursors); len(loaded) > 0 {
				dmCursors = loaded
				needStartupCatchup = true
			}
		}
		if restoredPeers == 0 && a.loadRecentDMPeersFromRedis(ctx) > 0 {
			restoredPeers = 1
			needStartupCatchup = true
		}
		scopes, err := a.groupQuestionSyncScopes(ctx, account)
		if err != nil {
			logger.Debugf(ctx, "[IM] Octo group recovery scope list unavailable")
		} else {
			cursors = a.pollGroupQuestionScopesWithAccept(ctx, scopes, cursors, started, route, a.acceptSyncedAsync(ctx))
		}
		if isReconnect || needStartupCatchup {
			dmCursors = a.pollReconnectDMPeers(ctx, dmCursors, started, route)
			needStartupCatchup = false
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
		prevSeq := previous[peer]
		cutoff := started
		if prevSeq > 0 {
			// A persisted/known cursor already fences pre-failover history; allow
			// messages sent during the 10-15s failover window to be caught up.
			cutoff = time.Time{}
		}
		seq, err := a.syncDMQuestionsWithAccept(budgetCtx, peer, prevSeq, cutoff, route, acceptFn)
		next[peer] = seq
		if seq > prevSeq {
			a.persistSyncCursorToRedis(ctx, redisKeyOctoDMCursors, peer, seq)
		}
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
		prevSeq := previous[scope.ID]
		cutoff := started
		if prevSeq > 0 {
			// When resuming from a known/persisted cursor, allow messages from
			// the failover window while still enforcing durable grant/update cutoffs.
			cutoff = time.Time{}
		}
		if scope.UpdatedAt.After(cutoff) {
			cutoff = scope.UpdatedAt
		}
		if scope.grantedAt.After(cutoff) {
			cutoff = scope.grantedAt
		}
		seq, err := a.syncGroupQuestionsWithAccept(ctx, scope.Scope, prevSeq, cutoff, route, acceptFn)
		next[scope.ID] = seq
		if seq > prevSeq {
			a.persistSyncCursorToRedis(ctx, redisKeyOctoGroupCursors, scope.ID, seq)
		}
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
