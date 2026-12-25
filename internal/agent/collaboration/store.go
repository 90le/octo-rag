// Package collaboration owns durable agent work. Queue notifications are hints;
// the database is the authority for admission, ownership and cancellation.
package collaboration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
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
	// ErrStorageContention indicates transient optimistic-concurrency contention
	// after retries were exhausted. It wraps ErrConflict for compatibility.
	ErrStorageContention = fmt.Errorf("collaboration storage contention: %w", ErrConflict)
	// ErrClosed indicates that the collaboration no longer accepts work.
	ErrClosed = errors.New("collaboration is closed")
	// ErrScope indicates that the caller cannot access the requested collaboration.
	ErrScope = errors.New("collaboration is outside the caller's scope")
	// ErrStoppedBeforeDispatch marks explicit pre-send user control.
	ErrStoppedBeforeDispatch = errors.New("task stopped before dispatch")
	// ErrHistoryLimit indicates that an active aggregate cannot accept more history.
	ErrHistoryLimit = errors.New("collaboration history limit reached")
	// ErrInvalidControl indicates an unsupported operation or malformed payload.
	ErrInvalidControl = errors.New("invalid collaboration control")
)

// maxAggregateBytes bounds active history. No new work can use the small
// emergency space for stop metadata when an existing row is at this bound.
var maxAggregateBytes = 32 << 20

const stopMetadataBytes = 4096

// isFenceError reports a durable ownership or admission decision, as opposed
// to a transient store failure that may be retried.
func isFenceError(err error) bool {
	return errors.Is(err, ErrConflict) || errors.Is(err, ErrClosed) || errors.Is(err, ErrScope) ||
		errors.Is(err, ErrHistoryLimit)
}

// Record carries the authority and revision for one group. RuntimeData is
// updated independently of the private payload and indexed child assignments.
type Record struct {
	ID              string `gorm:"primaryKey;type:varchar(36)"`
	TenantID        uint64 `gorm:"not null"`
	UserID          string `gorm:"type:varchar(64);not null"`
	SessionID       string `gorm:"type:varchar(36);not null"`
	Status          string `gorm:"type:varchar(32);not null;index"`
	Version         int64  `gorm:"not null"`
	Data            string `gorm:"type:text;not null"`
	ParentMessageID string `gorm:"type:text;not null;default:''"`
	RuntimeData     string `gorm:"type:text;not null;default:''"`
	Compacted       bool   `gorm:"not null;default:false"`
	UpdatedAt       time.Time
	Body            string `gorm:"->;-:migration"`
	payloadBytes    int
	labels          map[string]string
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
	SharedEvidence   map[string]EvidenceVersion `json:"shared_evidence,omitempty"`
	Execution        *ExecutionJournal          `json:"execution,omitempty"`
	SettledBreakdown *types.CollaborationUsage  `json:"settled_breakdown,omitempty"`
	FirstIssue       *Issue                     `json:"first_issue,omitempty"`
	StopReason       string                     `json:"stop_reason,omitempty"`
	ModelSettled     ModelTotals                `json:"model_settled,omitzero"`
	// Maintenance marker, private to the terminal compaction mutation.
	compacted bool
	// Revision is the database CAS version, never a caller-provided JSON field.
	Revision        int64 `json:"-"`
	InputBytes      int
	RootBudget      *taskBudget `json:"root_budget,omitempty"`
	Goals           *GoalPlan   `json:"goals,omitempty"`
	SuccessorID     string      // durable admission for a subsequent human turn
	ParentMessageID string
	ExecutionPolicy *ExecutionPolicy `json:"execution_policy,omitempty"`
	ModelAccount    *ModelAccount    `json:"model_account,omitempty"`
	EntryReserve    int              `json:"entry_reserve,omitempty"`
	RootStartedAt   time.Time        `json:"root_started_at,omitzero"`
	ParentOwner     string
	ParentLease     time.Time
	ParentWait      *ParentWait
	// PlanSteps is the logical work graph. Legacy aggregates omit it and are
	// upgraded lazily on their next plan or dispatch mutation.
	PlanSteps map[string]*PlanStep `json:"plan_steps,omitempty"`
	// ParentClosePending keeps interrupted/expired parents recoverable until their transcript and stream are closed.
	ParentClosePending    bool
	ParentCancelRequested bool
	RootQuery             string
	FixedTeam             *FixedTeamState `json:"fixed_team,omitempty"`
	Scope                 Scope
	Status                string
	Members               []*Member
	Events                []Event
	Requests              map[string]string
	RequestSignatures     map[string]string `json:"request_signatures,omitempty"`
	NextSequence          int64
	Deadline              time.Time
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
	// ControlReceipts is a bounded, request-level idempotency cache. Keys are
	// request digests, never raw channel message IDs or credentials.
	ControlReceipts map[string]controlReceipt `json:"control_receipts,omitempty"`
	ControlOrder    int64                     `json:"control_order,omitempty"`
	// CancelExpected makes a repeated Web stop with the same observed revision
	// return the already committed result without cancelling anything twice.
	CancelExpected *int64 `json:"cancel_expected,omitempty"`
}

