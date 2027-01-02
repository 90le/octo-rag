package format

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/netip"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// CardVersion15 is the AdaptiveCard schema version supported by Octo.
	CardVersion15 = "1.5"
	// CardProfileOctoV1 is the Octo display/compact AdaptiveCard wire profile.
	CardProfileOctoV1 = "octo/v1"
	// DefaultProgressMaxPayloadBytes caps serialized progress card payloads at 16 KiB.
	DefaultProgressMaxPayloadBytes = 16 << 10
	// MaxProgressTimelineRows caps rendered rows in the tool timeline section.
	MaxProgressTimelineRows = 10
	// MaxProgressDeliverableNames caps rendered file names in the file delivery section.
	MaxProgressDeliverableNames = 8
)

// ProgressDetailLevel controls rendering verbosity under normal and budget-constrained frames.
type ProgressDetailLevel string

// Supported progress detail levels for AdaptiveCard rendering.
const (
	ProgressDetailDetailed ProgressDetailLevel = "detailed"
	ProgressDetailCompact  ProgressDetailLevel = "compact"
	ProgressDetailMinimal  ProgressDetailLevel = "minimal"
)

// ProgressExpansion controls initial visibility of collapsible sections.
type ProgressExpansion string

// Supported initial expansion states for collapsible progress sections.
const (
	ProgressExpansionCollapsed ProgressExpansion = "collapsed"
	ProgressExpansionExpanded  ProgressExpansion = "expanded"
	ProgressExpansionAll       ProgressExpansion = "all"
)

// ProgressTimelineEntry represents one sanitized tool execution item.
type ProgressTimelineEntry struct {
	ToolName   string
	Label      string
	Status     string // "active" | "done" | "failed"
	DurationMs int64
	Retried    bool
}

// ProgressTeamMember represents one sanitized multi-agent member status row.
type ProgressTeamMember struct {
	Label  string
	Stage  string
	Status string // "active" | "done" | "failed"
}

// ProgressTeamSection represents the unified multi-agent collaboration section.
type ProgressTeamSection struct {
	TaskID       string
	Title        string
	Summary      string
	Detail       string
	Tone         string
	Members      []ProgressTeamMember
	CommandTitle string
	CommandHint  string
}

// ProgressFileSection represents the factual file delivery section.
type ProgressFileSection struct {
	Saved      int
	Staged     int
	Sent       int
	Failed     int
	Uncertain  int
	SaveFailed bool
	Names      []string
}

// ProgressCardInput is the pure, sanitized input for rendering an Octo progress card.
// Raw chain-of-thought text, tool arguments, tool outputs, retrieved snippets,
// and internal hostnames must never be passed here.
type ProgressCardInput struct {
	Mode        CardRenderMode
	ReasoningID string
	State       string // "reasoning" | "answering" | "completed" | "stopped" | "error"
	Elapsed     time.Duration
	DetailLevel ProgressDetailLevel
	Expansion   ProgressExpansion

	Step            int
	ThinkingSeconds int
	ThinkingChars   int
	OutputChars     int
	TTFTMs          int64
	ToolCallCount   int
	PendingQueue    int
	VisibleSources  int
	TeamReferences  int // <0 when unset
	TeamAttachments int // <0 when unset

	ActiveToolLabel string
	WaitingApproval bool
	ApprovalTextCmd bool
	PendingDelivery bool
	TimedOut        bool
	Quiet           bool
	StatusOverride  string
	ToneOverride    string
	Notice          string
	BackgroundNote  string

	Timeline []ProgressTimelineEntry
	Team     *ProgressTeamSection
	Files    *ProgressFileSection
}

// ProgressCardResult holds the rendered AdaptiveCard 1.5 payload and metadata.
type ProgressCardResult struct {
	Payload     map[string]any
	Plain       string
	State       string
	StatusLabel string
	StatusTone  string
	Summary     string
	Badge       string
	Fingerprint string
	DetailLevel ProgressDetailLevel
}

type progressActionItem struct {
	Tool        string
	Detail      string
	StatusGlyph string
	StatusTone  string
}

type progressPhaseGroup struct {
	ID      string
	Thought string
	Summary string
	Status  string
	Tone    string
	Kind    string // "" | "note"
	Actions []progressActionItem
}

// Approved chevron icon data URLs matching Octo server's inline_image whitelist
// byte-for-byte (encodeURIComponent encoding: %3D, %3A, %2F). Never build via
// url.PathEscape, which leaves =, :, / unescaped and causes HTTP 400 fallback
// from compact AdaptiveCard to flat display mode.
const (
	chevronDownURL = "data:image/svg+xml,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20width%3D%221em%22%20height%3D%221em%22%20viewBox%3D%220%200%2024%2024%22%3E%3Cpath%20fill%3D%22none%22%20stroke%3D%22%23a1a6ab%22%20stroke-linecap%3D%22round%22%20stroke-linejoin%3D%22round%22%20stroke-width%3D%222%22%20d%3D%22m6%209l6%206l6-6%22%2F%3E%3C%2Fsvg%3E"
	chevronUpURL   = "data:image/svg+xml,%3Csvg%20xmlns%3D%22http%3A%2F%2Fwww.w3.org%2F2000%2Fsvg%22%20width%3D%221em%22%20height%3D%221em%22%20viewBox%3D%220%200%2024%2024%22%3E%3Cpath%20fill%3D%22none%22%20stroke%3D%22%23a1a6ab%22%20stroke-linecap%3D%22round%22%20stroke-linejoin%3D%22round%22%20stroke-width%3D%222%22%20d%3D%22m18%2015l-6-6l-6%206%22%2F%3E%3C%2Fsvg%3E"
)

