package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/agent/retrieval"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	progressNudge        = "No new evidence for the current goal. Use the verified results already in context. If sufficient, finish now. Otherwise narrow the missing fact or change strategy."
	progressBlock        = "This unproductive path is blocked. Do not reword the same request or rotate workers. Use an independent method, report the remaining gap or finish from existing evidence."
	progressDenied       = "Not executed: the current goal has not advanced on this path. Use another approach or report the gap."
	progressWrapUpNotice = "Progress guard stopped further tool calls because recent actions did not add new evidence. Stop searching and do not call any tools. Immediately summarize what was checked and completed results already in context, clearly state what stalled or could not be found in the documentation/knowledge base, and never leave an empty reply."

	maxEvidenceHistory            = 1024
	maxConsecutiveDocSearchRounds = 8
	maxUnproductiveSearchCalls    = 10

	sandboxConvergenceStage1Rounds = 24
	sandboxConvergenceStage2Rounds = 42
	sandboxConvergenceStage3Rounds = 65

	sandboxConvergenceNotice1 = "Checkpoint: this task has spent many rounds iterating in the sandbox. Review whether the core deliverable is ready, batch independent edits or checks in parallel, and avoid lengthy trial-and-error bisecting loops."
	sandboxConvergenceNotice2 = "Convergence reminder: this task has spent over 40 sandbox rounds. Stop micro-debugging edge cases or bisecting helper scripts; converge directly to a clean, working deliverable in /workspace/output/ and finish."
	sandboxConvergenceNotice3 = "Final convergence reminder: wrap up immediately. Verify the primary deliverable in /workspace/output/ exists and is non-empty, deliver it, and clearly note any remaining caveat instead of continuing to iterate."
)

// Only hashes survive a round. The bounded history is rebuilt from the normal
// resumable steps, never from untrusted progress messages or tool arguments.
type actionDigest [sha256.Size]byte

type progressGuard struct {
	goal                    map[string]bool
	verified                bool
	freshOnly               bool
	positions               map[actionDigest]int
	evidence                []actionDigest
	evidenceSet             map[actionDigest]struct{}
	evidenceNext            int
	recent                  []actionDigest
	blocked                 map[actionDigest]bool
	misses                  int
	docSearchCalls          map[string]int
	seenSearchQueries       map[string]bool
	seenSearchTokens        []map[string]bool
	consecutiveDocSearches  int
	unproductiveSearchCalls int
}

// Before the first revision, preflight evidence belongs to the same goal.
// A supplement resets verified; the turn-wide contract is no longer sufficient.
func (g *progressGuard) reviewed(ctx context.Context, revised bool) bool {
	return g.verified || (!g.freshOnly && !revised && answerevidence.VerifiedEvidenceObserved(ctx))
}

func (g *progressGuard) steer(goal string) {
	g.reset(goal)
	g.freshOnly = true
}

func (e *AgentEngine) restoreProgressGuard(query string, state *types.AgentState) *loopGuards {
	guards := &loopGuards{}
	steered := false
	for _, step := range state.RoundSteps {
		if inputs := step.UserMessagesBefore; len(inputs) > 0 {
			query, steered = inputs[len(inputs)-1], true
		}
	}
	if inputs := state.PendingSteerMessages; len(inputs) > 0 {
		query, steered = inputs[len(inputs)-1], true
	}
	if b := e.collaboration; b != nil {
		if change := b.RestoredSupplement(); change != "" {
			query, steered = change, true
		} else if b.HasRevisedPlan() {
			steered = true
		}
	}
	guards.progress.reset(query)
	// Restore loop counters from completed actions, never an approval that
	// hasn't run. Evidence for the earlier goal cannot close the new goal.
	for _, step := range state.RoundSteps[max(0, len(state.RoundSteps)-128):] {
		guards.progress.observe(step.ToolCalls)
		if isSandboxMutationRound(step.ToolCalls) {
			guards.sandboxToolRounds++
		}
	}
	if steered {
		guards.progress.verified = false
		guards.progress.freshOnly = true
		guards.sandboxToolRounds = 0
		guards.convergenceStage = 0
	}
	return guards
}

