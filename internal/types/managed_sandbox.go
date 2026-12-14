package types

import "strings"

// ManagedSandboxSelection is an explicit agent-side grant, never a request hint.
type ManagedSandboxSelection struct {
	Profile      string   `json:"profile" yaml:"profile"`
	CandidateIDs []string `json:"candidate_ids" yaml:"candidate_ids"`
}

// ValidManagedSandboxProfile reports whether the named profile is supported.
func ValidManagedSandboxProfile(name string) bool {
	switch name {
	case "office", "data", "browser", "custom":
		return true
	}
	return false
}

// Valid checks the profile and candidate IDs before tenant authorization.
func (s *ManagedSandboxSelection) Valid() bool {
	if s == nil || !ValidManagedSandboxProfile(s.Profile) || len(s.CandidateIDs) == 0 || len(s.CandidateIDs) > 8 {
		return false
	}
	seen := make(map[string]bool, len(s.CandidateIDs))
	for _, id := range s.CandidateIDs {
		if id == "" || id == SandboxConfigIDGlobalDefault || id != strings.TrimSpace(id) || len(id) > 36 || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