// progressToolLabels maps known safe tool names and progress stages to concise
// zh-CN action labels (without a leading "正在"). Unknown names are never echoed.
var progressToolLabels = map[string]string{
	// Knowledge & retrieval tools
	"search_knowledge":      "检索知识库",
	"knowledge_search":      "检索知识库",
	"grep_chunks":           "检索知识关键词",
	"list_documents":        "浏览文档列表",
	"read_document":         "阅读文档原文",
	"get_document_info":     "查看文档信息",
	"get_document_content":  "阅读文档原文",
	"list_knowledge_chunks": "查看知识分块",
	"get_related_documents": "查找相关文档",
	"wiki_search":           "检索知识百科",
	"wiki_read_page":        "阅读知识百科",
	"wiki_read_source_doc":  "精读源文档",
	"query_knowledge_graph": "查询知识图谱",
	"source_browse":         "浏览代码仓库",
	"github_release_lookup": "查询版本发布",
	"web_search":            "搜索网页",
	"web_fetch":             "读取网页",
	"image_analysis":        "查看图片内容",
	"query_understand":      "理解问题",
	"data_analysis":         "分析数据",
	"data_schema":           "查看数据结构",
	"database_query":        "查询数据库",
	"todo_write":            "更新任务清单",
	"read_skill":            "加载技能",
	"execute_skill_script":  "运行技能脚本",

	// Sandbox & artifact tools
	"list_sandbox_files":     "查看工作区文件",
	"read_sandbox_file":      "读取工作区文件",
	"write_sandbox_file":     "写入工作区文件",
	"edit_sandbox_file":      "编辑工作区文件",
	"shell_exec":             "运行沙箱命令",
	"shell_exec_async":       "提交后台任务",
	"deliver_artifact":       "交付文件",
	"deliver_text_file":      "交付文本文件",
	"octo_send_markdown":     "交付文档文件",
	"list_session_artifacts": "查看会话文件",

	// Octo business & channel tools
	"octo_knowledge_documents": "浏览文档列表",
	"octo_configuration":       "核对区域配置",
	"octo_knowledge_preview":   "准备知识变更预览",
	"octo_knowledge_confirm":   "处理知识变更确认",
	"octo_contacts":            "查找资料负责人",
	"octo_issues":              "处理知识反馈",
	"octo_report":              "生成知识报告",
	"octo_message_search":      "检索历史消息",

	// Fixed legacy progress stage keys
	"knowledge":      "检索知识库",
	"documents":      "阅读文档原文",
	"source":         "查阅授权资料",
	"configuration":  "核对区域配置",
	"preview":        "准备知识变更预览",
	"confirmation":   "处理知识变更确认",
	"contacts":       "查找资料负责人",
	"issues":         "处理知识反馈",
	"report":         "生成知识报告",
	"sandbox":        "准备独立工作区",
	"attachment":     "读取本轮附件",
	"shell":          "运行沙箱命令",
	"shell_async":    "提交后台任务",
	"workspace_edit": "编辑工作区文件",
	"save":           "交付文件",
	"relay":          "等待外部助手答复",
	"steer":          "融合补充说明",
	"answer":         "生成回复",
}

// ProgressToolLabel returns a fixed zh-CN action label for a known tool or stage.
// Unknown or untrusted tool identifiers always collapse to "执行工具" so arbitrary
// runtime strings can never leak into a progress card.
func ProgressToolLabel(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "执行工具"
	}
	if label, ok := progressToolLabels[trimmed]; ok {
		return label
	}
	return "执行工具"
}

// HasKnownProgressToolLabel reports whether name is in the fixed public tool label table.
func HasKnownProgressToolLabel(name string) bool {
	_, ok := progressToolLabels[strings.TrimSpace(name)]
	return ok
}

// SafeProgressText strips control characters, redacts credentials and private
// host/IP literals, collapses whitespace, and truncates to maxRunes runes.
func SafeProgressText(raw string, maxRunes int) string {
	if raw == "" || maxRunes <= 0 {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	spacePending := false
	for _, r := range raw {
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) || r == '\u2028' || r == '\u2029' || unicode.IsSpace(r) {
			if b.Len() > 0 {
				spacePending = true
			}
			continue
		}
		if spacePending {
			b.WriteByte(' ')
			spacePending = false
		}
		b.WriteRune(r)
	}
	normalized := b.String()
	if normalized == "" {
		return ""
	}
	out := redactProgressTokens(normalized)
	if out == "" {
		return ""
	}
	if utf8.RuneCountInString(out) <= maxRunes {
		return out
	}
	runes := []rune(out)
	if maxRunes <= 1 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-1]) + "…"
}

func redactProgressTokens(s string) string {
	fields := strings.Fields(s)
	if len(fields) == 0 {
		return ""
	}
	out := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		lower := strings.ToLower(tok)
		if lower == "bearer" && i+1 < len(fields) {
			out = append(out, "[REDACTED]")
			i++
			continue
		}
		out = append(out, redactSingleProgressToken(tok))
	}
	return strings.Join(out, " ")
}

func redactSingleProgressToken(tok string) string {
	lower := strings.ToLower(tok)
	// Redact URLs carrying embedded credentials or private hosts.
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		if u, err := url.Parse(tok); err == nil {
			if u.User != nil || isPrivateProgressHost(u.Hostname()) {
				return "[REDACTED]"
			}
		}
	}
	// Redact key=value / key:value secret assignments.
	for _, key := range []string{"api_key", "api-key", "apikey", "token", "secret", "password"} {
		if strings.HasPrefix(lower, key+"=") || strings.HasPrefix(lower, key+":") {
			return "[REDACTED]"
		}
	}
	// Strip outer punctuation when checking standalone hostnames / IP literals.
	core := strings.Trim(tok, ".,;:!?()[]{}<>\"'")
	if isPrivateProgressHost(core) || strings.EqualFold(core, "dsh") {
		return "[REDACTED]"
	}
	if looksLikeSecretPrefix(tok) || looksLikeSecretPrefix(core) {
		return "[REDACTED]"
	}
	// Redact embedded secret prefixes inside composite filenames/tokens (e.g. secret_bf_12345678.txt).
	for _, pfx := range []string{"sk-", "bf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-"} {
		if idx := strings.Index(lower, pfx); idx >= 0 && len(tok)-idx >= len(pfx)+6 {
			return "[REDACTED]"
		}
	}
	if idx := strings.Index(tok, "AKIA"); idx >= 0 && len(tok)-idx >= 20 {
		return "[REDACTED]"
	}
	return tok
}

func looksLikeSecretPrefix(tok string) bool {
	lower := strings.ToLower(tok)
	for _, pfx := range []string{"sk-", "bf_", "ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", "xoxb-", "xoxa-", "xoxp-", "xoxr-", "xoxs-"} {
		if strings.HasPrefix(lower, pfx) && len(tok) >= len(pfx)+6 {
			return true
		}
	}
	return strings.HasPrefix(tok, "AKIA") && len(tok) >= 20
}

