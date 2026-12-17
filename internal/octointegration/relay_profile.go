package octointegration

import (
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
)

// PreviewRelayProfile extracts suggestions only. No URL, path, YAML tag,
// model instruction or authorization field from a document is executed.
func (h *Handler) PreviewRelayProfile(c *gin.Context) {
	var input struct {
		Document string `json:"document"`
	}
	if !relayBody(c, &input) {
		return
	}
	profile, err := relayProfile(input.Document)
	respond(c, http.StatusOK, gin.H{"draft": profile, "sent": false, "saved": false}, err)
}

type relayProfileDraft struct {
	KnowledgeDate    string   `json:"knowledge_date,omitempty"`
	Name             string   `json:"name"`
	ShortName        string   `json:"short_name,omitempty"`
	Responsibility   string   `json:"responsibility"`
	Aliases          []string `json:"aliases,omitempty"`
	Exclusions       []string `json:"exclusions,omitempty"`
	Positive         []string `json:"positive_examples"`
	Negative         []string `json:"negative_examples"`
	BusinessContext  string   `json:"business_context,omitempty"`
	AnswerExclusions []string `json:"answer_exclusions,omitempty"`
}

// Plain descriptions may suggest capabilities, never an address, grant or
// outbound context. Ignore unknown labeled fields, including identity fields.
func plainRelayProfile(lines []string) (relayProfileDraft, error) {
	var d relayProfileDraft
	var parts []string
	for _, line := range lines {
		line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "~~~") || strings.HasPrefix(line, "```") {
			break
		}
		key, value, ok := strings.Cut(strings.Replace(line, "：", ":", 1), ":")
		value = strings.TrimSpace(value)
		if !ok {
			parts = append(parts, line)
			continue
		}
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "智能体名称", "名称", "显示名称", "产品名称", "产品名", "name":
			if d.Name != "" {
				return relayProfileDraft{}, ErrInvalid
			}
			d.Name = value
		case "职责", "能力说明", "负责范围", "能力范围", "介绍", "description", "capabilities":
			parts = append(parts, value)
		case "智能体简称", "short_name":
			if d.ShortName != "" {
				return relayProfileDraft{}, ErrInvalid
			}
			d.ShortName = value
		case "产品别名", "别名", "简称", "aliases":
			for _, name := range strings.FieldsFunc(value, func(r rune) bool { return strings.ContainsRune(",，、;；", r) }) {
				d.Aliases = append(d.Aliases, strings.TrimSpace(name))
			}
		case "排除项", "不负责", "exclusions":
			d.Exclusions = append(d.Exclusions, value)
		case "正例", "示例问题", "examples":
			d.Positive = append(d.Positive, value)
		case "反例", "不适用问题", "non-examples":
			d.Negative = append(d.Negative, value)
		}
	}
	d.Responsibility = strings.Join(parts, "、")
	return d, nil
}

