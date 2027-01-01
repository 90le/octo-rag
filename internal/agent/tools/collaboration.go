package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/types"
)

// CollaborationToolNames lists the six runtime collaboration tools.
var CollaborationToolNames = []string{
	"spawn_agent",
	"list_agents",
	"send_message",
	"followup_task",
	"interrupt_agent",
	"wait_agent",
}

// ResolveDelegatedAgent authorizes and snapshots an existing template. It must
// never accept a model-supplied owner, tenant, permission or session identifier.
type ResolveDelegatedAgent func(context.Context, string) (string, error)

type lightweightWorkerKey struct{}

// WithLightweightWorkerRequest marks a spawn resolution as requesting the
// attenuated read-only lightweight Map-Reduce worker profile.
func WithLightweightWorkerRequest(ctx context.Context) context.Context {
	return context.WithValue(ctx, lightweightWorkerKey{}, true)
}

// IsLightweightWorkerRequest reports whether the current spawn resolution
// requested the attenuated read-only lightweight Map-Reduce worker profile.
func IsLightweightWorkerRequest(ctx context.Context) bool {
	v, _ := ctx.Value(lightweightWorkerKey{}).(bool)
	return v
}

// CollaborationTool executes a collaboration command within its runtime binding.
type CollaborationTool struct {
	BaseTool
	binding *collaboration.Binding
	resolve func(context.Context, string, string) (string, error)
	roster  map[string]types.CollaborationMember
}

// NewCollaborationTools builds the tool set available to a parent or child execution.
func NewCollaborationTools(b *collaboration.Binding, resolve ResolveDelegatedAgent) []types.Tool {
	if resolve == nil {
		return NewTeamCollaborationTools(b, nil)
	}
	return NewTeamCollaborationTools(b, func(ctx context.Context, _, id string) (string, error) {
		return resolve(ctx, id)
	})
}

