package types

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ArtifactType classifies a delivered or requested file artifact by format family.
type ArtifactType string

// Supported artifact type categories for file delivery matching.
const (
	ArtifactTypeDocument ArtifactType = "document"
	ArtifactTypeText     ArtifactType = "text"
	ArtifactTypeData     ArtifactType = "data"
	ArtifactTypeArchive  ArtifactType = "archive"
	ArtifactTypeMedia    ArtifactType = "media"
	ArtifactTypeCode     ArtifactType = "code"
)

// DeliveredTextFile represents a pure, path-free UTF-8 text artifact value.
type DeliveredTextFile struct {
	Name        string `json:"name"`
	Content     string `json:"content"`
	ContentType string `json:"content_type"`
}

// NamedArtifactInText matches file names with extensions in user prompts.
var NamedArtifactInText = regexp.MustCompile(`[\p{L}\p{N}_-][\p{L}\p{N}_.-]*\.[\p{L}\p{N}]{1,16}`)

// Require a delimiter after the number so "v1.0.2.pdf" stays a file name.
var artifactNumericInput = regexp.MustCompile(
	`((?:根据|基于|按照|针对|和|及)(?:(?:产品|软件)?版本号?\s+|(?:增长率|占比|比例|百分比)\s+))` +
		`(?:[vV]?[0-9]+(?:\.[0-9]+){1,3}|` +
		`[0-9]+\.[0-9]+[%％])(?:[\s，。；、,;]|$)`,
)

type fileSaveOnlyKey struct{}

// WithFileSaveOnly restricts this sink call to staging, including across IM
// adapters whose file DTO carries only the name, content and MIME type.
func WithFileSaveOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, fileSaveOnlyKey{}, true)
}

// FileSaveOnlyFromContext is a restriction, never a grant to persist a file.
func FileSaveOnlyFromContext(ctx context.Context) bool {
	only, _ := ctx.Value(fileSaveOnlyKey{}).(bool)
	return only
}

// ExplicitlyProhibitsFileDelivery reports whether the user explicitly forbade
// sending or exporting files (e.g. "不要发送文件", "只在沙箱保存", "do not send").
// Content or styling prohibitions inside a file-generation prompt (e.g. "不要灰白表格",
// "不要贴模糊旧图", "不要用传统模板", "禁止编造数据") must NOT trigger this guard.
func ExplicitlyProhibitsFileDelivery(text string) bool {
	text = strings.ToLower(text)
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("，。！？；,!?;\n", r)
	}) {
		clause = strings.TrimSpace(clause)
		if clause == "" {
			continue
		}
		if clause == "不要生成" {
			return true
		}
		for _, direct := range []string{
			"先不发", "暂不发", "暂时不发", "不发给", "不发我", "做好再说", "做好了再说",
			"不要创建文件", "不用创建文件", "不要保存文件", "不要持久化", "只留在沙箱", "仅留在沙箱", "仅限沙箱", "只存在沙箱", "只放在沙箱", "不保存", "不落盘",
			"保存在沙箱", "只在沙箱", "仅在沙箱", "仅保存", "只保存", "仅暂存", "只暂存", "不要暂存", "不暂存",
			"不要发到", "别发到", "不发送", "不导出", "不投递", "不上传", "不分享",
			"不要发文件", "不要发附件", "不用发文件", "不用发附件", "不发文件", "不发附件",
			"不要文件", "不用文件", "不需要文件", "无需文件",
			"不要附件", "不用附件", "不需要附件", "无需附件",
			"不要生成文件", "不要生成附件", "不用生成文件", "不需要生成文件", "无需生成文件",
			"不要输出文件", "不用输出文件", "禁止外发",
			"only save in sandbox", "keep in sandbox", "no file attachment",
		} {
			if strings.Contains(clause, direct) {
				return true
			}
		}
		negationText := strings.NewReplacer("分别", "", "区别", "", "特别", "", "按类别打包", "打包", "按类别逐件", "逐件").Replace(clause)
		negative := false
		for _, word := range []string{"不要", "不用", "不需要", "无需", "禁止", "别", "切勿", "请勿", "do not", "don't", "no need"} {
			if strings.Contains(negationText, word) {
				negative = true
				break
			}
		}
		if !negative {
			continue
		}
		for _, action := range []string{
			"发送", "发给", "发我", "发到", "发出来", "发出去", "发群", "外发",
			"传给", "传我", "传送", "给任何人", "给别人",
			"导出", "投递", "交付",
			"send", "attach", "deliver", "export",
		} {
			if strings.Contains(clause, action) {
				return true
			}
		}
		// Ambiguous verbs ("给我"/"公开"/"对外"/"分享"/"上传") and file-creation
		// verbs only prohibit file delivery when paired with an explicit
		// file/attachment object in the same clause, never on ordinary content
		// guidance such as "不要公开内部数据" or "不要用传统模板" or "不要发散".
		hasExplicitFileNoun := strings.Contains(clause, "文件") || strings.Contains(clause, "附件") ||
			strings.Contains(clause, "file") || strings.Contains(clause, "attachment")
		if hasExplicitFileNoun {
			for _, verb := range []string{
				"给我", "公开", "对外", "分享", "上传", "upload", "share",
				"写成", "存成", "存为", "创建", "生成",
				"不要发", "不用发", "不需要发", "无需发", "禁止发", "别发", "请勿发", "切勿发",
			} {
				if strings.Contains(clause, verb) {
					return true
				}
			}
		}
		// Handle concise trailing prohibitions such as "先不要发", "不要分享", or
		// "不要把文件发了", without falsely matching unrelated words ending in "发"
		// (e.g. "二次开发", "触发") or content guidance ("不要分享内部敏感数据").
		for _, trailing := range []string{
			"不要发", "别发", "不用发", "不需要发", "无需发", "请勿发", "切勿发",
			"不要发了", "别发了", "把文件发了", "把附件发了", "把它发了",
			"不要送", "别送",
			"不要分享", "别分享", "不用分享", "不需要分享", "无需分享", "请勿分享", "切勿分享", "禁止分享",
		} {
			if strings.HasSuffix(negationText, trailing) {
				return true
			}
		}
	}
	return false
}

