package octointegration

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Historical wire values remain signed for rollback. They no longer gate delegates.
const (
	RelayConsult = "consult"
	RelayRequest = "request"
)

var relayProhibited = regexp.MustCompile(`(?i)(?:代替|冒充|以).{0,8}(?:员工|本人|用户|管理员)身份|代我(?:审批|确认|登录)|跳过审批|绕过(?:授权|审批|权限)|(?:别|不要|不让|不希望).{0,12}(?:其他人|别人|群里|全群).{0,6}(?:看|知)|仅.{0,8}(?:本人|个人)可见|私下问|不要公开`)

// RelayQuestionIntent is the legacy admissibility API. It has no authority
// to infer a request, choose a recipient, split a task or trigger an action.
func RelayQuestionIntent(raw string) string {
	if !RelayDisclosureSafe(raw, true) || utf8.RuneCountInString(raw) > 2000 || relayLocalOnly(raw) {
		return ""
	}
	text := strings.TrimSpace(norm.NFKC.String(raw))
	if relayProhibited.MatchString(text) || relayProhibited.MatchString(strings.Join(strings.Fields(text), "")) {
		return ""
	}
	return RelayConsult
}
