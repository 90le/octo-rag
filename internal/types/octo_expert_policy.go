package types

// ExpertPolicy restricts an agent or an exact Octo scope. A policy can never
// grant a target that the source, role or live membership did not authorize.
type ExpertPolicy struct {
	TenantID         uint64 `gorm:"primaryKey;autoIncrement:false"`
	Kind             string `gorm:"primaryKey"`
	OwnerID          string `gorm:"primaryKey"`
	Mode             string
	TargetIDs        string `gorm:"column:target_ids"`
	Strategy         string
	Revision         int64
	ExternalRevision *int64
}

// TableName binds both policy kinds to the versioned Octo restriction table.
func (ExpertPolicy) TableName() string { return "octo_expert_policies" }
