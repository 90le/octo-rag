package im

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// OctoSendModeQueue preserves per-session FIFO lane queueing (default).
	OctoSendModeQueue = "queue"
	// OctoSendModeSteer enables opt-in safe mid-turn steering during pure model generation.
	OctoSendModeSteer = "steer"
	// maxSteersPerTurn caps how many follow-ups may steer a single active turn.
	maxSteersPerTurn = 4
)

// OctoSendMode returns the effective send_mode for an Octo channel config.
// Defaults to OctoSendModeQueue unless explicitly configured as "steer".
func OctoSendMode(config map[string]interface{}) string {
	if config == nil {
		return OctoSendModeQueue
	}
	if mode, ok := config["send_mode"].(string); ok && mode == OctoSendModeSteer {
		return OctoSendModeSteer
	}
	return OctoSendModeQueue
}

// ReadOctoSendMode parses and validates the optional send_mode setting from
// Octo channel credentials JSON. Missing values default to "queue".
func ReadOctoSendMode(config map[string]interface{}) (string, error) {
	if config == nil {
		return OctoSendModeQueue, nil
	}
	raw, exists := config["send_mode"]
	if !exists {
		return OctoSendModeQueue, nil
	}
	mode, ok := raw.(string)
	if !ok {
		return "", fmt.Errorf("invalid Octo send_mode")
	}
	switch mode {
	case OctoSendModeQueue, OctoSendModeSteer:
		return mode, nil
	default:
		return "", fmt.Errorf("invalid Octo send_mode: %s", mode)
	}
}

func (ch *IMChannel) octoSendMode() string {
	if ch == nil || !ch.isOcto() {
		return OctoSendModeQueue
	}
	cfg, err := ParseCredentials(ch.Credentials)
	if err != nil {
		return OctoSendModeQueue
	}
	return OctoSendMode(cfg)
}

// SteerInboxCoordinator is optionally implemented by durable IM adapters
// (such as Octo) to verify inbox persistence, re-verify live authorization
// (AuthorizeExecution + permitsReply), and guard against ambiguous receipts
// before a mid-turn steer reserves or cancels an obsolete generation stream.
type SteerInboxCoordinator interface {
	VerifyAndReserveSteer(ctx context.Context, followup *IncomingMessage, targetMessageID string) (*ExecutionScope, error)
	CompleteSteeredFollowup(ctx context.Context, followupMessageID, targetMessageID string) error
	ReopenSteeredFollowup(ctx context.Context, followupMessageID, targetMessageID string) error
}

type steeredFollowup struct {
	messageID string
	text      string
}

type activeSteerTurn struct {
	mu              sync.Mutex
	sessionKey      string
	tenantID        uint64
	channelID       string
	userID          string
	chatID          string
	chatType        ChatType
	groupID         string
	subareaID       string
	targetMessageID string
	targetMsg       *IncomingMessage
	scope           *ExecutionScope
	adapter         Adapter
	channel         *IMChannel
	progress        ProcessingProgress
	hasChildTasks   func() bool
	sealed          bool
	reserving       chan struct{}
	steerCount      int
	genCancel       context.CancelFunc
	pending         []steeredFollowup
}

func (t *activeSteerTurn) seal() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.sealed = true
	t.genCancel = nil
	t.mu.Unlock()
}

// sealIfIdle atomically transitions the turn to sealed only when no accepted
// or in-flight steer reservations are pending. If pending follow-ups exist, it
// returns false so the generation loop merges and processes them rather than
// dropping them.
func (t *activeSteerTurn) sealIfIdle() bool {
	if t == nil {
		return true
	}
	for {
		t.mu.Lock()
		if t.reserving != nil {
			wait := t.reserving
			t.mu.Unlock()
			<-wait
			continue
		}
		if len(t.pending) > 0 {
			t.mu.Unlock()
			return false
		}
		t.sealed = true
		t.genCancel = nil
		t.mu.Unlock()
		return true
	}
}

func (t *activeSteerTurn) isSealed() bool {
	if t == nil {
		return true
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.sealed
}

func (t *activeSteerTurn) setGenerationCancel(cancel context.CancelFunc) bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sealed {
		return false
	}
	t.genCancel = cancel
	if len(t.pending) > 0 && cancel != nil {
		t.genCancel = nil
		cancel()
	}
	return true
}

func (t *activeSteerTurn) clearGenerationCancel() {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.genCancel = nil
	t.mu.Unlock()
}

func (t *activeSteerTurn) hasPending() bool {
	if t == nil {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.pending) > 0
}

func (t *activeSteerTurn) drainPending() []steeredFollowup {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.pending) == 0 {
		return nil
	}
	out := append([]steeredFollowup(nil), t.pending...)
	t.pending = nil
	return out
}

func (t *activeSteerTurn) matchesRoute(channel *IMChannel, msg *IncomingMessage) bool {
	if t == nil || channel == nil || msg == nil {
		return false
	}
	return t.tenantID == channel.TenantID &&
		t.channelID == channel.ID &&
		t.userID == msg.UserID &&
		t.chatType == msg.ChatType &&
		t.chatID == msg.ChatID &&
		t.groupID == msg.Extra["octo_group_id"] &&
		t.subareaID == msg.Extra["octo_subarea_id"]
}

