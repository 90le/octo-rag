package octointegration

import (
	"context"
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
	"gorm.io/gorm"
)

// Resolve only the opaque IDs returned by this caller's current authority.
// One scope lookup and bounded catalog reads avoid per-expert SQL round trips.
// Route revalidates the selected registration and permission after discovery.
func (s *RelayStore) relayCatalog(ctx context.Context, tenant uint64, scope string, ids []string) ([]relayRuleRow, string, error) {
	db := s.db.WithContext(ctx)
	var source Scope
	if !isDMScopeID(scope) {
		err := verifiedRelayScopes(db, tenant).Select("group_id").Where("id = ?", scope).Take(&source).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, "", nil
		}
		if err != nil {
			return nil, "", err
		}
	}
	var catalog []relayRuleRow
	for batch := range slices.Chunk(ids, 128) {
		var rows []relayRuleRow
		err := db.Model(&RelayTarget{}).Select("*").Where("tenant_id = ? AND id IN ?", tenant, batch).Order("id").Find(&rows).Error
		if err != nil {
			return nil, "", err
		}
		catalog = append(catalog, rows...)
	}
	return catalog, source.GroupID, nil
}

func relayNormalized(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(norm.NFKC.String(text)), " "))
}

func splitRelayTopicSegments(text string) []string {
	return strings.FieldsFunc(text, func(r rune) bool {
		return strings.ContainsRune(",、;。|:", r)
	})
}

// IsRelayContinuation previously matched phrasing heuristics; continuation is
// now driven strictly by structured ContinueTopic or native quote metadata.
func IsRelayContinuation(string) bool {
	return false
}

func isRelayProfileLabel(code string) bool {
	if len(code) < 2 || len(code) > 32 {
		return false
	}
	for i := 0; i < len(code); i++ {
		c := code[i]
		isLetter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter {
				return false
			}
		} else if !isLetter && !isDigit && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func parentheticalCodeGroups(s string) []string {
	var groups []string
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		nextIdx := i + size
		if nextIdx < len(s) && s[nextIdx] == '(' && r != '(' && r != ')' && !unicode.IsSpace(r) {
			rest := s[nextIdx+1:]
			closeIdx := strings.IndexByte(rest, ')')
			openIdx := strings.IndexByte(rest, '(')
			if closeIdx > 0 && (openIdx < 0 || closeIdx < openIdx) {
				groups = append(groups, rest[:closeIdx])
				i = nextIdx + 1 + closeIdx + 1
				continue
			}
		}
		i = nextIdx
	}
	return groups
}

// relayProfileAliases suggests complete product codes, never free-form
// substrings, instructions or addresses. Explicit aliases keep priority.
// This is a preview aid, not a change to active matching or disclosure.
func relayProfileAliases(description string, explicit []string) []string {
	names := slices.Clone(explicit)
	for _, group := range parentheticalCodeGroups(norm.NFKC.String(description)) {
		parts := strings.Split(group, "/")
		if !slices.Contains(parts, "") && len(parts) <= 20 {
			var inferred []string
			for _, raw := range parts {
				code := strings.TrimSpace(raw)
				if !isRelayProfileLabel(code) || strings.HasSuffix(strings.ToLower(code), "_bot") {
					inferred = nil
					break
				}
				if !slices.ContainsFunc(names, func(name string) bool { return strings.EqualFold(name, code) }) && !slices.ContainsFunc(inferred, func(name string) bool { return strings.EqualFold(name, code) }) {
					inferred = append(inferred, code)
				}
			}
			if len(names)+len(inferred) <= 20 {
				names = append(names, inferred...)
			}
		}
	}
	return names
}
