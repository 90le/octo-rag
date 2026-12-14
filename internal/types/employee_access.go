package types

import "regexp"

// EmployeeRetrievalBinding is an owner-managed mapping for one signed
// subject on one workspace application. No external ID is a local user ID.
type EmployeeRetrievalBinding struct {
	Subject          string                `json:"subject"`
	UserID           string                `json:"user_id"`
	KnowledgeBaseIDs []string              `json:"knowledge_base_ids"`
	ExpertGrants     []EmployeeExpertGrant `json:"expert_grants,omitempty"`
}

// EmployeeExpertGrant grants one signed employee app bounded invoke, query,
// or artifact download access to one reviewed expert or team revision.
type EmployeeExpertGrant struct {
	Kind       string `json:"kind"`
	ID         string `json:"id"`
	Revision   int64  `json:"revision"`
	Invoke     bool   `json:"invoke"`
	Query      bool   `json:"query"`
	Download   bool   `json:"download"`
	DailyLimit int    `json:"daily_limit"`
}

var employeeExpertID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,128}$`)

// ValidEmployeeExpertID reports whether id is safe for expert, team, and task identifiers.
func ValidEmployeeExpertID(id string) bool { return employeeExpertID.MatchString(id) }

// ValidExpertGrants checks uniqueness, target kind, revision, permissions, and daily quotas.
func (g EmployeeRetrievalBinding) ValidExpertGrants() bool {
	seen := make(map[string]bool)
	for _, grant := range g.ExpertGrants {
		key := grant.Kind + ":" + grant.ID
		if seen[key] || (grant.Kind != "expert" && grant.Kind != "team") || !ValidEmployeeExpertID(grant.ID) ||
			grant.Revision < 1 || grant.DailyLimit < 1 || grant.DailyLimit > 100 || (!grant.Invoke && !grant.Query && !grant.Download) {
			return false
		}
		seen[key] = true
	}
	return len(seen) <= 100
}

// EmployeeExpertIdentity is installed only by signed employee authentication.
// The live tenant may have rotated signing settings during generation.
type EmployeeExpertIdentity struct {
	Subject  string
	Validate func(*Tenant, *TenantAPIKey) bool
}

// EmployeeExpertIdentityKey is the Gin context key holding the verified EmployeeExpertIdentity.
const EmployeeExpertIdentityKey = "octo.employee.expert.identity"