// WantsFileDelivery identifies an explicit request before automatic artifact
// publication. It is deliberately conservative about negative requests.
func WantsFileDelivery(text string) bool { return ExplicitlyRequestsFile(text) }

// ExplicitlyProhibitsPersistence separates ephemeral work from saving a
// deliverable for later. A request to withhold sending alone is not enough.
func ExplicitlyProhibitsPersistence(text string) bool {
	// Avoid interpreting the last character of “分别保存” as “别保存”.
	text = strings.NewReplacer("分别保存", "保存", "按类别保存", "保存", "特别保存", "保存").Replace(strings.ToLower(text))
	for _, token := range []string{
		"只在沙箱", "仅在沙箱", "保存在沙箱", "只留在沙箱", "仅留在沙箱", "仅限沙箱", "只存在沙箱", "只放在沙箱",
		"不要持久化", "不持久化", "禁止持久化", "不要落盘", "不落盘", "only save in sandbox", "keep in sandbox",
		"do not persist", "don't persist", "no persistence",
		"不要保存", "不用保存", "不需要保存", "无需保存", "不保存", "别保存", "请勿保存", "切勿保存", "禁止保存",
		"不要留存", "不留存", "不要存储", "不存储", "do not save", "don't save", "no save",
	} {
		if strings.Contains(text, token) {
			return true
		}
	}
	return false
}

// WantsFileSaveOnly separates a request to keep new deliverables for later
// from an explicit sandbox-only or no-generation request. It grants no access.
func WantsFileSaveOnly(text string) bool {
	text = strings.ToLower(text)
	if ExplicitlyProhibitsPersistence(text) || !ExplicitlyProhibitsFileDelivery(text) {
		return false
	}
	if !HasFileKeyword(text) && !strings.Contains(text, "保存") && !strings.Contains(text, "暂存") {
		return false
	}
	for _, token := range []string{
		"do not create", "do not generate", "do not save", "don't create", "don't generate", "don't save",
	} {
		if strings.Contains(text, token) {
			return false
		}
	}
	text = strings.NewReplacer("分别", "", "区别", "", "特别", "", "按类别打包", "打包", "按类别逐件", "逐件").Replace(text)
	for _, neg := range []string{"不", "不要", "不用", "不需要", "无需", "禁止", "别", "切勿", "请勿"} {
		for _, verb := range []string{"生成", "创建", "输出", "保存", "暂存", "制作", "写成", "存成", "存为", "文件", "附件", "存储", "留存"} {
			if strings.Contains(text, neg+verb) {
				return false
			}
		}
	}
	for _, verb := range []string{
		"创建", "创建为", "创建成", "生成", "制作", "保存", "暂存", "存为", "存成", "写成",
		"写一份", "做一份", "做成", "整理成", "输出", "create", "generate", "save",
	} {
		if strings.Contains(text, verb) {
			return true
		}
	}
	return false
}