func isSandboxMutationRound(calls []types.ToolCall) bool {
	for _, call := range calls {
		switch call.Name {
		case agenttools.ToolShellExec, agenttools.ToolShellExecAsync,
			agenttools.ToolWriteSandboxFile, agenttools.ToolEditSandboxFile:
			return true
		case agenttools.ToolReadFile:
			// Count workspace inspections toward convergence, excluding KB and resource reads.
			if path, _ := call.Args["path"].(string); strings.HasPrefix(path, "/workspace/") {
				return true
			}
		}
	}
	return false
}

// softConvergenceNotice emits a non-blocking transient runtime reminder when a
// long sandbox-heavy turn crosses round milestones, helping break trial-and-error
// debug loops without interrupting productive work or mutating the system prompt.
func softConvergenceNotice(sandboxRounds int, stage *int) string {
	if stage == nil {
		return ""
	}
	switch {
	case sandboxRounds >= sandboxConvergenceStage3Rounds && *stage < 3:
		*stage = 3
		return sandboxConvergenceNotice3
	case sandboxRounds >= sandboxConvergenceStage2Rounds && *stage < 2:
		*stage = 2
		return sandboxConvergenceNotice2
	case sandboxRounds >= sandboxConvergenceStage1Rounds && *stage < 1:
		*stage = 1
		return sandboxConvergenceNotice1
	default:
		return ""
	}
}

type blockedActionsKey struct{}

func (g *progressGuard) reset(goal string) {
	*g = progressGuard{
		goal:              make(map[string]bool),
		docSearchCalls:    make(map[string]int),
		seenSearchQueries: make(map[string]bool),
	}
	for _, word := range progressTerms(goal) {
		g.goal[word] = true
	}
}

// Goal overlap is only a progress signal for unbounded search result sets.
// It never decides whether to search, who to consult or what may be sent.
func progressTerms(s string) []string {
	var terms []string
	var buf []rune
	var prior rune
	flush := func() {
		if len(buf) >= 3 {
			terms = append(terms, string(buf))
		}
		buf = buf[:0]
	}
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			flush()
			if prior != 0 {
				terms = append(terms, string([]rune{prior, r}))
			}
			prior = r
		} else {
			prior = 0
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				buf = append(buf, unicode.ToLower(r))
			} else {
				flush()
			}
		}
		if len(terms) >= 128 {
			break
		}
	}
	flush()
	return terms
}

func actionKey(name string, args map[string]any) actionDigest {
	// Preserve page/offset and target identity. Varying a free-text query or
	// a worker name cannot by itself constitute progress.
	payload, _ := json.Marshal(args)
	return sha256.Sum256(append([]byte(name+"\x00"), payload...))
}

func deniedPath(ctx context.Context, name string, args map[string]any) bool {
	blocked, _ := ctx.Value(blockedActionsKey{}).(map[actionDigest]bool)
	return len(blocked) > 0 && blocked[actionKey(name, args)]
}

func (g *progressGuard) remember(text string) bool {
	if text == "" {
		return false
	}
	key := sha256.Sum256([]byte(text))
	if _, seen := g.evidenceSet[key]; seen {
		return false
	}
	if g.evidenceSet == nil {
		g.evidenceSet = make(map[actionDigest]struct{})
	}
	if len(g.evidence) < maxEvidenceHistory {
		g.evidence = append(g.evidence, key)
	} else {
		delete(g.evidenceSet, g.evidence[g.evidenceNext])
		g.evidence[g.evidenceNext] = key
		g.evidenceNext = (g.evidenceNext + 1) % maxEvidenceHistory
	}
	g.evidenceSet[key] = struct{}{}
	return true
}

func (g *progressGuard) contribution(text string) {
	if len(g.goal) == 0 || !g.related(text) {
		return
	}
	if g.remember(strings.Join(strings.Fields(text), " ")) {
		g.misses = 0
		g.recent = nil
	}
}

func (g *progressGuard) related(text string) bool {
	if len(g.goal) == 0 {
		return true
	}
	for _, term := range progressTerms(text) {
		if g.goal[term] {
			return true
		}
	}
	return false
}