func isPrivateProgressHost(raw string) bool {
	host := raw
	if h, _, ok := strings.Cut(host, ":"); ok && !strings.Contains(host, "]") {
		host = h
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return addr.IsPrivate() || addr.IsLoopback() || addr.IsLinkLocalUnicast()
}

// SafeProgressFilename extracts only the sanitized base filename (no directory paths).
func SafeProgressFilename(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	base := path.Base(normalized)
	if base == "." || base == "/" || base == ".." {
		return ""
	}
	return SafeProgressText(base, 64)
}

// DurationZh formats a duration into concise Chinese elapsed text.
func DurationZh(d time.Duration) string {
	secs := max(0, int(d.Seconds()))
	days := secs / 86400
	hours := (secs / 3600) % 24
	minutes := (secs / 60) % 60
	rest := secs % 60
	switch {
	case days > 0:
		return fmt.Sprintf("%d 天 %d 小时", days, hours)
	case hours > 0:
		return fmt.Sprintf("%d 小时 %d 分", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%d 分 %d 秒", minutes, rest)
	default:
		return fmt.Sprintf("%d 秒", rest)
	}
}

// CompactMs formats milliseconds compactly (e.g. "420ms", "1.2s", "1 分 5 秒").
func CompactMs(ms int64) string {
	if ms < 0 {
		return ""
	}
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	if ms < 60000 {
		return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
	}
	return DurationZh(time.Duration(ms) * time.Millisecond)
}

func formatCharCount(n int) string {
	if n < 0 {
		n = 0
	}
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func makeProgressActionItem(tool, detail, status string) progressActionItem {
	glyph, tone := "●", "Accent"
	switch status {
	case "done":
		glyph, tone = "✓", "Good"
	case "failed":
		glyph, tone = "!", "Attention"
	}
	return progressActionItem{
		Tool:        tool,
		Detail:      detail,
		StatusGlyph: glyph,
		StatusTone:  tone,
	}
}

func isTerminalProgressState(state string) bool {
	return state == "completed" || state == "stopped" || state == "error"
}

func normalizedProgressState(state string) string {
	switch state {
	case "reasoning", "answering", "completed", "stopped", "error":
		return state
	default:
		return "reasoning"
	}
}

// RenderProgressCard renders one Compact or Display AdaptiveCard 1.5 progress frame.
func RenderProgressCard(input ProgressCardInput) ProgressCardResult {
	return renderProgressCardWithLimits(input, MaxProgressTimelineRows, MaxProgressDeliverableNames, false)
}

// RenderProgressCardWithBudget renders a progress card guaranteed to fit within
// maxBytes (including extraOverheadBytes for optional reply/card_seq fields).
// It degrades gracefully by trimming timeline rows, pairing large team rosters,
// and finally switching to minimal mode. Returns ok=false only if even minimal
// mode cannot fit in maxBytes.
func RenderProgressCardWithBudget(input ProgressCardInput, maxBytes, extraOverheadBytes int) (ProgressCardResult, bool) {
	if maxBytes <= 0 || maxBytes > DefaultProgressMaxPayloadBytes {
		maxBytes = DefaultProgressMaxPayloadBytes
	}
	if extraOverheadBytes < 0 {
		extraOverheadBytes = 0
	}
	attempts := []struct {
		detail    ProgressDetailLevel
		maxRows   int
		maxFiles  int
		pairTeams bool
	}{
		{detail: input.DetailLevel, maxRows: MaxProgressTimelineRows, maxFiles: MaxProgressDeliverableNames, pairTeams: false},
		{detail: ProgressDetailDetailed, maxRows: 5, maxFiles: 4, pairTeams: false},
		{detail: ProgressDetailCompact, maxRows: 3, maxFiles: 2, pairTeams: true},
		{detail: ProgressDetailCompact, maxRows: 0, maxFiles: 0, pairTeams: true},
		{detail: ProgressDetailMinimal, maxRows: 0, maxFiles: 0, pairTeams: true},
	}
	for _, attempt := range attempts {
		candidate := input
		if attempt.detail != "" {
			candidate.DetailLevel = attempt.detail
		}
		res := renderProgressCardWithLimits(candidate, attempt.maxRows, attempt.maxFiles, attempt.pairTeams)
		raw, err := json.Marshal(res.Payload)
		if err == nil && len(raw)+extraOverheadBytes <= maxBytes {
			return res, true
		}
	}
	return ProgressCardResult{}, false
}

func renderProgressCardWithLimits(
	input ProgressCardInput,
	maxTimelineRows int,
	maxFileNames int,
	pairLargeTeam bool,
) ProgressCardResult {
	state := normalizedProgressState(input.State)
	terminal := isTerminalProgressState(state)
	mode := input.Mode
	if mode != CardModeDisplay {
		mode = CardModeCompact
	}
	detailLevel := input.DetailLevel
	if detailLevel == "" {
		detailLevel = ProgressDetailDetailed
	}
	expansion := input.Expansion
	if expansion == "" || terminal {
		expansion = ProgressExpansionCollapsed
	}

	// Stopped receipt is strictly minimal: zero steps, member names, or output counts.
	if state == "stopped" {
		return renderStoppedProgressCard(mode, detailLevel, input.StatusOverride, input.Notice)
	}

	thinkingChars := max(0, input.ThinkingChars)
	outputChars := max(0, input.OutputChars)
	step := max(0, input.Step)
	pendingQueue := max(0, input.PendingQueue)
	if pendingQueue > 99 {
		pendingQueue = 99
	}

	activeTools, failedTools := 0, 0
	for _, entry := range input.Timeline {
		switch entry.Status {
		case "active":
			activeTools++
		case "failed":
			failedTools++
		}
	}
	calls := max(max(0, input.ToolCallCount), len(input.Timeline))

	// Determine active phase kind for concise badge & default status line.
	hasThinkingSignal := !terminal && thinkingChars > 0 && outputChars == 0 && activeTools == 0 && state != "answering"
	actualKind := state
	if !terminal {
		switch {
		case activeTools > 0:
			actualKind = "tool"
		case state == "answering" || outputChars > 0:
			actualKind = "responding"
		case hasThinkingSignal:
			actualKind = "thinking"
		default:
			actualKind = "running"
		}
	}

	// Status line & tone.
	tone := "Accent"
	switch state {
	case "completed":
		tone = "Good"
	case "error":
		tone = "Attention"
	}

	status := ""
	switch {
	case input.StatusOverride != "":
		status = SafeProgressText(input.StatusOverride, 80)
		if validCardTone(input.ToneOverride) {
			tone = input.ToneOverride
		}
	case state == "completed":
		switch {
		case input.WaitingApproval:
			status, tone = "等待发起人确认", "Warning"
		case failedTools > 0:
			status, tone = "已回复，部分步骤未成功", "Warning"
		case input.VisibleSources > 0 && (input.Team == nil || len(input.Team.Members) == 0):
			status = fmt.Sprintf("已回复，引用 %d 个来源", input.VisibleSources)
		default:
			status = "回复已发送"
		}
	case state == "error":
		switch {
		case input.PendingDelivery:
			status, tone = "投递待确认", "Warning"
		case input.TimedOut:
			status, tone = "本次处理超时", "Attention"
		default:
			status, tone = "本次回复未完成", "Attention"
		}
	case actualKind == "tool":
		toolLabel := resolveActiveToolLabel(input.ActiveToolLabel, input.Timeline)
		if toolLabel != "" {
			status = "正在" + toolLabel
		} else {
			status = "正在执行工具"
		}
	case actualKind == "responding":
		if detailLevel == ProgressDetailDetailed && outputChars > 0 {
			status = fmt.Sprintf("正在生成回复（已输出 %s 字）", formatCharCount(outputChars))
		} else {
			status = "正在生成回复"
		}
	case actualKind == "thinking":
		status = "正在深度思考"
	default:
		status = "正在处理"
	}

	// Badge text (compact top-right status indicator).
	badge := ""
	if terminal {
		switch state {
		case "completed":
			badge = "已完成"
		case "error":
			badge = "未完成"
		}
	} else if detailLevel != ProgressDetailMinimal {
		switch {
		case step > 0:
			badge = fmt.Sprintf("第 %d 步", step)
		case actualKind == "thinking":
			badge = "思考中"
		case actualKind == "responding":
			badge = "输出中"
		case actualKind == "tool":
			badge = "执行中"
		}
	}

	// Quiet 45s reminder annotates only normal active progress, never overwrites alerts.
	notice := SafeProgressText(input.Notice, 160)
	if !terminal && input.Quiet && tone == "Accent" && utf8.RuneCountInString(status) <= 28 {
		status = "上次更新 · " + status
		tone = "Warning"
		if notice == "" {
			notice = "暂无新进度，仍在等待当前步骤返回"
		} else if !strings.Contains(notice, "暂无新进度") {
			notice = "暂无新进度 · " + notice
		}
	}

	// Approval / delivery / timeout default concise notices when not already supplied.
	if notice == "" {
		switch {
		case state == "completed" && input.WaitingApproval:
			if input.ApprovalTextCmd {
				notice = "请按回复中的确认命令操作，变更结果以最新回复为准"
			} else {
				notice = "请查看确认卡或最新回复，变更结果以最新回复为准"
			}
		case state == "error" && input.PendingDelivery:
			notice = "正在核对原答复的送达状态，请勿重复提交"
		case state == "error" && input.TimedOut:
			notice = "未确认本轮结果，请先核对会话中的回复和附件"
		}
	}

	// Build single-line summary bar (concise, only non-empty metrics).
	elapsedText := "已用时 " + DurationZh(input.Elapsed)
	summaryParts := []string{elapsedText}
	if detailLevel == ProgressDetailDetailed && input.TTFTMs > 0 {
		summaryParts = append(summaryParts, "首字 "+CompactMs(input.TTFTMs))
	}
	if detailLevel != ProgressDetailMinimal && step > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("第 %d 步", step))
	}
	if calls > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d 次工具", calls))
	}
	if !terminal && pendingQueue > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("排队中 %d 条", pendingQueue))
	}
	if input.Files != nil {
		if input.Files.Sent > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("已发 %d 个文件", input.Files.Sent))
		} else if input.Files.Saved > 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("已保存 %d 个文件", input.Files.Saved))
		}
	}
	if state == "completed" && input.Team != nil {
		if input.TeamReferences >= 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("引用 %d 条", input.TeamReferences))
		}
		if input.TeamAttachments >= 0 {
			summaryParts = append(summaryParts, fmt.Sprintf("附件 %d 个", input.TeamAttachments))
		}
	}
	summary := strings.Join(summaryParts, " · ")

	// Build up to 4 collapsible sections (rendered only when non-empty).
	var groups []progressPhaseGroup
	if detailLevel != ProgressDetailMinimal {
		// 1. 实时动态 (active + detailed only; numeric counters & safe fixed notes only).
		if detailLevel == ProgressDetailDetailed && !terminal {
			var liveActions []progressActionItem
			if thinkingChars > 0 {
				tSec := ""
				if input.ThinkingSeconds > 0 {
					tSec = "已思考 " + DurationZh(time.Duration(input.ThinkingSeconds)*time.Second) + "，"
				}
				tStatus := "active"
				if outputChars > 0 || activeTools > 0 {
					tStatus = "done"
				}
				liveActions = append(liveActions, makeProgressActionItem(
					"深度思考",
					fmt.Sprintf("深度思考：%s%s 字符", tSec, formatCharCount(thinkingChars)),
					tStatus,
				))
			}
			if outputChars > 0 {
				liveActions = append(liveActions, makeProgressActionItem(
					"正在生成",
					fmt.Sprintf("正在生成：已输出 %s 字", formatCharCount(outputChars)),
					"active",
				))
			}
			if bg := SafeProgressText(input.BackgroundNote, 96); bg != "" {
				liveActions = append(liveActions, makeProgressActionItem("外部等待", bg, "active"))
			}
			if len(liveActions) > 0 {
				liveStatus := "进行中"
				switch actualKind {
				case "thinking":
					liveStatus = "思考中"
				case "responding":
					liveStatus = "输出中"
				}
				groups = append(groups, progressPhaseGroup{
					ID:      "pl",
					Thought: "实时动态",
					Status:  liveStatus,
					Tone:    "Accent",
					Actions: liveActions,
				})
			}
		}

		// 2. 工具执行 (recent up to maxTimelineRows with ✓ / ● / ! and durations).
		if len(input.Timeline) > 0 && maxTimelineRows > 0 {
			actions := buildTimelineActionItems(input.Timeline, calls, maxTimelineRows)
			groupStatus := fmt.Sprintf("已完成 %d", calls)
			groupTone := "Good"
			if activeTools > 0 {
				groupStatus = fmt.Sprintf("执行中 %d/%d", activeTools, calls)
				groupTone = "Accent"
			} else if failedTools > 0 {
				groupStatus = fmt.Sprintf("异常 %d/%d", failedTools, calls)
				groupTone = "Attention"
			}
			groups = append(groups, progressPhaseGroup{
				ID:      "pt",
				Thought: "工具执行",
				Status:  groupStatus,
				Tone:    groupTone,
				Actions: actions,
			})
		}

		// 3. 智能体分工 (unified section for multi-agent collaboration).
		if input.Team != nil && (len(input.Team.Members) > 0 || input.Team.CommandHint != "") {
			teamGroup := buildTeamSectionGroup(input.Team, pairLargeTeam)
			groups = append(groups, teamGroup)
		}

		// 4. 文件交付 (factual counts + sanitized filenames up to maxFileNames).
		if input.Files != nil && (input.Files.Saved > 0 || input.Files.SaveFailed || len(input.Files.Names) > 0) {
			groups = append(groups, buildFileSectionGroup(input.Files, !terminal, maxFileNames))
		}

		// Keep the compact toggle skeleton on active frames before the first
		// tool/team/file arrives so initial sendMessage exercises WAF/card
		// capability probing immediately; terminal frames with zero real
		// sections omit it to stay ultra-minimal.
		if !terminal && len(groups) == 0 {
			groups = append(groups, progressPhaseGroup{
				ID:      "ps",
				Thought: "处理状态",
				Actions: []progressActionItem{makeProgressActionItem("状态", status, "active")},
			})
		}
	}

	// Highlight actionable notices directly below summary when collapsed so users
	// never miss approval prompts, relay choices, delivery checks, or quiet alerts.
	visibleNotice := ""
	if notice != "" && (expansion == ProgressExpansionCollapsed || detailLevel == ProgressDetailMinimal || len(groups) == 0) {
		visibleNotice = notice
	}

	plainParts := []string{status, summary}
	if notice != "" {
		plainParts = append(plainParts, notice)
	}
	plain := strings.Join(plainParts, " · ")

	var body []any
	if mode == CardModeCompact {
		body = buildCompactCardBody(state, status, summary, badge, tone, groups, notice, visibleNotice, expansion, detailLevel == ProgressDetailMinimal)
	} else {
		displayMinimal := detailLevel == ProgressDetailMinimal ||
			(state == "completed" && tone == "Good" && input.Team == nil && (input.Files == nil || (!input.Files.SaveFailed && input.Files.Failed == 0 && input.Files.Uncertain == 0)))
		body = buildDisplayCardBody(state, status, summary, badge, tone, groups, notice, displayMinimal)
	}

	payload := map[string]any{
		"type":         17,
		"profile":      CardProfileOctoV1,
		"card_version": CardVersion15,
		"plain":        plain,
		"card": map[string]any{
			"type":    "AdaptiveCard",
			"version": CardVersion15,
			"body":    body,
		},
	}

	fp := computeProgressCardFingerprint(state, status, tone, badge, detailLevel, input, calls, notice, groups)

	return ProgressCardResult{
		Payload:     payload,
		Plain:       plain,
		State:       state,
		StatusLabel: status,
		StatusTone:  tone,
		Summary:     summary,
		Badge:       badge,
		Fingerprint: fp,
		DetailLevel: detailLevel,
	}
}

