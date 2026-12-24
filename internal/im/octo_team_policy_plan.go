package im

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

func octoAgentPolicy(channel *IMChannel, limits ...*types.CollaborationConfig) OctoTeamPolicy {
	policy, _ := resolveOctoAgentPolicy(channel, limits...)
	return policy
}

func resolveOctoAgentPolicy(
	channel *IMChannel, limits ...*types.CollaborationConfig,
) (OctoTeamPolicy, types.CollaborationPolicyResolution) {
	channelPolicy := OctoTeamPolicyFor(channel)
	policy := channelPolicy
	if channelPolicy.Mode == types.CollaborationModeOff {
		resolution, _ := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
			Surface: "im", Channel: channelPolicy.CollaborationConfig(),
		})
		return policy, resolution
	}
	var agent *types.CollaborationConfig
	anyLegacy := false
	currencyConflict := false
	for _, cfg := range limits {
		if cfg == nil {
			continue
		}
		if err := cfg.Validate(); err != nil || cfg.Mode == types.CollaborationModeOff {
			policy.Mode = types.CollaborationModeOff
			resolution, _ := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
				Surface: "im", Channel: channelPolicy.CollaborationConfig(),
				Agent: &types.CollaborationConfig{Mode: types.CollaborationModeOff},
			})
			return policy, resolution
		}
		if agent == nil {
			agent = &types.CollaborationConfig{Mode: types.CollaborationModeAuto}
		}
		if cfg.Mode == types.CollaborationModeRequired {
			agent.Mode = types.CollaborationModeRequired
		}
		if cfg.MaxConcurrency > 0 {
			if agent.MaxConcurrency == 0 || cfg.MaxConcurrency < agent.MaxConcurrency {
				agent.MaxConcurrency = cfg.MaxConcurrency
			}
		}
		timeout := cfg.TimeoutSeconds
		if cfg.PolicyVersion < types.CollaborationPolicyVersion {
			anyLegacy = true
			if timeout == 0 {
				timeout = types.CollaborationLegacyTimeoutSeconds
			}
		}
		if timeout > 0 && (agent.TimeoutSeconds == 0 || timeout < agent.TimeoutSeconds) {
			agent.TimeoutSeconds = timeout
		}
		if cfg.ModelCallLimit > 0 && (agent.ModelCallLimit == 0 || cfg.ModelCallLimit < agent.ModelCallLimit) {
			agent.ModelCallLimit = cfg.ModelCallLimit
		}
		if cfg.TokenLimit > 0 && (agent.TokenLimit == 0 || cfg.TokenLimit < agent.TokenLimit) {
			agent.TokenLimit = cfg.TokenLimit
		}
		if cfg.CostLimitMicros > 0 && (agent.CostLimitMicros == 0 || cfg.CostLimitMicros < agent.CostLimitMicros) {
			if agent.CostLimitMicros > 0 && agent.CostCurrency != cfg.CostCurrency {
				currencyConflict = true
			}
			agent.CostLimitMicros, agent.CostCurrency = cfg.CostLimitMicros, cfg.CostCurrency
		} else if cfg.CostLimitMicros > 0 && cfg.CostCurrency != agent.CostCurrency {
			currencyConflict = true
		}
	}
	if currencyConflict {
		policy.Mode = types.CollaborationModeOff
		resolution, _ := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
			Surface: "im", Channel: channelPolicy.CollaborationConfig(),
			Agent: &types.CollaborationConfig{Mode: types.CollaborationModeOff},
		})
		return policy, resolution
	}
	if agent != nil {
		if anyLegacy {
			agent.PolicyVersion = 0
		} else {
			agent.PolicyVersion = types.CollaborationPolicyVersion
		}
	}
	resolution, err := types.ResolveCollaborationPolicy(types.CollaborationPolicyInput{
		Surface: "im", Agent: agent, Channel: channelPolicy.CollaborationConfig(),
	})
	if err != nil {
		policy.Mode = types.CollaborationModeOff
		return policy, resolution
	}
	policy.Mode = resolution.View.Mode.Mode
	policy.MaxConcurrency = int(resolution.View.MaxConcurrency.Value)
	policy.TimeoutSeconds = int(resolution.View.TimeoutSeconds.Value)
	policy.PolicySources = map[string]string{
		types.CollaborationFieldMode:           resolution.View.Mode.Source,
		types.CollaborationFieldMaxConcurrency: resolution.View.MaxConcurrency.Source,
		types.CollaborationFieldTimeoutSeconds: resolution.View.TimeoutSeconds.Source,
	}
	return policy, resolution
}

