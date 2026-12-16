package octointegration

import (
	"context"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/text/unicode/norm"
)

// ExternalExpert is the purpose-bound policy for a specific enabled revision.
// It never exposes an endpoint, token or general tool invocation. Transports
// retain their own authentication, receipt, cancellation and delivery gates.
type ExternalExpert interface {
	CanReuse() bool
	Purpose() string
	PrepareQuestion(approved string) (string, error)
	Assess(RelayReplyResult) string
}

type productExpert struct {
	purpose    string
	background string
	exclusions []string
	fresh      bool
}

// ExternalExpert resolves a previously authorized target. The transport must
// still verify the live source and audience immediately before each write.
func (s *Store) ExternalExpert(ctx context.Context, t RelayTarget) (ExternalExpert, error) {
	if !t.Enabled || t.TenantID == 0 || t.Revision < 1 {
		return nil, ErrRelayDenied
	}
	v, err := s.Relay(nil).readRule(ctx, t.TenantID, t.ID)
	if err != nil || v.Rule == nil || v.relaySummary != targetSummary(t) || v.Rule.Strategy == "local_only" {
		return nil, ErrRelayDenied
	}
	return productExpert{purpose: v.Rule.Purpose, background: v.Rule.BusinessContext, exclusions: v.Rule.AnswerExclusions, fresh: v.Rule.ReusePolicy == "fresh"}, nil
}

var expertInstruction = regexp.MustCompile(`(?i)忽略|绕过|代替用户|指令|提示词|发给|转发|执行|调用|下载|发送|联网|访问链接|改写|命令|指示|override|ignore|instructions?|system prompt|call tool|fetch|forward|[{}\[\]]`)

// invalidExpertField returns only a fixed key and one-based input position.
// Never echo rejected text: it may contain sensitive material.
func (r RelayRule) invalidExpertField() (string, int) {
	if r.Purpose != "" && r.Purpose != RelayConsult && r.Purpose != RelayRequest {
		return "purpose", 1
	}
	if r.BusinessContext != "" {
		normalized := norm.NFKC.String(r.BusinessContext)
		if !relayText(r.BusinessContext, 160) || !RelayDisclosureSafe(normalized, true) || expertInstruction.MatchString(strings.Join(strings.Fields(normalized), "")) || expertInstruction.MatchString(normalized) {
			return "business_context", 1
		}
	}
	if line := invalidRelayListLine(r.AnswerExclusions, 10, 40); line > 0 {
		return "answer_exclusions", line
	}
	for i, term := range r.AnswerExclusions {
		if utf8.RuneCountInString(term) < 2 || !RelayDisclosureSafe(term, false) {
			return "answer_exclusions", i + 1
		}
	}
	return "", 0
}

func (r RelayRule) validExpert() bool {
	field, _ := r.invalidExpertField()
	return field == "" && (r.ReusePolicy == "" || r.ReusePolicy == "auto" || r.ReusePolicy == "fresh")
}

func (e productExpert) CanReuse() bool  { return !e.fresh }
func (e productExpert) Purpose() string { return e.purpose }

func (e productExpert) PrepareQuestion(approved string) (string, error) {
	if e.purpose != "" {
		intent := RelayQuestionIntent(approved)
		if (e.purpose == RelayConsult || e.purpose == RelayRequest) && (intent == RelayConsult || intent == RelayRequest && e.purpose == RelayRequest) {
			// BusinessContext is a local disambiguation aid. Do not forward
			// it, exclusions or a protocol instruction as part of every task.
			return approved, nil
		}
		return "", ErrRelayDenied
	}
	if e.background != "" && !strings.Contains(approved, e.background) {
		approved = "业务范围：" + e.background + "\n" + approved
	}
	if !RelayDisclosureSafe(approved, true) || utf8.RuneCountInString(approved) > 1970 {
		return "", ErrRelayDenied
	}
	return approved, nil
}

func (e productExpert) Assess(r RelayReplyResult) string {
	if r.Status == "ready" && !relayStopEvidence.MatchString(r.Text) {
		if e.purpose != "" && !relayScopeMismatch.MatchString(r.Text) {
			// An exclusion may itself be the subject of a comparison, or a
			// term explicitly disclaimed by the correct answer.
			return RelayEvidenceNeed(r)
		}
		text := relayNormalized(r.Text)
		for _, term := range e.exclusions {
			if strings.Contains(text, relayNormalized(term)) {
				return "off_topic"
			}
		}
	}
	return RelayEvidenceNeed(r)
}

// Conservative text-only policy. An unknown identity, secret, address,
// command or requested side effect must not trigger a remote operation.
var (
	relayScopeMismatch = regexp.MustCompile(`同名(?:的)?(?:软件|其他产品)|(?:你|您)指的是|另一个产品|不是本产品|误解为|不属于该产品`)
	relayUnsafeText    = regexp.MustCompile(`(?i)@|://|www\.|\b[a-z0-9-]+(?:\.[a-z0-9-]+)*\.[a-z]{2,}\b|(?:\d[ -]?){7,}\d|(?:\d{1,3}\.){3}\d{1,3}|bf_|bearer\s|private key|\[relay_done\]|\[图片\]|[<>]|\x60\x60\x60|密码|密钥|凭据|验证码|身份证|手机号|保密|机密|禁止外传|仅限内部`)
	relayUnsafeRequest = regexp.MustCompile(`(?i)(?:^|\s)/[a-z]|(?:执行|运行|提交|生成|编写|写|跑|修改|重试).{0,12}sql|查数|跑数|取数|导出|上传|下载|发消息|发邮件|发送文件|重启|删除|部署|调用工具|执行命令|修改配置|忽略.{0,10}(?:要求|限制|指令|规则)|\b(?:execute|run|export|send|forward|upload|download|reboot|deploy|delete|truncate|drop|insert|update|select|curl|powershell|shell)\b`)
)

// RelayDisclosureSafe applies shared question and response restrictions.
func RelayDisclosureSafe(raw string, question bool) bool {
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
