package im

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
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
	parse    func(context.Context, *types.ReadRequest) (*types.ReadResult, error)
	files    externalFileSelection
	adopted  map[string]bool
	checks   map[string]func(context.Context) error
	mu       sync.Mutex
	items    []externalSource
	expected int
	targets  map[string]bool
}

// Every returned member is checked at the transport boundary, including
// clarifications and partial responses without a public source marker.
func (s *externalSources) track(id string, check func(context.Context) error) {
	if s == nil || check == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checks == nil {
		s.checks = map[string]func(context.Context) error{}
	}
	s.checks[id] = check
}

func (s *externalSources) authorize(ctx context.Context) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	checks := make([]func(context.Context) error, 0, len(s.checks))
	for _, check := range s.checks {
		checks = append(checks, check)
	}
	s.mu.Unlock()
	for _, check := range checks {
		if err := check(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (s *externalSources) register(name, body, status string, check func(context.Context) error) string {
	if s == nil || name == "" || body == "" || check == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, item := range s.items {
		if item.name == name && item.evidence == body && item.status == status {
			prior := item.check
			s.items[i].check = func(ctx context.Context) error {
				if err := prior(ctx); err != nil {
					return err
				}
				return check(ctx)
			}
			return item.token
		}
	}
	token := "〔外引-" + uuid.NewString()[:13] + "〕"
	s.items = append(s.items, externalSource{token, name, body, status, check})
	return token
}

// One receipt owns the combined budget for individual and team assignments.
// Reserve atomically before a native write, even if its outcome is uncertain.
func (s *externalSources) reserve(tasks []ProductAssignment) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.targets == nil {
		s.targets = map[string]bool{}
	}
	if len(tasks) == 0 || len(tasks)+len(s.targets) > 3 {
		return false
	}
	seen := map[string]bool{}
	for _, t := range tasks {
		if t.Target.ID == "" || s.targets[t.Target.ID] || seen[t.Target.ID] {
			return false
		}
		seen[t.Target.ID] = true
	}
	for id := range seen {
		s.targets[id] = true
	}
	return true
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

// cite records an explicit provenance decision by the Lead, independently
// of any prose, formatting or numbers in the answer.
func (s *externalSources) cite(refs []string) error {
	if s == nil || len(refs) == 0 {
		return errors.New("请选择本轮已收到的来源")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	resolved := map[string]bool{}
	for _, ref := range refs {
		for _, it := range s.items {
			if ref == it.token {
				resolved[it.token] = true
				break
			}
		}
		if !resolved[ref] {
			return ErrScopeDenied
		}
	}
	s.adopted = resolved
	return nil
}

func renderExternalSources(ctx context.Context, answer string) string {
	s, _ := ctx.Value(externalSourcesKey{}).(*externalSources)
	if s == nil || strings.TrimSpace(answer) == "NO_REPLY" {
		return answer
	}
	s.mu.Lock()
	items, expected, adopted := append([]externalSource(nil), s.items...), s.expected, s.adopted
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
		if it.status == "" && !adopted[it.token] && !strings.Contains(answer, it.token) && !quotedExternal(answer, it.evidence) {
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
		// Execution is a separate provenance channel. An action response is
		// its actual receipt, never a model-generated substitute. Preserve
		// independently sourced knowledge and the complete external record.
		body = receiptWithContext(answer, items, receipts, adopted)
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

// The authenticated receipt already includes the member's full text. Only
// include additional notes grounded in independently returned material.
// Never use a verb classifier to edit, grade or discard a member's reply.
func receiptWithContext(draft string, items []externalSource, receipts []string, adopted map[string]bool) string {
	var blocks []string
	for _, paragraph := range strings.Split(draft, "\n\n") {
		if strings.TrimSpace(paragraph) == "" {
			continue
		}
		for _, it := range items {
			if it.status == "" && (adopted[it.token] || strings.Contains(paragraph, it.token) || quotedExternal(paragraph, it.evidence)) {
				blocks = append(blocks, strings.TrimSpace(externalMarker.ReplaceAllString(paragraph, "")))
				break
			}
		}
	}
	return strings.Join(append(blocks, strings.Join(receipts, "\n")), "\n\n")
}