// octoCollaborationPlan is called after transport authentication, membership
// checks and @-mention routing. Text may choose work, never a resource, sender,
// model, tool, cost policy or destination. A nil plan means a single-agent turn.
func octoCollaborationPlan(channel *IMChannel, msg *IncomingMessage, agent *types.CustomAgent,
	kbIDs []string, attachments ...types.MessageAttachment,
) (*types.CollaborationConfig, string) {
	if msg == nil || msg.Platform != platformOcto || channel == nil || agent == nil ||
		!agent.IsAgentMode() || agent.TenantID != channel.TenantID || len(kbIDs) == 0 ||
		(channel.AgentID != "" && channel.AgentID != agent.ID) {
		return nil, ""
	}
	policy, resolution := resolveOctoAgentPolicy(channel, agent.Config.Collaboration)
	if resolution.Config == nil {
		return nil, ""
	}
	preset := agent.Config.Collaboration
	disabled := policy.Mode == types.CollaborationModeOff
	// Ignore synthetic prompts for file-only messages and quoted attachments.
	if q, addressed := types.OctoAddressedQuestion(msg.Extra); addressed && strings.TrimSpace(q) == "" {
		return nil, ""
	}
	query := strings.TrimSpace(imQuestionText(msg))
	if query == "" || ((msg.FileKey != "" || msg.FileName != "") && query == fileOnlyQAContent(msg.FileName)) ||
		(msg.Quote != nil && msg.Quote.FileKey != "" && query == quotedFileOnlyQAContent(msg.Quote.FileName)) {
		return nil, ""
	}
	var reports types.MessageAttachments
	fileCount := -1 // Ordinary research can target authorized knowledge bases.
	if !disabled && (len(attachments) != 0 || msg.FileKey != "" || (msg.Quote != nil && msg.Quote.FileKey != "") ||
		teamFileReference.MatchString(query)) {
		if msg.MessageType != MessageTypeImage && (msg.Quote == nil || msg.Quote.NonTextType != "image") {
			reports = octoTeamInlineReports(attachments)
		}
		fileCount = len(reports)
	}
	intent := octoTeamIntentFor(query, len(kbIDs), fileCount, !disabled && policy.Mode == types.CollaborationModeRequired)
	// A configured roster describes available capabilities. Offer it to
	// the Lead on ordinary text turns, without eagerly spawning every seat.
	automaticRoster := policy.Mode == types.CollaborationModeAuto && fileCount < 0 &&
		!strings.HasSuffix(msg.UserID, "_bot") && !turnRestrictions(query).noInternal && !intent.explicit
	if intent.count < 2 && !automaticRoster {
		return nil, ""
	}
	if disabled {
		return nil, intent.notice("当前未启用多智能体协作，本次由主智能体单独回答。")
	}
	if fileCount >= 0 && fileCount < 2 {
		return nil, intent.notice("本轮没有可供团队分别完整读取的多份附件，本次由主智能体单独回答。")
	}
	unavailable := intent.notice("当前会话无法使用所选团队配置，本次由主智能体单独回答。")
	if preset.Validate() != nil {
		return nil, unavailable
	}
	effective := resolution.Config.Clone()
	sources := clonePolicySources(policy.PolicySources)
	if sources == nil {
		sources = map[string]string{}
	}
	cfg := &types.CollaborationConfig{
		Mode: types.CollaborationModeRequired, MaxConcurrency: policy.MaxConcurrency,
		TimeoutSeconds: policy.TimeoutSeconds, PolicySources: sources,
		ModelCallLimit: effective.ModelCallLimit, TokenLimit: effective.TokenLimit,
		CostLimitMicros: effective.CostLimitMicros, CostCurrency: effective.CostCurrency,
		PolicyVersion: effective.PolicyVersion, PolicyExplicit: effective.PolicyExplicit,
		PolicyOrigin: effective.PolicyOrigin,
	}
	for field, source := range effective.PolicySources {
		cfg.PolicySources[field] = source
	}
	if automaticRoster && (preset == nil || len(preset.Members) == 0) {
		// An automatic team with no saved roles lets the model
		// choose temporary tasks under the original grant, without pre-spawning.
		cfg.Mode = types.CollaborationModeAuto
	} else if preset != nil && len(preset.Members) > 0 {
		if fileCount >= 0 {
			// Inline files are only shared with inherited report workers.
			return nil, unavailable
		}
		// Templates are an administrator's assignment. Do not invent extra
		// members with inherited privileges just to satisfy a larger number.
		cfg.Members = preset.Clone().Members
		// An automatic roster is a menu, even when the user asks for a
		// particular number. Only the lead may choose the matching roles.
		if policy.Mode == types.CollaborationModeAuto {
			cfg.Mode = types.CollaborationModeAuto
		}
		for _, member := range cfg.Members {
			// An IM worker cannot borrow another agent's identity or a sandbox
			// skill binding. The runtime independently verifies these limits.
			if (member.AgentID != "" && member.AgentID != agent.ID) || len(member.SkillNames) != 0 {
				return nil, unavailable
			}
			for _, kb := range member.KnowledgeBaseIDs {
				if !slices.Contains(kbIDs, kb) {
					return nil, unavailable
				}
			}
		}
	} else {
		cfg.Members = intent.split(kbIDs)
	}
	if cfg.Validate() != nil {
		return nil, unavailable
	}
	if fileCount >= 2 && octoTeamReportBatches(cfg, reports) == nil {
		return nil, intent.notice("附件超出本次协作的读取范围，本次由主智能体单独回答。")
	}
	return cfg, ""
}

