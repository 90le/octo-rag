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

func asksForSource(q string) bool {
	if containsAny(q, "文件", "行号", "file ", "line number", "字段") &&
		(containsAny(q, "仓库", "github.com/", "repo ", "source file") || sourceFile.MatchString(q)) {
		return true
	}
	if sourceToolSetting(q) {
		q = sourceToolNames.Replace(q)
	}
	if containsAny(q, "如何实现", "怎么实现") && containsAny(q, "行号", "文件名", "哪个文件", "开关", "配置项") {
		return true
	}
	return containsAny(q,
		"源码", "代码", "source_browse", "函数", "接口实现", "具体实现", "实现细节", "调用链", "变量",
		"类定义", "类名", "方法名", "方法实现", "调用方法", "字段如何传递",
		"错误码", "堆栈", "栈追踪", "仓库里面", "仓库中", "仓库内",
		"source code", "function", "method", "class ", "implementation", "call stack", "stack trace",
		"error code", "repository",
	) || sourcePath.MatchString(q) || scriptLine.MatchString(q)
}

var clauseBoundary = regexp.MustCompile(`[。？?!！；;，,\n]|另外|以及|同时|并确认| and `)

// A follow-up asking for the file name or page number is still attribution.
// A separate clause asking for a current fact retains its proof obligations.
func locatesMentionOnly(q string) bool {
	if !documentLookup(q) {
		return false
	}
	for _, clause := range clauseBoundary.Split(q, -1) {
		if claimNeeds(clause) == 0 {
			continue
		}
		if !documentLookup(clause) || !containsAny(clause, "提到", "提及", "出自", "引用自", "来自", "mentions", "mentioned in") {
			return false
		}
	}
	return true
}

func documentLookup(q string) bool {
	// A source, release or integration claim can accompany a citation
	// request. A document mention cannot substitute for that proof.
	if containsAny(q, "仓库", "github.com/", "channel-octo", "octo-channel",
		"版本是什么", "版本是多少", "最新版本号", "更新了什么", "发布了什么", "是否支持", "是否兼容",
		"是否真的支持", "真正支持", "核实是否支持", "what is the latest version", "does it support") {
		return false
	}
	return sourceToolSetting(q) || containsAny(q, "哪个文件", "哪份文件", "哪些文件", "哪个文档", "哪份文档", "哪些文档",
		"哪一个文件", "哪一份文件", "哪篇文档", "哪篇报告", "哪份报告", "哪个附件",
		"文件名", "文件叫", "文件里", "文件中", "文档里", "文档中", "哪一页", "第几页", "资料出处", "原文出处",
		"which file", "which document", "what file", "what document", "file name", "filename")
}
