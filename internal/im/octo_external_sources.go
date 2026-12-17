package im

import (
	"context"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/google/uuid"
)

type (
	externalSourcesKey struct{}
	externalSource     struct {
		token, name, evidence, status string
		check                         func(context.Context) error
	}
)

type externalSources struct {
	mu       sync.Mutex
	items    []externalSource
	expected int
}

func (s *externalSources) register(name, body, status string, check func(context.Context) error) string {
	if s == nil || name == "" || body == "" || check == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	token := "〔外引-" + uuid.NewString()[:13] + "〕"
	s.items = append(s.items, externalSource{token, name, body, status, check})
	return token
}

func (s *externalSources) expectReceipt() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.expected++
	s.mu.Unlock()
}

var (
	externalMarker = regexp.MustCompile(`〔外引-[^〕\r\n]*〕`)
	externalFooter = regexp.MustCompile(`(?m)^[ \t]*(?:\*\*)?外部智能体来源[：:][^\n]*`)
)

func renderExternalSources(ctx context.Context, answer string) string {
	s, _ := ctx.Value(externalSourcesKey{}).(*externalSources)
	if s == nil || strings.TrimSpace(answer) == "NO_REPLY" {
		return answer
	}
	s.mu.Lock()
	items, expected := append([]externalSource(nil), s.items...), s.expected
	s.mu.Unlock()
	answer = externalFooter.ReplaceAllString(answer, "")
	var names []string
	seen := map[string]bool{}
	var receipts []string
	for _, it := range items {
		// Revocation also invalidates paraphrases and unattributed excerpts.
		if it.check(ctx) != nil {
			return "外部资料的访问权限已变化，暂时无法交付，请重新核实。"
		}
		if it.status != "" {
			receipts = append(receipts, it.name+"："+it.status)
		}
		if it.status == "" && expected > 0 {
			continue
		}
		if it.status == "" && !strings.Contains(answer, it.token) && !quotedExternal(answer, it.evidence) {
			continue
		}
		if !seen[it.name] {
			seen[it.name] = true
			names = append(names, it.name)
		}
	}
	body := strings.TrimSpace(externalMarker.ReplaceAllString(answer, ""))
	if expected > 0 || len(receipts) > 0 {
		if len(receipts) < expected {
			receipts = append(receipts, "未取得可核实的办理结果，请核对原请求，勿重复提交。")
		}
		body = strings.Join(receipts, "\n")
	}
	if len(names) > 0 && body != "" {
		body += "\n\n外部智能体来源：" + strings.Join(names, "、")
	}
	return body
}

// Match a verbatim passage even when Markdown decoration or line wrapping
// changed. Never infer authorship from a topic, agent name or short keyword.
func quotedExternal(answer, body string) bool {
	compact := func(text string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsSpace(r) || strings.ContainsRune("*_~"+string(rune(96)), r) {
				return -1
			}
			return r
		}, text)
	}
	answer = compact(answer)
	for _, line := range strings.Split(body, "\n") {
		literal := compact(line)
		if len([]rune(literal)) >= 12 && strings.Contains(answer, literal) {
			return true
		}
	}
	return false
}
