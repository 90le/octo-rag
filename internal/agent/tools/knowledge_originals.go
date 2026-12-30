package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/Tencent/WeKnora/internal/types"
	"golang.org/x/mod/semver"
)

// OriginalFilter narrows one authorized KB without accepting a storage key.
type OriginalFilter struct {
	Batch      bool   `json:"batch"`
	Folder     string `json:"folder"`
	Source     string `json:"source"`
	Version    string `json:"version"`
	ImageIndex int    `json:"image_index"`
	Document   string `json:"knowledge_id"`
}

type originalCandidate struct {
	DocID       string `json:"knowledge_id"`
	Title       string `json:"title"`
	Version     string `json:"version,omitempty"`
	Source      string `json:"source"`
	Folder      string `json:"folder,omitempty"`
	series      string
	fingerprint string
	linkOnly    bool
}
type originalMatch struct {
	outcomeIDs []string
	Status     string              `json:"status"`
	Total      int                 `json:"total,omitempty"`
	Candidates []originalCandidate `json:"candidates,omitempty"`
	Handle     string              `json:"reference,omitempty"`
	Kind       string              `json:"kind,omitempty"`
	Name       string              `json:"name,omitempty"`
	Size       int64               `json:"bytes,omitempty"`
}

// SupportsKnowledgeOriginals reports whether this tool is bound to an active
// original catalog for the current turn.
func (t *ListDocumentsTool) SupportsKnowledgeOriginals() bool {
	return t != nil && t.catalog != nil
}

// ForOriginals exposes the locator only to a live release-bound tool.
func (t *ListDocumentsTool) ForOriginals(ctx context.Context) *ListDocumentsTool {
	catalog := types.OriginalCatalog(ctx)
	if catalog == nil {
		return t
	}
	t.catalog = catalog
	t.description += " For published knowledge originals always pass original:{} (stripping surrounding 《》/quotes from keyword) or narrow with source, folder, version, knowledge_id or image_index. For an entire explicit folder, set original:{folder:'exact folder',batch:true} without keyword, filters or pagination. " +
		"A reference authorizes no delivery. Clarify ambiguous matches, never recreate or claim a file was sent. For batch_verification_incomplete, do not send; explain verification failed and retry the full folder later. " +
		"For continue_in_verified_dm reply only 请在私聊继续. Never print opaque handles or infer names from them."
	t.schema = json.RawMessage(strings.Replace(string(t.schema), `"properties": {`, `"properties": {
 "original":{"type":"object","additionalProperties":false,"properties":{
 "folder":{"type":"string","description":"Exact relative folder"},
 "batch":{"type":"boolean","description":"Select all approved original files under a single named folder and its descendants, grouping by the next directory"},
 "source":{"type":"string","description":"Source channel or exact reviewed source reference"},
 "version":{"type":"string","description":"Explicit published version or latest. Never guess from dates."},
 "knowledge_id":{"type":"string","description":"Only for an explicitly identified document, not to guess between candidates"},
 "image_index":{"type":"integer","minimum":1,"description":"One-based image in sorted approved Office media entries, not a slide number"}
 }},`, 1))
	return t
}

func (t *ListDocumentsTool) originalResult(m originalMatch) (*types.ToolResult, error) {
	if !t.catalog.CanShowCandidates() {
		m = originalMatch{Status: m.Status, Handle: m.Handle, outcomeIDs: m.outcomeIDs}
		if m.Status == "ambiguous" {
			m.Status = "continue_in_verified_dm"
			m.outcomeIDs = nil
		}
	}
	data, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	return &types.ToolResult{Success: true, Output: string(data), Data: map[string]any{"original": m}}, nil
}

func cleanOriginalLabel(s string) string {
	return strings.Map(func(c rune) rune {
		if unicode.IsControl(c) || unicode.Is(unicode.Cf, c) {
			return -1
		}
		return c
	}, s)
}

var originalKeywordWrapperPairs = [][2]string{
	{"《", "》"},
	{"〈", "〉"},
	{"「", "」"},
	{"『", "』"},
	{"【", "】"},
	{"“", "”"},
	{"‘", "’"},
	{`"`, `"`},
	{`'`, `'`},
	{"`", "`"},
}

// normalizeOriginalKeyword strips whitespace and surrounding title marks or
// quotes (such as 《...》, 「...」, "...", '...') from a user-supplied lookup
// keyword. Callers must only invoke it after scope/catalog authorization passes.
func normalizeOriginalKeyword(raw string) string {
	s := cleanOriginalLabel(strings.TrimSpace(raw))
	for s != "" {
		trimmed := strings.TrimSpace(s)
		if trimmed != s {
			s = trimmed
			continue
		}
		unwrapped := s
		for _, pair := range originalKeywordWrapperPairs {
			if strings.HasPrefix(s, pair[0]) && strings.HasSuffix(s, pair[1]) && len(s) >= len(pair[0])+len(pair[1]) {
				unwrapped = s[len(pair[0]) : len(s)-len(pair[1])]
				break
			}
		}
		if unwrapped == s {
			break
		}
		s = unwrapped
	}
	return strings.TrimSpace(s)
}

