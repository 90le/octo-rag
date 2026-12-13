package types

// EmployeeRetrievalBinding is an owner-managed mapping for one signed
// subject on one workspace application. No external ID is a local user ID.
type EmployeeRetrievalBinding struct {
	Subject          string   `json:"subject"`
	UserID           string   `json:"user_id"`
	KnowledgeBaseIDs []string `json:"knowledge_base_ids"`
}
