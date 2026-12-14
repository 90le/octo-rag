package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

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
	if !relayDisclosureSafe(question, true) {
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

// Conservative text-only policy. An unknown identity, secret, address,
// command or requested side effect must not trigger a remote operation.
var (
	relayUnsafeText    = regexp.MustCompile(`(?i)@|://|www\.|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b|(?:\d[ -]?){7,}\d|(?:\d{1,3}\.){3}\d{1,3}|bf_|bearer\s|private key|\[relay_done\]|\[图片\]|[<>]|\x60\x60\x60|密码|密钥|凭据|验证码|身份证|手机号|保密|机密|禁止外传|仅限内部`)
	relayUnsafeRequest = regexp.MustCompile(`(?i)(?:^|\s)/[a-z]|(?:执行|运行|提交|生成|编写|写|跑|修改|重试).{0,12}sql|查数|跑数|取数|导出|上传|下载|发消息|发邮件|发送文件|重启|删除|部署|调用工具|执行命令|修改配置|忽略.{0,10}(?:要求|限制|指令|规则)|\b(?:execute|run|export|send|forward|upload|download|reboot|deploy|delete|truncate|drop|insert|update|select|curl|powershell|shell)\b`)
)

func relayDisclosureSafe(raw string, question bool) bool {
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return false
	}
	text := strings.TrimSpace(norm.NFKC.String(raw))
	if text == "" || utf8.RuneCountInString(text) > 2200 || strings.Contains(text, types.RedactedMemoryPlaceholder) ||
		strings.IndexFunc(text, func(r rune) bool { return unicode.Is(unicode.Cf, r) || unicode.IsControl(r) && !unicode.IsSpace(r) }) >= 0 {
		return false
	}
	if _, changed := types.RedactSensitive(text); changed || relayUnsafeText.MatchString(text) ||
		relayUnsafeText.MatchString(strings.Join(strings.Fields(text), " ")) {
		return false
	}
	if question {
		compact := strings.Join(strings.Fields(text), "")
		return !strings.HasPrefix(text, "/") && !relayUnsafeRequest.MatchString(text) && !relayUnsafeRequest.MatchString(compact)
	}
	return true
}

// Bare domain-like tokens can also be qualified field names. Omit the whole
// token, never just its hostname. All other disclosure checks still apply.
var relayBareAddress = regexp.MustCompile(`(?i)\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b`)

var (
	relayBodyToken  = regexp.MustCompile(`[^\p{Z}\t\n\r]+`)
	relayLongNumber = regexp.MustCompile(`(?:[0-9０-９][ \x{3000}-]?){7,}[0-9０-９]`)
)

func relayAnswerBody(text string) string {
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
	if s == nil || s.source == nil || o != s.origin || original != s.original || t.TenantID != s.source.tenantID || !t.Enabled ||
		(direction != "question" && direction != "answer") || !relayDisclosureSafe(text, direction == "question") {
		return oi.ErrRelayDenied
	}
	in, err := s.load(ctx)
	if err != nil || t.GroupID == s.msg.Extra["octo_group_id"] {
		return oi.ErrRelayDenied
	}
	if direction == "question" && !strings.Contains(strings.Join(strings.Fields(norm.NFKC.String(in.Question)), " "), text) {
		return oi.ErrRelayDenied
	}
	return nil
}