func splitOptionalFileExtension(keyword string) (string, string) {
	dot := strings.LastIndexByte(keyword, '.')
	if dot <= 0 || dot >= len(keyword)-1 {
		return "", ""
	}
	ext := keyword[dot+1:]
	if len(ext) == 0 || len(ext) > 10 {
		return "", ""
	}
	hasLetter := false
	for i := 0; i < len(ext); i++ {
		c := ext[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
			hasLetter = true
		case c >= '0' && c <= '9':
		default:
			return "", ""
		}
	}
	if !hasLetter {
		return "", ""
	}
	stem := strings.TrimSpace(keyword[:dot])
	if stem == "" {
		return "", ""
	}
	return stem, ext
}

func knowledgeMatchesOriginalStem(k *types.Knowledge, stem, ext string) bool {
	if k == nil || !knowledgeMatchesKeyword(k, stem) {
		return false
	}
	var declared []string
	if ft := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(k.FileType)), "."); ft != "" && ft != "manual" && ft != "url" {
		declared = append(declared, ft)
	}
	if _, fnExt := splitOptionalFileExtension(strings.TrimSpace(k.FileName)); fnExt != "" {
		declared = append(declared, strings.ToLower(fnExt))
	}
	if len(declared) == 0 {
		if _, titleExt := splitOptionalFileExtension(strings.TrimSpace(k.Title)); titleExt != "" {
			declared = append(declared, strings.ToLower(titleExt))
		}
	}
	if len(declared) == 0 {
		return true
	}
	return slices.Contains(declared, strings.ToLower(ext))
}

func matchOriginal(k *types.Knowledge, f OriginalFilter) (originalCandidate, bool) {
	c := originalCandidate{linkOnly: k.Type == "url" && k.FilePath == "", DocID: k.ID, Title: cleanOriginalLabel(k.Title), Source: k.Channel, Folder: cleanOriginalLabel(k.FolderPath), fingerprint: types.KnowledgeDistributionFingerprint(k)}
	var lifecycle types.KnowledgeLifecycle
	if k.OctoLifecycle != nil && json.Unmarshal([]byte(*k.OctoLifecycle), &lifecycle) == nil {
		c.Version = cleanOriginalLabel(lifecycle.Version)
		if strings.TrimSpace(lifecycle.SourceRef) != "" && strings.TrimSpace(lifecycle.Product) != "" && c.Version == lifecycle.Version {
			c.series = lifecycle.Product + "\x00" + lifecycle.SourceRef
		}
	} else if k.IsManual() {
		if meta, err := k.ManualMetadata(); err == nil && meta != nil {
			c.Version = strconv.Itoa(meta.Version)
		}
	}
	if (f.Document != "" && f.Document != k.ID) || (f.Folder != "" && f.Folder != c.Folder) || (f.Source != "" && f.Source != c.Source && f.Source != lifecycle.SourceRef) {
		return c, false
	}
	return c, f.Version == "" || f.Version == "latest" || f.Version == c.Version
}

// Across separate documents compare only explicitly related, published
// semantic versions. Updated-at and relevance never establish a version.
func latestOriginal(rows []originalCandidate) []originalCandidate {
	var latest []originalCandidate
	var best string
	for _, r := range rows {
		version := r.Version
		if strings.HasPrefix(version, "v") || strings.HasPrefix(version, "V") {
			version = version[1:]
		}
		version = "v" + version
		if r.series == "" || r.series != rows[0].series || !semver.IsValid(version) {
			if len(rows) == 1 {
				return nil
			}
			return rows
		}
		switch semver.Compare(version, best) {
		case 1:
			latest = []originalCandidate{r}
			best = version
		case 0:
			latest = append(latest, r)
		}
	}
	return latest
}

// Selection handles are newly minted on each call. Hash length-prefixed
// identity fields so neither a handle nor a private path enters the outcome.
func originalOutcomeID(kbID, kind string, fields ...string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "%d:%s", len(kbID), kbID)
	for _, field := range fields {
		_, _ = fmt.Fprintf(h, "%d:%s", len(field), field)
	}
	sum := h.Sum(nil)
	return fmt.Sprintf("original:%s:%s:%x", kbID, kind, sum[:12])
}

func originalCandidateIDs(kbID string, candidates []originalCandidate) []string {
	var ids []string
	for _, c := range candidates {
		if c.DocID != "" {
			ids = append(ids, "original:"+kbID+":"+c.DocID)
		}
	}
	if len(ids) < 2 {
		return ids
	}
	return dedupNonEmptyStrings(ids)
}