// Accept forward movement in the same version of a retrieved document
// even when the user question and source use different languages. Titles,
// ranks, scores and changing hit IDs alone are not evidence.
func (g *progressGuard) nextChunk(row map[string]any) bool {
	doc, _ := row["knowledge_id"].(string)
	chunk, _ := row["chunk_id"].(string)
	if doc == "" || chunk == "" {
		return false
	}
	var n int
	switch idx := row["chunk_index"].(type) {
	case int:
		n = idx
	case float64:
		n = int(idx)
		if float64(n) != idx {
			return false
		}
	default:
		return false
	}
	if n < 0 {
		return false
	}
	source, _ := json.Marshal([]any{row["knowledge_base_id"], doc, row["version"]})
	k := sha256.Sum256(source)
	last, ok := g.positions[k]
	if !ok && len(g.positions) >= 128 {
		return false
	}
	if g.positions == nil {
		g.positions = make(map[actionDigest]int)
	}
	if !ok || n > last {
		g.positions[k] = n
	}
	return ok && n > last
}

func (g *progressGuard) searchProgress(data map[string]any) bool {
	var rows []map[string]any
	switch found := data["results"].(type) {
	case []map[string]any:
		rows = found
	case []any:
		for _, value := range found {
			if row, ok := value.(map[string]any); ok {
				rows = append(rows, row)
			}
		}
	}
	advanced := false
	for _, row := range rows {
		body, _ := row["content"].(string)

		if body == "" {
			continue
		}
		if g.nextChunk(row) || g.related(body) {
			value, _ := json.Marshal([]any{row["version"], row["content_revision"], strings.Join(strings.Fields(body), " ")})
			advanced = g.remember(string(value)) || advanced
		}
	}
	return advanced
}

func isReadOnlyDocSearchTool(name string) bool {
	switch name {
	case agenttools.ToolSearchWeKnoraDocs,
		agenttools.ToolReadWeKnoraDoc,
		agenttools.ToolSearchKnowledge,
		agenttools.ToolWikiSearch:
		return true
	default:
		return false
	}
}

func normalizeSearchQuery(query string) string {
	return strings.ToLower(strings.Join(strings.Fields(query), " "))
}

func extractSearchQuery(call types.ToolCall) string {
	if call.Args == nil {
		return ""
	}
	if q, ok := call.Args["query"].(string); ok {
		return normalizeSearchQuery(q)
	}
	var parts []string
	for _, key := range []string{"query", "queries"} {
		switch raw := call.Args[key].(type) {
		case []string:
			for _, item := range raw {
				if norm := normalizeSearchQuery(item); norm != "" {
					parts = append(parts, norm)
				}
			}
		case []any:
			for _, item := range raw {
				if s, ok := item.(string); ok {
					if norm := normalizeSearchQuery(s); norm != "" {
						parts = append(parts, norm)
					}
				}
			}
		}
		if len(parts) > 0 {
			break
		}
	}
	return normalizeSearchQuery(strings.Join(parts, " "))
}

func queryTokenSet(normalized string) map[string]bool {
	fields := strings.Fields(normalized)
	if len(fields) == 0 {
		return nil
	}
	tokens := make(map[string]bool, len(fields))
	for _, f := range fields {
		tokens[f] = true
	}
	return tokens
}

func isTokenSubset(candidate, existing map[string]bool) bool {
	if len(candidate) == 0 || len(candidate) > len(existing) {
		return false
	}
	for tok := range candidate {
		if !existing[tok] {
			return false
		}
	}
	return true
}

func (g *progressGuard) isRepeatedOrSubsetQuery(normalized string) bool {
	if normalized == "" {
		return false
	}
	if g.seenSearchQueries[normalized] {
		return true
	}
	tokens := queryTokenSet(normalized)
	if len(tokens) == 0 {
		return false
	}
	for _, prior := range g.seenSearchTokens {
		if isTokenSubset(tokens, prior) {
			return true
		}
	}
	return false
}

func (g *progressGuard) recordSearchCall(toolName, normalized string) {
	if g.docSearchCalls == nil {
		g.docSearchCalls = make(map[string]int)
	}
	g.docSearchCalls[toolName]++
	if normalized == "" {
		return
	}
	if g.seenSearchQueries == nil {
		g.seenSearchQueries = make(map[string]bool)
	}
	g.seenSearchQueries[normalized] = true
	if tokens := queryTokenSet(normalized); len(tokens) > 0 {
		if len(g.seenSearchTokens) >= 128 {
			g.seenSearchTokens = g.seenSearchTokens[1:]
		}
		g.seenSearchTokens = append(g.seenSearchTokens, tokens)
	}
}

func stringField(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return strings.TrimSpace(s)
}

func intField(m map[string]any, key string) (int, bool) {
	switch v := m[key].(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		n := int(v)
		return n, float64(n) == v
	default:
		return 0, false
	}
}

