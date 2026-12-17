// Package collaboration owns durable agent work. Queue notifications are hints;
// the database is the authority for admission, ownership and cancellation.
package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

var (
	// ErrConflict indicates a stale revision or execution lease.
	ErrConflict = errors.New("collaboration changed; refresh its state")
	// ErrClosed indicates that the collaboration no longer accepts work.
	ErrClosed = errors.New("collaboration is closed")
	// ErrScope indicates that the caller cannot access the requested collaboration.
	ErrScope = errors.New("collaboration is outside the caller's scope")
	// ErrHistoryLimit indicates that an active aggregate cannot accept more history.
	ErrHistoryLimit = errors.New("collaboration history limit reached")
	// ErrInvalidControl indicates an unsupported operation or malformed payload.
	ErrInvalidControl = errors.New("invalid collaboration control")
)

// maxAggregateBytes bounds one serialized collaboration aggregate.
var maxAggregateBytes = 32 << 20

// isFenceError reports a durable ownership or admission decision, as opposed
// to a transient store failure that may be retried.
func isFenceError(err error) bool {
	return errors.Is(err, ErrConflict) || errors.Is(err, ErrClosed) || errors.Is(err, ErrScope) ||
		errors.Is(err, ErrHistoryLimit)
}

// Record is an aggregate with an optimistic concurrency fence. One bounded
// document makes admission, event publication and the pending-work outbox atomic
// on both SQLite and PostgreSQL, without relying on process-local locks.
type Record struct {
	ID        string `gorm:"primaryKey;type:varchar(36)"`
	TenantID  uint64 `gorm:"not null"`
	UserID    string `gorm:"type:varchar(64);not null"`
	SessionID string `gorm:"type:varchar(36);not null"`
	Status    string `gorm:"type:varchar(32);not null;index"`
	Version   int64  `gorm:"not null"`
	Data      string `gorm:"type:text;not null"`
	UpdatedAt time.Time
}

// TableName returns the durable collaboration aggregate table.
func (Record) TableName() string { return "agent_collaborations" }

// Scope identifies a collaboration within its tenant, user and session.
type Scope struct {
	TenantID              uint64
	UserID, SessionID, ID string
}

// Group holds the parent state, children and ordered mailbox in one atomic aggregate.
type Group struct {
	// Revision is the database CAS version, never a caller-provided JSON field.
	Revision        int64 `json:"-"`
	InputBytes      int
	RootBudget      *taskBudget `json:"root_budget,omitempty"`
	Goals           *GoalPlan   `json:"goals,omitempty"`
	SuccessorID     string      // durable admission for a subsequent human turn
	ParentMessageID string
	ParentOwner     string
	ParentLease     time.Time
	ParentWait      *ParentWait
	// ParentClosePending keeps interrupted/expired parents recoverable until their transcript and stream are closed.
	ParentClosePending bool
	RootQuery          string
	FixedTeam          *FixedTeamState `json:"fixed_team,omitempty"`
	Scope              Scope
	Status             string
	Members            []*Member
	Events             []Event
	Requests           map[string]string
	NextSequence       int64
	Deadline           time.Time
	// The roster is immutable after first admission. Limits may only decrease.
	// LocalOwner binds channel work to a runtime with an in-memory capability.
	Configured bool                       `json:"configured,omitempty"`
	Config     *types.CollaborationConfig `json:"team_config,omitempty"`
	LocalOwner string                     `json:"local_owner,omitempty"`
	// Only an authenticated native receiver can replace a lost parent. The
	// digest is a correlation fence, never a grant or a credential.
	OriginDigest string `json:"origin_digest,omitempty"`
	Rebinding    bool   `json:"rebinding,omitempty"`
	PlanRevision int64  `json:"plan_revision,omitempty"`
}

// Member is a named child task with its execution history and incoming mailbox.
type Member struct {
	// Inherited instances remain addressable across parent turns but are not
	// current-turn UI tasks until explicitly continued.
	Inherited bool      `json:"inherited,omitempty"`
	ID        string    `json:"member_id"`
	Name      string    `json:"task_name"`
	AgentID   string    `json:"agent_id"`
	Target    MemberRef `json:"target,omitzero"`
	SessionID string    `json:"session_id"`
	// ConfigJSON is stored separately from the model-visible projection.
	ConfigJSON string  `json:"config_snapshot"`
	Runs       []*Run  `json:"runs"`
	Mail       []Event `json:"mail,omitempty"`
}