func renderStoppedProgressCard(mode CardRenderMode, detailLevel ProgressDetailLevel, statusOverride, noticeOverride string) ProgressCardResult {
	status := "任务已停止"
	if s := SafeProgressText(statusOverride, 64); s != "" {
		status = s
	}
	notice := "已提交的操作请核对原回执"
	if n := SafeProgressText(noticeOverride, 120); n != "" {
		notice = n
	}
	summary := notice
	badge := "已中断"
	tone := "Warning"
	plain := status + " · " + summary

	var body []any
	if mode == CardModeCompact {
		body = buildCompactCardBody("stopped", status, summary, badge, tone, nil, "", "", ProgressExpansionCollapsed, true)
	} else {
		body = buildDisplayCardBody("stopped", status, summary, badge, tone, nil, "", true)
	}
	payload := map[string]any{
		"type":         17,
		"profile":      CardProfileOctoV1,
		"card_version": CardVersion15,
		"plain":        plain,
		"card": map[string]any{
			"type":    "AdaptiveCard",
			"version": CardVersion15,
			"body":    body,
		},
	}
	key, _ := json.Marshal([]any{"stopped", status, summary, mode})
	sum := sha256.Sum256(key)
	return ProgressCardResult{
		Payload:     payload,
		Plain:       plain,
		State:       "stopped",
		StatusLabel: status,
		StatusTone:  tone,
		Summary:     summary,
		Badge:       badge,
		Fingerprint: hex.EncodeToString(sum[:]),
		DetailLevel: detailLevel,
	}
}