// NewTeamCollaborationTools binds an optional server-approved roster. A model
// can assign work to a named member, but cannot change its template or scope.
func NewTeamCollaborationTools(
	b *collaboration.Binding, resolve func(context.Context, string, string) (string, error),
	members ...types.CollaborationMember,
) []types.Tool {
	roster := make(map[string]types.CollaborationMember, len(members))
	var roles []map[string]string
	for _, m := range members {
		roster[m.Name] = m
		roles = append(roles, map[string]string{"task_name": m.Name, "role": m.Role})
	}
	defs := []struct {
		name, description, properties string
		required                      []string
	}{
		{
			"spawn_agent",
			"Start a child task asynchronously. Omit agent_id to create a temporary worker with " +
				"the current agent's effective model, instructions, tools and authorized scope. " +
				"Supply agent_id to delegate to an existing same-workspace reasoning agent template " +
				"using that template's model and tools. Neither mode creates a saved agent template. " +
				"For continuation, check list_agents and use followup_task on the existing instance. " +
				"Reuse a logical task_name or step_id to recover its existing run instead of creating a duplicate expert. " +
				"Declare depends_on for required inputs and review_of for independent review inputs; a review waits until every input succeeds. " +
				"Once inputs are ready, the runtime injects bounded untrusted_evidence with their exact run IDs and fingerprints into the child's task context. " +
				"Pass a self-contained assignment: children have separate conversations and sandboxes, " +
				"without parent history or attachments. fork_turns/model/reasoning_effort and nested " +
				"spawning are unsupported. Returns member_id, task_name and agent_path immediately. " +
				"Limits: 16 instances per task, concurrency set by the server; others queue and approval " +
				"waits release their slots. Messages and final results arrive asynchronously.",
			"\"agent_id\":{\"type\":\"string\",\"description\":\"Optional existing reasoning agent template ID " +
				"in this workspace. Omit to inherit the current agent. Obtain template IDs from the agent " +
				"catalog.\"},\"task_name\":{\"type\":\"string\",\"pattern\":\"^[a-z][a-z0-9_]{0,47}$\",\"desc" +
				"ription\":\"Unique instance name within this task, for example research_docs. " +
				"Address it later as research_docs or /root/research_docs.\"},\"message\":{\"type\":\"s" +
				"tring\",\"description\":\"Self-contained task and required context, maximum 16000 " +
				"UTF-8 bytes.\"},\"step_id\":{\"type\":\"string\",\"pattern\":\"^[A-Za-z0-9][A-Za-z0-9_.:-]{0,63}$\"," +
				"\"description\":\"Optional stable logical step id for cross-turn retries. Reuse it with the same parameters and conflict on changes.\"}," +
				"\"depends_on\":{\"type\":\"array\",\"maxItems\":32,\"items\":{\"type\":\"string\",\"minLength\":1,\"maxLength\":512}," +
				"\"description\":\"Required prerequisite step ids or task names. The step waits for every input and does not start after failure, cancellation, timeout or replacement.\"}," +
				"\"review_of\":{\"type\":\"array\",\"maxItems\":32,\"items\":{\"type\":\"string\",\"minLength\":1,\"maxLength\":512}," +
				"\"description\":\"Inputs this independent reviewer must wait for and review. Review and lead summary are separate stages.\"}," +
				"\"lightweight\":{\"type\":\"boolean\",\"description\":\"Optional fast read-only Map-Reduce worker profile (zero-Docker, read-only tools, low reasoning, capped iterations). Requires omitting agent_id.\"}",
			[]string{"task_name", "message"},
		},
		{
			"list_agents",
			"Read child instances in this conversation, including previous-turn instances available for " +
				"followup_task: member_id, task_name, agent_id, session_id, " +
				"run_id, status, progress, prompt_id and cancel_requested. This snapshot does " +
				"not consume messages or contain transcripts/final answers. Step fields expose " +
				"step_id, depends_on, waiting_for, review and plan_revision without private inputs.\nStatuses: queued, " +
				"running, waiting (user approval/input), succeeded, failed, interrupted, " +
				"cancelled, paused, timed_out, taken_over, needs_attention (uncertain execution). Progress contains " +
				"phase/tool/iteration. cancel_requested means stopping, not yet stopped. Use " +
				"run_id as expected_run_id for commands tied to this observed turn.",
			"\"path_prefix\":{\"type\":\"string\",\"description\":\"Omit or /root for all children; " +
				"task_name or /root/task_name selects one child. No nested children in this " +
				"version.\"}",
			nil,
		},
		{
			"send_message",
			"Queue information for an existing child without starting an idle turn. Running " +
				"children receive it at the next model boundary after the in-flight call; " +
				"waiting children receive it after prompt resolution. Idle messages remain " +
				"queued until followup_task starts work.\nReturns the addressed run_id. Success " +
				"acknowledges queuing, not processing or completion. expected_run_id rejects " +
				"stale commands. This does not resolve approvals.",
			"\"target\":{\"type\":\"string\",\"description\":\"Child member_id, task_name or " +
				"/root/task_name. A child can target only " +
				"/root.\"},\"message\":{\"type\":\"string\",\"description\":\"Guidance or progress report, " +
				"maximum 16000 UTF-8 bytes.\"},\"expected_run_id\":{\"type\":\"string\",\"description\":\"O" +
				"ptional current run_id from list_agents; rejects stale commands targeting a " +
				"newer turn.\"}",
			[]string{"target", "message"},
		},
		{
			"followup_task",
			"Give an existing child a follow-up task. If idle after " +
				"success/failure/interruption, queue a new turn in the same conversation. If " +
				"queued/running/waiting, send guidance to that turn; an unconsumed followup " +
				"racing completion queues another turn.\nReturns run_id asynchronously. Cannot " +
				"target /root, a stopping child or needs_attention. Limit: 8 turns per child. " +
				"expected_run_id rejects stale commands. Pending approvals remain pending.",
			"\"target\":{\"type\":\"string\",\"description\":\"Existing child member_id, task_name or " +
				"/root/task_name.\"},\"message\":{\"type\":\"string\",\"description\":\"Next task or " +
				"active-task guidance, maximum 16000 UTF-8 " +
				"bytes.\"},\"expected_run_id\":{\"type\":\"string\",\"description\":\"Optional observed " +
				"run_id; reject the followup if a newer turn has started.\"}",
			[]string{"target", "message"},
		},
		{
			"interrupt_agent",
			"Request cancellation of a child's current turn, retaining the instance for " +
				"later followup_task. Queued/waiting turns stop immediately; running tools may " +
				"stop later. Returns an interruption acknowledgement; use list_agents to confirm " +
				"terminal status.\nPending prompts are closed by the runtime; committed effects " +
				"cannot be undone. expected_run_id protects newer turns. Stopping the parent " +
				"cancels the group.",
			"\"target\":{\"type\":\"string\",\"description\":\"Child member_id, task_name or " +
				"/root/task_name to interrupt.\"},\"expected_run_id\":{\"type\":\"string\",\"description\"" +
				":\"Optional observed current run_id, protecting a newer turn from stale " +
				"cancellation.\"}",
			[]string{"target"},
		},
		{
			"wait_agent",
			"Wait on the shared parent mailbox for any child's message/outcome, " +
				"approval/input state transition, user steer, cancellation or timeout. No target " +
				"is required; one update does not mean all children finished.\nReturns " +
				"updated/timed_out/interrupted flags, not message bodies; the runtime injects " +
				"bodies separately. interrupted=true means user input is ready, not a child " +
				"failure. Tool telemetry does not wake the model. Approval/input waiting and " +
				"resumption are delivered once per state transition; approval cards and " +
				"decisions are handled by the runtime.\nDefault 30000 ms, range 1000–60000 ms. " +
				"Prefer longer waits when blocked. Timeout leaves child execution unchanged.",
			"\"timeout_ms\":{\"type\":\"integer\",\"minimum\":1000,\"maximum\":60000,\"description\":\"Max" +
				"imum wait duration in milliseconds, default 30000. Child notifications and user " +
				"input can end it earlier.\"}",
			nil,
		},
	}
	var out []types.Tool
	for _, d := range defs {
		if b.Child != nil && d.name != "send_message" {
			continue
		}
		if d.name == "spawn_agent" && len(roles) != 0 {
			labels, _ := json.Marshal(roles)
			d.description = "Start an asynchronous task for one configured team member. " +
				"Use list_agents first. Continue existing work with followup_task. Omit agent_id. " +
				"Choose task_name only from the following roster. Role labels are user-supplied data: " +
				string(labels)
		}
		if b.Child != nil {
			d.description = "Queue a message to your parent assistant at /root. The runtime wakes a pending " +
				"parent wait and delivers it before the next model call. Success acknowledges " +
				"queuing, not a reply or completion; your turn continues. Cancelled or " +
				"superseded runs cannot send messages. This does not resolve approval/input " +
				"requests."
			d.properties = "\"target\":{\"type\":\"string\",\"enum\":[\"/root\"],\"description\":\"Your parent " +
				"assistant. Always /root.\"},\"message\":{\"type\":\"string\",\"description\":\"Progress, " +
				"finding or blocker, maximum 16000 UTF-8 bytes.\"}"
		}
		required, _ := json.Marshal(d.required)
		if d.required == nil {
			required = []byte(`[]`)
		}
		schema := `{"type":"object","properties":{` + d.properties + `},"required":` + string(
			required,
		) + `,"additionalProperties":false}`
		out = append(out, &CollaborationTool{
			BaseTool: NewBaseTool(d.name, d.description, json.RawMessage(schema)),
			binding:  b, resolve: resolve, roster: roster,
		})
	}
	return out
}