// WantsExplicitFileSend is used for group delivery, recognizing broad natural
// phrasings while still respecting explicit do-not-send prohibitions.
func WantsExplicitFileSend(text string) bool {
	if ExplicitlyProhibitsFileDelivery(text) {
		return false
	}
	if !ExplicitlyRequestsFile(text) {
		return false
	}
	lower := strings.ToLower(text)
	for _, word := range []string{
		"发送", "发给", "发我", "发到", "发出来", "发群", "放群", "请发", "传给", "传我", "给我",
		"投递", "导出", "下载", "打包", "出一份", "出份", "做一份", "做份", "写一份", "写份",
		"生成", "制作", "整理成", "做成", "转成", "输出",
		"send", "attach", "deliver", "export", "download", "generate", "create",
	} {
		if strings.Contains(lower, word) {
			return true
		}
	}
	return false
}

// HasNamedArtifact distinguishes a user's concrete selection from a generic
// request, so model links cannot silently add other files to that selection.
func HasNamedArtifact(text string) bool {
	// Only discount numbers explicitly presented as input data. A bare
	// "v1.0.2" or "123.001" may itself be the file selected by the user.
	if !strings.Contains(text, ".") {
		return false
	}
	return NamedArtifactInText.MatchString(artifactNumericInput.ReplaceAllString(text, "${1} "))
}

// FileDeliveryTargetText excludes source references before a conversion.
// Keep all output names and formats, including any named alongside the source.
func FileDeliveryTargetText(text string) string {
	if !strings.Contains(text, ".") {
		return text
	}
	cut := len(text)
	for _, verb := range []string{"创建为", "创建成", "存成", "存为", "写成", "转成", "转为", "转换为", "转换成", "整理成", "生成", "导出为"} {
		if i := strings.Index(text, verb); i >= 0 && i < cut {
			cut = i
		}
	}
	if cut == len(text) {
		return text
	}
	var out strings.Builder
	last := 0
	for _, span := range NamedArtifactInText.FindAllStringIndex(text[:cut], -1) {
		start, end := span[0], span[1]
		// The filename matcher also consumes adjacent Chinese characters.
		dot := start + strings.LastIndexByte(text[start:end], '.')
		extEnd := dot + 1
		for extEnd < end && isASCIIWordByte(text[extEnd]) {
			extEnd++
		}
		before, after := strings.TrimSpace(text[:start]), strings.TrimSpace(text[extEnd:cut])
		explicitTarget := false
		for _, sendVerb := range []string{"发送", "发给", "请发", "只发", "只发送", "传给", "发我", "给我", "导出", "交付"} {
			explicitTarget = explicitTarget || strings.HasSuffix(before, sendVerb)
		}
		if explicitTarget {
			continue
		}
		source := false
		for _, prefix := range []string{"参考", "根据", "基于", "按照", "分析", "解析", "总结", "解读"} {
			source = source || strings.HasSuffix(before, prefix)
		}
		for _, suffix := range []string{"的说明", "的内容", "里的", "中的"} {
			source = source || strings.HasPrefix(after, suffix)
		}
		if source {
			out.WriteString(text[last:start])
			out.WriteByte(' ')
			last = end
		}
	}
	if last == 0 {
		return text
	}
	out.WriteString(text[last:])
	return out.String()
}

// HasNamedDeliveryTarget distinguishes an output selection from an input reference.
func HasNamedDeliveryTarget(text string) bool {
	return HasNamedArtifact(FileDeliveryTargetText(text))
}

