package collaboration

import (
	"context"
	"slices"
)

// FixedProductGrant is valid only for this native turn. The ticket refers to
// a disclosure-checked question. The coordinator can supply a follow-up
// task but cannot replace the recipient, principal or channel.
type FixedProductGrant struct {
	Ticket string
	// Followup reserves a run ticket. Its callback commits or releases only this reservation after Runtime.Send.
	Followup func(context.Context, ExecutionHandle, string) (string, func(bool), error)
	Read     func(context.Context, ExecutionHandle) (string, error)
	Check    func(context.Context) error
	Close    func()
}

// FixedTeamAdmission is constructed after the native account, sender,
// conversation and template revision have been verified. Never persist it.
type FixedTeamAdmission struct {
	Team            AdmittedTeam
	RequireInternal bool
	ProductRoster   func(context.Context, *Binding) (map[string]string, error)
	AssignProducts  func(context.Context, *Binding, map[string]string) (map[string]FixedProductGrant, error)
	Products        func(context.Context, *Binding) (map[string]FixedProductGrant, error)
}

type fixedTeamKey struct{}

// WithFixedTeam attaches a validated team to the current turn.
func WithFixedTeam(ctx context.Context, admission *FixedTeamAdmission) context.Context {
	return context.WithValue(ctx, fixedTeamKey{}, admission)
}

// FixedTeamFromContext returns the fixed plan admitted for this turn.
func FixedTeamFromContext(ctx context.Context) *FixedTeamAdmission {
	admission, _ := ctx.Value(fixedTeamKey{}).(*FixedTeamAdmission)
	return admission
}

// TeamSeat uses the name as a stable machine key within this revision. DisplayName and
// Role are descriptive only. Products never occupy a local resource profile.
type TeamSeat struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Kind        string   `json:"kind"`
	Ref         string   `json:"ref"`
	Revision    int64    `json:"revision,omitempty"`
	Role        string   `json:"role"`
	DependsOn   []string `json:"depends_on,omitempty"`
	ReviewOf    string   `json:"review_of,omitempty"`
	Optional    bool     `json:"optional,omitempty"`
}

// Dependencies includes the exact result being reviewed. A review is a
// dependency even when the editor did not repeat it in depends_on.
func (s TeamSeat) Dependencies() []string {
	if s.ReviewOf == "" || slices.Contains(s.DependsOn, s.ReviewOf) {
		return slices.Clone(s.DependsOn)
	}
	return append(slices.Clone(s.DependsOn), s.ReviewOf)
}

// AdmittedTeam omits the editor, ownership and sharing configuration.
type AdmittedTeam struct {
	ID, LeadAgentID                  string
	Revision                         int64
	Versions                         map[string]int64
	CoordinatorAgentID, Instructions string
	Seats                            []TeamSeat
}
