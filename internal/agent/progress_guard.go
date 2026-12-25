package agent

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"unicode"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	progressNudge        = "No new evidence for the current goal. Use the verified results already in context. If sufficient, finish now. Otherwise narrow the missing fact or change strategy."
	progressBlock        = "This unproductive path is blocked. Do not reword the same request or rotate workers. Use an independent method, report the remaining gap or finish from existing evidence."
	progressDenied       = "Not executed: the current goal has not advanced on this path. Use another approach or report the gap."
	progressWrapUpNotice = "Progress guard stopped further tool calls because recent actions did not add new evidence. Do not call any tools. Immediately summarize the completed results already in context and clearly state what stalled or remains unverified."
)

// Only hashes survive a round. The bounded history is rebuilt from the normal
// resumable steps, never from untrusted progress messages or tool arguments.
type actionDigest [sha256.Size]byte

type progressGuard struct {
	goal      map[string]bool
	verified  bool
	freshOnly bool
	positions map[actionDigest]int
	evidence  []actionDigest
	recent    []actionDigest
	blocked   map[actionDigest]bool
	misses    int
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
	}
	if steered {
		guards.progress.verified = false
		guards.progress.freshOnly = true
	}
	return guards
}

type blockedActionsKey struct{}

func (g *progressGuard) reset(goal string) {
	*g = progressGuard{goal: make(map[string]bool)}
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
	for _, old := range g.evidence {
		if key == old {
			return false
		}
	}
	if len(g.evidence) == 128 {
		g.evidence = g.evidence[1:]
	}
	g.evidence = append(g.evidence, key)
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

func (g *progressGuard) advanced(call types.ToolCall) bool {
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
	case agenttools.ToolSearchKnowledge:
		if _, ok := r.Data["results"]; ok {
			return g.searchProgress(r.Data)
		}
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
	for _, call := range calls {
		if call.Name == "" || call.Result == nil || call.Result.Suspend != nil {
			continue
		}
		if call.Result.Success && (call.Name == agenttools.ToolAskUser || call.Result.RuntimeWait) {
			continue
		}
		key := actionKey(call.Name, call.Args)
		if g.blocked[key] {
			skipped++
			continue
		}
		if len(g.recent) == 6 {
			g.recent = g.recent[1:]
		}
		g.recent = append(g.recent, key)
		if g.advanced(call) {
			if hasDocumentEvidence(call.Name, call.Result) {
				g.verified = true
			}
			g.misses = 0
			changed = true
			continue
		}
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
	return notice, !changed && (hold || skipped > 0)
}