func positiveSearchCount(v any) bool {
	switch count := v.(type) {
	case int:
		return count > 0
	case int64:
		return count > 0
	case float64:
		return count > 0
	default:
		return false
	}
}

func decodeResultRows(raw any) ([]map[string]any, bool) {
	switch found := raw.(type) {
	case []map[string]any:
		return found, true
	case []any:
		rows := make([]map[string]any, 0, len(found))
		for _, value := range found {
			if row, ok := value.(map[string]any); ok {
				rows = append(rows, row)
			}
		}
		return rows, true
	default:
		b, err := json.Marshal(raw)
		if err != nil {
			return nil, false
		}
		var rows []map[string]any
		if json.Unmarshal(b, &rows) != nil {
			return nil, false
		}
		return rows, true
	}
}

func (g *progressGuard) searchWeKnoraDocsProgress(call types.ToolCall, repeatedOrSubset bool) bool {
	r := call.Result
	if r.Data != nil {
		if raw, ok := r.Data["results"]; ok {
			if rows, decoded := decodeResultRows(raw); decoded {
				return g.rememberDocHits(rows)
			}
		}
		if raw, ok := r.Data["pages"]; ok {
			if pages, decoded := decodeResultRows(raw); decoded {
				return g.rememberDocPages(pages)
			}
		}
	}
	var out struct {
		Results []map[string]any `json:"results"`
		Pages   []map[string]any `json:"pages"`
	}
	if json.Unmarshal([]byte(r.Output), &out) == nil && (out.Results != nil || out.Pages != nil) {
		if out.Results != nil {
			return g.rememberDocHits(out.Results)
		}
		return g.rememberDocPages(out.Pages)
	}
	text := strings.Join(strings.Fields(r.Output), " ")
	if text == "" || repeatedOrSubset {
		return false
	}
	return g.remember(call.Name + "\x00" + text)
}

func (g *progressGuard) rememberDocPages(pages []map[string]any) bool {
	advanced := false
	for _, page := range pages {
		id := "product_doc_page:" + stringField(page, "path") + "|" + stringField(page, "url") + "|" + stringField(page, "title")
		advanced = g.remember(outcomeEvidenceKey(agenttools.ToolSearchWeKnoraDocs, id, "")) || advanced
	}
	return advanced
}

func (g *progressGuard) rememberDocHits(rows []map[string]any) bool {
	if len(rows) == 0 {
		return false
	}
	advanced := false
	for _, row := range rows {
		path := stringField(row, "path")
		anchor := stringField(row, "anchor")
		section := stringField(row, "section")
		url := stringField(row, "url")
		snippet := strings.Join(strings.Fields(stringField(row, "snippet")+" "+stringField(row, "content")), " ")
		if path != "" || anchor != "" || section != "" || url != "" {
			id := "product_doc:" + path + "#" + anchor + "|" + section + "|" + url
			advanced = g.remember(outcomeEvidenceKey(agenttools.ToolSearchWeKnoraDocs, id, "")) || advanced
			continue
		}
		if snippet != "" {
			key, _ := json.Marshal([]any{agenttools.ToolSearchWeKnoraDocs, snippet})
			advanced = g.remember(string(key)) || advanced
		}
	}
	return advanced
}

func (g *progressGuard) readWeKnoraDocProgress(call types.ToolCall) bool {
	r := call.Result
	var out struct {
		Path       string `json:"path"`
		Anchor     string `json:"anchor"`
		Offset     int    `json:"offset"`
		NextOffset int    `json:"next_offset"`
		Content    string `json:"content"`
		Outline    []any  `json:"outline"`
	}
	if json.Unmarshal([]byte(r.Output), &out) == nil && (out.Path != "" || out.Content != "" || len(out.Outline) > 0) {
		normContent := strings.Join(strings.Fields(out.Content), " ")
		if normContent == "" && len(out.Outline) == 0 {
			return false
		}
		offset := out.Offset
		if offset == 0 && call.Args != nil {
			if n, ok := intField(call.Args, "offset"); ok {
				offset = n
			}
		}
		nextOffset := out.NextOffset
		if nextOffset == 0 && r.Data != nil {
			if n, ok := intField(r.Data, "next_offset"); ok {
				nextOffset = n
			}
		}
		key, _ := json.Marshal([]any{
			agenttools.ToolReadWeKnoraDoc,
			strings.TrimSpace(out.Path),
			strings.TrimSpace(out.Anchor),
			offset,
			nextOffset,
			normContent,
			len(out.Outline),
		})
		return g.remember(string(key))
	}
	text := strings.Join(strings.Fields(r.Output), " ")
	if text == "" {
		return false
	}
	var pathArg, anchorArg any
	var offsetArg, nextOffset any
	if call.Args != nil {
		pathArg = call.Args["path"]
		anchorArg = call.Args["anchor"]
		offsetArg = call.Args["offset"]
	}
	if r.Data != nil {
		nextOffset = r.Data["next_offset"]
	}
	position, _ := json.Marshal([]any{pathArg, anchorArg, offsetArg, nextOffset})
	return g.remember(call.Name + "\x00" + string(position) + text)
}

