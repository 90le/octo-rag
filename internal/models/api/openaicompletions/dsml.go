package openaicompletions

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/types"
)

// DeepSeek models (V3.2 and later) sometimes leak their native tool-call
// syntax into the content channel instead of returning structured
// tool_calls, typically when the serving gateway's parser misses it:
//
//	<｜DSML｜function_calls>
//	<｜DSML｜invoke name="search_knowledge">
//	<｜DSML｜parameter name="query" string="true">foo</｜DSML｜parameter>
//	</｜DSML｜invoke>
//	</｜DSML｜function_calls>
//
// Left alone, the round reaches the agent as a plain answer and the turn ends
// with the markup shown to the user. dsmlFilter holds that markup back from
// the stream and recovers the calls from it.

// dsmlMarkers are the openings of a DSML tag, with the full-width bar the
// model emits and the ASCII bar some gateways normalise it to. deepseek-flash
// repeats the bar on both sides, so the doubled widths are listed as well.
var dsmlMarkers = []string{"<｜DSML｜", "<|DSML|", "<｜｜DSML", "<||DSML"}

// dsmlIndexBase keeps recovered calls clear of the vendor's own indices.
const dsmlIndexBase = 1 << 20

// dsmlBar is one or two bars: deepseek-flash doubles them.
const dsmlBar = `(?:\s*[｜|]){1,2}\s*`

// dsmlEnvelope is the tag that wraps the calls; deepseek-flash shortens it
// from function_calls to calls.
const dsmlEnvelope = `(?:function_calls|calls)`

var (
	dsmlInvokeRe = regexp.MustCompile(
		`(?s)<` + dsmlBar + `DSML` + dsmlBar + `invoke\s+name\s*=\s*"([^"]+)"\s*>(.*?)</` +
			dsmlBar + `DSML` + dsmlBar + `invoke\s*>`)
	dsmlParamRe = regexp.MustCompile(
		`(?s)<` + dsmlBar + `DSML` + dsmlBar + `parameter\s+name\s*=\s*"([^"]+)"` +
			`(?:\s+string\s*=\s*"(true|false)")?\s*>(.*?)</` + dsmlBar + `DSML` + dsmlBar + `parameter\s*>`)
	dsmlBlockRe = regexp.MustCompile(
		`(?s)^<` + dsmlBar + `DSML` + dsmlBar + dsmlEnvelope + `\s*>(.*?)</` + dsmlBar + `DSML` + dsmlBar +
			dsmlEnvelope + `\s*>\s*$`)
)

// dsmlFilter is fed the streamed content. Everything before the first DSML
// tag passes through; from that tag on the text is held until Flush.
type dsmlFilter struct {
	options   *api.Options
	prefix    strings.Builder
	held      strings.Builder
	capturing bool
}

// Feed returns the part of chunk that is safe to show now.
func (f *dsmlFilter) Feed(chunk string) string {
	if f.options == nil || len(f.options.Tools) == 0 || f.options.ToolChoice == "none" {
		return chunk
	}
	if chunk == "" {
		return ""
	}
	if f.capturing {
		f.held.WriteString(chunk)
		return ""
	}
	buf := f.held.String() + chunk
	f.held.Reset()
	shown := buf
	if idx := indexDSML(buf); idx >= 0 {
		f.capturing = true
		f.held.WriteString(buf[idx:])
		shown = buf[:idx]
	} else if cut := partialMarkerStart(buf); cut >= 0 {
		// Keep a trailing partial marker back: the tag may be split across chunks.
		f.held.WriteString(buf[cut:])
		shown = buf[:cut]
	}
	f.prefix.WriteString(shown)
	return shown
}