type controlReceipt struct {
	Digest string `json:"digest"`
	Order  int64  `json:"order"`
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
	ConfigJSON string     `json:"config_snapshot"`
	Clock      *TaskClock `json:"clock,omitempty"`
	Runs       []*Run     `json:"runs"`
	Mail       []Event    `json:"mail,omitempty"`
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
	Failure string `json:"failure,omitempty"`
	// Issued only on claim; never sent to agents or reused across reclaims.
	claimParent string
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
	// PromptSessionID pins the child session that owns PromptID across a
	// revised/reopened member session rotation. It is never used as authority.
	PromptSessionID string `json:"prompt_session_id,omitempty"`
	// PromptCancelReason records why an invalidated run's prompt must be
	// canceled by exact RunID/PromptID reconciliation.
	PromptCancelReason string `json:"prompt_cancel_reason,omitempty"`
	MessageID          string `json:"message_id,omitempty"`
	UserMessageID      string `json:"user_message_id,omitempty"`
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
	StepID               string           `json:"step_id,omitempty"`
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
	// SourceProof binds every model-visible result field to server-observed
	// sources. It is carried in the durable delivery envelope but never
	// rendered as model text.
	SourceProof *types.ResultSourceProof `json:"source_proof,omitempty"`
}

// Event is an ordered, run-correlated mailbox message.
type Event struct {
	Sequence int64  `json:"sequence"`
	From     string `json:"from"`
	RunID    string `json:"run_id,omitempty"`
	Kind     string `json:"kind"`
	Content  string `json:"content"`
	// SourceProof binds model-authored mailbox content (message/followup) to
	// its live sources. It is durable context, never rendered to the model.
	SourceProof *types.ResultSourceProof `json:"source_proof,omitempty"`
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
	now := time.Now()
	g := Group{
		Execution:     &ExecutionJournal{Version: 1},
		RootStartedAt: now,
		Scope:         scope, Status: "active", Members: members,
		Requests:   map[string]string{},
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
	if len(b) > maxAggregateBytes {
		return ErrHistoryLimit
	}
	r, err := splitGroup(&g, len(b), false, Record{})
	if err != nil {
		return err
	}
	r.ID, r.TenantID, r.UserID, r.SessionID, r.Version = scope.ID, scope.TenantID, scope.UserID, scope.SessionID, 1
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		q := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&r)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected != 1 {
			if localOwner != "" {
				return ErrConflict
			}
			return nil
		}
		if err := tx.Create(&PayloadRecord{GroupID: r.ID, Body: r.Body}).Error; err != nil {
			return err
		}
		if ids := childKeys(&g); len(ids) > 0 {
			return writeChildren(tx, r.ID, ids)
		}
		return nil
	})
	if err != nil {
		return err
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
	return s.readParts(ctx, scope, seen, false)
}

const payloadJoin = "LEFT JOIN agent_collaboration_payloads p ON p.group_id = agent_collaborations.id"

func (s *Store) readParts(ctx context.Context, scope Scope, seen int64, hotOnly bool) (Record, *Group, error) {
	var row Record
	q := s.db.WithContext(ctx)
	if !hotOnly {
		q = q.Joins(payloadJoin)
		if seen > 0 {
			q = q.Select("id, tenant_id, user_id, session_id, version, CASE WHEN version = ? THEN '' ELSE data END AS data, "+
				"CASE WHEN version = ? THEN '' ELSE runtime_data END AS runtime_data, CASE WHEN version = ? THEN '' ELSE p.body END AS body", seen, seen, seen)
		} else {
			q = q.Select("agent_collaborations.*, p.body AS body")
		}
	}
	err := q.Where("id = ? AND tenant_id = ? AND user_id = ? AND session_id = ?", scope.ID, scope.TenantID, scope.UserID, scope.SessionID).Take(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return row, nil, ErrScope
	}
	if err != nil || seen > 0 && row.Version == seen {
		return row, nil, err
	}
	g, err := row.decode(hotOnly)
	return row, g, err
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
	return s.change(ctx, scope, fn, nil, false)
}

type groupSnapshot struct {
	row   Record
	group *Group
}

// errRuntimeNoChange lets runtime callbacks bail out after hot-only checks
// without invoking splitGroup or json.Marshal.
var errRuntimeNoChange = errors.New("collaboration runtime unchanged")

// Only lease renewals, progress and budget accounting use this path. They do not
// consult or mutate snapshots, mail or results.
func (s *Store) changeRuntime(ctx context.Context, scope Scope, fn func(*Group) error) error {
	return s.change(ctx, scope, fn, nil, true)
}