func resolveActiveToolLabel(explicit string, timeline []ProgressTimelineEntry) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		if HasKnownProgressToolLabel(trimmed) {
			return ProgressToolLabel(trimmed)
		}
		// Allow pre-localized safe Chinese label from our own table.
		for _, v := range progressToolLabels {
			if v == trimmed {
				return v
			}
		}
	}
	for i := len(timeline) - 1; i >= 0; i-- {
		if timeline[i].Status == "active" {
			return timelineEntryLabel(timeline[i])
		}
	}
	return ""
}

func timelineEntryLabel(e ProgressTimelineEntry) string {
	if e.Label != "" {
		for _, v := range progressToolLabels {
			if v == e.Label {
				return v
			}
		}
	}
	return ProgressToolLabel(e.ToolName)
}

func buildTimelineActionItems(timeline []ProgressTimelineEntry, totalCalls, maxRows int) []progressActionItem {
	omitted := max(0, len(timeline)-maxRows)
	extraOmitted := max(0, totalCalls-len(timeline))
	totalOmitted := omitted + extraOmitted
	slice := timeline
	if omitted > 0 {
		slice = timeline[len(timeline)-maxRows:]
	}
	actions := make([]progressActionItem, 0, len(slice)+1)
	if totalOmitted > 0 {
		actions = append(actions, makeProgressActionItem("历史记录", fmt.Sprintf("另有 %d 条更早记录", totalOmitted), "done"))
	}
	for _, item := range slice {
		label := timelineEntryLabel(item)
		detail := label
		if item.Retried {
			detail += "（重试后）"
		}
		if item.DurationMs > 0 {
			detail += " (" + CompactMs(item.DurationMs) + ")"
		}
		actions = append(actions, makeProgressActionItem(label, detail, item.Status))
	}
	return actions
}

