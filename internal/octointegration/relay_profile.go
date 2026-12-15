package octointegration

import (
	"net/http"
	"strings"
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
	Name             string   `json:"name"`
	Responsibility   string   `json:"responsibility"`
	Aliases          []string `json:"aliases,omitempty"`
	Exclusions       []string `json:"exclusions,omitempty"`
	Positive         []string `json:"positive_examples"`
	Negative         []string `json:"negative_examples"`
	BusinessContext  string   `json:"business_context,omitempty"`
	AnswerExclusions []string `json:"answer_exclusions,omitempty"`
}

func relayProfile(raw string) (relayProfileDraft, error) {
	var draft relayProfileDraft
	if len(raw) > 64<<10 || !utf8.ValidString(raw) {
		return draft, ErrInvalid
	}
	if _, changed := types.RedactSensitive(raw); changed || relayContacts.MatchString(raw) || strings.Contains(raw, "PRIVATE KEY") {
		return draft, ErrInvalid
	}
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(raw, "\r\n", "\n")), "\n")
	header := lines[0] == "---"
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
		case "产品别名", "Aliases", "Product aliases":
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
	rule := RelayRule{Name: draft.Name, Responsibility: draft.Responsibility, PositiveExamples: draft.Positive, NegativeExamples: draft.Negative, ScopeIDs: []string{"preview"}, Roles: []string{"member"}, Strategy: "local_only"}
	rule.BusinessContext, rule.AnswerExclusions = draft.BusinessContext, draft.AnswerExclusions
	rule.Aliases, rule.Exclusions = draft.Aliases, draft.Exclusions
	if header || !rule.valid() || draft.Responsibility == "|" || draft.Responsibility == ">" {
		return relayProfileDraft{}, ErrInvalid
	}
	return draft, nil
}
