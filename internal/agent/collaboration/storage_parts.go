package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// PayloadRecord is owned by one group. Payload updates and child lookup keys
// commit in the same transaction as the group's version fence.
type PayloadRecord struct {
	GroupID string `gorm:"primaryKey;type:varchar(36)"`
	Body    string `gorm:"type:text;not null"`
}

// TableName returns the private cold storage table.
func (PayloadRecord) TableName() string { return "agent_collaboration_payloads" }

// ChildRecord is a lookup key, never an authorization grant. A child can be
// inherited by several groups and several children can share a parent.
type ChildRecord struct {
	GroupID        string `gorm:"primaryKey;type:varchar(36)"`
	ChildSessionID string `gorm:"primaryKey;type:text;index"`
}

// TableName returns the reverse child-session lookup table.
func (ChildRecord) TableName() string { return "agent_collaboration_children" }

type liveState struct {
	ParentLease, Deadline time.Time
	Attempts              []ModelAttempt
	EntryReserve          int `json:",omitempty"`
	Runs                  [][]liveRun
	Labels                map[string]string `json:",omitempty"`
	// Exact additional bytes in the original JSON representation. Hot
	// mutations can enforce the same history limit without reading the body.
	PayloadBytes int
}

type liveRun struct {
	ID          string
	Progress    *Progress
	Lease       time.Time
	ToolStarted bool
}

type coldPayload struct {
	Snapshot []byte
	Members  []coldMember
	Events   []string
}

type coldMember struct {
	ID, Config string
	Runs       []coldRun
}

type coldRun struct{ ID, Answer, Evidence string }

var errSplitData = errors.New("inconsistent collaboration payload")

// Detach on a private copy. The caller, status publisher and any Work claimed
// by the callback must still see the original aggregate after a successful CAS.
func splitGroup(g *Group, fullBytes int, hotOnly bool, previous Record) (Record, error) {
	core := *g
	core.Members = slices.Clone(g.Members)
	core.Events = slices.Clone(g.Events)
	live := liveState{ParentLease: g.ParentLease, Deadline: g.Deadline, EntryReserve: g.EntryReserve}
	cold := coldPayload{}
	if core.ParentWait != nil {
		w := *core.ParentWait
		cold.Snapshot = w.Snapshot
		if len(w.Snapshot) > 0 {
			w.Snapshot = nil
		}
		core.ParentWait = &w
	}
	if core.FixedTeam != nil {
		team := *core.FixedTeam
		live.Attempts = team.Attempts
		core.FixedTeam = &team
	} else if core.ModelAccount != nil {
		account := *core.ModelAccount
		live.Attempts = account.Attempts
		core.ModelAccount = &account
	}
	for i, e := range core.Events {
		if e.Kind == "message" {
			// The latest member message is part of the progress projection.
			cold.Events = append(cold.Events, "")
			continue
		}
		cold.Events = append(cold.Events, e.Content)
		core.Events[i].Content = ""
	}
	for i, m := range g.Members {
		if m == nil {
			return Record{}, errSplitData
		}
		member := *m
		core.Members[i] = &member
		member.Runs = slices.Clone(m.Runs)
		payload := coldMember{ID: m.ID, Config: m.ConfigJSON}
		member.ConfigJSON = ""
		var runs []liveRun
		for j, v := range m.Runs {
			if v == nil {
				return Record{}, errSplitData
			}
			run := *v
			member.Runs[j] = &run
			payload.Runs = append(payload.Runs, coldRun{v.ID, v.Result.Answer, v.Result.Evidence})
			run.Result.Answer, run.Result.Evidence = "", ""
			runs = append(runs, liveRun{v.ID, v.Progress, v.Lease, v.ToolStarted})
		}
		live.Runs = append(live.Runs, runs)
		cold.Members = append(cold.Members, payload)
	}
	row := Record{Status: g.Status, ParentMessageID: g.ParentMessageID, Compacted: g.compacted}
	if hotOnly {
		live.PayloadBytes = previous.payloadBytes
		live.Labels = previous.labels
	} else {
		live.Labels = g.statusLabels()
		withoutPayload, err := json.Marshal(core)
		if err != nil {
			return Record{}, err
		}
		live.PayloadBytes = fullBytes - len(withoutPayload)
		body, err := json.Marshal(cold)
		if err != nil {
			return Record{}, err
		}
		row.Body = string(body)
	}
	core.ParentLease, core.Deadline = time.Time{}, time.Time{}
	core.EntryReserve = 0
	if core.FixedTeam != nil {
		core.FixedTeam.Attempts = nil
	} else if core.ModelAccount != nil {
		core.ModelAccount.Attempts = nil
	}
	for _, m := range core.Members {
		for _, v := range m.Runs {
			v.Progress, v.Lease, v.ToolStarted = nil, time.Time{}, false
		}
	}
	data, err := json.Marshal(core)
	if err != nil {
		return Record{}, err
	}
	runtime, err := json.Marshal(live)
	if err != nil {
		return Record{}, err
	}
	row.Data, row.RuntimeData = string(data), string(runtime)
	return row, nil
}