func (t *activeSteerTurn) reverifyLiveAuth(ctx context.Context) error {
	if t == nil || t.scope == nil {
		return nil
	}
	liveScope, err := authorizeExecution(withFreshAuthContext(ctx), t.adapter, t.channel, t.targetMsg)
	if err != nil {
		t.seal()
		return err
	}
	if liveScope == nil || !liveScope.MonotonicallyCovers(t.scope) {
		t.seal()
		return ErrScopeDenied
	}
	return nil
}

func (t *activeSteerTurn) acceptFollowup(
	ctx context.Context,
	adapter Adapter,
	followup *IncomingMessage,
	text string,
) (bool, error) {
	if t == nil || followup == nil || strings.TrimSpace(text) == "" {
		return false, nil
	}
	// Fast pre-check before live verification.
	t.mu.Lock()
	if t.hasChildTasks != nil && t.hasChildTasks() {
		t.sealed = true
		t.genCancel = nil
		t.mu.Unlock()
		return false, nil
	}
	if t.sealed || t.steerCount >= maxSteersPerTurn || t.genCancel == nil {
		t.mu.Unlock()
		return false, nil
	}
	targetID := t.targetMessageID
	t.mu.Unlock()

	// Verify durable inbox persistence, absence of ambiguous receipts, and live
	// authorization BEFORE reserving a steer slot or cancelling the stream.
	if coord, ok := adapter.(SteerInboxCoordinator); ok {
		liveScope, err := coord.VerifyAndReserveSteer(withFreshAuthContext(ctx), followup, targetID)
		if err != nil {
			if errors.Is(err, ErrScopeDenied) {
				return false, ErrScopeDenied
			}
			// Target already delivering, ambiguous receipt, or inbox not eligible:
			// fail closed on steer without cancelling target; fall back to FIFO lane.
			return false, nil
		}
		if t.scope != nil && (liveScope == nil || !liveScope.MonotonicallyCovers(t.scope)) {
			return false, ErrScopeDenied
		}
	} else if t.scope != nil {
		liveScope, err := authorizeExecution(withFreshAuthContext(ctx), adapter, t.channel, followup)
		if err != nil {
			if errors.Is(err, ErrScopeDenied) {
				return false, ErrScopeDenied
			}
			return false, nil
		}
		if liveScope == nil || !liveScope.MonotonicallyCovers(t.scope) {
			return false, ErrScopeDenied
		}
	}

	// Atomically reserve steer ownership and take the obsolete cancel func.
	// While reserving is active, sealIfIdle waits for commit/rollback so
	// CompleteSteeredFollowup failure never leaves a stale pending entry or
	// cancels the running generation.
	t.mu.Lock()
	if t.hasChildTasks != nil && t.hasChildTasks() {
		t.sealed = true
		t.genCancel = nil
		t.mu.Unlock()
		return false, nil
	}
	if t.sealed || t.reserving != nil || t.steerCount >= maxSteersPerTurn || t.genCancel == nil {
		t.mu.Unlock()
		return false, nil
	}
	reserving := make(chan struct{})
	t.reserving = reserving
	cancel := t.genCancel
	t.genCancel = nil
	progress := t.progress
	t.mu.Unlock()

	coord, hasCoord := adapter.(SteerInboxCoordinator)
	if hasCoord {
		if err := coord.CompleteSteeredFollowup(context.WithoutCancel(ctx), followup.MessageID, targetID); err != nil {
			t.mu.Lock()
			if t.reserving == reserving {
				t.reserving = nil
				close(reserving)
			}
			if !t.sealed && t.genCancel == nil {
				t.genCancel = cancel
			}
			t.mu.Unlock()
			return false, nil
		}
	}

	t.mu.Lock()
	aborted := t.sealed || (t.hasChildTasks != nil && t.hasChildTasks())
	if aborted {
		t.sealed = true
		t.genCancel = nil
	}
	if t.reserving == reserving {
		t.reserving = nil
		close(reserving)
	}
	if aborted {
		t.mu.Unlock()
		if hasCoord {
			if err := coord.ReopenSteeredFollowup(context.WithoutCancel(ctx), followup.MessageID, targetID); err != nil {
				return false, err
			}
		}
		return false, nil
	}
	t.steerCount++
	t.pending = append(t.pending, steeredFollowup{
		messageID: followup.MessageID,
		text:      text,
	})
	t.mu.Unlock()

	if progress != nil {
		progress.Report("answer:retract")
		progress.Report("steer")
	}
	cancel()
	return true, nil
}

func activeSteerFromContext(ctx context.Context) *activeSteerTurn {
	if st := imTurnStateFromContext(ctx); st != nil {
		return st.activeSteer
	}
	return nil
}