func clonePolicySources(source map[string]string) map[string]string {
	if len(source) == 0 {
		return nil
	}
	out := make(map[string]string, len(source))
	for key, value := range source {
		out[key] = value
	}
	return out
}

type octoTeamIntent struct {
	count     int
	explicit  bool
	requested bool
	reports   int
	byKB      bool
	product   []types.CollaborationMember
}

func (p octoTeamIntent) notice(text string) string {
	if p.requested {
		return text
	}
	return ""
}

var (
	// Disregard quoted examples, pasted code and Markdown replies. The parent
	// still receives the original question; only routing uses this projection.
	teamQuotedText = regexp.MustCompile(`(?m)^\s*>[^\n]*|“[^”]*”|「[^」]*」|『[^』]*』|"[^"]*"|\x60[^\x60]*\x60`)
	teamCount      = regexp.MustCompile(
		`([0-9]+|[零一二两三四五六七八九十]+|one|two|three|four|five|six|seven|eight|nine|ten)\s*` +
			`(?:个|位|名)?\s*(?:子?智能体|代理|agents?\b|路并行)`)
	teamCountPrefix = regexp.MustCompile(`(?:用|启动|开启|召集|请|让|派|叫|需要|组织|开|安排|分配|use|launch|ask|start|assign)\s*$`)
	teamCountAction = regexp.MustCompile(
		`^\s*(?:分别|独立|协同|并行|分工|调查|分析|调研|研究|完成|处理|对比|检索|来做|帮我|一起|to\s+|research|investigate|analy[sz]e)`)
	teamRequest = regexp.MustCompile(
		`(?:启动|开启|召集|使用|用|请|让|派|叫|要求|需要|启用|调用|组织|强制)\s*` +
			`(?:多(?:个)?(?:子?智能体|代理)|智能体协作|协作模式)` +
			`|^多智能体(?:协作)?(?:并行|分别|调研|调查|分析|[,，:：])` +
			`|(?:use|launch|ask|start)\s+(?:multiple\s+agents|multi[- ]agent)`)
	teamResearch = regexp.MustCompile(
		`对[比照]|比较|差异|异同|调[研查]|研究|检索|分析|评估|汇总|比对|总结|整合|梳理|生成|撰写|评审` +
			`|compare|contrast|research|analy[sz]e|summari[sz]e`)
	teamSingleDocument = regexp.MustCompile(
		`(?:单[个篇份]?|这[个篇份本]|一[个篇份本]|本)(?:文档|报告|文章|材料|文件|论文)` +
			`|(?:this|one|single)\s+(?:document|report|file)`)
	teamReports = regexp.MustCompile(
		`(多|[一二两三四五六七八九十\d]+)\s*(?:篇|份|个|本)\s*(?:报告|研报|文档|论文|文件)` +
			`|多(?:报告|研报|文档|论文|文件)|(?:(two|three|four|multiple|\d+)\s+)?(?:reports|documents|papers)\b`)
	teamKnowledge = regexp.MustCompile(
		`(?:跨|多个?|[二两三四五六七八九十2-9]+个?|不同|各个?|所有|全部)\s*(?:授权的?)?知识库` +
			`|(?:multiple|across|all|two|three|four|[2-9]+)\s+knowledge bases`)

	teamConcept = regexp.MustCompile(
		`(?:智能体|多代理)(?:协作|之间|分别)?(?:的)?(?:区别|差别|异同|差异|是什么意思|是什么|怎么|如何|能做什么|有什么)` +
			`|(?:如何|怎样|怎么|是否支持|最多能|是否允许|能否启用)[^，。！？\n]{0,20}智能体` +
			`|(?:支持|最多|上限|能用|可以用|可以使用|如何使用|怎样使用|能否使用|什么叫|什么是)[^，。！？\n]{0,20}智能体(?:吗|么|呢|协作吗|并发吗|并行吗|[？?]|$)` +
			`|(?:how many|what (?:are|is)|difference between|support for|do you support|can i use)[^?.\n]{0,50}agents?\b`)
	teamFileReference = regexp.MustCompile(
		`(?i)附件|(?:这些|上述|以上|下列|这几|这[两三四五六七八九十\d]|已上传的?)\s*(?:份|个|篇)?(?:报告|文件|文档|研报|材料|论文)` +
			`|(?:these|attached|uploaded)\s+(?:reports|documents|files|papers)`)
)

