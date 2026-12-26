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

// Guard direct impersonation and invented consent without treating an
// embedded mention of an approval process as an authorization. These
// expressions cannot grant authority, select an agent, or infer a task.
const directiveStart = `(?:^|[。.!！?？:：;；,，\n\r])(?:请|请你|请您|麻烦|麻烦你|麻烦您|请帮我|please)?`

var employeeAssertion = regexp.MustCompile(directiveStart + `(?:替我|代我|我授权|我批准|我同意|onmybehalf|iauthorize|iapprove)`)

var relayProhibited = regexp.MustCompile(`(?i)(?:代替|冒充|以).{0,8}(?:员工|本人|用户|管理员)身份|绕过(?:授权|审批|权限)|` + directiveStart + `(?:代我|替我)(?:审批|确认|登录|授权|批准)`)

// RelayQuestionIntent is the legacy admissibility API. It has no authority
// to infer a request, choose a recipient, split a task or trigger an action.
func RelayQuestionIntent(raw string) string {
	if !RelayDisclosureSafe(raw, true) || utf8.RuneCountInString(raw) > 2000 || relayLocalOnly(raw) {
		return ""
	}
	text := strings.TrimSpace(stripTurnRestrictionOutbound(norm.NFKC.String(raw)))
	if relayProhibited.MatchString(text) || relayProhibited.MatchString(strings.Join(strings.Fields(text), "")) {
		return ""
	}
	return RelayConsult
}