// Progress is bounded operational telemetry, not model reasoning or tool payloads.
type Progress struct {
	Phase      string    `json:"phase"`
	ToolName   string    `json:"tool_name,omitempty"`
	ToolCallID string    `json:"tool_call_id,omitempty"`
	Iteration  int       `json:"iteration,omitempty"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Run tracks one child execution, its lease and eventual result.
type Run struct {
	// Inherited identifies a baseline run copied from an earlier parent turn.
	Inherited       bool         `json:"inherited,omitempty"`
	Prompt          *PromptState `json:"prompt,omitempty"`
	Progress        *Progress    `json:"progress,omitempty"`
	ID              string       `json:"run_id"`
	State           string       `json:"status"`
	Query           string       `json:"query"`
	Owner           string       `json:"-"`
	Lease           time.Time    `json:"lease_until"`
	Attempt         int          `json:"attempt"`
	CancelRequested bool         `json:"cancel_requested"`
	Result          Result       `json:"result"`
	// InputRuns conservatively records other published results available to
	// the delegating parent when this work was created.
	InputRuns []string `json:"input_runs,omitempty"`
	// DeliveredSequence fences automatic followups even when the executor cannot return a result.
	DeliveredSequence int64  `json:"delivered_sequence,omitempty"`
	PromptID          string `json:"prompt_id,omitempty"`
	MessageID         string `json:"message_id,omitempty"`
	UserMessageID     string `json:"user_message_id,omitempty"`
	// Pausing keeps the lease and the original execution. The version only
	// changes on user controls, not on progress updates or lease renewals.
	Paused         bool       `json:"paused,omitempty"`
	ControlVersion int64      `json:"control_version,omitempty"`
	StartedAt      *time.Time `json:"started_at,omitempty"`
	Deadline       *time.Time `json:"deadline,omitempty"`
	ToolStarted    bool       `json:"tool_started,omitempty"`
	// Revocation is immediate. The old worker still occupies a slot until it
	// acknowledges cancellation or the old lease expires.
	DrainingOwner string `json:"draining_owner,omitempty"`
	// RetrySafe is affirmative evidence from a known executor outcome. Older
	// aggregates, lost leases and unfinished approvals never opt into retry.
	RetrySafe            bool             `json:"retry_safe,omitempty"`
	Remote               *ExecutionHandle `json:"remote,omitempty"`
	PreviousRemote       *ExecutionHandle `json:"previous_remote,omitempty"`
	PendingRemote        *remoteEnvelope  `json:"pending_remote,omitempty"`
	RemoteCancel         string           `json:"remote_cancel,omitempty"`
	AcceptedPlanRevision int64            `json:"accepted_plan_revision,omitempty"`
}

// MarshalJSON preserves private ownership for persistence; model projections omit it.
func (r Run) MarshalJSON() ([]byte, error) {
	type alias Run
	return json.Marshal(struct {
		alias
		Owner string `json:"owner"`
	}{alias(r), r.Owner})
}

// UnmarshalJSON restores private ownership alongside the persisted execution state.
func (r *Run) UnmarshalJSON(b []byte) error {
	type alias Run
	v := struct {
		*alias
		Owner string `json:"owner"`
	}{alias: (*alias)(r)}
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	r.Owner = v.Owner
	return nil
}

// Result records a child’s answer, evidence and execution outcome.
type Result struct {
	// Remote is a private transport signal. The persisted handle lives on Run;
	// publish must never include it in a model-visible mailbox event.
	Remote *ExecutionHandle `json:"-"`
	// Uncertain flags recovered adapter failures that must never be retried.
	// Only the resulting retry decision is persisted.
	Uncertain bool `json:"-"`
	// Artifacts are runtime-produced metadata, never parsed from model prose.
	Artifacts        types.MessageArtifacts `json:"artifacts,omitempty"`
	Truncated        bool                   `json:"truncated,omitempty"`
	Evidence         string                 `json:"evidence,omitempty"`
	Answer           string                 `json:"answer,omitempty"`
	Error            string                 `json:"error,omitempty"`
	MessageID        string                 `json:"message_id,omitempty"`
	ConsumedSequence int64                  `json:"consumed_sequence,omitempty"`
	Suspended        bool                   `json:"suspended,omitempty"`
	Usage            *Usage                 `json:"usage,omitempty"`
	ModelID          string                 `json:"model_id,omitempty"`
}

// Event is an ordered, run-correlated mailbox message.
type Event struct {
	Sequence int64  `json:"sequence"`
	From     string `json:"from"`
	RunID    string `json:"run_id,omitempty"`
	Kind     string `json:"kind"`
	Content  string `json:"content"`
}

// Store persists collaboration aggregates using optimistic concurrency.
type Store struct {
	db      *gorm.DB
	wakeups localWakeups
	// OnStatus runs after a successful commit, never inside a retried mutation.
	// Consumers must tolerate duplicate and out-of-order snapshots by revision.
	OnStatus func(context.Context, *Group)
}

// NewStore wraps a database connection for collaboration persistence.
func NewStore(db *gorm.DB) *Store { return &Store{db: db} }

// Ensure creates a scoped group if absent and verifies access to an existing group.
func (s *Store) Ensure(ctx context.Context, scope Scope) error {
	return s.ensure(ctx, scope, nil)
}

func (s *Store) ensure(ctx context.Context, scope Scope, members []*Member) error {
	return s.insert(ctx, scope, members, "", "", "", time.Time{})
}

func (s *Store) insert(ctx context.Context, scope Scope, members []*Member, localOwner, parentOwner, origin string, lease time.Time) error {
	if scope.ID == "" || scope.SessionID == "" || scope.UserID == "" || scope.TenantID == 0 {
		return ErrScope
	}
	g := Group{
		Scope: scope, Status: "active", Members: members,
		Requests: map[string]string{}, Deadline: time.Now().Add(collaborationHorizon),
		LocalOwner: localOwner, ParentOwner: parentOwner, ParentLease: lease,
		OriginDigest: origin,
	}
	if localOwner != "" {
		g.ParentMessageID = scope.ID
		g.RootBudget = &taskBudget{}
	}
	b, err := json.Marshal(g)
	if err != nil {
		return err
	}
	r := Record{
		ID:        scope.ID,
		TenantID:  scope.TenantID,
		UserID:    scope.UserID,
		SessionID: scope.SessionID,
		Status:    g.Status,
		Version:   1,
		Data:      string(b),
	}
	q := s.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(&r)
	if q.Error != nil {
		return q.Error
	}
	if localOwner != "" && q.RowsAffected != 1 {
		return ErrConflict
	}
	_, err = s.Read(ctx, scope)
	return err
}

func (s *Store) read(ctx context.Context, scope Scope) (Record, *Group, error) {
	return s.readChanged(ctx, scope, 0)
}

// readChanged omits the potentially large history when a waiting caller has
// already examined this revision. Even an unchanged poll must match the full
// scope. A single SELECT avoids a race between checking and reading a version.
func (s *Store) readChanged(ctx context.Context, scope Scope, seen int64) (Record, *Group, error) {
	var row Record
	q := s.db.WithContext(ctx)
	if seen > 0 {
		q = q.Select("version, CASE WHEN version = ? THEN '' ELSE data END AS data", seen)
	}
	err := q.
		Where("id = ? AND tenant_id = ? AND user_id = ? AND session_id = ?",
			scope.ID,
			scope.TenantID,
			scope.UserID,
			scope.SessionID).
		First(&row).
		Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, nil, ErrScope
	}
	if err != nil {
		return row, nil, err
	}
	if seen > 0 && row.Version == seen {
		return row, nil, nil
	}
	var g Group
	if err = json.Unmarshal([]byte(row.Data), &g); err != nil {
		return row, nil, fmt.Errorf("decode collaboration: %w", err)
	}
	g.Revision = row.Version
	return row, &g, nil
}

func (s *Store) Read(ctx context.Context, scope Scope) (*Group, error) {
	_, g, e := s.read(ctx, scope)
	return g, e
}

// Change callbacks can be retried: no IO or non-idempotent external actions in fn.
//
// An active aggregate that would exceed maxAggregateBytes is closed instead of
// rejecting every later mutation, including the cancellation that would end it.
// The caller's mutation is discarded and ErrHistoryLimit is returned.
func (s *Store) Change(ctx context.Context, scope Scope, fn func(*Group) error) error {
	forceClose := false
	for attempt := 0; attempt < 60; attempt++ {
		row, g, err := s.read(ctx, scope)
		if err == nil {
			before := g.StatusView()
			previousEvents := len(g.Events)
			parentMessageID := g.ParentMessageID
			if forceClose {
				closeForHistoryLimit(g)
			} else {
				if owner, ok := ctx.Value(parentOwnerKey{}).(string); ok &&
					(g.ParentOwner != owner || time.Now().After(g.ParentLease)) {
					return ErrConflict
				}
				if err = fn(g); err != nil {
					return err
				}
			}
			var b []byte
			b, err = json.Marshal(g)
			if err == nil && len(b) > maxAggregateBytes {
				if g.Status == "active" && !forceClose {
					forceClose = true
					continue
				}
				compactClosed(g)
				if b, err = json.Marshal(g); err == nil && len(b) > maxAggregateBytes {
					return ErrHistoryLimit
				}
			}
			if err == nil {
				if string(b) == row.Data && g.Status == row.Status {
					if forceClose {
						return ErrHistoryLimit
					}
					return nil
				}
				q := s.db.WithContext(ctx).
					Model(&Record{}).
					Where("id = ? AND version = ?", row.ID, row.Version).
					Updates(map[string]any{
						"data":       string(b),
						"status":     g.Status,
						"version":    row.Version + 1,
						"updated_at": time.Now().UTC(),
					})
				err = q.Error
				if err == nil && q.RowsAffected == 1 {
					g.Revision = row.Version + 1
					s.wakeups.committed(scope, g, previousEvents)
					after := g.StatusView()
					after.Revision = before.Revision
					if s.OnStatus != nil &&
						(parentMessageID != g.ParentMessageID || !reflect.DeepEqual(before, after)) {
						s.OnStatus(context.WithoutCancel(ctx), g)
					}
					if forceClose {
						return ErrHistoryLimit
					}
					return nil
				}
			}
		}
		if err != nil && !strings.Contains(err.Error(), "locked") && !strings.Contains(err.Error(), "busy") {
			return err
		}
		t := time.NewTimer(time.Duration(min(attempt+1, 20)) * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return ErrConflict
}

// Pending lists groups that require scheduling, recovery or cancellation.
func (s *Store) Pending(ctx context.Context) ([]Scope, error) {
	var rows []Record
	if err := s.db.WithContext(ctx).Select("id, tenant_id, user_id, session_id").Where("status IN ?",
		[]string{
			"active",
			"cancelling",
		}).Order("updated_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Scope, 0, len(rows))
	for _, r := range rows {
		out = append(out, Scope{r.TenantID, r.UserID, r.SessionID, r.ID})
	}
	return out, nil
}

func current(m *Member) *Run {
	if len(m.Runs) == 0 {
		return nil
	}
	return m.Runs[len(m.Runs)-1]
}

func active(r *Run) bool {
	return r != nil && (r.State == "queued" || r.State == "running" || r.State == "waiting")
}

func member(g *Group, target string) (*Member, error) {
	for _, m := range g.Members {
		if target == m.ID || target == m.Name || target == "/root/"+m.Name {
			return m, nil
		}
	}
	return nil, errors.New("unknown child agent in this collaboration")
}

// CanDeliverArtifacts requires a complete result, including on replay of
// older events that retained files after a failed or interrupted execution.
func (r Result) CanDeliverArtifacts(state string) bool {
	return state == "succeeded" && !r.Suspended && !r.Truncated && r.Error == ""
}

func publish(g *Group, m *Member, r *Run) {
	g.NextSequence++
	payload := struct {
		Result    Result `json:"result"`
		SessionID string `json:"session_id"`
	}{r.Result, m.SessionID}
	// The parent mailbox becomes model context and transcript history. Billing
	// data must be available only through the explicitly privileged projection.
	payload.Result.Usage, payload.Result.ModelID = nil, ""
	if r.CancelRequested || !r.Result.CanDeliverArtifacts(r.State) {
		payload.Result.Artifacts = nil
	}
	data, _ := json.Marshal(payload)
	g.Events = append(g.Events, Event{g.NextSequence, m.Name, r.ID, r.State, string(data)})
}

func reserveInput(g *Group, n int) error {
	if g.InputBytes+n > 512<<10 {
		return errors.New("collaboration input budget exhausted")
	}
	g.InputBytes += n
	return nil
}
