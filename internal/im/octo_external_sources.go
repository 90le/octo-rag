package im

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

type externalSource struct {
	token, name, evidence, status, member string
	check                                 func(context.Context) error
}

type externalSources struct {
	parse          func(context.Context, *types.ReadRequest) (*types.ReadResult, error)
	files          externalFileSelection
	originals      map[string]bool
	adopted        map[string]bool
	checks         map[string]func(context.Context) error
	mu             sync.Mutex
	items          []externalSource
	expected       int
	maxTargets     int
	targets        map[string]bool
	blockedReason  string
	blockedFixPath string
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

func (s *externalSources) setMaxTargets(limit int) {
	if s == nil || limit <= 0 {
		return
	}
	if limit > types.MaxExternalMaxTurnCalls {
		limit = types.MaxExternalMaxTurnCalls
	}
	s.mu.Lock()
	s.maxTargets = limit
	s.mu.Unlock()
}

// One receipt owns the combined budget for individual and team assignments.
// Reserve atomically before a native write, even if its outcome is uncertain.
func (s *externalSources) reserve(tasks []ProductAssignment) bool {
	return s.reserveWithLimit(tasks, 0)
}

func (s *externalSources) reserveWithLimit(tasks []ProductAssignment, limit int) bool {
	if s == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.targets == nil {
		s.targets = map[string]bool{}
	}
	effectiveLimit := limit
	if effectiveLimit <= 0 {
		effectiveLimit = s.maxTargets
	}
	if effectiveLimit <= 0 {
		effectiveLimit = types.DefaultExternalMaxTurnCalls
	}
	if effectiveLimit > types.MaxExternalMaxTurnCalls {
		effectiveLimit = types.MaxExternalMaxTurnCalls
	}
	if len(tasks) == 0 || len(tasks)+len(s.targets) > effectiveLimit {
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

func (s *externalSources) setDiscoveryBlocked(reason, fixPath string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.blockedReason = strings.TrimSpace(reason)
	s.blockedFixPath = strings.TrimSpace(fixPath)
}

func (s *externalSources) discoveryBlocked() (reason, fixPath string) {
	if s == nil {
		return "", ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.blockedReason, s.blockedFixPath
}

func (s *externalSources) hasRecordedTargetEvidenceLocked(targetID string) bool {
	if targetID == "" {
		return false
	}
	if s.checks != nil && s.checks[targetID] != nil {
		return true
	}
	for _, item := range s.items {
		if item.member == targetID {
			return true
		}
	}
	for _, offer := range s.files.offers {
		if offer.TargetID == targetID {
			return true
		}
	}
	return false
}

// releaseTargets releases pre-send target reservations ONLY when no platform
// dispatch has occurred and no external evidence has been recorded for the target.
func (s *externalSources) releaseTargets(tasks []ProductAssignment) {
	if s == nil || len(tasks) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.targets) == 0 {
		return
	}
	for _, task := range tasks {
		id := task.Target.ID
		if id == "" || !s.targets[id] || s.hasRecordedTargetEvidenceLocked(id) {
			continue
		}
		delete(s.targets, id)
	}
}

func (s *externalSources) hasEvidence() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.items) > 0 || len(s.files.offers) > 0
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

var errOriginalTooLarge = errors.New("原文合计超过单次交付上限")

// originalEvidence is local to this authenticated turn. Validate the entire
// selection before changing it. In particular a receipt is never an ordinary
// quotation that can replace the verified action status.
func (s *externalSources) originalEvidence(ctx context.Context, refs []string, offset *int, include bool) (string, error) {
	if s == nil || ctx.Err() != nil || len(refs) == 0 || (!include && len(refs) != 1) || (include && offset != nil) {
		return "", ErrScopeDenied
	}
	s.mu.Lock()
	items := append([]externalSource(nil), s.items...)
	s.mu.Unlock()
	chosen := make(map[string]bool, len(refs))
	total := 0
	var body string
	for _, ref := range refs {
		if chosen[ref] {
			return "", ErrScopeDenied
		}
		for _, it := range items {
			if it.token != ref {
				continue
			}
			if it.status != "" || it.check == nil || it.check(ctx) != nil || ctx.Err() != nil {
				return "", ErrScopeDenied
			}
			body = it.evidence
			total += len(body)
			chosen[ref] = true
			break
		}
		if !chosen[ref] {
			return "", ErrScopeDenied
		}
	}
	if include {
		if total > 256<<10 {
			return "", errOriginalTooLarge
		}
		s.mu.Lock()
		if s.expected > 0 {
			s.mu.Unlock()
			return "", ErrScopeDenied
		}
		for _, item := range s.items {
			if item.status != "" {
				s.mu.Unlock()
				return "", ErrScopeDenied
			}
		}
		s.originals = chosen
		s.mu.Unlock()
		return "已选择本轮原文，最终答复会自动附上所选正文和来源。无需复写原文。", nil
	}
	start := 0
	if offset != nil {
		start = *offset
	}
	chars := []rune(body)
	if start < 0 || start >= len(chars) {
		return "", ErrScopeDenied
	}
	end := min(start+6000, len(chars))
	page, err := json.Marshal(struct {
		Ref  string `json:"source_ref"`
		Text string `json:"text"`
		Next int    `json:"next_offset"`
		Done bool   `json:"done"`
	}{refs[0], string(chars[start:end]), end, end == len(chars)})
	return string(page), err
}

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
	st := imTurnStateFromContext(ctx)
	var s *externalSources
	if st != nil {
		s = st.externalSources
	}
	if s == nil || strings.TrimSpace(answer) == "NO_REPLY" {
		return answer
	}
	s.mu.Lock()
	items, expected, adopted, originals := append([]externalSource(nil), s.items...), s.expected, s.adopted, s.originals
	s.mu.Unlock()
	answer = externalFooter.ReplaceAllString(answer, "")
	var names []string
	seen := map[string]bool{}
	var receipts []string
	// Explicit adoption takes precedence over matching the same verbatim
	// answer from a different member. Never expose a transport identifier.
	citedBodies := map[string]bool{}
	for _, it := range items {
		if originals[it.token] || adopted[it.token] || strings.Contains(answer, it.token) {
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
		if it.status == "" && !originals[it.token] && !adopted[it.token] && !strings.Contains(answer, it.token) && (citedBodies[it.evidence] || !quotedExternal(answer, it.evidence)) {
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
	// Append after resolving markers, so remote text can never select another
	// source. Do not turn a failed or missing answer into an external delivery.
	if expected == 0 && len(receipts) == 0 && strings.TrimSpace(answer) != "" {
		var quoted []string
		for _, it := range items {
			if originals[it.token] && !strings.Contains(body, it.evidence) {
				quoted = append(quoted, labels[it.member]+"（原文）\n"+it.evidence)
			}
		}
		if len(quoted) > 0 {
			full := strings.TrimLeft(body+"\n\n"+strings.Join(quoted, "\n\n"), "\n")
			if len(full)+len(strings.Join(names, "、"))+64 > 256<<10 {
				body += "\n\n所选原文超出本次交付上限，未附完整原文。"
			} else {
				body = full
			}
		}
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
		if p, err := resolveOctoBusinessPortFromContext(ctx).ValidatedPrincipal(ctx); err == nil {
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
