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

// A setting name alone is not a request to inspect source.
var sourceToolNames = strings.NewReplacer(
	"代码查询", "", "源码查询", "", "源码与文本检索", "", "source_browse", "",
)

func sourceToolSetting(q string) bool {
	if containsAny(q, "如何实现", "怎么实现", "哪里实现", "在哪定义", "在哪里定义", "源码实现", "代码实现",
		"implemented", "implementation") {
		return false
	}
	return containsAny(q, "代码查询", "源码查询", "源码与文本检索", "source_browse") &&
		containsAny(q, "界面", "设置", "开关", "关闭", "关掉", "开启", "禁用", "启用", "勾选")
}

func sourceInspectionText(q string) string {
	if sourceToolSetting(q) {
		q = sourceToolNames.Replace(q)
	}
	return strings.ReplaceAll(q, "错误代码", "错误码")
}

func hasLineNumberReference(s string) bool {
	for i := range s {
		rest, chinese := strings.CutPrefix(s[i:], "第")
		if !chinese {
			if i > 0 && (s[i-1] >= 'a' && s[i-1] <= 'z' || s[i-1] >= '0' && s[i-1] <= '9' || s[i-1] == '_') {
				continue
			}
			if !strings.HasPrefix(rest, "line ") && !strings.HasPrefix(rest, "line:") {
				continue
			}
			rest = rest[len("line "):]
		}
		rest = strings.TrimLeft(rest, " \t")
		tail := strings.TrimLeft(rest, "0123456789")
		if len(tail) < len(rest) && (!chinese || strings.HasPrefix(strings.TrimLeft(tail, " \t"), "行")) {
			return true
		}
	}
	return false
}

func containsEnglishWord(text string, words ...string) bool {
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r < 'a' || r > 'z' }) {
		for _, target := range words {
			if word == target {
				return true
			}
		}
	}
	return false
}

func isProseEditOrCreate(text string) bool {
	return containsAny(text, "翻译", "润色", "改写", "草稿", "模板", "示例", "写一个", "编写", "起草", "write a ") ||
		containsEnglishWord(text, "translate", "polish", "rewrite", "draft", "template", "example", "examples")
}

func hasDirectSourceFileCue(text string) bool {
	if hasLineNumberReference(text) || containsAny(text,
		"源码", "源代码", "代码查询", "代码实现", "代码位置", "代码逻辑", "源码实现",
		"解释", "分析", "审查", "审阅", "作用", "用途", "逻辑", "做什么", "干什么", "干嘛",
		"内容", "正文", "显示", "展示", "读一下", "看看", "content of", "show me",
		"what does", "how does",
		"确切实现", "具体实现", "如何实现", "怎么实现", "哪里实现", "在哪定义", "在哪里定义", "阅读", "读取",
		"哪个文件", "哪一行", "这一行", "第几行", "行号", "来自哪里", "变量", "函数", "方法", "类定义", "错误码", "调用链",
		"source code", "source file", "which file", "which line", "line ") {
		return true
	}
	return containsEnglishWord(text, "explain", "analyze", "review", "inspect", "read", "contents",
		"implemented", "implementation", "defined", "function", "method", "class")
}

func hasGenericSourceVerifyCue(text string) bool {
	return containsAny(text, "查阅", "查看", "检查", "核实", "核对") ||
		containsEnglishWord(text, "verify", "check")
}

func hasTrailingColonLine(s string, spans [][]int) bool {
	for _, sp := range spans {
		if sp[1]+1 < len(s) && s[sp[1]] == ':' && s[sp[1]+1] >= '0' && s[sp[1]+1] <= '9' {
			return true
		}
	}
	return false
}

func maskSpans(s string, spans ...[][]int) string {
	b := []byte(s)
	for _, group := range spans {
		for _, sp := range group {
			for i := sp[0]; i < sp[1]; i++ {
				b[i] = ' '
			}
		}
	}
	return string(b)
}