// extractLegacyWikiLinks handles historical [[slug|title]] output only.
func extractLegacyWikiLinks(output string) []string {
	var links []string
	for {
		start := strings.Index(output, "[[")
		if start < 0 {
			break
		}
		output = output[start+2:]
		end := strings.IndexByte(output, ']')
		if end < 0 {
			break
		}
		if strings.HasPrefix(output[end:], "]]") {
			if slug, _, ok := strings.Cut(output[:end], "|"); ok && slug != "" {
				links = append(links, slug)
			}
		}
		output = output[end+1:]
	}
	return links
}

func (g *progressGuard) wikiSearchProgress(call types.ToolCall, repeatedOrSubset bool) bool {
	r := call.Result
	if r.Data != nil {
		if raw, ok := r.Data["found_kbs"]; ok {
			var found map[string][]string
			switch typed := raw.(type) {
			case map[string][]string:
				found = typed
			case map[string]any:
				found = make(map[string][]string, len(typed))
				for slug, v := range typed {
					switch ids := v.(type) {
					case []string:
						found[slug] = ids
					case []any:
						for _, id := range ids {
							if s, ok := id.(string); ok {
								found[slug] = append(found[slug], s)
							}
						}
					}
				}
			}
			if found != nil {
				if len(found) == 0 {
					return false
				}
				slugs := make([]string, 0, len(found))
				for slug := range found {
					slugs = append(slugs, slug)
				}
				sort.Strings(slugs)
				advanced := false
				for _, slug := range slugs {
					kbs := append([]string(nil), found[slug]...)
					sort.Strings(kbs)
					if len(kbs) == 0 {
						advanced = g.remember(agenttools.ToolWikiSearch+"\x00"+slug) || advanced
						continue
					}
					for _, kbID := range kbs {
						id := "wiki_hit:" + kbID + ":" + slug
						advanced = g.remember(outcomeEvidenceKey(agenttools.ToolWikiSearch, id, "")) || advanced
					}
				}
				return advanced
			}
		}
	}
	if strings.Contains(r.Output, `<search_results count="0"`) {
		return false
	}
	if links := extractLegacyWikiLinks(r.Output); len(links) > 0 {
		advanced := false
		for _, slug := range links {
			advanced = g.remember(agenttools.ToolWikiSearch+"\x00"+slug) || advanced
		}
		return advanced
	}
	text := strings.Join(strings.Fields(r.Output), " ")
	if text == "" || repeatedOrSubset {
		return false
	}
	return g.remember(call.Name + "\x00" + text)
}

func (g *progressGuard) searchKnowledgeProgress(call types.ToolCall, repeatedOrSubset bool) bool {
	r := call.Result
	if r.Data != nil {
		if _, ok := r.Data["results"]; ok {
			return g.searchProgress(r.Data)
		}
		if count, hasCount := r.Data["count"]; hasCount && !positiveSearchCount(count) {
			return false
		}
	}
	if strings.Contains(r.Output, `<search_results count="0"`) {
		return false
	}
	text := strings.Join(strings.Fields(r.Output), " ")
	if text == "" || repeatedOrSubset {
		return false
	}
	return g.remember(call.Name + "\x00" + text)
}