// Flush ends the stream: it returns the held text that turned out not to be
// tool calls, and the calls recovered from the rest.
func (f *dsmlFilter) Flush(recoverCalls bool) (string, []types.LLMToolCall) {
	prefix := f.prefix.String()
	held := f.held.String()
	f.prefix.Reset()
	f.held.Reset()
	f.capturing = false
	if held == "" || !recoverCalls {
		return held, nil
	}
	// Include already-streamed text when checking whether the marker belongs
	// to a quoted example, but never emit that prefix a second time.
	rest, calls := extractDSMLToolCalls(prefix+held, f.options)
	return rest[len(prefix):], calls
}

// extractDSMLToolCalls recovers a complete trailing protocol block, optionally
// preceded by a plain-text preamble. Ambiguous examples, undeclared tools and
// malformed calls stay intact: a partial parse must not silently change a call.
func extractDSMLToolCalls(content string, opts *api.Options) (string, []types.LLMToolCall) {
	if opts == nil || len(opts.Tools) == 0 || opts.ToolChoice == "none" {
		return content, nil
	}
	start := indexDSML(content)
	if start < 0 {
		return content, nil
	}
	prefix := content[:start]
	// Only recover a block starting on its own line. Code spans/fences that are
	// still open at `start` make the context ambiguous, so leave them alone;
	// closed inline code or closed fences earlier in the preamble are fine.
	lineStart := strings.LastIndexByte(prefix, '\n') + 1
	if strings.TrimSpace(prefix[lineStart:]) != "" ||
		strings.HasPrefix(prefix[lineStart:], "    ") || strings.HasPrefix(prefix[lineStart:], "\t") ||
		isInsideCodeAt(content, start) {
		return content, nil
	}
	block := dsmlBlockRe.FindStringSubmatch(content[start:])
	if len(block) == 0 {
		return content, nil
	}
	allowed := make(map[string]bool, len(opts.Tools))
	for _, tool := range opts.Tools {
		if tool.Type != "" && tool.Type != "function" {
			continue
		}
		name := tool.Function.Name
		if opts.ToolChoice == "" || opts.ToolChoice == "auto" || opts.ToolChoice == "required" ||
			opts.ToolChoice == name {
			allowed[name] = true
		}
	}
	inner := block[1]
	matches := dsmlInvokeRe.FindAllStringSubmatchIndex(inner, -1)
	calls := make([]types.LLMToolCall, 0, len(matches))
	consumed := 0
	for _, m := range matches {
		name, body := inner[m[2]:m[3]], inner[m[4]:m[5]]
		if strings.TrimSpace(inner[consumed:m[0]]) != "" || !allowed[name] {
			return content, nil
		}
		consumed = m[1]
		args := map[string]any{}
		paramEnd := 0
		for _, p := range dsmlParamRe.FindAllStringSubmatchIndex(body, -1) {
			key := body[p[2]:p[3]]
			if strings.TrimSpace(body[paramEnd:p[0]]) != "" {
				return content, nil
			}
			if _, duplicate := args[key]; duplicate {
				return content, nil
			}
			paramEnd = p[1]
			isString := ""
			if p[4] >= 0 {
				isString = body[p[4]:p[5]]
			}
			value, ok := dsmlParamValue(body[p[6]:p[7]], isString)
			if !ok {
				return content, nil
			}
			args[key] = value
		}
		if strings.TrimSpace(body[paramEnd:]) != "" {
			return content, nil
		}
		raw, err := json.Marshal(args)
		if err != nil {
			return content, nil
		}
		calls = append(calls, types.LLMToolCall{
			ID:       "call_dsml_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:24],
			Type:     "function",
			Function: types.FunctionCall{Name: name, Arguments: string(raw)},
		})
	}
	if len(calls) == 0 || strings.TrimSpace(inner[consumed:]) != "" ||
		(opts.ParallelToolCalls != nil && !*opts.ParallelToolCalls && len(calls) > 1) {
		return content, nil
	}
	return prefix, calls
}

// dsmlParamValue keeps JSON numbers verbatim instead of rounding them through
// float64. An explicitly non-string parameter must contain complete JSON.
func dsmlParamValue(body, isString string) (any, bool) {
	if isString == "true" {
		return body, true
	}
	trimmed := strings.TrimSpace(body)
	if json.Valid([]byte(trimmed)) {
		return json.RawMessage(trimmed), true
	}
	return body, isString == ""
}

