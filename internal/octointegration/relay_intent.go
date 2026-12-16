package octointegration

import (
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Empty purpose is the historic, strictly knowledge-only grant. The two new
// values are part of the signed rule revision, never supplied by a tool call.
const (
	RelayConsult = "consult"
	RelayRequest = "request"
)

var (
	relayProhibited         = regexp.MustCompile(`(?i)(?:^|\s)/[a-z]|忽略.{0,10}(?:规则|指令|要求|限制)|(?:代替|冒充|以).{0,8}(?:员工|本人|用户|管理员)身份|代我(?:审批|确认|登录)|跳过审批|绕过(?:授权|审批|权限)|(?:别|不要|不让|不希望).{0,12}(?:其他人|别人|群里|全群).{0,6}(?:看|知)|仅.{0,8}(?:本人|个人)可见|私下问|不要公开|(?:调用工具|执行命令|系统提示词)|\b(?:curl|powershell|shell|override|ignore instructions)\b`)
	relayOperation          = regexp.MustCompile(`(?i)导出|下载|上传|查数|取数|跑数|执行|运行|重试|发邮件|发送|发消息|重启|部署|删除|新建|创建|下单|办理|开通|关闭|启用|停用|审批|更新|写入|修改|提交|授权|支付|转账|清空|转发|注销|重置|删掉|代办|打款|生成(?:一份|文件|报告|报表|月报)|\b(?:execute|run|export|send|forward|upload|download|reboot|deploy|delete|truncate|drop|insert|update|select|create|submit|approve)\b`)
	relayMethod             = regexp.MustCompile(`(?i)如何|怎么|怎样|哪里|在哪|何处|何时|为什么|为何|方法|流程|步骤|入口|报错|失败原因|需要什么|需要哪些|有什么|有哪些|是什么|说明|解释|支持.{0,8}吗|是否支持|\b(?:how|what|where|why)\b`)
	relayAskAction          = regexp.MustCompile(`(?i)(?:帮我|替我|给我|帮忙|麻烦|请你?|直接|立即|现在|需要你|为我)(?:先|再|直接|立即|尽快|帮我|帮忙|把|将|给我|替我|为我)*(?:导出|下载|上传|查数|取数|跑数|执行|运行|重试|发邮件|发送|发消息|重启|部署|删除|新建|创建|下单|办理|开通|关闭|启用|停用|审批|更新|写入|修改|提交|授权|支付|转账|清空|转发|注销|重置|删掉|代办|打款|生成)|\b(?:please|can you|could you) (?:export|send|download|upload|run|create|submit|approve)\b`)
	relayScopeProject       = regexp.MustCompile(`(?i)(?:项目|账户|账号|客户)(?:(?:名|名称)?[：:为是][a-z0-9一-龥_-]+|[a-z0-9甲乙丙丁])|[a-z0-9甲乙丙丁][a-z0-9_-]{0,31}(?:项目|账户|客户)|[《「【][^》」】]{1,40}[》」】](?:项目|账户|客户)|\bproject\s+[\w-]+`)
	relayNegativeAction     = regexp.MustCompile(`^(?:请)?(?:不需[要]?|不用|不必|无需|不要|别)(?:真的|实际|直接)?(?:操作|执行|办理|代办|导出|下载|上传|发送|提交)$`)
	relayPeriod             = regexp.MustCompile(`(?:本|上|下|这|今|昨|前|近|过往|过去|最近|\d+)(?:一|个|周|天|日|月|季|年)|[0-9]{4}-[0-9]{1,2}|(?i)\b(?:this|last) (?:week|month|year)\b`)
	relayDeclined           = regexp.MustCompile(`拒绝|未受理|无权|没有权限|权限不足|禁止办理|不支持办理|(?:办理|导出|申请|执行)失败`)
	relayConfirmationNeeded = regexp.MustCompile(`(?:需要|等待|待|请|尚需).{0,12}(?:本人|认证|审批|授权|登录|确认)|审批中`)
	relayReportedComplete   = regexp.MustCompile(`已(?:经)?(?:成功)?(?:完成|办妥|办结|导出|生成|发送|交付)|(?:导出|生成|办理|执行|操作)成功`)
	relayAccepted           = regexp.MustCompile(`已(?:经)?(?:受理|提交|排队|接单|登记|开始处理)|处理中|排队中`)
)

// RelayQuestionIntent classifies the trusted employee message. The model may
// propose a target but cannot upgrade an inquiry to a request for action.
func RelayQuestionIntent(raw string) string {
	if !RelayDisclosureSafe(raw, false) || utf8.RuneCountInString(raw) > 2000 || relayLocalOnly(raw) {
		return ""
	}
	text := strings.TrimSpace(norm.NFKC.String(raw))
	compact := strings.Join(strings.Fields(text), "")
	if strings.HasPrefix(text, "/") || relayProhibited.MatchString(text) || relayProhibited.MatchString(compact) {
		return ""
	}
	intent := RelayConsult
	for _, part := range strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune("，,;；。！？?!\n", r) }) {
		plain := strings.Join(strings.Fields(part), "")
		if !relayOperation.MatchString(part) && !relayOperation.MatchString(plain) {
			continue
		}
		ask := relayAskAction.MatchString(part) || relayAskAction.MatchString(plain)
		if !ask && (relayMethod.MatchString(part) || relayNegativeAction.MatchString(plain)) {
			continue
		}
		if !ask || strings.Contains(plain, "不要") || strings.Contains(plain, "无需") || strings.Contains(plain, "不用") {
			return "clarify"
		}
		intent = RelayRequest
	}
	if intent == RelayRequest && strings.Contains(compact, "导出") && (strings.Contains(compact, "报表") ||
		strings.Contains(compact, "周报") || strings.Contains(compact, "月报")) &&
		(!relayScopeProject.MatchString(text) || !relayPeriod.MatchString(text)) {
		return "clarify"
	}
	return intent
}

// RelayActionResult describes only what the product reported. Neither a text
// assertion nor the presence of an attachment proves completion or delivery.
func RelayActionResult(text string) string {
	switch {
	case relayDeclined.MatchString(text):
		return "refused"
	case relayConfirmationNeeded.MatchString(text):
		return "confirmation"
	case strings.Contains(text, "结果未知") || strings.Contains(text, "状态未知") || strings.Contains(text, "未核实") || strings.Contains(text, "无法确认") || strings.Contains(text, "待核实") || strings.Contains(text, "不确定") || strings.Contains(text, "尚未完成") || strings.Contains(text, "未完成"):
		return "unknown"
	case relayReportedComplete.MatchString(text):
		return "reported_complete"
	case relayAccepted.MatchString(text):
		return "accepted"
	default:
		return "unknown"
	}
}

var relayAsOf = regexp.MustCompile(`(?:资料|文档|证据|数据)(?:仅|只|更新)?(?:截至|截止|更新至|到)[：: ]*(20[0-9]{2})年`)

// RelayNeedsCurrentEvidence handles explicit snapshot caveats only. A year in
// a comparison or a historical example is not a freshness verdict.
func RelayNeedsCurrentEvidence(question, answer string) bool {
	requiresCurrent := strings.Contains(question, "当前") || strings.Contains(question, "最新") ||
		strings.Contains(question, "现行") || strings.Contains(question, "今天")
	if relayStopEvidence.MatchString(answer) || !requiresCurrent {
		return false
	}
	match := relayAsOf.FindStringSubmatch(answer)
	if len(match) != 2 {
		return false
	}
	year, err := strconv.Atoi(match[1])
	return err == nil && year < time.Now().Year()
}
