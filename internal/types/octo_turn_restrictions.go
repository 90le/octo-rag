package types

import (
	"strings"
	"unicode"
)

// TurnRestrictions captures deterministic per-turn collaboration restrictions
// derived from explicit slash commands or structured turn/tool policy flags.
// User intent can only narrow the authenticated policy; never derive a
// destination, a new permission, or a persistent preference from these flags.
type TurnRestrictions struct {
	NoInternal bool `json:"no_internal,omitempty"`
	NoExternal bool `json:"no_external,omitempty"`
}

// OctoTurnRestrictions is shared by IM admission and rule preview.
// It inspects ONLY explicit leading slash-command prefixes (/local, /solo,
// /no-external, /no-internal, with optional @<bot> suffix) and never runs
// heuristic regexes over natural language.
func OctoTurnRestrictions(question string) (noInternal, noExternal bool) {
	r, _, _ := parseLeadingTurnRestriction(question)
	return r.NoInternal, r.NoExternal
}

// ParseTurnRestrictions returns structured restrictions parsed deterministically
// from explicit leading slash commands (with optional @<bot> suffix).
func ParseTurnRestrictions(question string) TurnRestrictions {
	r, _, _ := parseLeadingTurnRestriction(question)
	return r
}

// StripTurnRestrictionPrefix recognizes an explicit leading slash-restriction
// token (/local, /solo, /no-external, /no-internal, with optional @<bot> suffix)
// and returns the remaining trimmed question text with matched=true, or
// (question, false) when no restriction prefix matched.
func StripTurnRestrictionPrefix(question string) (string, bool) {
	_, rest, matched := parseLeadingTurnRestriction(question)
	return rest, matched
}

func parseLeadingTurnRestriction(question string) (r TurnRestrictions, rest string, matched bool) {
	trimmed := strings.TrimSpace(question)
	if !strings.HasPrefix(trimmed, "/") {
		return TurnRestrictions{}, question, false
	}
	cmd := trimmed
	if idx := strings.IndexFunc(trimmed, unicode.IsSpace); idx >= 0 {
		cmd = trimmed[:idx]
	}
	tok, bot, hasAt := strings.Cut(strings.ToLower(cmd), "@")
	if hasAt && (bot == "" || strings.ContainsRune(bot, '/')) {
		return TurnRestrictions{}, question, false
	}
	switch tok {
	case "/local", "/solo":
		r = TurnRestrictions{NoInternal: true, NoExternal: true}
	case "/no-external":
		r = TurnRestrictions{NoInternal: false, NoExternal: true}
	case "/no-internal":
		r = TurnRestrictions{NoInternal: true, NoExternal: false}
	default:
		return TurnRestrictions{}, question, false
	}
	return r, strings.TrimSpace(trimmed[len(cmd):]), true
}

// ApplyTurnRestrictionFlags combines explicit restriction flags deterministically.
// When localOnly is true, both internal collaboration and external consultation are disabled.
func ApplyTurnRestrictionFlags(noInternal, noExternal, localOnly, optOutInternal, optOutExternal bool) (bool, bool) {
	if localOnly {
		return true, true
	}
	return noInternal || optOutInternal, noExternal || optOutExternal
}

// Apply merges structured turn/tool opt-out flags into a TurnRestrictions value.
func (r TurnRestrictions) Apply(localOnly, optOutInternal, optOutExternal bool) TurnRestrictions {
	noInternal, noExternal := ApplyTurnRestrictionFlags(r.NoInternal, r.NoExternal, localOnly, optOutInternal, optOutExternal)
	return TurnRestrictions{NoInternal: noInternal, NoExternal: noExternal}
}
