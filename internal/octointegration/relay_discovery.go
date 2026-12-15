package octointegration

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
)

// Resolve only the opaque IDs returned by this caller's current authority.
// One scope lookup and bounded catalog reads avoid per-expert SQL round trips.
// Route revalidates the selected registration and permission after discovery.
func (s *RelayStore) relayCatalog(ctx context.Context, tenant uint64, scope string, ids []string) ([]relayRuleRow, string, error) {
	db := s.db.WithContext(ctx)
	var source Scope
	err := verifiedRelayScopes(db, tenant).Select("group_id").Where("id = ?", scope).Take(&source).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var catalog []relayRuleRow
	for batch := range slices.Chunk(ids, 128) {
		var rows []relayRuleRow
		err = db.Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND id IN ?", tenant, batch).Order("id").Find(&rows).Error
		if err != nil {
			return nil, "", err
		}
		catalog = append(catalog, rows...)
	}
	return catalog, source.GroupID, nil
}

func relayNormalized(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFKC.String(text)), " "))
}

var (
	relayTopicPrefix    = regexp.MustCompile("^(?:(?:请问一下|请问|请介绍一下|请介绍|请说明|帮我了解一下|我想了解|我想知道|想请教一下|介绍一下|什么是|负责解答|负责|解答|支持查询|关于)[ ,]*)+")
	relayTopicSuffix    = regexp.MustCompile("(?:是什么|有哪些|的含义|是啥|是指什么|吗|呢)$")
	relayTopicPrompt    = strings.NewReplacer("怎么", "", "如何", "", "怎样", "")
	relayShortQuery     = regexp.MustCompile(`(?:怎么|如何|怎样)查$`)
	relayShortCalc      = regexp.MustCompile(`(?:怎么|如何|怎样)算(?:的)?$`)
	relayGenericTopic   = regexp.MustCompile("^(?:配置|介绍|产品|使用|功能|咨询|知识|问题|方法|指南|设置|操作|支持|说明|管理|帮助|业务|数据|查询|主要|用途|作用|流程|步骤|原理|以及|与|和|的|及| )+$")
	relayTopicSeparator = regexp.MustCompile("[,、;。|:]+")
	relaySecondRequest  = regexp.MustCompile(`\?[^?]*[\p{L}\p{N}][^?]*\?|(?:[.,。?!] *| +)(?:另外|还有一个问题|顺便|再问|另一个问题|再帮|也请|同时帮)|(?:顺便问|另外问|再问一下)`)
)

// Match a small, closed vocabulary of intents, not a fuzzy similarity score.
// The complete subject must survive unchanged. Only equivalent verbs can
// move around it ("怎么配置同步任务" and "同步任务怎么设置").
var relayTopicIntents = []struct {
	intent string
	suffix *regexp.Regexp
	prefix *regexp.Regexp
}{
	{"去重", regexp.MustCompile(`(?:的)?去重(?:方式|方法|策略|规则)?$`), regexp.MustCompile(`^去重 *`)},
	{"用途", regexp.MustCompile(`(?:的)?(?:主要|具体)?(?:用途|作用|用处|有什么用途|有什么用处|有什么用|有什么作用|有何用途|有何作用|是做什么的|是干什么的|用来做什么|用来干什么)$`), nil},
	{"原理", regexp.MustCompile(`(?:的)?(?:工作原理|基本原理|原理|是?工作的|是?运作的)$`), nil},
	{"配置", regexp.MustCompile(`(?:的)?(?:配置|设置)(?:方法|步骤|流程)?$`), regexp.MustCompile(`^(?:配置|设置) *`)},
	{"查询", regexp.MustCompile(`(?:的)?(?:查询|查找|在哪里查|在哪查|查看)(?:方法|步骤)?$`), regexp.MustCompile(`^(?:查询|查找|查看) *`)},
	{"计算", regexp.MustCompile(`(?:的)?(?:计算方式|计算方法|计算)(?:的)?$`), regexp.MustCompile(`^计算 *`)},
}

func relayTopicIntent(topic string) (string, string) {
	for _, pattern := range relayTopicIntents {
		if suffix := pattern.suffix.FindStringIndex(topic); suffix != nil {
			return strings.TrimSpace(topic[:suffix[0]]), pattern.intent
		}
		if pattern.prefix != nil {
			if prefix := pattern.prefix.FindStringIndex(topic); prefix != nil {
				return strings.TrimSpace(topic[prefix[1]:]), pattern.intent
			}
		}
	}
	return topic, ""
}

// Normalize equivalent cross-source phrasing only when the operation and
// both parts of the subject agree. Never remove exclusions or version tokens.
var relayCrossSource = regexp.MustCompile(`^(?:不同|跨|多个|各)(媒体|渠道|平台)的?(.+)$`)

func relaySubject(s string) string {
	if m := relayCrossSource.FindStringSubmatch(s); m != nil {
		return "跨" + m[1] + m[2]
	}
	return s
}