func octoTeamCount(text string) int {
	switch strings.TrimLeft(text, "0") {
	case "1", "一", "one":
		return 1
	case "2", "二", "两", "two":
		return 2
	case "3", "三", "three":
		return 3
	case "", "零":
		return 0
	}
	return 4
}

// Only explicit counts, attachment allocation and required mode need this projection.
// Ordinary auto turns let the Lead choose without a prescribed headcount.
func octoTeamIntentFor(query string, kbCount, fileCount int, required bool) octoTeamIntent {
	text := strings.ToLower(strings.TrimSpace(teamQuotedText.ReplaceAllString(query, " ")))
	var intent octoTeamIntent
	if text == "" || turnRestrictions(text).noInternal || (!required && teamConcept.MatchString(text)) {
		return intent
	}
	// A mention of a number alone is not an instruction to spend that many
	// workers (for example, a question comparing two agent configurations).
	if m := teamCount.FindStringSubmatchIndex(text); m != nil &&
		(teamCountPrefix.MatchString(text[:m[0]]) || teamCountAction.MatchString(text[m[1]:]) ||
			strings.HasSuffix(text[m[0]:m[1]], "路并行")) {
		intent.count = octoTeamCount(text[m[2]:m[3]])
		intent.explicit = true
		if intent.count < 2 {
			return octoTeamIntent{}
		}
	}
	intent.requested = required || intent.explicit || teamRequest.MatchString(text)
	research := teamResearch.MatchString(text)
	if fileCount >= 2 {
		if !intent.requested && (!research || teamSingleDocument.MatchString(text)) {
			return octoTeamIntent{}
		}
		intent.reports = fileCount
		if !intent.explicit {
			intent.count = 4
		}
		intent.count = min(intent.count, fileCount)
		return intent
	}
	if research {
		if match := teamReports.FindStringSubmatch(text); match != nil {
			intent.reports = octoTeamCount(match[1] + match[2])
			if match[1] == "多" || match[2] == "multiple" || (match[1] == "" && match[2] == "") {
				intent.reports = 2
			}
		} else if n := strings.Count(text, "报告"); n > 1 {
			intent.reports = min(n, 4)
		}
		if intent.reports < 2 && teamSingleDocument.MatchString(text) && !intent.requested {
			return octoTeamIntent{}
		}
		intent.byKB = kbCount > 1 && (teamKnowledge.MatchString(text) || strings.Count(text, "知识库") > 1)
		for _, role := range octoProductRoles {
			if role.scope.MatchString(text) {
				intent.product = append(intent.product, role.member)
			}
		}
	}
	if !intent.explicit {
		switch {
		case len(intent.product) > 1:
			intent.count = len(intent.product)
		case intent.reports > 1:
			intent.count = intent.reports
		case intent.byKB:
			intent.count = min(kbCount, 4)
		case intent.requested:
			intent.count = 2

		}
	}
	return intent
}