func hasExplicitCodeRepoCue(text string) bool {
	return hasLineNumberReference(text) || containsAny(text,
		"源码", "源代码", "代码查询", "代码实现", "代码位置", "代码逻辑", "源码实现", "代码库", "代码中", "代码里",
		"仓库", "github", "source_browse", "source code", "source file", "codebase",
		"行号", "哪一行", "第几行", "which file", "which line", "line number", "调用链")
}

func isWorkspaceOrDeliverableCreation(text string) bool {
	return containsAny(text,
		"/workspace/", "/tmp/", "沙箱", "工作区", "演示文稿", "幻灯片", "ppt", "pptx",
		"制作一份", "生成一份", "拆分模块化", "编写脚本", "写一个脚本", "写一份", "帮我写",
		"生成报表", "制作报告", "拼装", "导出为",
		"create a ", "write a ", "generate a ", "build a ")
}

func clauseContaining(s string, start, end int) string {
	lo := start
	for lo > 0 && !isMajorClauseBreakBefore(s, lo) {
		lo--
	}
	hi := end
	for hi < len(s) && !isMajorClauseBreakAt(s, hi) {
		hi++
	}
	return s[lo:hi]
}

func stripWorkspaceTempPaths(s string) string {
	b := []byte(s)
	for _, prefix := range []string{"/workspace/", "/tmp/", "/var/tmp/"} {
		for offset := 0; offset < len(b); {
			idx := strings.Index(string(b[offset:]), prefix)
			if idx < 0 {
				break
			}
			start := offset + idx
			end := start + len(prefix)
			for end < len(b) && isWorkspacePathByte(b[end]) {
				end++
			}
			for i := start; i < end; i++ {
				b[i] = ' '
			}
			offset = end
		}
	}
	return string(b)
}

func isWorkspacePathByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
		(c >= '0' && c <= '9') || c == '_' || c == '.' || c == '/' || c == '-'
}

func asksForExplicitSourceFile(q string) bool {
	// A link to a blob can name the repository for a release question.
	withoutURLs := explicitGitHubRepositoryURL.ReplaceAllString(sourceInspectionText(q), " ")
	if scriptLine.MatchString(strings.ReplaceAll(withoutURLs, "line:", "line ")) {
		return true
	}
	// Sandbox/workspace authoring tasks (e.g. creating /workspace/slides/build.py
	// or building an HTML deck with a script) are never GitHub source-repo
	// verification requests unless they also explicitly ask to inspect source code.
	withoutWorkspace := stripWorkspaceTempPaths(withoutURLs)
	pathSpans := sourcePath.FindAllStringIndex(withoutWorkspace, -1)
	fileSpans := sourceFile.FindAllStringIndex(withoutWorkspace, -1)
	if len(pathSpans) == 0 && len(fileSpans) == 0 {
		return false
	}
	if hasTrailingColonLine(withoutWorkspace, pathSpans) || hasTrailingColonLine(withoutWorkspace, fileSpans) {
		return true
	}
	// Evaluate surrounding intent without file path segments (e.g. examples/main.go).
	surrounding := maskSpans(withoutWorkspace, pathSpans, fileSpans)
	explicitCodeCue := hasExplicitCodeRepoCue(surrounding)
	if isWorkspaceOrDeliverableCreation(withoutURLs) && !explicitCodeCue {
		return false
	}
	if explicitCodeCue {
		return true
	}
	if len(pathSpans) > 0 {
		if hasDirectSourceFileCue(surrounding) || hasGenericSourceVerifyCue(surrounding) {
			return true
		}
		// A directory-qualified source path (e.g. src/auth.go) is itself an
		// unambiguous source target unless the prompt is purely translating,
		// editing, or drafting prose/examples.
		return !isProseEditOrCreate(surrounding)
	}
	// For bare filenames without a directory or line number (e.g. build.py in an
	// example list), require the inspection cue in the same clause as the file so
	// unrelated words in another bullet ("并在正文给出摘要") never misclassify.
	for _, sp := range fileSpans {
		clause := clauseContaining(surrounding, sp[0], sp[1])
		if isProseEditOrCreate(clause) {
			continue
		}
		if hasDirectSourceFileCue(clause) || hasGenericSourceVerifyCue(clause) {
			return true
		}
	}
	return false
}