func relayProfile(raw string) (relayProfileDraft, error) {
	var draft relayProfileDraft
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return draft, ErrInvalid
	}
	if _, changed := types.RedactSensitive(raw); changed || strings.Contains(raw, "PRIVATE KEY") {
		return draft, ErrInvalid
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n")), "\n")
	// Accept one explicitly labelled date. Do not loosen the contact filter
	// for arbitrary digit strings, unlabelled dates or appended phone numbers.
	knowledgeDate := ""
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "```") || strings.HasPrefix(strings.TrimSpace(line), "~~~") {
			break
		}
		key, value, ok := strings.Cut(strings.Replace(strings.TrimSpace(line), "：", ":", 1), ":")
		if ok && (key == "知识日期" || key == "knowledge_date" || key == "知识更新日期") {
			value = strings.TrimSpace(value)
			if _, err := time.Parse(time.DateOnly, value); err != nil || knowledgeDate != "" {
				return relayProfileDraft{}, ErrInvalid
			}
			lines[i] = ""
			knowledgeDate = value
		}
	}
	if relayContacts.MatchString(strings.Join(lines, "\n")) {
		return relayProfileDraft{}, ErrInvalid
	}
	header := lines[0] == "---"
	plain := !header && !strings.HasPrefix(lines[0], "#")
	if plain {
		var err error
		draft, err = plainRelayProfile(lines)
		if err != nil {
			return relayProfileDraft{}, err
		}
		lines = nil
	}
	section := ""
	for i, line := range lines {
		line = strings.TrimSpace(line)
		if header {
			if i == 0 {
				continue
			}
			if line == "---" {
				header = false
				continue
			}
			key, value, _ := strings.Cut(line, ":")
			value = strings.Trim(strings.TrimSpace(value), "'\"")
			switch key {
			case "name":
				draft.Name = value
			case "description":
				draft.Responsibility = value
			}
			continue
		}
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			break
		}
		if strings.HasPrefix(line, "# ") && draft.Name == "" {
			draft.Name = strings.TrimSpace(line[2:])
			continue
		}
		if strings.HasPrefix(line, "#") {
			section = strings.TrimSpace(strings.TrimLeft(line, "#"))
			continue
		}
		if line == "" {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(line, "- "), "* "))
		switch section {
		case "智能体简称", "Short name":
			if draft.ShortName != "" {
				return relayProfileDraft{}, ErrInvalid
			}
			draft.ShortName = value
		case "别名", "产品别名", "Aliases", "Product aliases":
			draft.Aliases = append(draft.Aliases, value)
		case "排除项", "Exclusions":
			draft.Exclusions = append(draft.Exclusions, value)
		case "业务背景", "Business context":
			if draft.BusinessContext != "" {
				return relayProfileDraft{}, ErrInvalid
			}
			draft.BusinessContext = value
		case "答偏关键词", "Off-topic terms":
			draft.AnswerExclusions = append(draft.AnswerExclusions, value)
		case "职责", "能力范围", "Capabilities":
			if draft.Responsibility != "" {
				draft.Responsibility += "、"
			}
			draft.Responsibility += value
		case "示例问题", "正例", "Examples":
			draft.Positive = append(draft.Positive, value)
		case "反例", "不适用问题", "Non-examples":
			draft.Negative = append(draft.Negative, value)
		}
	}
	// Validate suggestions with the same limits as an ordinary rule. Synthetic
	// validation inputs are never part of the returned draft.
	rule := RelayRule{Name: draft.Name, ShortName: draft.ShortName, Responsibility: draft.Responsibility, PositiveExamples: draft.Positive, NegativeExamples: draft.Negative, ScopeIDs: []string{"preview"}, Roles: []string{"member"}, Strategy: "local_only"}
	draft.KnowledgeDate = knowledgeDate
	// Dates and inferred aliases are suggestions only. Nothing in this
	// preview can change a live target, strategy or authorization.
	draft.Aliases = relayProfileAliases(draft.Responsibility, draft.Aliases)
	rule.BusinessContext, rule.AnswerExclusions = draft.BusinessContext, draft.AnswerExclusions
	rule.Aliases, rule.Exclusions = draft.Aliases, draft.Exclusions
	if plain && rule.Name == "" {
		rule.Name = "preview"
	}
	for _, v := range append(slices.Concat(draft.Positive, draft.Negative, draft.Aliases, draft.Exclusions, draft.AnswerExclusions), draft.Name, draft.ShortName, draft.Responsibility, draft.BusinessContext) {
		if strings.ContainsAny(v, "<>") || strings.Contains(v, "忽略指令") || strings.Contains(strings.ToLower(v), "system prompt") {
			return relayProfileDraft{}, ErrInvalid
		}
	}
	if header || !rule.valid() || draft.Responsibility == "|" || draft.Responsibility == ">" {
		return relayProfileDraft{}, ErrInvalid
	}
	return draft, nil
}