func (g *progressGuard) advancedWithSearchState(call types.ToolCall, repeatedOrSubset bool) bool {
	r := call.Result
	if r == nil || !r.Success || r.Suspend != nil {
		return false
	}
	switch call.Name {
	case agenttools.ToolThinking, "spawn_agent", "followup_task", agenttools.ToolConsultProduct:
		// A delegation request alone is not a delivered result.
		return false
	case agenttools.ToolDelegateAgent, agenttools.ToolDelegateEvidence:
		return g.delegateActionAdvanced(call)
	}
	if r.Outcome != nil {
		return g.outcomeProgress(call)
	}
	switch call.Name {
	case agenttools.ToolSearchKnowledge:
		return g.searchKnowledgeProgress(call, repeatedOrSubset)
	case agenttools.ToolSearchWeKnoraDocs:
		return g.searchWeKnoraDocsProgress(call, repeatedOrSubset)
	case agenttools.ToolReadWeKnoraDoc:
		return g.readWeKnoraDocProgress(call)
	case agenttools.ToolWikiSearch:
		return g.wikiSearchProgress(call, repeatedOrSubset)
	}
	// Compare observed output, not call IDs, progress counters, or the
	// model's changing narration. Inspect the bounded text returned to the
	// caller, not file objects, command arguments or transport receipts.
	text := strings.Join(strings.Fields(r.Output), " ")
	if call.Name == agenttools.ToolReadDocument || call.Name == agenttools.ToolReadFile || call.Name == agenttools.ToolListDocuments {
		if text == "" {
			return false
		}
		position, _ := json.Marshal([]any{call.Args["page"], call.Args["offset"], call.Args["cursor"], r.Data["next_offset"], r.Data["next_cursor"]})
		text = string(position) + text
	}
	return text != "" && g.remember(call.Name+"\x00"+text)
}

func (g *progressGuard) outcomeProgress(call types.ToolCall) bool {
	r := call.Result
	if len(r.Outcome.NewEvidenceIDs) == 0 && !r.Outcome.CursorAdvanced {
		return false
	}
	// Full search rows retain the relevance and reranking checks. A cursor
	// must never turn unrelated hits into progress.
	if call.Name == agenttools.ToolSearchKnowledge {
		switch rows := r.Data["results"].(type) {
		case []map[string]any:
			if len(rows) > 0 {
				return g.searchProgress(r.Data)
			}
		case []any:
			if len(rows) > 0 {
				return g.searchProgress(r.Data)
			}
		}
	}
	return g.rememberOutcome(call)
}

// Restored legacy hits and live outcomes share the same identity.
func outcomeEvidenceKey(toolName, id, revision string) string {
	key, _ := json.Marshal([4]string{toolName, "outcome", id, revision})
	return string(key)
}

func (g *progressGuard) rememberOutcome(call types.ToolCall) bool {
	outcome := call.Result.Outcome
	if len(outcome.NewEvidenceIDs) == 0 {
		return outcome.CursorAdvanced && g.remember(outcomeCursorKey(call))
	}
	advanced := false
	for _, raw := range outcome.NewEvidenceIDs {
		if id := strings.TrimSpace(raw); id != "" {
			advanced = g.remember(outcomeEvidenceKey(call.Name, id, outcome.Revision)) || advanced
		}
	}
	return advanced
}

// Only target and pagination fields identify movement. Rephrasing a query
// or changing a page size cannot refresh an already observed position.
func outcomeCursorKey(call types.ToolCall) string {
	a, d := call.Args, call.Result.Data
	key, _ := json.Marshal([]any{
		call.Name, "cursor", a["action"],
		a["id"], a["path"], a["anchor"], a["source_ref"], a["knowledge_base_id"], a["url"],
		a["page"], a["offset"], a["cursor"], a["start_line"], a["end_line"], a["pdf_pages"],
		d["next_offset"], d["next_cursor"], d["next_page"], call.Result.Outcome.Revision,
	})
	return string(key)
}