// dsmlToolCallDeltas turns recovered calls into stream deltas numbered after
// any native calls so the two never share an index.
func dsmlToolCallDeltas(calls []types.LLMToolCall, base int) []api.ToolCallDelta {
	deltas := make([]api.ToolCallDelta, 0, len(calls))
	for i, c := range calls {
		deltas = append(deltas, api.ToolCallDelta{
			Index: base + i, ID: c.ID, Type: c.Type, Name: c.Function.Name, Arguments: c.Function.Arguments,
		})
	}
	return deltas
}

func indexDSML(s string) int {
	best := -1
	for _, m := range dsmlMarkers {
		if i := strings.Index(s, m); i >= 0 && (best < 0 || i < best) {
			best = i
		}
	}
	return best
}

// partialMarkerStart reports where a trailing prefix of a DSML marker begins,
// or -1.
func partialMarkerStart(s string) int {
	i := strings.LastIndexByte(s, '<')
	if i < 0 {
		return -1
	}
	tail := s[i:]
	for _, m := range dsmlMarkers {
		if len(tail) < len(m) && strings.HasPrefix(m, tail) {
			return i
		}
	}
	return -1
}

// isInsideCodeAt reports whether byte offset pos in text lies inside an open
// Markdown fenced code block (``` or ~~~) or an unclosed inline backtick span.
func isInsideCodeAt(text string, pos int) bool {
	if pos <= 0 {
		return false
	}
	if pos > len(text) {
		pos = len(text)
	}
	prefix := text[:pos]
	inFence := false
	var fenceChar byte
	fenceLen := 0
	inlineTicks := 0

	offset := 0
	for offset < len(prefix) {
		nl := strings.IndexByte(prefix[offset:], '\n')
		var line string
		if nl < 0 {
			line = prefix[offset:]
			offset = len(prefix)
		} else {
			line = prefix[offset : offset+nl]
			offset += nl + 1
		}
		line = strings.TrimSuffix(line, "\r")

		lead := 0
		for lead < 3 && lead < len(line) && line[lead] == ' ' {
			lead++
		}
		if inFence {
			if lead < len(line) && line[lead] == fenceChar {
				run := 0
				for lead+run < len(line) && line[lead+run] == fenceChar {
					run++
				}
				if run >= fenceLen && strings.Trim(line[lead+run:], " \t") == "" {
					inFence = false
					fenceChar = 0
					fenceLen = 0
					continue
				}
			}
			continue
		}

		if inlineTicks == 0 && lead < len(line) && (line[lead] == '`' || line[lead] == '~') {
			ch := line[lead]
			run := 0
			for lead+run < len(line) && line[lead+run] == ch {
				run++
			}
			if run >= 3 && (ch == '~' || !strings.ContainsRune(line[lead+run:], '`')) {
				inFence = true
				fenceChar = ch
				fenceLen = run
				continue
			}
		}

		if strings.TrimSpace(line) == "" {
			inlineTicks = 0
			continue
		}

		for i := 0; i < len(line); {
			if inlineTicks == 0 && line[i] == '\\' && i+1 < len(line) && line[i+1] == '`' {
				i += 2
				continue
			}
			if line[i] == '`' {
				run := 0
				for i+run < len(line) && line[i+run] == '`' {
					run++
				}
				if inlineTicks == 0 {
					inlineTicks = run
				} else if run == inlineTicks {
					inlineTicks = 0
				}
				i += run
				continue
			}
			i++
		}
	}

	return inFence || inlineTicks > 0
}

type dsmlTagSpan struct {
	start   int
	end     int
	closing bool
	name    string // canonical: "function_calls", "invoke", "parameter"
}

func skipDSMLPad(s string, i int) int {
	for i < len(s) {
		r, w := utf8.DecodeRuneInString(s[i:])
		if r == ' ' || r == '\t' || r == '\u200b' {
			i += w
			continue
		}
		break
	}
	return i
}