// decode restores a single-statement snapshot. Legacy rows have no runtime
// column value, so the first successful mutation also upgrades their representation.
func (row *Record) decode(hotOnly bool) (*Group, error) {
	var g Group
	if err := json.Unmarshal([]byte(row.Data), &g); err != nil {
		return nil, fmt.Errorf("decode collaboration: %w", err)
	}
	if g.Scope != (Scope{row.TenantID, row.UserID, row.SessionID, row.ID}) {
		return nil, ErrScope
	}
	g.Revision = row.Version
	if row.RuntimeData == "" {
		return &g, nil
	}
	var live liveState
	if err := json.Unmarshal([]byte(row.RuntimeData), &live); err != nil {
		return nil, err
	}
	if len(live.Runs) != len(g.Members) || live.PayloadBytes < 0 {
		return nil, errSplitData
	}
	row.payloadBytes = live.PayloadBytes
	row.labels = live.Labels
	g.ParentLease, g.Deadline = live.ParentLease, live.Deadline
	g.EntryReserve = live.EntryReserve
	if g.FixedTeam != nil {
		g.FixedTeam.Attempts = live.Attempts
	} else if g.ModelAccount != nil {
		g.ModelAccount.Attempts = live.Attempts
	}
	var cold coldPayload
	if !hotOnly {
		if err := json.Unmarshal([]byte(row.Body), &cold); err != nil {
			return nil, fmt.Errorf("decode collaboration payload: %w", err)
		}
		if len(cold.Members) != len(g.Members) || len(cold.Events) != len(g.Events) {
			return nil, errSplitData
		}
		for i := range g.Events {
			if g.Events[i].Kind != "message" {
				g.Events[i].Content = cold.Events[i]
			}
		}
		if g.ParentWait != nil {
			g.ParentWait.Snapshot = cold.Snapshot
		}
	}
	for i, m := range g.Members {
		if m == nil || len(live.Runs[i]) != len(m.Runs) {
			return nil, errSplitData
		}
		if !hotOnly {
			c := cold.Members[i]
			if c.ID != m.ID || len(c.Runs) != len(m.Runs) {
				return nil, errSplitData
			}
			m.ConfigJSON = c.Config
		}
		for j, v := range m.Runs {
			r := live.Runs[i][j]
			if v == nil || r.ID != v.ID {
				return nil, errSplitData
			}
			v.Progress, v.Lease, v.ToolStarted = r.Progress, r.Lease, r.ToolStarted
			if !hotOnly {
				c := cold.Members[i].Runs[j]
				if c.ID != v.ID {
					return nil, errSplitData
				}
				v.Result.Answer, v.Result.Evidence = c.Answer, c.Evidence
			}
		}
	}
	return &g, nil
}

func childKeys(g *Group) []string {
	var ids []string
	for _, m := range g.Members {
		if m != nil && m.SessionID != "" {
			ids = append(ids, m.SessionID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func writeChildren(tx *gorm.DB, id string, ids []string) error {
	if err := tx.Where("group_id = ?", id).Delete(&ChildRecord{}).Error; err != nil {
		return err
	}
	if len(ids) == 0 {
		return nil
	}
	children := make([]ChildRecord, len(ids))
	for i, child := range ids {
		children[i] = ChildRecord{id, child}
	}
	return tx.Create(&children).Error
}

func (s *Store) commitParts(ctx context.Context, row, next Record, oldChildren, children []string) (bool, error) {
	changes := map[string]any{"version": row.Version + 1, "updated_at": time.Now().UTC()}
	if next.Compacted && !row.Compacted {
		// Maintenance must not make an old group the newest inheritance candidate.
		changes["updated_at"] = row.UpdatedAt
		changes["compacted"] = true
	}
	if next.Data != row.Data {
		changes["data"] = next.Data
	}
	if next.Status != row.Status {
		changes["status"] = next.Status
	}
	if next.RuntimeData != row.RuntimeData {
		changes["runtime_data"] = next.RuntimeData
	}
	if next.ParentMessageID != row.ParentMessageID {
		changes["parent_message_id"] = next.ParentMessageID
	}
	bodyChanged := row.Body != next.Body
	childrenChanged := row.RuntimeData == "" || !slices.Equal(oldChildren, children)
	if len(changes) == 2 && !bodyChanged && !childrenChanged {
		return false, nil
	}
	update := func(tx *gorm.DB) error {
		q := tx.Model(&Record{}).Where("id = ? AND tenant_id = ? AND user_id = ? AND session_id = ? AND version = ?",
			row.ID, row.TenantID, row.UserID, row.SessionID, row.Version).Updates(changes)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			return ErrConflict
		}
		if bodyChanged {
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "group_id"}}, DoUpdates: clause.AssignmentColumns([]string{"body"})}).
				Create(&PayloadRecord{GroupID: row.ID, Body: next.Body}).Error; err != nil {
				return err
			}
		}
		if childrenChanged {
			return writeChildren(tx, row.ID, children)
		}
		return nil
	}
	db := s.db.WithContext(ctx)
	if !bodyChanged && !childrenChanged {
		return true, update(db)
	}
	return true, db.Transaction(update)
}