func explicitGitHubSourceURL(q string) bool {
	urlSpans := explicitGitHubRepositoryURL.FindAllStringIndex(q, -1)
	if len(urlSpans) == 0 {
		return false
	}
	var blobSpans [][]int
	for _, sp := range urlSpans {
		link := q[sp[0]:sp[1]]
		path, fragment, _ := strings.Cut(link, "#")
		path, _, _ = strings.Cut(path, "?")
		_, file, blob := strings.Cut(path, "/blob/")
		if !blob || !sourcePath.MatchString(file) {
			continue
		}
		if len(fragment) >= 2 && (fragment[0] == 'l' || fragment[0] == 'L') && fragment[1] >= '0' && fragment[1] <= '9' {
			return true
		}
		blobSpans = append(blobSpans, sp)
	}
	if len(blobSpans) == 0 {
		return false
	}
	// Strip URL bytes once in O(n) and evaluate file-inspection cues.
	stripped := maskSpans(q, urlSpans)
	if hasDirectSourceFileCue(stripped) {
		return true
	}
	if !hasGenericSourceVerifyCue(stripped) {
		return false
	}
	if !asksForExplicitRepoRelease(stripped) {
		return true
	}
	// When the prompt also asks a release question in a separate clause
	// (e.g. "请查看 <blob>，另外核实最新版本号"), check whether the blob's own
	// clause carries a generic inspect verb without a release cue (O(n) scan).
	checkedEnd := -1
	for _, sp := range blobSpans {
		if sp[0] < checkedEnd {
			continue
		}
		lo := sp[0]
		for lo > 0 && !isMajorClauseBreakBefore(stripped, lo) {
			lo--
		}
		hi := sp[1]
		for hi < len(stripped) && !isMajorClauseBreakAt(stripped, hi) {
			hi++
		}
		checkedEnd = hi
		clause := stripped[lo:hi]
		if hasGenericSourceVerifyCue(clause) && !asksForExplicitRepoRelease(clause) {
			return true
		}
	}
	return false
}

func isMajorClauseBreakAt(s string, i int) bool {
	if strings.ContainsRune("。？?!！；;，,\n", firstRune(s[i:])) {
		return true
	}
	return strings.HasPrefix(s[i:], "另外") || strings.HasPrefix(s[i:], "同时") || strings.HasPrefix(s[i:], "并确认")
}

func isMajorClauseBreakBefore(s string, i int) bool {
	if strings.HasSuffix(s[:i], "另外") || strings.HasSuffix(s[:i], "同时") || strings.HasSuffix(s[:i], "并确认") {
		return true
	}
	for _, sep := range []string{"。", "？", "?", "!", "！", "；", ";", "，", ",", "\n"} {
		if strings.HasSuffix(s[:i], sep) {
			return true
		}
	}
	return false
}

func firstRune(s string) rune {
	for _, r := range s {
		return r
	}
	return 0
}

func asksForExplicitRepoSource(q string) bool {
	// A path segment such as implementation.go is not a request to inspect code.
	withoutURLs := explicitGitHubRepositoryURL.ReplaceAllString(q, " ")
	if explicitGitHubSourceURL(q) || asksForExplicitSourceFile(withoutURLs) {
		return true
	}
	text := sourceInspectionText(withoutURLs)
	// Asking for a file can be document attribution or a code location.
	if containsAny(text, "哪个文件", "which file") && hasCodeLocationCue(text) {
		return true
	}
	if hasSymbolDefinitionCue(text) || hasLineNumberReference(text) {
		return true
	}
	return containsAny(text,
		"源码", "源代码", "代码查询", "source_browse", "source code", "source file", "代码库", "代码中", "代码里",
		"看代码", "查代码", "查阅代码", "阅读代码", "读取代码", "检查代码", "代码实现", "代码位置",
		"inspect code", "read the code", "codebase", "如何实现", "怎么实现", "哪里实现", "在哪定义", "在哪里定义",
		"行号", "哪一行", "第几行", "line number", "which line", "类定义", "调用链",
		"class ", "call stack", "implementation", "implemented", "inspect the repo")
}

