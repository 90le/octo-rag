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
	relayTopicPrefix    = regexp.MustCompile("^(?:(?:请问|请介绍一下|请介绍|请说明|帮我了解一下|我想了解|我想知道|介绍一下|什么是|负责解答|负责|解答|支持查询|关于)[ ,]*)+")
	relayTopicSuffix    = regexp.MustCompile("(?:是什么|有哪些|的含义|是啥|是指什么|吗|呢)$")
	relayTopicPrompt    = strings.NewReplacer("怎么", "", "如何", "", "怎样", "")
	relayGenericTopic   = regexp.MustCompile("^(?:配置|介绍|产品|使用|功能|咨询|知识|问题|方法|指南|设置|操作|支持|说明|管理|帮助|业务|数据|查询|以及|与|和|的|及| )+$")
	relayTopicSeparator = regexp.MustCompile("[,、;。|:]+")
)

// Preserve the whole subject. A shared word, an arbitrary substring, or a
// sentence containing a second question must not authorize a new disclosure.
func relayTopicPhrase(text string) string {
	topic := strings.TrimRight(relayNormalized(text), "?!。 .")
	topic = relayTopicPrefix.ReplaceAllString(topic, "")
	topic = relayTopicSuffix.ReplaceAllString(topic, "")
	return strings.TrimSpace(relayTopicPrompt.Replace(topic))
}

func (rule RelayRule) coversRelayTopic(topic string) bool {
	if utf8.RuneCountInString(topic) < 4 || relayGenericTopic.MatchString(topic) {
		return false
	}
	if slices.ContainsFunc(rule.PositiveExamples, func(example string) bool {
		return topic == relayTopicPhrase(example)
	}) {
		return true
	}
	for _, phrase := range relayTopicSeparator.Split(relayNormalized(rule.Responsibility), -1) {
		if topic == relayTopicPhrase(phrase) {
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
