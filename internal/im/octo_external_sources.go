package im

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

type (
	externalSourcesKey struct{}
	externalSource     struct {
		token, name, evidence, status, member string
		check                                 func(context.Context) error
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

func (s *externalSources) register(name, body, status string, check func(context.Context) error, identity ...string) string {
	if s == nil || name == "" || body == "" || check == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	member := name
	if len(identity) == 1 && identity[0] != "" && name != "外部智能体" {
		member = identity[0]
	}
	for i, item := range s.items {
		if item.member == member && item.name == name && item.evidence == body && item.status == status {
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
	s.items = append(s.items, externalSource{token, name, body, status, member, check})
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
	if len(tasks) == 0 || len(tasks)+len(s.targets) > types.MaxCollaborationMembers {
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

func renderExternalSources(ctx context.Context, answer string, local ...*types.SearchResult) string {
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
	// Explicit adoption takes precedence over matching the same verbatim
	// answer from a different member. Never expose a transport identifier.
	citedBodies := map[string]bool{}
	for _, it := range items {
		if adopted[it.token] || strings.Contains(answer, it.token) {
			citedBodies[it.evidence] = true
		}
	}
	labels := map[string]string{}
	counts := map[string]int{}
	for _, it := range items {
		// Revocation also invalidates paraphrases and unattributed excerpts.
		if it.check(ctx) != nil {
			return "外部资料的访问权限已变化，暂时无法交付，请重新核实。"
		}
		if it.status == "" && !adopted[it.token] && !strings.Contains(answer, it.token) && (citedBodies[it.evidence] || !quotedExternal(answer, it.evidence)) {
			continue
		}
		if !seen[it.member] {
			seen[it.member] = true
			label := it.name
			counts[label]++
			if counts[label] > 1 {
				label += "（" + strconv.Itoa(counts[label]) + "）"
			}
			labels[it.member] = label
			names = append(names, label)
		}
		if it.status != "" {
			receipts = append(receipts, labels[it.member]+"："+it.status)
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
		body = receiptWithContext(ctx, answer, items, receipts, adopted, local)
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

// A turn-level adoption proves the source was used, not which generated
// sentence it supports. Never promote the entire draft to receipt evidence.
func receiptWithContext(ctx context.Context, draft string, items []externalSource, receipts []string, adopted map[string]bool, local []*types.SearchResult) string {
	var docs []*types.SearchResult
	if len(local) > 0 {
		if p, err := octobusiness.ValidatedPrincipal(ctx); err == nil {
			for _, ref := range local {
				if ref != nil && ref.KnowledgeID != "" && octoAllowedKB(p, ref.KnowledgeBaseID) {
					docs = append(docs, ref)
				}
			}
		}
	}
	var blocks []string
	shown := map[string]bool{}
	selected := map[string]bool{}
	for _, line := range strings.Split(draft, "\n") {
		visible := strings.TrimSpace(externalMarker.ReplaceAllString(line, ""))
		if visible == "" {
			continue
		}
		supported := false
		receipt := false
		var tokens []string
		for _, it := range items {
			if it.status != "" {
				if strings.Contains(line, it.token) {
					receipt = true
				}
				continue
			}
			if strings.Contains(line, it.token) || exactReceiptExcerpt(visible, it.evidence) {
				selected[it.token] = true
				supported = true
				tokens = append(tokens, it.token)
			}
		}
		if receipt || (!supported && !receiptLocalNote(visible, docs)) {
			continue
		}
		for _, token := range tokens {
			shown[token] = true
		}
		blocks = append(blocks, visible)
	}
	for _, it := range items {
		if it.status == "" && (adopted[it.token] || selected[it.token]) && !shown[it.token] {
			blocks = append(blocks, it.evidence)
		}
	}
	return strings.Join(append(blocks, strings.Join(receipts, "\n")), "\n\n")
}

// A quoted excerpt must cover the entire note, not a substring of a longer
// generated assertion. No timing, business verbs or completion phrases matter.
func exactReceiptExcerpt(line, source string) bool {
	return line != "" && strings.Contains(source, line)
}

func receiptLocalNote(line string, refs []*types.SearchResult) bool {
	for _, tag := range octoSourceTagRE.FindAllStringSubmatch(line, -1) {
		if tag[1] == "kb" {
			a := octoCitationAttrs(tag[2])
			if uniqueCitedKnowledge(refs, a["chunk_id"], a["kb_id"], a["doc"]) != nil {
				return true
			}
		}
	}
	for _, ref := range refs {
		if exactReceiptExcerpt(line, ref.Content) {
			return true
		}
	}
	return false
}
