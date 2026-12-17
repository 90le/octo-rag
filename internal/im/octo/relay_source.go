package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// relaySource binds one authenticated inbound receipt. Never use the mutable
// QA prompt (which may include quoted messages or documents) as relay input.
type relaySource struct {
	source   *Adapter
	channel  *im.IMChannel
	msg      *im.IncomingMessage
	scope    *im.ExecutionScope
	origin   oi.RelayOrigin
	original string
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
	// This check precedes selection. Check the active purpose and its
	// stricter legacy policy before opening a thread and before sending.
	if oi.RelayQuestionIntent(question) == "" {
		return "", "", oi.ErrRelayDenied
	}

	current, err := a.AuthorizeExecution(ctx, ch, &in)
	if err != nil || current == nil || relayScopeKey(*current) != relayScopeKey(admitted) {
		return "", "", oi.ErrRelayDenied
	}
	// The native execution policy may also admit trusted bots. Relay only
	// accepts a single unambiguous human row, never a Bot administrator.
	var members []struct {
		UID   string `json:"uid"`
		Robot *int   `json:"robot"`
		Role  *int   `json:"role"`
	}
	if a.api.request(ctx, http.MethodGet, "/v1/bot/groups/"+group+"/members", nil, &members) != nil {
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

// Bare domain-like tokens can also be qualified field names. Omit the whole
// token, never just its hostname. All other disclosure checks still apply.
var relayBareAddress = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`)

var (
	relayBodyToken  = regexp.MustCompile(`[^\p{Z}\t\n\r]+`)
	relayLongNumber = regexp.MustCompile(`(?:[0-9０-９][ \x{3000}-]?){7,}[0-9０-９]`)
)

// Only omit addresses on labelled citation lines. Keep all other text
// subject to the original checks. Never fetch the link or accept a URL alone.
var relaySourceURL = regexp.MustCompile(`(?im)^([ \t]*(?:来源|参考来源|sources?)[ \t]*[:：][ \t]*)https?://[a-zA-Z0-9._~:/?#%&=+!-]+([ \t\r\n，。；（【]|$)`)

// Only a labelled contact in a multi-line answer can be omitted. Native
// mentions, malformed addresses and standalone contacts remain ineligible.
var relayContact = regexp.MustCompile(`(?i)((?:邮件|邮箱|e-?mail)[ \t]*[:：]?[ \t]*)[a-z0-9._%+-]+@[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}([ \t\r\n，。；、！？）]|$)`)

func relayAnswerBody(text string) string {
	if len(text) <= 64<<10 && strings.Contains(text, "\n") && strings.Contains(text, "@") && !strings.ContainsAny(text, "<>") {
		if _, sensitive := types.RedactSensitive(norm.NFKC.String(text)); !sensitive {
			for _, line := range strings.Split(text, "\n") {
				if strings.TrimSpace(line) != "" && !strings.Contains(line, "@") && !relaySourceURL.MatchString(line) {
					text = relayContact.ReplaceAllString(text, "$1〔联系地址已隐藏〕$2")
					break
				}
			}
		}
	}
	if len(text) <= 64<<10 && strings.Contains(text, "\n") && !strings.ContainsAny(text, "@<>") && relaySourceURL.MatchString(text) {
		if _, sensitive := types.RedactSensitive(norm.NFKC.String(text)); !sensitive {
			for _, line := range strings.Split(text, "\n") {
				if strings.TrimSpace(line) != "" && !relaySourceURL.MatchString(line) {
					text = relaySourceURL.ReplaceAllString(text, "$1〔来源地址已隐藏〕$2")
					break
				}
			}
		}
	}
	normalized := norm.NFKC.String(text)
	if _, sensitive := types.RedactSensitive(normalized); sensitive || strings.ContainsAny(normalized, "@<>") || strings.Contains(normalized, "://") {
		return text
	}
	// Example identifiers and phone numbers are indistinguishable. Mask
	// both, retaining the surrounding prose without guessing the type.
	masked := relayLongNumber.ReplaceAllString(text, "〔长数字已隐藏〕")
	if !relayDisclosureSafe(relayBareAddress.ReplaceAllString(norm.NFKC.String(masked), "…"), false) {
		return text
	}
	if !relayBareAddress.MatchString(normalized) {
		return masked
	}
	return relayBodyToken.ReplaceAllStringFunc(masked, func(part string) string {
		if relayBareAddress.MatchString(norm.NFKC.String(part)) {
			return "〔已隐藏疑似地址〕"
		}
		return part
	})
}

// CheckRelayText rechecks the source authority and limits disclosure to an
// actual excerpt of the inbound question or plain text returned to its origin.
func (s *relaySource) CheckRelayText(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, original, direction, text string) error {
	return s.checkRelayText(ctx, t, o, original, direction, text, false)
}

func (s *relaySource) checkRelayText(ctx context.Context, t oi.RelayTarget, o oi.RelayOrigin, original, direction, text string, natural bool, assignments ...im.ProductAssignment) error {
	if s == nil || s.source == nil || o != s.origin || original != s.original || t.TenantID != s.source.tenantID || !t.Enabled ||
		(direction != "question" && direction != "answer") || !relayDisclosureSafe(text, direction == "question" && !natural) {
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

// An extracted question is valid only for the precise assignment the Lead
// made. Legacy receipts have no such proof and keep their original checks.
func assignedRelayQuestion(original, folded string, t oi.RelayTarget, assignments []im.ProductAssignment) (string, bool) {
	if len(assignments) == 0 {
		return naturalRelayQuestion(original, folded)
	}
	native, ok := oi.ResolveLeadRelayQuestion(original, folded)
	if !ok {
		return "", false
	}
	for _, a := range assignments {
		if a.Target == t && a.Question == native {
			return native, true
		}
	}
	return "", false
}
