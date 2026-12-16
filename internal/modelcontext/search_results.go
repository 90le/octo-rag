package modelcontext

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
)

// SearchStatusNote is shared by the canonical output and the handle-only
// model view. A rejected identifier must never create a new source handle.
func SearchStatusNote(statuses map[string]string, label func(id, status string) string) string {
	var b strings.Builder
	incomplete := false
	for _, id := range slices.Sorted(maps.Keys(statuses)) {
		status := statuses[id]
		incomplete = incomplete || (status != "ok" && status != "empty")
		name := id
		if label != nil {
			name = label(id, status)
		}
		fmt.Fprintf(&b, "<retrieval_status kb=\"%s\" status=\"%s\"/>\n", escapeAttr(name), escapeAttr(status))
	}
	if incomplete {
		b.WriteString("<limitation>Only ok and empty sources were fully searched. Answer only from verified passages. " +
			"State explicitly which sources could not be fully verified. Never infer that no documents exist across all knowledge bases.</limitation>\n")
	}
	return b.String()
}

// SearchProvenanceAttrs keeps raw locator IDs, hashes and overlapping quotes
// in the structured result only. An index in the chunk store is not a page.
func SearchProvenanceAttrs(row map[string]any) string {
	var b strings.Builder
	for _, key := range []string{"knowledge_filename", "version", "updated_at", "effective_status"} {
		fmt.Fprintf(&b, " %s=\"%s\"", key, escapeAttr(firstNonEmpty(stringValue(row, key), "unknown")))
	}
	locators, ok := row["source_locators"].(types.SourceLocators)
	if !ok && row["source_locators"] != nil {
		raw, _ := json.Marshal(row["source_locators"])
		_ = json.Unmarshal(raw, &locators)
	}
	label := "unknown"
	if len(locators) > 0 {
		positions := slices.Clone(locators)
		for i := range positions {
			positions[i].SourceID, positions[i].SourceHash, positions[i].Quote = "", "", ""
		}
		if raw, err := json.Marshal(positions); err == nil {
			label = string(raw)
		}
	}
	fmt.Fprintf(&b, " source_locators=\"%s\"", escapeAttr(label))
	if stringValue(row, "effective_status") == "expired" {
		b.WriteString(" caution=\"Expired source. Do not present as currently effective policy.\"")
	}
	return b.String()
}

func (r *sourceRegistry) searchResultsOutput(result *types.ToolResult) string {
	data := result.Data
	statuses, _ := data["retrieval_status"].(map[string]string)
	if decoded, ok := data["retrieval_status"].(map[string]any); ok {
		statuses = make(map[string]string, len(decoded))
		for id, raw := range decoded {
			statuses[id], _ = raw.(string)
		}
	}
	denied := 0
	note := SearchStatusNote(statuses, func(id, status string) string {
		if status != "denied" {
			return r.RegisterKnowledgeBase(id)
		}
		if handle, known := r.kbs.handleForKey(id); known {
			return handle
		}
		if strings.HasPrefix(id, "kb://") && isSourceHandleShaped(id) {
			return id
		}
		denied++
		return fmt.Sprintf("denied request %d", denied)
	})
	rows := mapsValue(data["results"])
	if len(statuses) > 0 {
		// Never replay raw failure messages or turn denied rows into citations.
		if !result.Success {
			return note + "Knowledge search failed."
		}
		rows = slices.DeleteFunc(slices.Clone(rows), func(row map[string]any) bool {
			status := statuses[stringValue(row, "knowledge_base_id")]
			return status == "denied" || status == ""
		})
		if len(rows) > 0 {
			result.Data = maps.Clone(data)
			result.Data["results"] = rows
			// Legacy failure text can echo raw adapter errors. The status
			// block already identifies every unavailable source by handle.
			delete(result.Data, "partial_failures")
			result.Output = ""
		} else {
			for _, status := range statuses {
				if status != "empty" {
					return note + "No verified passages returned."
				}
			}
			// The tool already includes the status block in its empty statement.
			result.Output = strings.TrimSuffix(result.Output, SearchStatusNote(statuses, nil))
		}
	}
	output := r.ModelOutput(result)
	if !strings.HasSuffix(output, "</retrieval>") {
		return note + output
	}
	var b strings.Builder
	b.WriteString(strings.TrimSuffix(output, "</retrieval>"))
	b.WriteString(note)
	for _, row := range rows {
		id := firstNonEmpty(stringValue(row, "chunk_id"), stringValue(row, "faq_id"), stringValue(row, "id"))
		if handle, ok := r.chunks.handleForKey(id); ok {
			fmt.Fprintf(&b, "  <provenance chunk=\"%s\"%s/>\n", escapeAttr(handle), SearchProvenanceAttrs(row))
		}
	}
	b.WriteString("</retrieval>")
	return b.String()
}