func (s *Service) registerActiveSteer(
	req *qaRequest,
	progress ProcessingProgress,
	hasChildTasks func() bool,
) *activeSteerTurn {
	if s == nil || req == nil || req.session == nil || req.channel == nil || req.msg == nil {
		return nil
	}
	key := imTurnKey(req.session)
	turn := &activeSteerTurn{
		sessionKey:      key,
		tenantID:        req.channel.TenantID,
		channelID:       req.channelID,
		userID:          req.msg.UserID,
		chatID:          req.msg.ChatID,
		chatType:        req.msg.ChatType,
		groupID:         req.msg.Extra["octo_group_id"],
		subareaID:       req.msg.Extra["octo_subarea_id"],
		targetMessageID: req.msg.MessageID,
		targetMsg:       req.msg,
		scope:           req.scope,
		adapter:         req.adapter,
		channel:         req.channel,
		progress:        progress,
		hasChildTasks:   hasChildTasks,
	}
	s.steerMu.Lock()
	if s.activeSteers == nil {
		s.activeSteers = make(map[string]*activeSteerTurn)
	}
	s.activeSteers[key] = turn
	s.steerMu.Unlock()
	return turn
}

func (s *Service) unregisterActiveSteer(turn *activeSteerTurn) {
	if s == nil || turn == nil {
		return
	}
	turn.seal()
	s.steerMu.Lock()
	if s.activeSteers[turn.sessionKey] == turn {
		delete(s.activeSteers, turn.sessionKey)
	}
	s.steerMu.Unlock()
}

func (s *Service) sealActiveSteer(sessionKey string) {
	if s == nil || sessionKey == "" {
		return
	}
	s.steerMu.Lock()
	turn := s.activeSteers[sessionKey]
	s.steerMu.Unlock()
	if turn != nil {
		turn.seal()
	}
}

func (s *Service) isEligibleSteerFollowup(
	channel *IMChannel,
	adapter Adapter,
	msg *IncomingMessage,
	commandText string,
	teamCommand octoTeamCommand,
) bool {
	if channel == nil || !channel.isOcto() || channel.octoSendMode() != OctoSendModeSteer {
		return false
	}
	if msg == nil || msg.Platform != platformOcto || msg.MessageType != MessageTypeText {
		return false
	}
	if isVoiceTranscribed(msg) {
		return false
	}
	if strings.TrimSpace(msg.FileKey) != "" || strings.TrimSpace(msg.FileName) != "" || msg.FileSize != 0 {
		return false
	}
	if msg.Extra["raw_msgtype"] != "" {
		return false
	}
	if msg.Quote != nil {
		return false
	}
	if teamCommand.action != "" || teamCommand.fromCard || msg.octoOutputCommand != "" {
		return false
	}
	if commandText != "" {
		if s.cmdRegistry.IsRegistered(commandText) || LooksLikeCommand(commandText) {
			return false
		}
		if noInternal, noExternal := types.OctoTurnRestrictions(commandText); noInternal || noExternal {
			return false
		}
	}
	if provider, ok := adapter.(InlineImageProvider); ok {
		items, err := provider.InlineImages(msg)
		if err != nil || len(items) > 0 {
			return false
		}
	}
	return strings.TrimSpace(imQuestionText(msg)) != ""
}

// trySteerActiveTurn attempts to merge an eligible plain-text follow-up from
// the exact same verified sender and route into an active pure-generation turn.
// Returns (true, nil) when steered, (false, nil) to fall back cleanly to FIFO
// lane queueing, or (false, ErrScopeDenied) when live authorization fails.
func (s *Service) trySteerActiveTurn(
	ctx context.Context,
	adapter Adapter,
	channel *IMChannel,
	msg *IncomingMessage,
	session *types.Session,
	scope *ExecutionScope,
	commandText string,
	teamCommand octoTeamCommand,
) (bool, error) {
	if s == nil || session == nil || scope == nil {
		return false, nil
	}
	if !s.isEligibleSteerFollowup(channel, adapter, msg, commandText, teamCommand) {
		return false, nil
	}
	key := imTurnKey(session)
	s.steerMu.Lock()
	active := s.activeSteers[key]
	s.steerMu.Unlock()
	if active == nil || !active.matchesRoute(channel, msg) {
		return false, nil
	}
	// Re-check live channel config when DB is available so disabling steer takes effect immediately.
	if s.db != nil {
		if live, err := s.GetChannelByIDAndTenant(channel.ID, channel.TenantID); err == nil && live != nil {
			if !live.Enabled {
				return false, ErrScopeDenied
			}
			if live.octoSendMode() != OctoSendModeSteer {
				return false, nil
			}
		}
	}
	return active.acceptFollowup(ctx, adapter, msg, strings.TrimSpace(imQuestionText(msg)))
}

func mergeSteeredQuery(base string, followups []steeredFollowup) string {
	var parts []string
	for _, f := range followups {
		if trimmed := strings.TrimSpace(f.text); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return base
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return strings.Join(parts, "\n")
	}
	return base + "\n\n[补充说明]\n" + strings.Join(parts, "\n")
}