func scanDSMLBars(s string, i int) (int, int) {
	count := 0
	for count < 2 {
		i = skipDSMLPad(s, i)
		if strings.HasPrefix(s[i:], "｜") {
			i += len("｜")
			count++
			continue
		}
		if i < len(s) && s[i] == '|' {
			i++
			count++
			continue
		}
		break
	}
	return i, count
}

// parseDSMLTagAt parses a complete DSML protocol tag starting at s[pos] == '<'.
func parseDSMLTagAt(s string, pos int) (dsmlTagSpan, bool) {
	if pos < 0 || pos >= len(s) || s[pos] != '<' {
		return dsmlTagSpan{}, false
	}
	i := skipDSMLPad(s, pos+1)
	closing := false
	if i < len(s) && s[i] == '/' {
		closing = true
		i = skipDSMLPad(s, i+1)
	}
	var bars int
	i, bars = scanDSMLBars(s, i)
	if bars < 1 {
		return dsmlTagSpan{}, false
	}
	i = skipDSMLPad(s, i)
	if !strings.HasPrefix(s[i:], "DSML") {
		return dsmlTagSpan{}, false
	}
	i += len("DSML")
	i, bars = scanDSMLBars(s, i)
	if bars < 1 {
		return dsmlTagSpan{}, false
	}
	i = skipDSMLPad(s, i)

	var name string
	switch {
	case strings.HasPrefix(s[i:], "function_calls"):
		name = "function_calls"
		i += len("function_calls")
	case strings.HasPrefix(s[i:], "calls"):
		name = "function_calls"
		i += len("calls")
	case strings.HasPrefix(s[i:], "invoke"):
		name = "invoke"
		i += len("invoke")
	case strings.HasPrefix(s[i:], "parameter"):
		name = "parameter"
		i += len("parameter")
	default:
		return dsmlTagSpan{}, false
	}

	if i >= len(s) {
		return dsmlTagSpan{}, false
	}
	r, _ := utf8.DecodeRuneInString(s[i:])
	if r != '>' && r != ' ' && r != '\t' && r != '\r' && r != '\n' && r != '\u200b' {
		return dsmlTagSpan{}, false
	}

	if closing {
		i = skipDSMLPad(s, i)
		for i < len(s) && (s[i] == '\r' || s[i] == '\n') {
			i++
		}
		i = skipDSMLPad(s, i)
		if i >= len(s) || s[i] != '>' {
			return dsmlTagSpan{}, false
		}
		return dsmlTagSpan{start: pos, end: i + 1, closing: true, name: name}, true
	}

	inQuote := byte(0)
	for i < len(s) {
		ch := s[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(s) {
				i += 2
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			i++
			continue
		}
		if ch == '"' || ch == '\'' {
			inQuote = ch
			i++
			continue
		}
		if ch == '<' {
			return dsmlTagSpan{}, false
		}
		if ch == '>' {
			return dsmlTagSpan{start: pos, end: i + 1, closing: false, name: name}, true
		}
		i++
	}
	return dsmlTagSpan{}, false
}

// scanDSMLTagsOutsideCode finds complete DSML protocol tags in s that are not
// enclosed inside Markdown fenced code blocks or inline backtick code spans.
func scanDSMLTagsOutsideCode(s string) []dsmlTagSpan {
	var tags []dsmlTagSpan
	inFence := false
	var fenceChar byte
	fenceLen := 0
	inlineTicks := 0

	offset := 0
	for offset < len(s) {
		nl := strings.IndexByte(s[offset:], '\n')
		lineStart := offset
		var line string
		if nl < 0 {
			line = s[offset:]
			offset = len(s)
		} else {
			line = s[offset : offset+nl]
			offset += nl + 1
		}
		line = strings.TrimSuffix(line, "\r")

		lead := 0
		for lead < 3 && lead < len(line) && line[lead] == ' ' {
			lead++
		}
		scanFrom := 0
		if inFence {
			if lead < len(line) && line[lead] == fenceChar {
				run := 0
				for lead+run < len(line) && line[lead+run] == fenceChar {
					run++
				}
				if run >= fenceLen {
					rest := line[lead+run:]
					if strings.Trim(rest, " \t") == "" {
						inFence = false
						fenceChar = 0
						fenceLen = 0
						continue
					}
					if tag, ok := parseDSMLTagAt(line, lead+run); ok && tag.closing {
						inFence = false
						fenceChar = 0
						fenceLen = 0
						scanFrom = lead + run
					}
				}
			}
			if inFence {
				continue
			}
		} else if inlineTicks == 0 && lead < len(line) && (line[lead] == '`' || line[lead] == '~') {
			ch := line[lead]
			run := 0
			for lead+run < len(line) && line[lead+run] == ch {
				run++
			}
			if run >= 3 && (ch == '~' || !strings.ContainsRune(line[lead+run:], '`')) {
				inFence = true
				fenceChar = ch
				fenceLen = run
				continue
			}
		}

		if strings.TrimSpace(line[scanFrom:]) == "" {
			inlineTicks = 0
			continue
		}

		for i := scanFrom; i < len(line); {
			if inlineTicks == 0 && line[i] == '\\' && i+1 < len(line) && line[i+1] == '`' {
				i += 2
				continue
			}
			if line[i] == '`' {
				run := 0
				for i+run < len(line) && line[i+run] == '`' {
					run++
				}
				if inlineTicks == 0 {
					inlineTicks = run
				} else if run == inlineTicks {
					inlineTicks = 0
				}
				i += run
				continue
			}
			if inlineTicks == 0 && line[i] == '<' {
				if tag, ok := parseDSMLTagAt(s, lineStart+i); ok {
					tags = append(tags, tag)
					if tag.end > lineStart+len(line) {
						// Multi-line tag attribute spanned beyond this line.
						offset = tag.end
						break
					}
					i = tag.end - lineStart
					continue
				}
			}
			i++
		}
	}
	return tags
}

// stripLeakedDSMLTail removes leaked trailing DSML protocol fragments from a
// JSON tool-argument string value while preserving balanced DSML documentation
// blocks, code-fenced/inline-code examples, and any fragments followed by prose.
func stripLeakedDSMLTail(s string) (string, bool) {
	if !strings.Contains(s, "DSML") {
		return s, false
	}
	tags := scanDSMLTagsOutsideCode(s)
	if len(tags) == 0 {
		return s, false
	}

	var stack []int // indices into tags
	matchedOpener := make([]int, len(tags))
	for i := range matchedOpener {
		matchedOpener[i] = -1
	}
	firstUnmatchedClose := -1
	for i, tag := range tags {
		if !tag.closing {
			stack = append(stack, i)
			continue
		}
		matchPos := -1
		for k := len(stack) - 1; k >= 0; k-- {
			if tags[stack[k]].name == tag.name {
				matchPos = k
				break
			}
		}
		if matchPos < 0 {
			if firstUnmatchedClose < 0 {
				firstUnmatchedClose = i
			}
			continue
		}
		matchedOpener[i] = stack[matchPos]
		stack = stack[:matchPos]
	}

	// Verify gaps between tail tags contain no unexpected non-whitespace prose
	// (only parameter values between <parameter> and </parameter> or inside a
	// trailing unclosed <parameter> may have text).
	validProtocolTail := func(fromIdx int) bool {
		last := tags[len(tags)-1]
		if (last.closing || last.name != "parameter") && strings.TrimSpace(s[last.end:]) != "" {
			return false
		}
		for k := fromIdx; k+1 < len(tags); k++ {
			cur, next := tags[k], tags[k+1]
			if !cur.closing && cur.name == "parameter" && (next.name == "parameter" || next.closing) {
				continue
			}
			if strings.TrimSpace(s[cur.end:next.start]) != "" {
				return false
			}
		}
		return true
	}

	walkBackBareParams := func(idx int) int {
		for idx > 0 {
			prev := idx - 1
			if !tags[prev].closing {
				if tags[prev].name == "parameter" {
					idx = prev
					continue
				}
				break
			}
			opener := matchedOpener[prev]
			if opener < 0 || tags[opener].name == "function_calls" {
				break
			}
			if strings.TrimSpace(s[tags[prev].end:tags[idx].start]) != "" {
				break
			}
			idx = opener
		}
		return idx
	}

	cutIdx := -1
	switch {
	case firstUnmatchedClose >= 0:
		if !validProtocolTail(firstUnmatchedClose) {
			return s, false
		}
		cutIdx = walkBackBareParams(firstUnmatchedClose)
	case len(stack) > 0:
		// Unclosed trailing <parameter> (without an outer <function_calls> frame).
		top := stack[0]
		if tags[top].name != "parameter" || !validProtocolTail(top) {
			return s, false
		}
		cutIdx = walkBackBareParams(top)
	default:
		// Fully balanced tags: only strip if a bare <parameter>...</parameter>
		// is directly appended to non-whitespace text at the very end with no
		// <invoke>/<function_calls> wrapper.
		if tags[0].name == "parameter" && !tags[0].closing &&
			len(tags) == 2 && tags[1].closing && tags[1].name == "parameter" &&
			strings.TrimSpace(s[tags[1].end:]) == "" && tags[0].start > 0 {
			r, _ := utf8.DecodeLastRuneInString(s[:tags[0].start])
			if !unicode.IsSpace(r) {
				cutIdx = 0
			}
		}
	}

	if cutIdx < 0 {
		return s, false
	}
	trimmed := s[:tags[cutIdx].start]
	if tags[cutIdx].name != "parameter" && !strings.Contains(strings.TrimRight(trimmed, "\r\n"), "\n") {
		trimmed = strings.TrimRight(trimmed, "\r\n")
	}
	return trimmed, true
}

func sanitizeDSMLValue(v any) (any, bool) {
	switch val := v.(type) {
	case string:
		cleaned, changed := stripLeakedDSMLTail(val)
		if !changed {
			return v, false
		}
		return cleaned, true
	case map[string]any:
		changed := false
		for k, child := range val {
			if cleaned, childChanged := sanitizeDSMLValue(child); childChanged {
				val[k] = cleaned
				changed = true
			}
		}
		return val, changed
	case []any:
		changed := false
		for i, elem := range val {
			if cleaned, elemChanged := sanitizeDSMLValue(elem); elemChanged {
				val[i] = cleaned
				changed = true
			}
		}
		return val, changed
	default:
		return v, false
	}
}

// sanitizeDSMLInToolCallArguments strips leaked trailing DSML protocol
// fragments from string values inside a JSON object tool-call argument payload.
func sanitizeDSMLInToolCallArguments(args string) (string, bool) {
	if !strings.Contains(args, "DSML") {
		return args, false
	}
	dec := json.NewDecoder(strings.NewReader(args))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil || obj == nil {
		return args, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err == nil {
		return args, false
	}
	cleaned, changed := sanitizeDSMLValue(obj)
	if !changed {
		return args, false
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(cleaned); err != nil {
		return args, false
	}
	return strings.TrimSuffix(buf.String(), "\n"), true
}

func sanitizeDSMLInToolCalls(calls []types.LLMToolCall) ([]types.LLMToolCall, bool) {
	changed := false
	var out []types.LLMToolCall
	for i, call := range calls {
		cleaned, ok := sanitizeDSMLInToolCallArguments(call.Function.Arguments)
		if !ok {
			continue
		}
		if !changed {
			out = make([]types.LLMToolCall, len(calls))
			copy(out, calls)
			changed = true
		}
		out[i].Function.Arguments = cleaned
	}
	if !changed {
		return calls, false
	}
	return out, true
}