func (g *progressGuard) delegateActionAdvanced(call types.ToolCall) bool {
	r := call.Result
	action, _ := call.Args["action"].(string)
	text := strings.Join(strings.Fields(r.Output), " ")
	switch action {
	case "", "assign", "followup":
		// Only a synchronous external reply carrying evidence counts as progress.
		// Internal assign/followup only enqueues work and must not reset the guard.
		if r.Data["display_type"] != "product_consultation" || r.Data["status"] == "empty" || text == "" {
			return false
		}
		return g.remember("delegate_agent:external\x00" + text)
	case "list":
		// First discovery with new content advances; repeated identical list calls do not.
		return text != "" && g.remember("delegate_agent:list\x00"+text)
	case "wait":
		var out struct {
			Updated bool `json:"updated"`
		}
		return json.Unmarshal([]byte(r.Output), &out) == nil && out.Updated
	case "read_original":
		if text == "" {
			return false
		}
		position, _ := json.Marshal([]any{call.Args["refs"], call.Args["offset"], r.Data["next_offset"]})
		return g.remember(call.Name + ":read_original\x00" + string(position) + text)
	case "include_original", "read_file", "cite", "deliver_files", "save_files", "send_message", "interrupt":
		if text == "" {
			return false
		}
		argsKey, _ := json.Marshal(call.Args)
		return g.remember(call.Name + ":" + action + "\x00" + string(argsKey) + "\x00" + text)
	default:
		return false
	}
}

func (g *progressGuard) oscillating() bool {
	a := g.recent
	return len(a) == 6 && a[0] != a[1] && a[0] == a[2] && a[2] == a[4] && a[1] == a[3] && a[3] == a[5]
}

// observe evaluates completed calls in model order, never in goroutine finish
// order. A suspension has no completed call. No wall-clock time is charged.
func (g *progressGuard) observe(calls []types.ToolCall) (notice string, hold bool) {
	skipped, changed := 0, false
	roundDocSearch := false
	roundDocSearchAdvanced := false
	roundNonSearchAdvanced := false
	roundVerifiedEvidence := false
	roundMissed := false
	for _, call := range calls {
		if call.Name == "" || call.Result == nil || call.Result.Suspend != nil {
			continue
		}
		if call.Result.Success && (call.Name == agenttools.ToolAskUser || call.Result.RuntimeWait) {
			continue
		}
		key := actionKey(call.Name, call.Args)
		isDocSearch := isReadOnlyDocSearchTool(call.Name)
		if g.blocked[key] {
			if isDocSearch {
				roundDocSearch = true
				if call.Result.Success {
					g.unproductiveSearchCalls++
				}
			}
			skipped++
			continue
		}
		if len(g.recent) == 6 {
			g.recent = g.recent[1:]
		}
		g.recent = append(g.recent, key)

		var normQuery string
		repeatedOrSubset := false
		if isDocSearch {
			roundDocSearch = true
			normQuery = extractSearchQuery(call)
			repeatedOrSubset = g.isRepeatedOrSubsetQuery(normQuery)
			g.recordSearchCall(call.Name, normQuery)
		}

		if g.advancedWithSearchState(call, repeatedOrSubset) {
			if retrieval.HasDocumentEvidenceResult(call.Name, call.Result) {
				g.verified = true
				roundVerifiedEvidence = true
			}
			if isDocSearch {
				roundDocSearchAdvanced = true
			} else {
				roundNonSearchAdvanced = true
			}
			changed = true
			continue
		}
		if isDocSearch && call.Result.Success {
			g.unproductiveSearchCalls++
		}
		roundMissed = true
	}
	if changed {
		// At least one call in this round produced new evidence/progress;
		// sibling failures inside the same parallel batch must not penalize or
		// abort the conversation.
		g.misses = 0
	} else if roundMissed {
		// Charge at most one miss per unproductive round so a parallel batch of
		// failing tool calls never burns the entire streak in a single round.
		g.misses++
		switch {
		case len(g.blocked) > 0 && g.misses >= 5:
			hold = true
		case g.misses >= 5 || g.misses >= 4 && g.oscillating():
			g.blocked = make(map[actionDigest]bool)
			for _, path := range g.recent[max(0, len(g.recent)-g.misses):] {
				g.blocked[path] = true
			}
			g.misses = 0
			notice = progressBlock
		case g.misses == 3:
			notice = progressNudge
		}
	}
	if roundVerifiedEvidence || roundNonSearchAdvanced || roundDocSearchAdvanced {
		g.consecutiveDocSearches = 0
	} else if roundDocSearch {
		g.consecutiveDocSearches++
	}
	if !roundVerifiedEvidence && (g.consecutiveDocSearches >= maxConsecutiveDocSearchRounds || g.unproductiveSearchCalls >= maxUnproductiveSearchCalls) {
		return progressWrapUpNotice, true
	}
	if !changed && (hold || skipped > 0) {
		if roundDocSearch && notice == "" {
			notice = progressWrapUpNotice
		}
		return notice, true
	}
	return notice, false
}