func hasSymbolDefinitionCue(text string) bool {
	if isProseEditOrCreate(text) {
		return false
	}
	hasDef := containsAny(text, "定义")
	hasSymbol := containsAny(text, "函数", "方法", "变量", "常量", "接口", "结构体", "类")
	if !hasDef || !hasSymbol {
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r < 'a' || r > 'z' }) {
			switch word {
			case "define", "defines", "defined", "definition":
				hasDef = true
			case "function", "method", "class", "struct", "interface", "symbol", "variable", "constant":
				hasSymbol = true
			}
		}
	}
	return hasDef && hasSymbol
}

func hasCodeLocationCue(text string) bool {
	if containsAny(text, "实现", "定义", "函数", "代码", "源码", "行号", "逻辑", "变量", "类定义") {
		return true
	}
	// Match words so "offline" and "opencode" do not imply "line" or "code".
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r < 'a' || r > 'z' }) {
		switch word {
		case "code", "source", "line", "function", "define", "defines", "defined", "implement", "implements", "implemented", "implementation":
			return true
		}
	}
	return false
}

func asksForExplicitRepoRelease(q string) bool {
	// A documented API call such as release() is not a publication.
	return containsAny(strings.ReplaceAll(q, "release(", "("), "release", "changelog", "github_release_lookup",
		"官方发布", "发布记录", "发行版本", "版本发布", "发布了什么", "版本更新", "更新日志", "更新了什么", "更新内容",
		"发布版本", "发布说明", "发行说明", "发布日志", "最新发布", "最新版", "版本号", "版本是什么", "版本是多少",
		"哪个版本", "当前版本", "latest version", "current version")
}

func (rules RepositoryRules) hasRepositoryHint(q string) bool {
	return containsAny(q, rules.RepositoryHints...) || (rules.IntegrationSuffix != "" && strings.Contains(q, rules.IntegrationSuffix))
}

func (rules RepositoryRules) explicitRepositoryTarget(q string) bool {
	explicit, _ := rules.namedReleaseTargets(q)
	return explicitGitHubRepositoryURL.MatchString(q) || rules.hasRepositoryHint(q) ||
		len(rules.namedChannelRepositories(q)) > 0 || len(explicit) > 0
}

func hasUnnamedRepoSourceCue(q string) bool {
	text := sourceInspectionText(q)
	if containsAny(text, "仓库", "源码", "源代码", "代码库", "代码中", "代码里",
		"查代码", "看代码", "查阅代码", "阅读代码", "读取代码", "检查代码", "github", "source_browse",
		"github_release_lookup", "source code", "repository", "codebase") {
		return true
	}
	if containsAny(text, "哪个文件", "which file") && hasCodeLocationCue(text) {
		return true
	}
	for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r < 'a' || r > 'z' }) {
		if word == "repo" || word == "repos" {
			return true
		}
	}
	return false
}

func (rules RepositoryRules) documentLookup(q string) bool {
	if rules.explicitRepositoryTarget(q) || asksForExplicitSourceFile(q) {
		return false
	}
	// Unnamed repository or release verification questions leave tool selection to the agent.
	if hasUnnamedRepoSourceCue(q) {
		return false
	}
	if asksForExplicitRepoRelease(q) && !rules.isPureDocumentAttribution(q) {
		return false
	}
	if containsAny(q, "错误码", "错误代码") && containsAny(q, "怎么处理", "如何处理", "怎么解决", "如何解决", "是什么意思") {
		return true
	}
	return sourceToolSetting(q) || hasDocumentAttributionCue(q)
}