func buildTeamSectionGroup(team *ProgressTeamSection, pairLarge bool) progressPhaseGroup {
	tone := "Accent"
	if validCardTone(team.Tone) {
		tone = team.Tone
	}
	var actions []progressActionItem
	members := team.Members
	step := 1
	if pairLarge && len(members) > 8 {
		step = 2
	}
	for i := 0; i < len(members); i += step {
		m := members[i]
		mLabel := SafeProgressText(m.Label, 48)
		mStage := SafeProgressText(m.Stage, 64)
		detail := mLabel
		if mStage != "" {
			detail = mLabel + " · " + mStage
		}
		status := m.Status
		if step == 2 && i+1 < len(members) {
			next := members[i+1]
			nLabel := SafeProgressText(next.Label, 48)
			nStage := SafeProgressText(next.Stage, 64)
			nDetail := nLabel
			if nStage != "" {
				nDetail = nLabel + " · " + nStage
			}
			detail = detail + "；" + nDetail
			if status == "failed" || next.Status == "failed" {
				status = "failed"
			} else if status == "active" || next.Status == "active" {
				status = "active"
			} else {
				status = "done"
			}
		}
		actions = append(actions, makeProgressActionItem(mLabel, detail, status))
	}
	if cmd := SafeProgressText(team.CommandHint, 160); cmd != "" {
		cmdTitle := SafeProgressText(team.CommandTitle, 48)
		if cmdTitle == "" {
			cmdTitle = "任务操作"
		}
		actions = append(actions, makeProgressActionItem(cmdTitle, cmdTitle+"："+cmd, "active"))
	}
	summaryParts := []string{}
	if t := SafeProgressText(team.Title, 64); t != "" {
		summaryParts = append(summaryParts, t)
	}
	if d := SafeProgressText(team.Detail, 120); d != "" {
		summaryParts = append(summaryParts, d)
	}
	return progressPhaseGroup{
		ID:      "pm",
		Thought: "智能体分工",
		Summary: strings.Join(summaryParts, " · "),
		Status:  SafeProgressText(team.Summary, 48),
		Tone:    tone,
		Actions: actions,
	}
}

func buildFileSectionGroup(f *ProgressFileSection, active bool, maxNames int) progressPhaseGroup {
	pending := max(0, f.Saved-f.Staged-f.Sent-f.Failed)
	unknown := f.Uncertain
	if !active {
		unknown = pending
	}
	sending := max(0, pending-unknown)

	// Factual delivery summary line (never overstates delivery).
	var summary string
	if f.Saved == 0 && f.SaveFailed {
		summary = "原件保存未确认，未发送附件"
	} else {
		if f.Staged > 0 && f.Staged == f.Saved {
			summary = fmt.Sprintf("已暂存 %d 份原件 · 按要求未发送", f.Staged)
		} else {
			summary = fmt.Sprintf("原件已保存 %d 份 · 平台已确认 %d 份", f.Saved, f.Sent)
			if f.Staged > 0 {
				summary += fmt.Sprintf(" · 仅暂存 %d 份", f.Staged)
			}
		}
		if f.Failed > 0 {
			summary += fmt.Sprintf(" · 发送失败 %d 份", f.Failed)
		}
		if unknown > 0 {
			summary += fmt.Sprintf(" · 发送待核实 %d 份", unknown)
		}
		if sending > 0 {
			summary += fmt.Sprintf(" · 发送中 %d 份", sending)
		}
		if f.SaveFailed {
			summary += " · 部分原件保存未确认"
		}
	}

	groupStatus, groupTone := fmt.Sprintf("已发 %d 份", f.Sent), "Good"
	switch {
	case f.Failed > 0:
		groupStatus, groupTone = fmt.Sprintf("失败 %d 份", f.Failed), "Attention"
	case f.SaveFailed:
		groupStatus, groupTone = "保存未确认", "Warning"
	case unknown > 0:
		groupStatus, groupTone = fmt.Sprintf("待确认 %d 份", unknown), "Warning"
	case sending > 0:
		groupStatus, groupTone = fmt.Sprintf("发送中 %d 份", sending), "Accent"
	case f.Staged > 0 && f.Staged == f.Saved:
		groupStatus, groupTone = fmt.Sprintf("已暂存 %d 份", f.Staged), "Good"
	case f.Sent == 0 && f.Saved > 0:
		groupStatus, groupTone = fmt.Sprintf("已保存 %d 份", f.Saved), "Accent"
	}

	var actions []progressActionItem
	limit := min(len(f.Names), max(0, maxNames))
	for _, rawName := range f.Names[:limit] {
		if safe := SafeProgressFilename(rawName); safe != "" {
			actions = append(actions, makeProgressActionItem("交付文件", safe, "done"))
		}
	}
	if len(f.Names) > limit && limit > 0 {
		actions = append(actions, makeProgressActionItem("交付文件", fmt.Sprintf("另有 %d 个文件", len(f.Names)-limit), "done"))
	}
	if len(actions) == 0 {
		rowStatus := "done"
		if f.Failed > 0 || f.SaveFailed {
			rowStatus = "failed"
		} else if sending > 0 || unknown > 0 {
			rowStatus = "active"
		}
		actions = append(actions, makeProgressActionItem("附件状态", summary, rowStatus))
	}

	return progressPhaseGroup{
		ID:      "pf",
		Thought: "文件交付",
		Summary: summary,
		Status:  groupStatus,
		Tone:    groupTone,
		Actions: actions,
	}
}

func validCardTone(tone string) bool {
	switch tone {
	case "Default", "Accent", "Good", "Warning", "Attention":
		return true
	default:
		return false
	}
}

func cardVisibilityTarget(elementID string, isVisible bool) map[string]any {
	return map[string]any{"elementId": elementID, "isVisible": isVisible}
}

func disclosureTargets(id string, expanded bool) []map[string]any {
	return []map[string]any{
		cardVisibilityTarget(id+"_details", expanded),
		cardVisibilityTarget(id+"_open", !expanded),
		cardVisibilityTarget(id+"_close", expanded),
	}
}

func cardToggleAction(title string, targets []map[string]any) map[string]any {
	return map[string]any{
		"type":           "Action.ToggleVisibility",
		"title":          title,
		"targetElements": targets,
	}
}

func cardTextBlock(text string, opts map[string]any) map[string]any {
	block := map[string]any{
		"type":    "TextBlock",
		"text":    text,
		"size":    "Default",
		"wrap":    true,
		"spacing": "Small",
	}
	for k, v := range opts {
		block[k] = v
	}
	return block
}

func cardColumn(width string, items []any) map[string]any {
	return map[string]any{
		"type":                     "Column",
		"width":                    width,
		"spacing":                  "Small",
		"verticalContentAlignment": "Center",
		"items":                    items,
	}
}

func cardColumnSet(columns []any, spacing string) map[string]any {
	if spacing == "" {
		spacing = "None"
	}
	return map[string]any{
		"type":    "ColumnSet",
		"spacing": spacing,
		"columns": columns,
	}
}

func cardContainer(items []any, opts map[string]any) map[string]any {
	c := map[string]any{
		"type":  "Container",
		"items": items,
	}
	for k, v := range opts {
		c[k] = v
	}
	return c
}