func (t *ListDocumentsTool) locateOriginal(ctx context.Context, kbID, keyword string, filter OriginalFilter, page, pageSize int) (*types.ToolResult, error) {
	unavailable := func() (*types.ToolResult, error) { return t.originalResult(originalMatch{Status: "unavailable"}) }
	tenant, _ := types.TenantIDFromContext(ctx)
	if tenant == 0 || !types.IMOriginalScopeAllows(ctx, kbID) || t.catalog == nil || filter.ImageIndex < 0 || page > listDocumentsScopeCap || t.catalog.Check(ctx) != nil {
		return unavailable()
	}
	if owner := t.searchTargets.GetTenantIDForKB(kbID); owner != 0 && owner != tenant {
		return unavailable()
	}
	if filter.Batch {
		if keyword != "" || filter != (OriginalFilter{Folder: filter.Folder, Batch: true}) {
			return unavailable()
		}
		return t.locateBatch(ctx, kbID, filter.Folder)
	}
	normKeyword := normalizeOriginalKeyword(keyword)
	collectCandidates := func(queryKeyword string, matches func(*types.Knowledge) bool) ([]originalCandidate, bool, error) {
		// Resolve ambiguity across pages before issuing a selection. Even a single
		// match on the first page must not silently win against later candidates.
		docs, total, err := t.listScoped(ctx, kbID, queryKeyword, 1, listDocumentsScopeCap)
		if err != nil {
			return nil, false, err
		}
		if int64(len(docs)) < total || len(docs) > listDocumentsScopeCap {
			return nil, true, nil
		}
		var out []originalCandidate
		seen := map[string]bool{}
		for _, k := range docs {
			if !currentIMDocument(ctx, k) || k.KnowledgeBaseID != kbID || seen[k.ID] || !matches(k) {
				continue
			}
			if _, err := authorizeLoadedKnowledge(ctx, t.searchTargets, k, t.knowledgeService); err != nil {
				continue
			}
			seen[k.ID] = true
			if item, ok := matchOriginal(k, filter); ok {
				out = append(out, item)
			}
		}
		return out, false, nil
	}
	matchDoc := func(k *types.Knowledge) bool {
		return knowledgeMatchesKeyword(k, normKeyword)
	}
	rows, truncated, err := collectCandidates(normKeyword, matchDoc)
	if err != nil {
		return unavailable()
	}
	if truncated {
		return t.originalResult(originalMatch{Status: "narrow_query"})
	}
	if len(rows) == 0 && normKeyword != "" {
		if stem, ext := splitOptionalFileExtension(normKeyword); stem != "" && ext != "" {
			stemMatch := func(k *types.Knowledge) bool {
				return knowledgeMatchesOriginalStem(k, stem, ext)
			}
			stemRows, stemTruncated, stemErr := collectCandidates(stem, stemMatch)
			if stemErr != nil {
				return unavailable()
			}
			if stemTruncated {
				return t.originalResult(originalMatch{Status: "narrow_query"})
			}
			if len(stemRows) > 0 {
				rows = stemRows
				matchDoc = stemMatch
			}
		}
	}
	if filter.Version == "latest" {
		whole := slices.ContainsFunc(t.searchTargets, func(target *types.SearchTarget) bool {
			return target != nil && target.KnowledgeBaseID == kbID && searchTargetIsWholeKB(target)
		})
		if filter.Document != "" || !whole {
			return unavailable()
		}
		rows = latestOriginal(rows)
	}
	if len(rows) == 0 || t.catalog.Check(ctx) != nil {
		return unavailable()
	}
	slices.SortFunc(rows, func(a, b originalCandidate) int { return strings.Compare(a.DocID, b.DocID) })
	if len(rows) > 1 {
		start := min((page-1)*pageSize, len(rows))
		candidates := rows[start:min(start+pageSize, len(rows))]
		return t.originalResult(originalMatch{
			Status: "ambiguous", Total: len(rows), Candidates: candidates,
			outcomeIDs: originalCandidateIDs(kbID, candidates),
		})
	}
	item := rows[0]
	if item.linkOnly {
		return t.originalResult(originalMatch{Status: "no_original", Total: 1})
	}
	reload := func(ctx context.Context) (*types.Knowledge, error) {
		k, err := t.knowledgeService.GetKnowledgeByIDOnly(ctx, item.DocID)
		if err != nil || !currentIMDocument(ctx, k) || k.KnowledgeBaseID != kbID || types.KnowledgeDistributionFingerprint(k) != item.fingerprint {
			return nil, types.ErrIncompleteRetrieval
		}
		if current, ok := matchOriginal(k, filter); !ok || current != item || !matchDoc(k) {
			return nil, types.ErrIncompleteRetrieval
		}
		return authorizeLoadedKnowledge(ctx, t.searchTargets, k, t.knowledgeService)
	}
	handle, ref, err := t.catalog.Select(ctx, filter.ImageIndex, reload)
	if err != nil {
		return t.originalResult(originalMatch{Status: "original_unavailable", Total: 1})
	}
	id := originalOutcomeID(kbID, "located", item.DocID, item.fingerprint, ref.Kind, ref.SHA256, strconv.Itoa(filter.ImageIndex))
	return t.originalResult(originalMatch{
		Status: "located", Total: 1, Candidates: rows, Handle: handle, Kind: ref.Kind, Name: ref.Name, Size: ref.Size,
		outcomeIDs: []string{id},
	})
}