func hasDocumentAttributionCue(q string) bool {
	return containsAny(q, "哪个文件", "哪份文件", "哪些文件", "哪个文档", "哪份文档", "哪些文档",
		"哪一个文件", "哪一份文件", "哪篇文档", "哪篇报告", "哪份报告", "哪个附件",
		"文件名", "文件叫", "文件里", "文件中", "文档里", "文档中", "哪一页", "第几页", "页码", "资料出处", "原文出处",
		"which file", "which document", "what file", "what document", "file name", "filename")
}

// isPureDocumentAttribution reports whether an unnamed-repo question asking
// about versions/releases is strictly locating a document or citation (e.g.
// "合同的最新版本在哪个文件" or "提到最新官方发布的是哪个文件"), rather than
// carrying a separate verification clause ("上面的答复来自哪个文件？另外请核实最新版本").
func (rules RepositoryRules) isPureDocumentAttribution(q string) bool {
	if !hasDocumentAttributionCue(q) || hasUnnamedRepoSourceCue(q) {
		return false
	}
	if containsAny(q, "核实", "核对", "版本是什么", "版本是多少", "更新了什么", "发布了什么",
		"是否支持", "是否兼容", "支持导出吗", "what is the latest version", "what is the current version",
		"does it support", "verify ") {
		return false
	}
	for _, major := range splitMajorClauses(q) {
		major = strings.TrimSpace(major)
		if major == "" {
			continue
		}
		if !hasDocumentAttributionCue(major) {
			return false
		}
		for _, sub := range strings.Split(minorClauseConjunctions.Replace(major), "\n") {
			sub = strings.TrimSpace(sub)
			if sub == "" || hasDocumentAttributionCue(sub) {
				continue
			}
			if !isNounListContinuation(sub) {
				return false
			}
		}
	}
	return true
}

var (
	majorClauseConjunctions = strings.NewReplacer("另外", "\n", "同时", "\n", "并确认", "\n")
	minorClauseConjunctions = strings.NewReplacer("以及", "\n", " and ", "\n")
)

func splitMajorClauses(q string) []string {
	return strings.FieldsFunc(majorClauseConjunctions.Replace(q), func(r rune) bool {
		return strings.ContainsRune("。？?!！；;，,\n", r)
	})
}

func hasDocumentMention(q string) bool {
	return hasDocumentAttributionCue(q) && containsAny(q,
		"提到", "提及", "出自", "引用自", "来自", "mentions", "mentioned in")
}

func isNounListContinuation(sub string) bool {
	if containsAny(sub, "核实", "核对", "确认", "查询", "是否", "吗", "呢", "什么", "多少", "怎样", "怎么", "如何", "哪", "几") {
		return false
	}
	for _, word := range strings.FieldsFunc(sub, func(r rune) bool { return r < 'a' || r > 'z' }) {
		switch word {
		case "what", "when", "where", "who", "why", "how", "which",
			"is", "are", "was", "were", "do", "does", "did", "can", "could", "has", "have", "will",
			"verify", "check", "confirm", "tell", "show", "explain":
			return false
		}
	}
	return true
}

// isPureMentionLookup checks whether a mention query keeps every major clause
// strictly within document attribution without smuggling an independent claim.
func (rules RepositoryRules) isPureMentionLookup(q string) bool {
	if !hasDocumentMention(q) || !rules.isPureDocumentAttribution(q) {
		return false
	}
	for _, major := range splitMajorClauses(q) {
		for _, sub := range strings.Split(minorClauseConjunctions.Replace(major), "\n") {
			sub = strings.TrimSpace(sub)
			if sub == "" || hasDocumentAttributionCue(sub) {
				continue
			}
			if rules.rawClaimNeeds(sub).needs != 0 {
				return false
			}
		}
	}
	return true
}