func relayEquivalentTopic(a, b string) bool {
	if a == b {
		return true
	}
	subject, intent := relayTopicIntent(a)
	if intent == "" || utf8.RuneCountInString(subject) < 2 || relayGenericTopic.MatchString(subject) {
		return false
	}
	other, want := relayTopicIntent(b)
	return relaySubject(subject) == relaySubject(other) && intent == want
}

func (rule expertCapability) relayUnprefixedTopic(topic string) string {
	best := topic
	for _, name := range append([]string{rule.Name}, rule.Aliases...) {
		suffix, ok := strings.CutPrefix(topic, relayNormalized(name))
		if ok && len(suffix) < len(best) {
			best = suffix
		}
	}
	return strings.TrimLeft(best, " ,:的")
}

// Preserve the whole subject. A shared word, an arbitrary substring, or a
// sentence containing a second question must not authorize a new disclosure.
func relayTopicPhrase(text string) string {
	topic := strings.TrimRight(relayNormalized(text), "?!。 .")
	topic = relayTopicPrefix.ReplaceAllString(topic, "")
	topic = relayTopicSuffix.ReplaceAllString(topic, "")
	// Never parse the final character of nouns like 预算 or 调查 as a verb.
	topic = relayShortQuery.ReplaceAllString(topic, "查询")
	topic = relayShortCalc.ReplaceAllString(topic, "计算")
	return strings.TrimSpace(relayTopicPrompt.Replace(topic))
}

var (
	// Parenthesized aliases must be complete labels. Do not infer names from
	// arbitrary substrings, executable examples, URLs or unrelated sentences.
	relayLabel         = regexp.MustCompile(`^[a-z][a-z0-9_-]{1,31}$`)
	relayParenthetical = regexp.MustCompile(`^([^()]+)\(([^()]+)\)(?:的?(?:咨询|问题|相关问题|相关咨询|使用说明|知识))?$`)
	relayBriefQuestion = regexp.MustCompile(`(?:是做什么的|做什么|有什么用|是干什么的|的用途|的作用|用来做什么)$`)
	relayBareName      = regexp.MustCompile(`^[\p{Han}]{2,16}$`)
)

// A declared label with no other context only supports a definition or
// purpose question. It is never added to persistent aliases or permissions.
func (rule expertCapability) describesLabel(topic string) bool {
	name := strings.TrimSpace(relayBriefQuestion.ReplaceAllString(topic, ""))
	if relayGenericTopic.MatchString(name) || (!relayLabel.MatchString(name) && !relayBareName.MatchString(name)) {
		return false
	}
	parts := relayTopicSeparator.Split(relayNormalized(rule.Responsibility), -1)
	for _, p := range parts {
		title := strings.TrimSpace(p)
		pair := relayParenthetical.FindStringSubmatch(title)
		if pair != nil {
			title = strings.TrimSpace(pair[1])
			for _, short := range strings.Split(pair[2], "/") {
				if relayLabel.MatchString(name) && strings.TrimSpace(short) == name {
					return true
				}
			}
		}
		if name == title && (len(parts) > 1 || pair != nil || relayLabel.MatchString(name)) {
			return true
		}
	}
	return false
}

func (rule expertCapability) coversRelayTopic(topic string) bool {
	if rule.describesLabel(topic) {
		return true
	}
	if utf8.RuneCountInString(topic) < 4 || relayGenericTopic.MatchString(topic) {
		return false
	}
	if slices.ContainsFunc(rule.PositiveExamples, func(example string) bool {
		return relayEquivalentTopic(topic, relayTopicPhrase(example))
	}) {
		return true
	}
	for _, phrase := range relayTopicSeparator.Split(relayNormalized(rule.Responsibility), -1) {
		if relayEquivalentTopic(topic, relayTopicPhrase(phrase)) {
			return true
		}
	}
	return false
}

// Only short, self-contained requests for elaboration can use implicit
// history. No arbitrary suffix is allowed. Identity, recency, exclusivity
// and live authorization must be established separately by the channel.
var relayContinuation = regexp.MustCompile(
	`^(?:那|那么|所以|请|请问|麻烦)?[ ,]*(?:再|继续)?(?:` +
		`详细说说|详细说明|展开讲讲|展开说说|解释一下|补充一下|举个例子|举例说明|具体一点|还有呢|然后呢|接下来呢|下一步呢|具体步骤呢|` +
		`(?:上面提到的|刚才说的|这个|它|这一步|这个功能|这个问题|下一步|接下来)(?:具体)?` +
		`(?:(?:怎么|如何|怎样)(?:办|操作|做|配置|设置|用|使用|处理|解决)|有哪些限制|有什么限制|的依据是什么|有例子|有出处|有来源)` +
		`)(?:一下)?(?:呢|吗|么)?[?!.。]*$`)

// IsRelayContinuation checks phrasing and never chooses a product.
func IsRelayContinuation(text string) bool {
	if relayLocalOnly(text) {
		return false
	}
	return relayContinuation.MatchString(relayNormalized(text))
}
