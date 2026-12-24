package types

import (
	"context"
	"errors"
)

// ErrAgentNoProgress marks a guarded branch requiring fresh input, not a successful result.
var ErrAgentNoProgress = errors.New("no progress on the current goal; review completed work before changing strategy")

// ChannelCollaboration is a turn-local capability. Only a channel that has
// authenticated the sender and resolved the real conversation may supply it.
// Never reconstruct it from an agent configuration, model output or a message.
type ChannelCollaboration struct {
	TenantID                                        uint64
	Platform, ChannelID, SenderID, ChatID, ThreadID string
	// SubareaID is the canonical room identity used by new collaboration
	// checkpoints. ThreadID stays as the transport-native field for legacy
	// read-only lookup compatibility.
	SubareaID                     string
	ScopeID, AccountID, SessionID string
	Reauthorize                   func(context.Context) error
	// ValidateResumeSources verifies durable wait provenance against the
	// caller's live KB permissions, explicit document/tag scope and current
	// published chunk versions. It is never derived from model output.
	ValidateResumeSources func(context.Context, *QARequest, []ResumeSource) error
	// RoleLabel recognizes only stable task identifiers from the channel's
	// approved role catalogue. Unknown identifiers must return an empty label.
	RoleLabel func(string) string
	// MemberPrompts resolves only a named, already admitted specialist. The
	// service checks the selected versions and grants separately. No script,
	// sandbox, model or file privilege can pass through this capability.
	MemberPrompts func(name string) (agentID string, names []string)
	// ExpertRoster lists candidates for this turn only. It is not a
	// dispatch list. SelectExpert revalidates a named assignment and pins
	// that exact revision for subsequent operation and delivery checks.
	ExpertRoster func() []CollaborationMember
	SelectExpert func(context.Context, string) error
	// ReportAttachments returns only the current member's authorized inline
	// reports. It is never exposed to the model or persisted in the group.
	ReportAttachments func(member string) MessageAttachments
	Bind              func(ChannelCollaborationControl)
	Progress          func(ChannelCollaborationStatus)
	// RecordStop stores only an allowlisted reason in this turn, never a send capability.
	RecordStop func(string)
}

// ChannelGoalRevision narrows an active turn. Only native, authenticated
// replies may carry these references. The model is never given this handle.
type ChannelGoalRevision struct {
	RequestID string
	Expected  int64
	Goal      string
	Keep      []ChannelRunRef
	// Affected lists exact member runs the user asked to redo. The runtime
	// invalidates those steps and their transitive dependents while retaining
	// every unrelated result. Keep and Affected are mutually exclusive.
	Affected []ChannelRunRef
	NoFiles  bool
}

// ChannelRunRef binds a task selection to the execution the user saw.
type ChannelRunRef struct {
	TaskID, RunID string
}

// ChannelCollaborationControl applies to exactly one admitted parent turn.
// The channel must validate the actor, origin and replay key before dispatch.
type ChannelCollaborationControl struct {
	// ReadUsage is only for owner-scoped detail requests, never a broadcast card.
	ReadUsage func(context.Context) *CollaborationUsage
	Stop      func(context.Context) error
	// AdminStop tags the already authorized channel action for audit only.
	AdminStop func(context.Context) error
	// Control is bound to the admitted parent. The runtime validates the
	// task, run, allowed action and version again inside a single update.
	Control func(ctx context.Context, taskID, runID, action string, version int64) error
	// ControlWithRequestID carries the native message or button intent ID so
	// retrying the same authenticated action returns its executed result.
	ControlWithRequestID func(ctx context.Context, requestID, taskID, runID, action string, version int64) error
	Revise               func(ctx context.Context, cmd ChannelGoalRevision) error
	Supplement           func(ctx context.Context, requestID, content string) error
}

// ChannelCollaborationStatus is the bounded public projection sent to channel
// adapters. In particular it carries no model text, pricing or tool arguments.
type ChannelCollaborationStatus struct {
	FirstIssue   string `json:",omitempty"`
	StopReason   string `json:",omitempty"`
	GroupID      string
	Revision     int64
	PlanRevision int64
	Tasks        []ChannelCollaborationTask
}

// ChannelCollaborationTask IDs are for coalescing updates, not for display.
type ChannelCollaborationTask struct {
	ID, RunID, Name, Role, Status, Phase, ToolName string
	Failure                                        string `json:",omitempty"`
	Started                                        bool
	ControlVersion                                 int64  `json:"-"`
	ControlAction                                  string `json:"-"`
}

// Public drops model-generated names and descriptions. Resolve known planned
// roles from the local catalogue rather than trusting the stored role string.
func (t ChannelCollaborationTask) Public(label func(string) string) ChannelCollaborationTask {
	t.Failure = PublicTeamIssue(t.Failure)
	t.Role = ""
	if label != nil {
		t.Role = label(t.Name)
	}
	if t.Role == "" {
		t.Name = ""
	}
	switch t.Status {
	case "queued", "running", "waiting", "succeeded", "failed", "timed_out",
		"cancelled", "cancelling", "interrupted", "needs_attention", "paused", "taken_over":
	default:
		t.Status = ""
	}
	switch t.Phase {
	case "tool_running", "tool_succeeded", "tool_failed":
	default:
		t.Phase = ""
	}
	switch t.ToolName {
	case "search_knowledge", "read_document", "list_documents", "wiki_search", "wiki_read_page",
		"source_browse", "github_release_lookup", "query_knowledge_graph", "thinking", "todo_write":
	default:
		t.ToolName = ""
	}
	return t
}

// PublicTeamIssue never returns raw provider diagnostics to a channel.
func PublicTeamIssue(code string) string {
	switch code {
	case "no_progress", "model_token_bound", "model_token_budget", "model_cost_bound", "model_cost_budget", "user_stop", "admin_stop", "deadline", "lease_lost", "access_changed", "interrupted",
		"task_budget", "budget_exhausted", "output_limit", "uncertain", "failed", "timed_out", "history_limit":
		return code
	}
	return ""
}

type channelCollaborationKey struct{}

// WithChannelCollaboration freezes the admitted origin for this turn.
func WithChannelCollaboration(ctx context.Context, c *ChannelCollaboration) context.Context {
	if c != nil {
		snapshot := *c
		c = &snapshot
	}
	return context.WithValue(ctx, channelCollaborationKey{}, c)
}

// ChannelCollaborationFromContext returns a detached copy of the capability.
func ChannelCollaborationFromContext(ctx context.Context) *ChannelCollaboration {
	c, _ := ctx.Value(channelCollaborationKey{}).(*ChannelCollaboration)
	if c == nil {
		return nil
	}
	snapshot := *c
	return &snapshot
}