func (s *Store) change(ctx context.Context, scope Scope, fn func(*Group) error, initial *groupSnapshot, hotOnly bool) error {
	forceClose := false
	for attempt := 0; attempt < 60; attempt++ {
		var row Record
		var g *Group
		var err error
		light := hotOnly && !forceClose
		if initial != nil {
			row, g = initial.row, initial.group
			initial = nil
		} else {
			row, g, err = s.readParts(ctx, scope, 0, light)
		}
		if err == nil {
			// Legacy rows are self-contained and can be upgraded in place.
			light = light && row.RuntimeData != ""
			before := g.StatusView()
			var oldChildren []string
			if !light {
				oldChildren = childKeys(g)
			}
			previousEvents := len(g.Events)
			previousSequence := g.NextSequence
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
			var fullBytes int
			if light {
				// On hot-only mutations, skip full json.Marshal(g) and reuse
				// previous.payloadBytes in splitGroup.
				next, splitErr := splitGroup(g, 0, true, row)
				if splitErr != nil {
					return splitErr
				}
				if len(next.Data)+len(next.RuntimeData)+row.payloadBytes > maxAggregateBytes {
					// Recheck the full aggregate before discarding or compacting
					// history. Never write a partial snapshot to cold storage.
					hotOnly = false
					continue
				}
				changed, commitErr := s.commitParts(ctx, row, next, nil, nil)
				err = commitErr
				if errors.Is(err, ErrConflict) {
					err = nil
					changed = false
				} else if !changed && err == nil {
					return nil
				}
				if err == nil && changed {
					g.Revision = row.Version + 1
					s.wakeups.committed(scope, g, previousEvents)
					after := g.StatusView()
					after.Revision = before.Revision
					if s.OnStatus != nil &&
						(parentMessageID != g.ParentMessageID || !reflect.DeepEqual(before, after)) {
						s.OnStatus(context.WithoutCancel(ctx), g)
					}
					return nil
				}
			} else {
				b, err = json.Marshal(g)
				fullBytes = len(b)
				if err == nil && fullBytes > maxAggregateBytes {
					if g.Status == "active" && !forceClose {
						forceClose = true
						continue
					}
					compactClosed(g)
					b, err = json.Marshal(g)
					fullBytes = len(b)
					if err == nil && fullBytes > maxAggregateBytes && forceClose && len(g.Events) > previousEvents {
						// Only cancelGroup ran on this fresh snapshot. A burst of
						// synthetic cancellation notices must not prevent recording
						// the actual member states and the incident. Preserve all
						// previously committed events and their sequence numbers.
						g.Events = g.Events[:previousEvents]
						g.NextSequence = previousSequence
						b, err = json.Marshal(g)
						fullBytes = len(b)
					}
					if err == nil && fullBytes > maxAggregateBytes {
						// A stop must remain writable even when compacting the prior
						// history reclaimed nothing. Never increase the admission
						// limit for a message, active turn or successful result.
						closing := g.Status == "cancelling" || g.Status == "cancelled"
						if !closing || g.StopReason == "" || fullBytes-maxAggregateBytes > stopMetadataBytes {
							return ErrHistoryLimit
						}
					}
				}
				if err == nil {
					next, splitErr := splitGroup(g, fullBytes, false, row)
					if splitErr != nil {
						return splitErr
					}
					changed, commitErr := s.commitParts(ctx, row, next, oldChildren, childKeys(g))
					err = commitErr
					if errors.Is(err, ErrConflict) {
						// A racing writer won. Retry with a new snapshot after
						// the bounded backoff, including the original lease checks.
						err = nil
						changed = false
					} else if !changed && err == nil {
						if forceClose {
							return ErrHistoryLimit
						}
						return nil
					}
					if err == nil && changed {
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
		}
		if err != nil && !strings.Contains(err.Error(), "locked") && !strings.Contains(err.Error(), "busy") {
			return err
		}
		base := time.Duration(min(attempt+1, 20)) * time.Millisecond
		jitter := time.Duration(rand.Int64N(int64(base/2) + 1))
		t := time.NewTimer(base + jitter)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return ErrStorageContention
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
	if !r.Inherited && !m.Inherited && (!r.CancelRequested || r.State == "timed_out") {
		g.noteIssue(publicRunError(r), "member", r.ID)
	}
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
	if payload.Result.SourceProof == nil && !resultHasReplayableContent(payload.Result) {
		payload.Result.SourceProof = &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		}
	}
	SealResultSourceProof(&payload.Result, r.State, payload.SessionID)
	data, _ := json.Marshal(payload)
	g.Events = append(g.Events, Event{
		Sequence: g.NextSequence, From: m.Name, RunID: r.ID, Kind: r.State, Content: string(data),
	})
}

func reserveInput(g *Group, n int) error {
	if g.InputBytes+n > 512<<10 {
		return errors.New("collaboration input budget exhausted")
	}
	g.InputBytes += n
	return nil
}