// GroupsForMessages returns only the owner's requested page. A nil page is the
// compatibility path for callers deliberately requesting every prompt.
func (s *Store) GroupsForMessages(ctx context.Context, tenant uint64, user, session string, ids []string) ([]*Group, error) {
	if ids != nil && len(ids) == 0 {
		return nil, nil
	}
	q := s.db.WithContext(ctx).Joins(payloadJoin).Select("agent_collaborations.*, p.body AS body").
		Where("tenant_id = ? AND user_id = ? AND session_id = ?", tenant, user, session)
	if ids != nil {
		q = q.Where("(id IN ? OR parent_message_id IN ?)", ids, ids)
	}
	var rows []Record
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	groups := make([]*Group, 0, len(rows))
	for i := range rows {
		g, err := rows[i].decode(false)
		if errors.Is(err, ErrScope) {
			// History is a filtered projection. Omit a mismatched aggregate
			// without disclosing its existence or blocking other results.
			continue
		}
		if err != nil {
			return nil, err
		}
		groups = append(groups, g)
	}
	return groups, nil
}

// ChildGroups retrieves candidates only. Each action must still fence its
// specific run, prompt and owner before it performs a transition.
func (s *Store) ChildGroups(ctx context.Context, tenant uint64, user, child string, status []string) ([]Scope, error) {
	var rows []Record
	err := s.db.WithContext(ctx).Select("id", "session_id").
		Joins("JOIN agent_collaboration_children c ON c.group_id = agent_collaborations.id").
		Where("c.child_session_id = ? AND tenant_id = ? AND user_id = ? AND status IN ?", child, tenant, user, status).Find(&rows).Error
	scopes := make([]Scope, 0, len(rows))
	for _, row := range rows {
		scopes = append(scopes, Scope{tenant, user, row.SessionID, row.ID})
	}
	return scopes, err
}

// LeaseActive is only a recovery delay hint. It includes both parent and
// child renewals but never reads a private checkpoint or answer.
func (row Record) LeaseActive(now time.Time) bool {
	group, err := row.decode(true)
	if err != nil {
		return false
	}
	if group.Status == "active" && group.ParentOwner != "" && now.Before(group.ParentLease) {
		return true
	}
	for _, m := range group.Members {
		if m == nil {
			continue
		}
		for _, run := range m.Runs {
			if run != nil && (run.State == "running" || run.DrainingOwner != "" || run.State == "waiting" && run.Owner != "") && now.Before(run.Lease) {
				return true
			}
		}
	}
	return false
}

// Only this allowlisted name is duplicated alongside progress. Template
// workers use their pinned name. Inherited workers use the task name.
func (g *Group) statusLabels() map[string]string {
	labels := make(map[string]string, len(g.Members))
	for _, m := range g.Members {
		var label struct {
			Inherited json.RawMessage `json:"inherited"`
			Agent     struct {
				Name string `json:"name"`
			} `json:"agent"`
		}
		if json.Unmarshal([]byte(m.ConfigJSON), &label) != nil {
			continue
		}
		if len(label.Inherited) > 0 && string(label.Inherited) != "null" {
			labels[m.ID] = m.Name
		} else if label.Agent.Name != "" {
			labels[m.ID] = label.Agent.Name
		}
	}
	return labels
}

func applyStatusLabels(view StatusSnapshot, labels map[string]string) StatusSnapshot {
	for i := range view.Tasks {
		view.Tasks[i].DisplayName = labels[view.Tasks[i].ID]
	}
	return view
}

// NamedStatus applies the pinned display names to an already authorized view.
func (g *Group) NamedStatus(view StatusSnapshot) StatusSnapshot {
	return applyStatusLabels(view, g.statusLabels())
}

// ReadWebStatus rechecks the current parent and revision in a scoped SELECT.
// Do not expose a partially hydrated Group to the caller or fall back to the
// privileged usage projection. Legacy records still carry the original config.
func (s *Store) ReadWebStatus(ctx context.Context, scope Scope) (StatusSnapshot, string, error) {
	row, g, err := s.readParts(ctx, scope, 0, true)
	if err != nil {
		return StatusSnapshot{}, "", err
	}
	if g.LocalOwner != "" {
		return StatusSnapshot{}, "", ErrScope
	}
	labels := row.labels
	if row.RuntimeData == "" {
		labels = g.statusLabels()
	}
	return applyStatusLabels(g.StatusView(), labels), g.ParentMessageID, nil
}
