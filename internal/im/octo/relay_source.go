package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/logger"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/sync/singleflight"
	"golang.org/x/text/unicode/norm"
)

type turnAuthCacheKey struct{}

type turnAuthCacheCtx struct {
	cache      *turnAuthCache
	forceFresh bool
}

// turnAuthCache is strictly turn-scoped (one qaRequest / RunProductRelay).
// It is NEVER shared across turns or stored on Adapter. External writes MUST
// always pass forceFresh=true to re-verify live authority before writing.
type turnAuthCache struct {
	sf singleflight.Group
	mu sync.RWMutex

	membersRaw map[string][]byte

	hasInspect bool
	inspectQ   string
	inspectR   string
	inspectErr error

	hasRecheck bool
	recheckErr error

	preflights map[string]preflightEntry
	grants     map[string]error
}

type preflightEntry struct {
	roster RelayPreflight
	err    error
}

func newTurnAuthCache() *turnAuthCache {
	return &turnAuthCache{
		membersRaw: make(map[string][]byte),
		preflights: make(map[string]preflightEntry),
		grants:     make(map[string]error),
	}
}

func withTurnAuthCache(ctx context.Context, c *turnAuthCache, forceFresh bool) context.Context {
	if c == nil {
		return ctx
	}
	return context.WithValue(ctx, turnAuthCacheKey{}, turnAuthCacheCtx{cache: c, forceFresh: forceFresh})
}

func turnAuthCacheFromContext(ctx context.Context) (*turnAuthCache, bool) {
	v, ok := ctx.Value(turnAuthCacheKey{}).(turnAuthCacheCtx)
	if !ok || v.cache == nil {
		return nil, false
	}
	return v.cache, v.forceFresh
}

func isForceFresh(ctx context.Context) bool {
	_, fresh := turnAuthCacheFromContext(ctx)
	return fresh
}

func (c *turnAuthCache) getMembersRaw(path string) ([]byte, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	raw, ok := c.membersRaw[path]
	return raw, ok
}

func (c *turnAuthCache) setMembersRaw(path string, raw []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.membersRaw[path] = slices.Clone(raw)
}

func (c *turnAuthCache) getPreflight(key string) (RelayPreflight, error, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	entry, ok := c.preflights[key]
	if !ok {
		return RelayPreflight{}, nil, false
	}
	return entry.roster, entry.err, true
}

func (c *turnAuthCache) setPreflight(key string, roster RelayPreflight, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.preflights[key] = preflightEntry{roster: roster, err: err}
}

func (c *turnAuthCache) getGrant(key string) (error, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	err, ok := c.grants[key]
	return err, ok
}

func (c *turnAuthCache) setGrant(key string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.grants[key] = err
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
	fresh := isForceFresh(ctx)
	if s.authCache != nil && !fresh {
		s.authCache.mu.RLock()
		if s.authCache.hasInspect {
			q, r, err := s.authCache.inspectQ, s.authCache.inspectR, s.authCache.inspectErr
			s.authCache.mu.RUnlock()
			return q, r, err
		}
		s.authCache.mu.RUnlock()

		type inspectResult struct {
			q, r string
		}
		res, err, _ := s.authCache.sf.Do("inspect", func() (any, error) {
			q, r, e := s.inspectLive(withTurnAuthCache(ctx, s.authCache, false))
			s.authCache.mu.Lock()
			s.authCache.hasInspect = true
			s.authCache.inspectQ, s.authCache.inspectR, s.authCache.inspectErr = q, r, e
			s.authCache.mu.Unlock()
			return inspectResult{q: q, r: r}, e
		})
		if err != nil {
			return "", "", err
		}
		ir := res.(inspectResult)
		return ir.q, ir.r, nil
	}
	if s.authCache != nil {
		ctx = withTurnAuthCache(ctx, s.authCache, true)
	}
	q, r, err := s.inspectLive(ctx)
	if s.authCache != nil && err == nil {
		s.authCache.mu.Lock()
		s.authCache.hasInspect = true
		s.authCache.inspectQ, s.authCache.inspectR, s.authCache.inspectErr = q, r, nil
		s.authCache.mu.Unlock()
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
	if a.inboxQuery(ctx, s.original).Where("state = ?", "processing").Take(&row).Error != nil {
		return "", "", oi.ErrRelayDenied
	}
	var in im.IncomingMessage
	var admitted im.ExecutionScope
	if json.Unmarshal([]byte(row.Input), &in) != nil || json.Unmarshal([]byte(row.Authority), &admitted) != nil ||
		relayScopeKey(admitted) != relayScopeKey(*s.scope) || in.MessageID != s.original || in.UserID != o.UserID ||
		in.ChatType != im.ChatTypeGroup || !a.sameTeamConversation(&in, s.msg) ||
		in.MessageType != im.MessageTypeText || in.FileKey != "" || in.FileName != "" || in.FileSize != 0 ||
		in.Extra["octo_addressed"] != "true" || in.Extra["octo_card_event_key"] != "" || in.Extra["raw_msgtype"] != "" {
		return "", "", oi.ErrRelayDenied
	}
	id, group := in.Extra["octo_message_id"], in.Extra["octo_group_id"]
	if !wire.DecimalID(id) || s.original != "octo:"+a.uid+":"+id || s.msg.Extra["octo_message_id"] != id || group == "." || group == ".." {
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
	question, ok := types.OctoAddressedQuestion(in.Extra)
	if !ok {
		question = in.Content
	}
	// Recheck the original employee instruction before selection and sending.
	if oi.RelayQuestionIntent(question) == "" {
		return "", "", oi.ErrRelayDenied
	}

	current, err := a.AuthorizeExecution(ctx, ch, &in)
	if err != nil || current == nil || relayScopeKey(*current) != relayScopeKey(admitted) {
		logger.Warnf(ctx, "[Relay] source authorization denied for channel %s", ch.ID)
		return "", "", oi.ErrRelayDenied
	}
	// The native execution policy may also admit trusted bots. Relay only
	// accepts a single unambiguous human row, never a Bot administrator.
	// Reuse the turn-scoped members GET response fetched by AuthorizeExecution
	// unless forceFresh is set.
	var members []struct {
		UID   string `json:"uid"`
		Robot *int   `json:"robot"`
		Role  *int   `json:"role"`
	}
	membersCtx := ctx
	if s.authCache != nil && !isForceFresh(ctx) {
		membersCtx = withTurnAuthCache(ctx, s.authCache, false)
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
		if a.Target != t {
			continue
		}
		native, ok := oi.AuthorizeLeadRelay(original, a.Question, a.Intent, a.Authorization)
		if ok && strings.Join(strings.Fields(norm.NFKC.String(native)), " ") == folded {
			return native, true
		}
	}
	return "", false
}