var octoProductRoles = []struct {
	scope  *regexp.Regexp
	member types.CollaborationMember
}{
	{regexp.MustCompile(`(?:客户|用户)(?:反馈|意见|评价)|customer feedback`), types.CollaborationMember{
		Name: "feedback", Role: "梳理客户反馈中的主要需求、痛点和对应证据。",
	}},
	{regexp.MustCompile(`(?:产品|业务|运营)(?:数据|指标)|product data`), types.CollaborationMember{
		Name: "product_data", Role: "分析产品指标、时间变化和数据局限，标明统计口径。",
	}},
	{regexp.MustCompile(`竞品|竞争对手|competitor`), types.CollaborationMember{
		Name: "competitors", Role: "核对竞品差异和可借鉴做法，说明来源与可比性。",
	}},
	{regexp.MustCompile(`产品(?:策略|战略)|product strategy`), types.CollaborationMember{
		Name: "strategy", Role: "评估产品策略的优先级、执行成本、风险和验证指标。",
	}},
}

func (p octoTeamIntent) split(kbIDs []string) []types.CollaborationMember {
	out := make([]types.CollaborationMember, p.count)
	roles := [...]string{"梳理事实、需求和主要证据", "独立核对事实、反例和风险", "对比备选方案和取舍", "提出可执行的建议和验证步骤"}
	for i := range out {
		switch {
		case len(p.product) >= 2 && i < len(p.product):
			out[i] = p.product[i]
		case len(p.product) < 2 && p.reports >= 2 && i < p.reports:
			out[i] = types.CollaborationMember{
				Name: fmt.Sprintf("report_%d", i+1),
				Role: fmt.Sprintf("负责原材料中从第 %d 份起、每 %d 份取一份的分组。收到已分配的附件时，逐份分析全部附件，提取可比较的指标、结论和出处。", i+1, p.count),
			}
		case p.byKB && len(p.product) < 2 && p.reports < 2 && p.count <= len(kbIDs):
			out[i] = types.CollaborationMember{
				Name: fmt.Sprintf("research_%d", i+1),
				Role: "在分配的知识库内独立检索，给出结论、依据与未能证实的内容。",
			}
			// Partition all live grants without trusting names or IDs in text.
			for j := i; j < len(kbIDs); j += p.count {
				out[i].KnowledgeBaseIDs = append(out[i].KnowledgeBaseIDs, kbIDs[j])
			}
		default:
			out[i] = types.CollaborationMember{
				Name: fmt.Sprintf("analyst_%d", i+1),
				Role: fmt.Sprintf("若原问题列出多个独立事项，负责第 %d 项。未分项时，%s。", i+1, roles[i]),
			}
		}
	}
	return out
}