func cardChevronControls(
	id, label string,
	targets func(expanded bool) []map[string]any,
	double bool,
	initiallyExpanded bool,
) []any {
	out := make([]any, 0, 2)
	for _, expanded := range []bool{false, true} {
		prefix := "展开"
		suffix := "_open"
		iconURL := chevronDownURL
		if expanded {
			prefix = "收起"
			suffix = "_close"
			iconURL = chevronUpURL
		}
		title := prefix + label
		height := "14px"
		if double {
			height = "8px"
		}
		icon := map[string]any{
			"type":    "Image",
			"url":     iconURL,
			"altText": title,
			"size":    "Small",
			"width":   "14px",
			"height":  height,
			"spacing": "None",
		}
		action := cardToggleAction(title, targets(!expanded))
		if double {
			icon2 := map[string]any{
				"type":    "Image",
				"url":     iconURL,
				"altText": title,
				"size":    "Small",
				"width":   "14px",
				"height":  height,
				"spacing": "None",
			}
			out = append(out, cardContainer([]any{icon, icon2}, map[string]any{
				"id":           id + suffix,
				"isVisible":    expanded == initiallyExpanded,
				"spacing":      "None",
				"selectAction": action,
			}))
		} else {
			icon["id"] = id + suffix
			icon["isVisible"] = expanded == initiallyExpanded
			icon["selectAction"] = action
			out = append(out, icon)
		}
	}
	return out
}

func terminalHeaderParts(state, status, badge, tone string) (leftText, rightBadge string) {
	glyph := "✓ "
	if tone == "Warning" || tone == "Attention" || state == "stopped" || state == "error" {
		glyph = "! "
	}
	if state == "completed" && tone == "Good" && status == "回复已发送" {
		return "✓ 已完成", ""
	}
	leftText = glyph + status
	if badge != "" && !strings.Contains(leftText, badge) {
		if state == "completed" && tone != "Good" {
			return leftText, ""
		}
		rightBadge = badge
	}
	return leftText, rightBadge
}

func buildCompactCardBody(
	state, status, summary, badge, tone string,
	groups []progressPhaseGroup,
	note, visibleNotice string,
	expansion ProgressExpansion,
	minimal bool,
) []any {
	terminal := isTerminalProgressState(state)

	if minimal || len(groups) == 0 {
		var items []any
		if terminal {
			leftText, rightBadge := terminalHeaderParts(state, status, badge, tone)
			headerCols := []any{
				cardColumn("auto", []any{cardTextBlock(leftText, map[string]any{"color": tone, "weight": "Bolder", "size": "Default", "spacing": "None"})}),
				cardColumn("stretch", []any{}),
			}
			if rightBadge != "" {
				headerCols = append(headerCols, cardColumn("auto", []any{
					cardTextBlock(rightBadge, map[string]any{"color": tone, "isSubtle": true, "size": "Small", "spacing": "None"}),
				}))
			}
			items = []any{
				cardColumnSet(headerCols, "None"),
				cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "None"}),
			}
		} else {
			headerCols := []any{
				cardColumn("auto", []any{cardTextBlock("回复进度", map[string]any{"weight": "Bolder", "size": "Medium", "spacing": "None"})}),
				cardColumn("stretch", []any{}),
			}
			if badge != "" {
				headerCols = append(headerCols, cardColumn("auto", []any{
					cardTextBlock(badge, map[string]any{"color": tone, "isSubtle": true, "size": "Small", "spacing": "None"}),
				}))
			}
			items = []any{
				cardColumnSet(headerCols, "None"),
				cardTextBlock(status, map[string]any{"color": tone, "spacing": "Small"}),
				cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "None"}),
			}
		}
		if note != "" {
			items = append(items, cardTextBlock(note, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}))
		}
		return []any{
			cardContainer(items, map[string]any{"style": "emphasis", "bleed": true, "spacing": "None"}),
		}
	}

	outerExpanded := expansion != ProgressExpansionCollapsed
	singleGroup := len(groups) == 1
	childrenExpanded := expansion == ProgressExpansionAll || singleGroup
	const (
		outerID = "p"
		allID   = "pa"
	)

	allTargets := func(expanded bool) []map[string]any {
		targets := make([]map[string]any, 0, (len(groups)+1)*3+2)
		targets = append(targets, disclosureTargets(outerID, expanded)...)
		for _, g := range groups {
			targets = append(targets, disclosureTargets(g.ID, expanded)...)
		}
		targets = append(targets,
			cardVisibilityTarget(allID+"_open", !expanded),
			cardVisibilityTarget(allID+"_close", expanded),
		)
		return targets
	}

	var headerCols []any
	var rootItems []any
	if terminal {
		leftText, rightBadge := terminalHeaderParts(state, status, badge, tone)
		headerCols = []any{
			cardColumn("auto", []any{cardTextBlock(leftText, map[string]any{"color": tone, "weight": "Bolder", "size": "Default", "spacing": "None"})}),
			cardColumn("auto", cardChevronControls(outerID, "详情", func(exp bool) []map[string]any {
				return disclosureTargets(outerID, exp)
			}, false, outerExpanded)),
			cardColumn("stretch", []any{}),
		}
		if rightBadge != "" {
			headerCols = append(headerCols, cardColumn("auto", []any{
				cardTextBlock(rightBadge, map[string]any{"color": tone, "isSubtle": true, "size": "Small", "spacing": "None"}),
			}))
		}
		if !singleGroup {
			headerCols = append(headerCols, cardColumn("auto", cardChevronControls(allID, "全部详情", allTargets, true, expansion == ProgressExpansionAll)))
		}
		rootItems = []any{
			cardColumnSet(headerCols, "None"),
			cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "None"}),
		}
	} else {
		headerCols = []any{
			cardColumn("auto", []any{cardTextBlock("回复进度", map[string]any{"weight": "Bolder", "size": "Medium", "spacing": "None"})}),
			cardColumn("auto", cardChevronControls(outerID, "详情", func(exp bool) []map[string]any {
				return disclosureTargets(outerID, exp)
			}, false, outerExpanded)),
			cardColumn("stretch", []any{}),
		}
		if badge != "" {
			headerCols = append(headerCols, cardColumn("auto", []any{
				cardTextBlock(badge, map[string]any{"color": tone, "isSubtle": true, "size": "Small", "spacing": "None"}),
			}))
		}
		if !singleGroup {
			headerCols = append(headerCols, cardColumn("auto", cardChevronControls(allID, "全部详情", allTargets, true, expansion == ProgressExpansionAll)))
		}
		rootItems = []any{
			cardColumnSet(headerCols, "None"),
			cardTextBlock(status, map[string]any{"color": tone, "spacing": "None"}),
			cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small"}),
		}
	}

	detailItems := make([]any, 0, len(groups)+1)
	for _, g := range groups {
		thoughtOpts := map[string]any{
			"spacing": "None",
			"weight":  "Bolder",
			"size":    "Default",
		}
		if g.Kind == "note" {
			thoughtOpts["weight"] = "Default"
			thoughtOpts["size"] = "Small"
			thoughtOpts["isSubtle"] = true
		}
		groupHeaderCols := []any{
			cardColumn("stretch", []any{cardTextBlock(g.Thought, thoughtOpts)}),
		}
		if g.Status != "" {
			stTone := g.Tone
			if !validCardTone(stTone) {
				stTone = "Default"
			}
			groupHeaderCols = append(groupHeaderCols, cardColumn("auto", []any{
				cardTextBlock(g.Status, map[string]any{
					"color":    stTone,
					"isSubtle": true,
					"spacing":  "None",
					"size":     "Small",
				}),
			}))
		}
		if !singleGroup {
			gid := g.ID
			groupHeaderCols = append(groupHeaderCols, cardColumn("auto", cardChevronControls(gid, g.Thought, func(exp bool) []map[string]any {
				return disclosureTargets(gid, exp)
			}, false, childrenExpanded)))
		}

		actionRows := make([]any, 0, len(g.Actions))
		for idx, item := range g.Actions {
			rowSpacing := "Small"
			if idx == 0 {
				rowSpacing = "None"
			}
			actionRows = append(actionRows, cardColumnSet([]any{
				cardColumn("16px", []any{cardTextBlock(item.StatusGlyph, map[string]any{
					"color":   item.StatusTone,
					"size":    "Small",
					"spacing": "None",
				})}),
				cardColumn("stretch", []any{cardTextBlock(item.Detail, map[string]any{
					"isSubtle": true,
					"size":     "Small",
					"spacing":  "None",
				})}),
			}, rowSpacing))
		}

		groupItems := []any{cardColumnSet(groupHeaderCols, "None")}
		if g.Summary != "" {
			groupItems = append(groupItems, cardTextBlock(g.Summary, map[string]any{"isSubtle": true, "size": "Small"}))
		}
		groupItems = append(groupItems, cardContainer(actionRows, map[string]any{
			"id":        g.ID + "_details",
			"isVisible": childrenExpanded,
			"spacing":   "Small",
		}))
		detailItems = append(detailItems, cardContainer(groupItems, map[string]any{"spacing": "Medium"}))
	}
	if note != "" && visibleNotice == "" {
		detailItems = append(detailItems, cardTextBlock(note, map[string]any{"isSubtle": true, "size": "Small"}))
	}

	if visibleNotice != "" {
		rootItems = append(rootItems, cardTextBlock(visibleNotice, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}))
	}
	rootItems = append(rootItems, cardContainer(detailItems, map[string]any{
		"id":        outerID + "_details",
		"isVisible": outerExpanded,
		"separator": true,
		"spacing":   "Small",
	}))

	return []any{
		cardContainer(rootItems, map[string]any{"style": "emphasis", "bleed": true, "spacing": "None"}),
	}
}