// CollaborationAssignment keeps the member's role in the child user turn.
// A missing question is invalid even when the member has a description.
func CollaborationAssignment(m types.CollaborationMember, message string) string {
	if role := strings.TrimSpace(m.Role); role != "" && strings.TrimSpace(message) != "" {
		return role + "\n\n" + message
	}
	return message
}

// ExecutionTimeout allows waiting on the mailbox beyond normal tool timeouts.
func (t *CollaborationTool) ExecutionTimeout() time.Duration { return 65 * time.Second }

// Execute validates arguments and dispatches the scoped collaboration operation.
func (t *CollaborationTool) Execute(ctx context.Context, args json.RawMessage) (*types.ToolResult, error) {
	var in struct {
		AgentID     string   `json:"agent_id"`
		Name        string   `json:"task_name"`
		Message     string   `json:"message"`
		Target      string   `json:"target"`
		Expected    string   `json:"expected_run_id"`
		Prefix      string   `json:"path_prefix"`
		Timeout     *int     `json:"timeout_ms"`
		StepID      string   `json:"step_id"`
		DependsOn   []string `json:"depends_on"`
		ReviewOf    []string `json:"review_of"`
		Lightweight bool     `json:"lightweight"`
	}
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return MemberFailure("invalid", "none"), nil
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return MemberFailure("invalid", "none"), nil
	}
	b := t.binding
	ctx = b.Context(ctx)
	exec, _ := ToolExecFromContext(ctx)
	if t.Name() != "spawn_agent" && (in.StepID != "" || len(in.DependsOn) > 0 || len(in.ReviewOf) > 0 || in.Lightweight) {
		return MemberFailure("invalid", "none"), nil
	}
	var out any
	var runtimeWait bool
	var err error
	if b.Child != nil && (t.Name() != "send_message" || in.Target != "/root") {
		return memberFailure("denied", "none", "子任务只能向入口报告进展。"), nil
	}
	switch t.Name() {
	case "spawn_agent":
		if t.resolve == nil {
			return memberFailure("denied", "none", "当前会话未启用成员解析。"), nil
		}
		if len(t.roster) != 0 {
			if in.Lightweight {
				return memberFailure("invalid", "none", "固定团队名单不支持临时切换 lightweight 模式。"), nil
			}
			m, ok := t.roster[in.Name]
			if !ok || (in.AgentID != "" && in.AgentID != m.AgentID) {
				return memberFailure("invalid", "none", "请选择已配置的任务名，不要另传 agent_id。"), nil
			}
			in.AgentID = m.AgentID
			in.Message = CollaborationAssignment(m, in.Message)
		}
		if in.Lightweight && in.AgentID != "" {
			return memberFailure("invalid", "none", "lightweight 模式不能与 agent_id 同时使用。"), nil
		}
		resolveCtx := ctx
		if in.Lightweight {
			resolveCtx = WithLightweightWorkerRequest(ctx)
		}
		var snapshot string
		snapshot, err = t.resolve(resolveCtx, in.Name, in.AgentID)
		if err != nil {
			break
		}
		key := ""
		if exec != nil && exec.ToolCallID != "" {
			switch {
			case in.StepID != "":
				key = "step:" + in.StepID
			case len(t.roster) != 0:
				key = "seat:" + in.Name
			default:
				deps := append([]string(nil), in.DependsOn...)
				review := append([]string(nil), in.ReviewOf...)
				slices.Sort(deps)
				slices.Sort(review)
				if in.Lightweight {
					key = "plan:" + collaborationToolDigest(t.Name(), "lightweight", in.AgentID, in.Message, deps, review)
				} else {
					key = "plan:" + collaborationToolDigest(t.Name(), in.AgentID, in.Message, deps, review)
				}
			}
		}
		role := ""
		if member, ok := t.roster[in.Name]; ok {
			role = member.Role
		}
		planRevision := b.PlanRevision()
		receipts, spawnErr := b.Runtime.SpawnBatchWithReceipts(ctx, b.Scope, []collaboration.SpawnRequest{{
			Key: key, Name: in.Name, AgentID: in.AgentID, Config: snapshot, Query: in.Message,
			StepID: in.StepID, Role: role, DependsOn: in.DependsOn, ReviewOf: in.ReviewOf,
			ExplicitPlan: true, ExpectedPlanRevision: &planRevision,
		}})
		err = spawnErr
		if err == nil && len(receipts) == 1 {
			out = map[string]any{
				"member_id": receipts[0].MemberID, "task_name": receipts[0].TaskName,
				"agent_path": "/root/" + receipts[0].TaskName, "step_id": receipts[0].StepID,
				"run_id": receipts[0].RunID, "status": receipts[0].Status, "reused": receipts[0].Reused,
			}
		}
	case "list_agents":
		out, err = b.List(ctx, in.Prefix)
	case "send_message", "followup_task":
		// Message delivery is not a logical task step. Keep the provider call
		// identity so only a replay of this exact tool call is idempotent; a new
		// call with the same text must still recheck a closed parent or scope.
		key := ""
		if exec != nil && exec.ToolCallID != "" {
			key = exec.AssistantMessageID + ":" + exec.ToolCallID + ":" + t.Name()
		}
		proof := CurrentSourceProof(ctx)
		if in.Target == "/root" {
			err = b.MessageParentWithSourceProof(ctx, key, in.Message, proof)
			out = map[string]bool{"queued": err == nil}
			break
		}
		planRevision := b.PlanRevision()
		var id string
		id, err = b.Runtime.SendPlan(ctx, b.Scope, collaboration.SendRequest{
			Key: key, Target: in.Target, Query: in.Message, Expected: in.Expected,
			Followup: t.Name() == "followup_task", ExpectedPlanRevision: &planRevision, SourceProof: proof,
		})
		out = map[string]string{"run_id": id}
	case "interrupt_agent":
		err = b.Runtime.Interrupt(ctx, b.Scope, in.Target, in.Expected)
		out = map[string]bool{"cancellation_requested": err == nil}
	case "wait_agent":
		ms := 30000
		if in.Timeout != nil {
			ms = *in.Timeout
		}
		if ms < 1000 || ms > 60000 {
			return memberFailure("invalid", "none", "timeout_ms 范围为 1000 到 60000 毫秒。"), nil
		}
		until := time.Now().Add(time.Duration(ms) * time.Millisecond)
		if !b.WaitUntil.IsZero() {
			if b.WaitUntil.Before(until) {
				until = b.WaitUntil
			}
			b.WaitUntil = time.Time{}
		}
		const fastWaitWindow = 2 * time.Second
		var updated bool
		var interrupted bool
		savedWait := false
		remaining := max(time.Until(until), time.Duration(0))
		if remaining > 0 {
			fastDuration := min(remaining, fastWaitWindow)
			updated, err = b.Wait(ctx, max(b.WaitCursor, b.Seen), fastDuration)
			interrupted = errors.Is(err, collaboration.ErrInput)
			if interrupted {
				err = nil
			}
		}
		if err == nil && !updated && !interrupted && time.Until(until) > 0 {
			if exec != nil && exec.Snapshot != nil && b.ParentOwner != "" {
				snapshot, _, captureErr := exec.Snapshot()
				if captureErr != nil {
					err = captureErr
					break
				}
				// The engine validates the call name as well as this marker on resume.
				var saved map[string]json.RawMessage
				if err = json.Unmarshal(snapshot, &saved); err != nil {
					break
				}
				saved["collaboration_wait"] = json.RawMessage(`true`)
				snapshot, err = json.Marshal(saved)
				if err != nil {
					break
				}
				if err = b.SaveWait(ctx, snapshot, until); err != nil {
					break
				}
				savedWait = true
			}
			updated, err = b.Wait(ctx, max(b.WaitCursor, b.Seen), max(time.Until(until), time.Duration(0)))
			interrupted = errors.Is(err, collaboration.ErrInput)
			if interrupted {
				err = nil
			}
		}
		if err == nil && savedWait {
			err = b.ClearWait(ctx)
		}
		if err == nil {
			var g *collaboration.Group
			g, err = b.Runtime.Store.Read(ctx, b.Scope)
			if err == nil {
				b.WaitCursor = g.NextSequence
				if !updated && !interrupted {
					for _, task := range g.StatusView().Tasks {
						switch task.Status {
						case "running", "queued", "waiting", "paused":
							runtimeWait = true
						}
					}
				}
			}
		}
		out = map[string]bool{"updated": updated, "timed_out": !updated && !interrupted, "interrupted": interrupted}
	}
	if err != nil {
		return MemberExecutionFailure(err), nil
	}
	data, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	return &types.ToolResult{Success: true, Output: string(data), RuntimeWait: runtimeWait}, nil
}

func collaborationToolDigest(parts ...any) string {
	raw, _ := json.Marshal(parts)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
