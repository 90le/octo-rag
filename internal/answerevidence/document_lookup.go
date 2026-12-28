package answerevidence

import (
	"regexp"
	"strings"
)

// A source path is a stronger signal than a file suffix alone. Product names
// such as Node.js and Vue.js must still work in ordinary knowledge questions.
const sourceExtensions = "go|py|jsx|tsx|vue|java|rs|rb|php|c|cpp|cs|h|kt|scala|swift|sql"

var (
	sourcePath = regexp.MustCompile(`[\w.-]+[/\\][\w.-]+\.(?:js|ts|` + sourceExtensions + `)\b`)
	sourceFile = regexp.MustCompile(`\b[\w.-]+\.(?:` + sourceExtensions + `)\b`)
	scriptLine = regexp.MustCompile(`\b[\w.-]+\.(?:js|ts)\b.*(?:第\s*\d+\s*行|行号|line\s*\d+)`)
)

// The product's tool names can occur in questions about using the UI.
// Ignore only the name itself so "how is this tool implemented?" still
// requires evidence.
var sourceToolNames = strings.NewReplacer(
	"代码查询", "", "源码查询", "", "源码与文本检索", "", "source_browse", "",
)

func sourceToolSetting(q string) bool {
	return containsAny(q, "代码查询", "源码查询", "源码与文本检索", "source_browse") &&
		containsAny(q, "界面", "设置", "开关", "关闭", "关掉", "开启", "禁用", "启用", "勾选")
}

func explicitSource(q string) bool {
	if sourceToolSetting(q) {
		q = sourceToolNames.Replace(q)
	}
	q = strings.ReplaceAll(q, "错误代码", "错误码")
	if sourcePath.MatchString(q) || scriptLine.MatchString(q) || sourceFile.MatchString(q) ||
		containsAny(q, "源码", "源代码", "代码查询", "source_browse", "source code", "source file",
			"代码库", "代码中", "代码里", "看代码", "查代码", "查阅代码", "阅读代码", "读取代码", "检查代码",
			"代码实现", "代码位置", "inspect code", "read the code", "codebase") {
		return true
	}
	if containsAny(q, "行号", "文件名", "哪个文件", "哪一行", "which file", "line number", "开关", "配置项") &&
		containsAny(q, "如何实现", "怎么实现", "哪里实现", "implemented", "implementation of") {
		return true
	}
	return containsAny(q, "仓库", "github", "repo ", "repository") &&
		containsAny(q, "文件", "行号", "字段", "实现", "代码", "逻辑", "调用链", "错误码", "函数", "方法", "变量", "类定义",
			"file ", "implementation", "the code", "call stack", "function", "method", "class ", "logic", "inspect the repo")
}

func asksForSource(q string) bool {
	// An SDK function, error code or implementation detail alone is also
	// ordinary documentation vocabulary. Look for a request to inspect it.
	return explicitSource(q) || (containsAny(q, "函数", "方法", "变量", "类定义", "function", "method", "class ") &&
		containsAny(q, "如何实现", "怎么实现", "哪里实现", "在哪定义", "在哪里定义", "implemented", "implementation of"))
}

func isDocumentOrEditingClause(clause string) bool {
	clause = strings.ToLower(clause)
	if containsAny(clause,
		"作为当前版本", "以当前版本", "基于当前版本",
		"编辑", "修订", "改写", "复核", "草稿", "全文", "正文",
		"/workspace", ".md", ".docx", ".xlsx", ".pdf",
		"文件", "文档", "方案", "模板", "旧版", "v0.",
	) {
		return true
	}
	return containsAny(clause, "合同") && !containsAny(clause, "合同管理", "合同系统")
}

func splitLookupClauses(q string) []string {
	return clauseBoundary.Split(q, -1)
}