// WantsAllFiles is deliberately not interpreted as a directory-wide grant.
func WantsAllFiles(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{
		"所有文件", "全部文件", "所有附件", "全部附件", "所有产物", "全部产物", "所有输出", "全部输出", "发全部",
		"发所有", "all files", "every file", "everything",
	} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// containsOpenEndedCountSuffix detects Chinese plural count enumerations such as
// "等15种", "等 3 个", "等4份", or "等2类" without introducing a new regex.
func containsOpenEndedCountSuffix(text string) bool {
	rest := text
	for {
		idx := strings.Index(rest, "等")
		if idx < 0 {
			return false
		}
		rest = rest[idx+len("等"):]
		tail := strings.TrimLeftFunc(rest, unicode.IsSpace)
		digits := 0
		for digits < len(tail) && tail[digits] >= '0' && tail[digits] <= '9' {
			digits++
		}
		if digits == 0 {
			continue
		}
		after := strings.TrimLeftFunc(tail[digits:], unicode.IsSpace)
		r, _ := utf8.DecodeRuneInString(after)
		switch r {
		case '种', '个', '份', '类':
			return true
		}
	}
}

// IsOpenEndedMultiFileRequest reports whether the user asked for an open-ended
// set of multiple files (e.g. "包括不限于等15种文件类型", "生成报告、表格等文件"),
// where mentioning an example filename or format must not exclude other
// deliverables created in the same turn. Incidental topic phrases like
// "等内容", "等数据", "等级", "等一下", or substrings inside words ("fetch")
// must not trigger this bypass.
func IsOpenEndedMultiFileRequest(text string) bool {
	if WantsAllFiles(text) {
		return true
	}
	lower := strings.ToLower(text)
	if containsWordOrToken(lower, "etc") {
		return true
	}
	if containsOpenEndedCountSuffix(lower) {
		return true
	}
	for _, phrase := range []string{
		"不限于", "包括但不限于", "包括不限于",
		"等文件", "等附件", "等格式", "等文档", "等材料", "等产出", "等成品", "等报告", "等多种",
		"多个文件", "多个附件", "多种格式", "各类文件", "各类格式", "不同格式", "各种格式",
		"and more", "various formats", "multiple formats", "multiple files",
	} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// MatchesRequestedArtifactType checks whether a generated file matches the
// format(s) requested by the user. Supports all common document, web, media,
// archive, and code formats, plus direct extension mentions in the prompt.
func MatchesRequestedArtifactType(text, name string) bool {
	text, ext := strings.ToLower(text), strings.ToLower(path.Ext(name))
	if ext != "" {
		bareExt := strings.TrimPrefix(ext, ".")
		// Direct extension mention in user text (e.g. "html", ".html", "pptx", "svg", "yaml") always matches.
		if bareExt != "" && containsWordOrToken(text, bareExt) {
			return true
		}
	}
	// A format such as "pptx" or "PDF" narrows "slide deck". Other
	// explicitly requested formats (e.g. HTML and PPTX) still form a union.
	presentation := !containsWordOrToken(text, "pptx") && !containsWordOrToken(text, "pdf") &&
		(containsWordOrToken(text, "ppt") || containsWordOrToken(text, "powerpoint") ||
			containsWordOrToken(text, "presentation") || containsWordOrToken(text, "presentations") ||
			containsWordOrToken(text, "slide") || containsWordOrToken(text, "slides") ||
			containsWordOrToken(text, "deck") || strings.Contains(text, "演示文稿") || strings.Contains(text, "幻灯片"))
	if presentation {
		switch ext {
		case ".ppt", ".pptx", ".pdf", ".html", ".htm":
			return true
		}
	}
	categories := []struct {
		words []string
		exts  []string
	}{
		{[]string{"word", "docx", "doc"}, []string{".doc", ".docx", ".rtf"}},
		{[]string{"excel", "xlsx", "xls", "电子表格", "数据表"}, []string{".xls", ".xlsx", ".csv"}},
		{[]string{"pdf"}, []string{".pdf"}},
		{[]string{"pptx"}, []string{".pptx"}},
		{[]string{"html", "htm", "网页", "页面", "h5"}, []string{".html", ".htm"}},
		{[]string{"markdown", ".md", "md", "md文件", "md文档"}, []string{".md", ".markdown"}},
		{[]string{"txt", ".txt"}, []string{".txt"}},
		{[]string{"纯文本", "文本文件"}, []string{".txt", ".md"}},
		{[]string{"csv"}, []string{".csv"}},
		{[]string{"json"}, []string{".json"}},
		{[]string{"yaml", "yml"}, []string{".yaml", ".yml"}},
		{[]string{"xml"}, []string{".xml"}},
		{[]string{"svg", "矢量图"}, []string{".svg"}},
		{[]string{"压缩包", "打包", "归档", "zip", "tar", "archive"}, []string{".zip", ".tar", ".gz", ".tgz", ".7z", ".rar"}},
		{
			[]string{"图片", "png", "jpeg", "jpg", "webp", "gif", "image"},
			[]string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg"},
		},
		{[]string{"音频", "mp3", "wav", "audio"}, []string{".mp3", ".wav", ".m4a", ".ogg", ".flac"}},
		{[]string{"视频", "mp4", "video"}, []string{".mp4", ".mov", ".webm", ".mkv"}},
		{
			[]string{"代码", "脚本", "sql", "python", "script", "code"},
			[]string{
				".py",
				".js",
				".ts",
				".go",
				".sh",
				".sql",
				".java",
				".cpp",
				".c",
				".h",
				".css",
				".html",
				".json",
				".yaml",
				".yml",
				".jsx", ".tsx", ".vue", ".rs", ".rb", ".php", ".toml",
				".md", ".txt", ".zip", ".tar", ".gz", ".tgz",
			},
		},
	}
	found := presentation
	for _, category := range categories {
		if mentionsArtifactCategory(text, category.words...) {
			if slices.Contains(category.exts, ext) {
				return true
			}
			found = true
		}
	}
	if found {
		return false
	}

	// Tables and diagrams can describe a document's contents. Only infer
	// formats from them when the user has not specified a format above.
	table := strings.Contains(text, "表格")
	diagram := mentionsArtifactCategory(text, "图表", "流程图", "脑图", "思维导图", "chart", "diagram", "mindmap", "mind map")
	if !table && !diagram {
		return true
	}
	if table && slices.Contains([]string{".xls", ".xlsx", ".csv"}, ext) {
		return true
	}
	if diagram && slices.Contains([]string{
		".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg", ".html", ".htm", ".pdf", ".drawio", ".md", ".mmd",
	}, ext) {
		return true
	}
	return mentionsArtifactCategory(text, "报告", "文档", "方案", "总结", "汇报", "说明", "report", "document", "analysis") &&
		slices.Contains([]string{".docx", ".pdf", ".md", ".html", ".htm", ".pptx"}, ext)
}

func mentionsArtifactCategory(text string, words ...string) bool {
	for _, word := range words {
		if len(word) <= 3 && isASCIIAlnum(word) {
			if containsWordOrToken(text, word) {
				return true
			}
		} else if strings.Contains(text, word) {
			return true
		}
	}
	return false
}

func isASCIIAlnum(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// containsWordOrToken matches ASCII token without splitting another ASCII word
// (e.g. "html" matches "生成html和pptx", "html文件", ".html", but "md" does not match "cmd").
func containsWordOrToken(text, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; offset <= len(text)-len(token); {
		idx := strings.Index(text[offset:], token)
		if idx < 0 {
			return false
		}
		idx += offset
		leftOK := idx == 0 || !isASCIIWordByte(text[idx-1])
		rightIdx := idx + len(token)
		rightOK := rightIdx == len(text) || !isASCIIWordByte(text[rightIdx])
		if leftOK && rightOK {
			return true
		}
		offset = idx + len(token)
	}
	return false
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// MentionsArtifactName matches a concrete file name or relative path in the
// original user text. A suffix inside a different filename is not a selection.
// Common Chinese action words are accepted without requiring spaces.
func MentionsArtifactName(text, name string) bool {
	if name == "" || strings.ContainsAny(name, "\\\r\n\x00") {
		return false
	}
	for offset := 0; offset <= len(text)-len(name); {
		i := strings.Index(text[offset:], name)
		if i < 0 {
			return false
		}
		i += offset
		before, after := text[:i], text[i+len(name):]
		if artifactBoundary(before, true) && artifactBoundary(after, false) {
			return true
		}
		offset = i + len(name)
	}
	return false
}

func artifactBoundary(text string, before bool) bool {
	if text == "" {
		return true
	}
	var r rune
	if before {
		r, _ = utf8.DecodeLastRuneInString(text)
	} else {
		r, _ = utf8.DecodeRuneInString(text)
	}
	if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-/\\", r) {
		return true
	}
	if before {
		for _, word := range []string{"发送", "发给", "请发", "生成", "制作", "导出", "选择", "发", "和", "及", "与", "把", "将", "创建为", "创建成", "存为", "存成", "写成"} {
			if strings.HasSuffix(text, word) {
				return true
			}
		}
	} else {
		for _, word := range []string{"发给", "发我", "发送", "给我", "和", "与", "以及", "还有"} {
			if strings.HasPrefix(text, word) {
				return true
			}
		}
	}
	return false
}

// RequestsMultipleVersions reports whether the user asked for multiple versions
// of a generated deliverable in the same turn.
func RequestsMultipleVersions(text string) bool {
	text = strings.ToLower(text)
	for _, phrase := range []string{
		"两个版本", "两种版本", "两版", "多个版本", "不同版本", "多版本", "两份", "two versions",
		"multiple versions", "both versions",
	} {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

// HasFileKeyword reports whether a clause mentions a file or deliverable format.
func HasFileKeyword(clause string) bool {
	fileWords := []string{
		"文件", "附件", "压缩包", "电子表格", "表格", "数据表", "演示文稿", "幻灯片", "文档", "报告",
		"网页", "页面", "图片", "图表", "流程图", "脑图", "思维导图", "音频", "视频", "代码", "脚本", "清单",
		"markdown", ".md", "md", ".txt", "txt", ".csv", ".json", ".html", ".htm", ".zip", ".7z", ".rar", ".tar",
		".png", ".jpg", ".jpeg", ".webp", ".gif", ".svg", ".mp3", ".wav", ".mp4",
		".yaml", ".yml", ".xml", ".sql", ".py", ".js", ".ts",
		"pdf", "docx", "xlsx", "pptx", "ppt", "html", "htm", "svg", "csv", "json", "yaml", "zip",
		"word", "excel", "powerpoint", "attachment", "file", "slides", "slide", "deck", "report", "document",
	}
	for _, word := range fileWords {
		if len(word) <= 3 && isASCIIAlnum(word) {
			if containsWordOrToken(clause, word) {
				return true
			}
		} else if strings.Contains(clause, word) {
			return true
		}
	}
	return false
}

func hasDeliverableDeliveryRequest(clause string) bool {
	hasSend := false
	for _, phrase := range []string{
		"发给我", "发我", "发出来", "发到群", "传给我", "传我", "send me", "send it",
	} {
		if strings.Contains(clause, phrase) {
			hasSend = true
			break
		}
	}
	if !hasSend {
		return false
	}
	if HasFileKeyword(clause) {
		return true
	}
	for _, noun := range []string{"结果", "汇总", "整理", "清单", "正文", "报告"} {
		if strings.Contains(clause, noun) {
			return true
		}
	}
	return false
}

// Strip the subject of a how-to question, preserving a surrounding request
// such as "发送一份关于如何生成文件的 Markdown 文件".
func withoutFileHowToTopics(clause string) string {
	trimOne := func(text string, words ...string) string {
		for _, word := range words {
			if rest, ok := strings.CutPrefix(text, word); ok {
				return strings.TrimLeftFunc(rest, unicode.IsSpace)
			}
		}
		return text
	}
	var out strings.Builder
	start := 0
	for i := range clause {
		if i < start {
			continue
		}
		question := trimOne(clause[i:], "如何", "怎么", "怎样")
		if len(question) == len(clause)-i {
			continue
		}
		rest := trimOne(question, "创建", "新建", "生成", "写成", "存成", "存为")
		if rest == question {
			continue
		}
		rest = trimOne(rest, "一个", "一份", "个", "份")
		rest = trimOne(rest, "文件", "文档", "附件", "报告", "代码", "脚本", "表格", "网页", "页面",
			"markdown", ".md", "md", "txt", "pdf", "docx", "xlsx", "pptx")
		out.WriteString(strings.TrimSuffix(clause[start:i], "关于"))
		out.WriteByte(' ')
		start = len(clause) - len(rest)
	}
	if start == 0 {
		return clause
	}
	out.WriteString(clause[start:])
	return out.String()
}

// ExplicitlyRequestsFile reports whether the user explicitly asked for a file
// or deliverable without prohibiting file delivery.
func ExplicitlyRequestsFile(text string) bool {
	if ExplicitlyProhibitsFileDelivery(text) {
		return false
	}
	text = strings.ToLower(text)
	requestWords := []string{
		"发给", "发送", "发我", "发文件", "发附件", "发 markdown", "发md", "发 .md", "发群", "放群", "请发", "传给", "传我", "给我",
		"生成", "导出", "下载", "保存", "输出", "整理成", "整理一份", "做成", "做一份", "做份", "做一个", "做个",
		"创建为", "创建成", "存成", "存为", "写成",
		"写一份", "写份", "写个", "出一份", "出份", "转成", "制作", "打包", "归档", "投递",
		"send", "attach", "export", "download", "generate", "create",
		"save", "write", "make", "build", "produce", "render",
	}
	requested := false
	for _, clause := range strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune("，。！？；,!?;\n", r)
	}) {
		clause = withoutFileHowToTopics(clause)
		hasFile := HasFileKeyword(clause)
		hasRequest := false
		for _, word := range requestWords {
			hasRequest = hasRequest || strings.Contains(clause, word)
		}
		requested = requested || (hasFile && hasRequest) ||
			hasDeliverableDeliveryRequest(clause) ||
			strings.Contains(clause, "导出") || strings.Contains(clause, "export")
	}
	return requested
}
