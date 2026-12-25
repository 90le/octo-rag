package types

import (
	"regexp"
	"strings"
	"unicode"
)

// User intent can only narrow the authenticated policy. Never derive a
// destination, a new permission or a persistent preference from these flags.
var (
	teamOptOut = regexp.MustCompile(
		`(?:不要|不用|不需(?:要)?|不使用|不启用|禁止|拒绝|关闭|禁用|别|无需|取消|不想|不允许)\s*` +
			`(?:再|请|让|启动|开启|调用|启用|使用|用|做|进行|任何|\s)*` +
			`(?:(?:多|子|多个|[一二两三四五六七八九十\d]+个?)?\s*智能体|多代理|协作|并行|分工|委派|拆分)` +
			`|单个?智能体|(?:只|仅)(?:用|需|让)?(?:一个|一名|1个)智能体` +
			`|(?:no|without|do not|don't|disable|never)\s+(?:use\s+)?(?:multiple\s+|multi[- ]?)?(?:agents?|collaboration)|single[- ]agent`)
	leadAlone                = regexp.MustCompile(`(?:只|仅)(?:由|让|要|需)?你(?:自己|独自|单独|一个人)?(?:回答|处理|完成|答复)|不要问其他人|别问其他人|onlyyou(?:answer|reply)`)
	internalOptOut           = regexp.MustCompile(`(?:关闭|禁用|不用|禁止|无需|不要|别)(?:使用|启动|调用|开启)?内部(?:协作|委派|成员|团队|智能体)`)
	allowProductAfterRefusal = regexp.MustCompile(`^(?:请)?(?:不要|禁用|关闭|不用|禁止|无需)(?:使用|启用)?(?:多智能体|内部协作|协作)[ ，,]*(?:但|不过|仍然|仍)(?:可以|允许|可)(?:直接)?(?:咨询|询问|转询|问)(?:外部)?产品`)
	// Preserve clause boundaries when the object comes before the verb.
	// An unrelated instruction about the format of a report is not a veto.
	forbidForwarding = regexp.MustCompile(`(?:不要|不用|请勿|禁止|不许|不能|不允许|别|无需|不可|不得)(?:再|帮我|直接|去)*(?:把|将)[^。！？；，,;!?\n]*(?:转给|转问|转发|转询|发给|发送|外发|外传|交给|对外|询问|咨询|问其他|问产品)`)
	forbidProduct    = regexp.MustCompile(`(?:仅|只)(?:查|用|看|在|从|使用|查询|根据|参考)*(?:本地|本库|内部知识库|当前知识库)|(?:禁止|禁用|关闭|不允许|不要|不能|不用|不需要|请勿|不可|别|无需|不)(?:再|向|使用|进行|发起|调用|去|帮我|直接)*(?:对外|外部|产品助手|产品bot|外询|咨询|转询|转问|问其他|发给|转给|外发|询问|联系|转发|外传|发送到)|localonly|onlylocal|(?:donot|dont|never)(?:consult|ask|contact|relay|forward|send)`)
	// Mask benign Chinese "...别" compounds (e.g. "分别", "特别", "个别", "差别", "天壤之别") with a
	// non-empty separator so bare "别" negations never match inside them and
	// adjacent runes never concatenate into accidental negations.
	benignBieCompound = regexp.MustCompile(`([分特个类区识辨甄鉴告级性派离差之])别`)
)

// OctoTurnRestrictions is shared by IM admission and rule preview.
// An explicit internal-only restriction leaves product policy unchanged.
// A general opt-out defaults to no consultation unless the user explicitly
// distinguishes product inquiries in the same instruction.
func OctoTurnRestrictions(question string) (noInternal, noExternal bool) {
	q := strings.ToLower(question)
	compact := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, q)
	clause := strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, q)
	qMasked := benignBieCompound.ReplaceAllString(q, "${1} ")
	compact = benignBieCompound.ReplaceAllString(compact, "${1}_")
	clause = benignBieCompound.ReplaceAllString(clause, "${1}_")
	if leadAlone.MatchString(compact) {
		return true, true
	}
	general := teamOptOut.MatchString(qMasked) || teamOptOut.MatchString(compact)
	return general || internalOptOut.MatchString(compact), forbidProduct.MatchString(compact) || forbidForwarding.MatchString(clause) || (general && !allowProductAfterRefusal.MatchString(q))
}