func (rules RepositoryRules) explicitRelease(q string) bool {
	// A documented API call such as release() is not a publication.
	q = strings.ReplaceAll(q, "release(", "(")
	if containsAny(q, "release", "changelog", "官方发布", "发布记录", "发行版本", "版本发布", "发布了什么") {
		return true
	}
	if rules.repositoryTarget(q) {
		return containsAny(q, "版本更新", "更新日志", "更新了什么", "更新内容", "发布版本",
			"发布说明", "发行说明", "发布日志", "最新发布")
	}
	for _, clause := range splitLookupClauses(q) {
		if isDocumentOrEditingClause(clause) {
			continue
		}
		if containsAny(clause, "版本更新", "更新日志", "更新了什么", "发布版本",
			"发布说明", "发行说明", "发布日志", "最新发布") {
			return true
		}
		if containsAny(clause, "更新内容") && !containsAny(clause, "输出更新内容") {
			return true
		}
	}
	return false
}

func (rules RepositoryRules) hasRepositoryHint(q string) bool {
	return containsAny(q, rules.RepositoryHints...) || (rules.IntegrationSuffix != "" && strings.Contains(q, rules.IntegrationSuffix))
}

func (rules RepositoryRules) repositoryTarget(q string) bool {
	return containsAny(q, "github", "仓库", "repository", "repo ", "官方发布", "官方最新", "官方版本") ||
		rules.hasRepositoryHint(q) ||
		len(rules.namedReleaseRepositories(q)) > 0
}

func (rules RepositoryRules) asksForRelease(q string, source bool) bool {
	if rules.explicitRelease(q) {
		return true
	}
	// A field in a manual is not a claim about the latest published build.
	// A citation request in another clause cannot waive verification.
	for _, clause := range splitLookupClauses(q) {
		broadVersion := containsAny(clause, "最新版", "版本号", "版本是什么", "版本是多少", "哪个版本", "latest version")
		currentVersion := containsAny(clause, "当前版本", "current version")
		if !broadVersion && !currentVersion {
			continue
		}
		if source || rules.repositoryTarget(q) {
			return true
		}
		// A request to locate a contract revision or edit a workspace draft
		// does not ask about the latest software release. Do not exempt a
		// contract management app.
		contractFile := rules.documentLookup(clause) && containsAny(clause, "合同最新版", "合同的最新版", "合同版本号")
		if isDocumentOrEditingClause(clause) || contractFile || containsAny(clause, "知识库", "文档", "手册", "说明书", "版本号字段",
			"查看版本号", "填写版本号", "documentation", "manual", "knowledge base") {
			continue
		}
		if broadVersion || containsAny(clause, "当前版本是什么", "当前版本是多少", "what is the current version") {
			return true
		}
	}
	return false
}

var clauseBoundary = regexp.MustCompile(`[。？?!！；;，,\n]|另外|以及|同时|并确认| and `)

// A follow-up asking for the file name or page number is still attribution.
// A separate clause asking for a current fact retains its proof obligations.
func (rules RepositoryRules) locatesMentionOnly(q string) bool {
	if !rules.documentLookup(q) {
		return false
	}
	for _, clause := range splitLookupClauses(q) {
		if rules.claimNeeds(clause) == 0 {
			continue
		}
		if !rules.documentLookup(clause) || !containsAny(clause, "提到", "提及", "出自", "引用自", "来自", "mentions", "mentioned in") {
			return false
		}
	}
	return true
}

func (rules RepositoryRules) documentLookup(q string) bool {
	// A source, release or integration claim can accompany a citation
	// request. A document mention cannot substitute for that proof.
	if rules.hasRepositoryHint(q) || containsAny(q, "仓库", "github.com/",
		"版本是什么", "版本是多少", "更新了什么", "发布了什么", "是否支持", "是否兼容",
		"是否真的支持", "真正支持", "核实是否支持", "what is the latest version", "does it support") {
		return false
	}
	// Troubleshooting an error code uses the manual. An explicit request
	// for the code path is still checked first by classifyNeeds.
	if containsAny(q, "错误码", "错误代码") && containsAny(q, "怎么处理", "如何处理", "怎么解决", "如何解决", "是什么意思") {
		return true
	}
	return sourceToolSetting(q) || containsAny(q, "哪个文件", "哪份文件", "哪些文件", "哪个文档", "哪份文档", "哪些文档",
		"哪一个文件", "哪一份文件", "哪篇文档", "哪篇报告", "哪份报告", "哪个附件",
		"文件名", "文件叫", "文件里", "文件中", "文档里", "文档中", "哪一页", "第几页", "资料出处", "原文出处",
		"which file", "which document", "what file", "what document", "file name", "filename")
}