func buildDisplayCardBody(
	state, status, summary, badge, tone string,
	groups []progressPhaseGroup,
	note string,
	minimal bool,
) []any {
	var body []any
	if isTerminalProgressState(state) {
		leftText, rightBadge := terminalHeaderParts(state, status, badge, tone)
		if rightBadge != "" {
			leftText += " · " + rightBadge
		}
		body = []any{
			cardTextBlock(leftText, map[string]any{"color": tone, "weight": "Bolder", "spacing": "None"}),
			cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}),
		}
	} else {
		title := "回复进度"
		if badge != "" {
			title += " · " + badge
		}
		body = []any{
			cardTextBlock(title, map[string]any{"weight": "Bolder", "spacing": "None"}),
			cardTextBlock(status, map[string]any{"color": tone, "spacing": "Small"}),
			cardTextBlock(summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}),
		}
	}
	if !minimal {
		for _, g := range groups {
			header := g.Thought
			if g.Status != "" {
				header += " · " + g.Status
			}
			body = append(body, cardTextBlock(header, map[string]any{"weight": "Bolder", "spacing": "Medium"}))
			if g.Summary != "" {
				body = append(body, cardTextBlock(g.Summary, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}))
			}
			for _, a := range g.Actions {
				body = append(body, cardTextBlock(a.StatusGlyph+" "+a.Detail, map[string]any{"size": "Small", "spacing": "Small"}))
			}
		}
	}
	if note != "" {
		body = append(body, cardTextBlock(note, map[string]any{"isSubtle": true, "size": "Small", "spacing": "Small"}))
	}
	return body
}

// computeProgressCardFingerprint hashes only semantic progress state, completely
// ignoring wall-clock Elapsed drift and thinking-seconds drift so hour-scale
// idle frames never trigger redundant card edits.
func computeProgressCardFingerprint(
	state, status, tone, badge string,
	detailLevel ProgressDetailLevel,
	input ProgressCardInput,
	calls int,
	notice string,
	groups []progressPhaseGroup,
) string {
	type fpAction struct {
		Glyph  string
		Detail string
	}
	type fpGroup struct {
		ID      string
		Thought string
		Summary string
		Status  string
		Tone    string
		Actions []fpAction
	}
	fpGroups := make([]fpGroup, 0, len(groups))
	for _, g := range groups {
		fg := fpGroup{
			ID:      g.ID,
			Thought: g.Thought,
			Summary: g.Summary,
			Status:  g.Status,
			Tone:    g.Tone,
		}
		for _, a := range g.Actions {
			detail := a.Detail
			// Strip pure thinking elapsed seconds from live section fingerprint so
			// thinking duration ticks alone never cause redundant edits.
			if g.ID == "pl" && a.Tool == "深度思考" {
				detail = fmt.Sprintf("深度思考:%d", input.ThinkingChars)
			}
			fg.Actions = append(fg.Actions, fpAction{Glyph: a.StatusGlyph, Detail: detail})
		}
		fpGroups = append(fpGroups, fg)
	}
	key, _ := json.Marshal([]any{
		state,
		status,
		tone,
		badge,
		detailLevel,
		input.Step,
		calls,
		input.PendingQueue,
		input.VisibleSources,
		input.TeamReferences,
		input.TeamAttachments,
		input.OutputChars,
		input.ThinkingChars,
		input.TTFTMs > 0,
		input.WaitingApproval,
		input.ApprovalTextCmd,
		input.PendingDelivery,
		input.TimedOut,
		input.Quiet,
		notice,
		fpGroups,
	})
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:])
}
