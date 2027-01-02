package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

var errChannelWorker = errors.New("channel worker could not complete the assignment")

// Build from the turn's empty cancellation root, not the parent request or
// scheduler context. In particular there is no channel sender,
// browser, approval, Web identity or inherited tool callback on this context.
func (t *channelCollaborationTurn) workerContext(
	ctx context.Context, b *collaboration.Binding, ids []string,
) (context.Context, context.CancelFunc) {
	var worker context.Context
	var cancel context.CancelFunc
	root := t.live
	if t.parentDone != nil {
		root = t.parentDone
	}
	if deadline, ok := ctx.Deadline(); ok {
		worker, cancel = context.WithDeadline(root, deadline)
	} else {
		worker, cancel = context.WithCancel(root)
	}
	stop := context.AfterFunc(ctx, cancel)
	worker = b.WithWorkerSlot(worker, ctx)
	worker = types.WithPrincipal(worker, t.principal)
	worker = types.WithPrincipalAuthSource(worker, types.AuthSourceIM)
	worker = types.WithTenantScope(worker, b.Scope.TenantID, t.tenantInfo, t.language)
	worker = context.WithValue(worker, types.UserIDContextKey, fmt.Sprintf("system-%d", b.Scope.TenantID))
	worker = context.WithValue(worker, types.TenantRoleContextKey, types.TenantRoleViewer)
	worker = types.WithRunMode(worker, types.RunModeUnattended)
	worker = types.WithSessionID(worker, b.Child.Member.SessionID)
	worker = types.WithIMKnowledgeScope(worker, ids)
	worker = types.WithMCPOAuthNonInteractive(worker)
	if grant := t.parentSandboxGrant; grant != nil && grant.SessionID == b.Scope.SessionID && grant.TenantID == b.Scope.TenantID {
		child := *grant
		child.AllowFileDelivery = false
		worker = types.WithIMSandboxGrant(worker, child)
		worker = types.WithSharedSandboxSessionID(worker, b.Scope.SessionID)
		if t.parentSandboxCtx != nil {
			worker = carryWorkerSandbox(worker, t.parentSandboxCtx)
		}
	}
	// Carry only the explicit request-scoped authority fences (task lease,
	// tool, model and platform-write gates) across the cancellation root.
	worker = agenttools.CarryExecutionGuards(worker, ctx)
	return collaboration.WithBinding(worker, b), func() {
		stop()
		cancel()
	}
}

func (s *AgentCollaboration) runChannel(
	ctx context.Context, w collaboration.Work,
) (collaboration.Result, bool, error) {
	var result collaboration.Result
	if !isChannelCollaborationScope(w.Scope) {
		return result, false, nil
	}
	t := s.channelTurn(w.Scope)
	if t == nil || s.sessions == nil || w.Run.PromptID != "" || w.Member.SessionID == "" ||
		w.Member.SessionID == w.Scope.SessionID {
		return result, true, collaboration.ErrScope
	}
	defer t.awaitChannelRelease()
	grant, ok := t.workerForConfig(w.Member.Name, w.Member.AgentID, w.Member.ConfigJSON)
	if !ok || grant.ticket != w.Member.ConfigJSON {
		return result, true, collaboration.ErrScope
	}
	if err := s.Runtime.CheckOwner(ctx, w); err != nil {
		return result, true, err
	}
	if err := s.authorizeChannel(ctx, t); err != nil {
		return result, true, err
	}
	// The private copy is decoded by AgentQA's normal inherited-worker path.
	// It cannot modify the durable member, even on follow-up or cancellation.
	w.Member.ConfigJSON = grant.snapshot
	b := &collaboration.Binding{Runtime: s.Runtime, Scope: w.Scope, Child: &w}
	var saved delegatedConfig
	if err := json.Unmarshal([]byte(grant.snapshot), &saved); err != nil || saved.Inherited == nil {
		return result, true, collaboration.ErrScope
	}
	worker, cancel := t.workerContext(ctx, b, saved.Inherited.Config.KnowledgeBases)
	defer cancel()
	if len(grant.prompts) > 0 {
		if err := s.checkChannelInstructions(worker, grant); err != nil {
			return result, true, err
		}
		session, ok := s.sessions.(*sessionService)
		if !ok {
			return result, true, errDelegatedSkill
		}
		var loadErr error
		worker, loadErr = session.memberInstructions(worker, w.Scope.TenantID, grant.specialist, grant.prompts)
		if loadErr != nil {
			return result, true, loadErr
		}
	}
	reports, err := t.reportAttachments(w.Member.Name)
	if err != nil {
		return result, true, err
	}
	result, err = s.executeChannelWorker(worker, b, &saved, reports)
	if err != nil {
		return result, true, err
	}
	if err := s.Runtime.CheckOwner(worker, w); err != nil {
		return collaboration.Result{}, true, err
	}
	if err := s.authorizeChannel(worker, t); err != nil {
		return collaboration.Result{}, true, err
	}
	if err := s.checkChannelInstructions(worker, grant); err != nil {
		return collaboration.Result{}, true, err
	}
	return result, true, nil
}

func (t *channelCollaborationTurn) reportAttachments(name string) (types.MessageAttachments, error) {
	// Only a server-assigned roster name can select a partition. A later
	// dynamically spawned worker cannot request a report by guessing a name.
	if _, planned := t.workers[name]; !planned || name == "" || t.capability.ReportAttachments == nil {
		return nil, nil
	}
	attachments := t.capability.ReportAttachments(name)
	if len(attachments) == 0 {
		return nil, nil
	}
	reports, ok := types.InlineChannelReportBatch(attachments)
	if !ok {
		return nil, collaboration.ErrScope
	}
	return reports, nil
}

// A private bus collects only the final answer, authorized reference IDs,
// usage and bounded operational progress. Do not run channel delivery or Web
// transcript handlers for a delegated native task.
func (s *AgentCollaboration) executeChannelWorker(
	ctx context.Context, b *collaboration.Binding, saved *delegatedConfig, reports types.MessageAttachments,
) (collaboration.Result, error) {
	w := b.Child
	session := &types.Session{
		ID: w.Member.SessionID, TenantID: w.Scope.TenantID, UserID: w.Scope.UserID,
		Kind: types.SessionKindAgentDelegated,
	}
	req := &types.QARequest{
		Mode: types.RunModeUnattended, Session: session, Query: w.Run.Query, CustomAgent: &saved.Agent,
		AssistantMessageID: w.Run.ID, UserMessageID: uuid.NewString(), SummaryModelID: saved.modelID(),
		AssistantAccess: types.AssistantAccessReadOnly, SharedAgentReadOnly: true, Attachments: reports,
	}
	ctx = event.WithCompletionEvidence(ctx)
	bus := event.NewEventBus()
	s.trackProgress(b, bus)
	var mu sync.Mutex
	var completed bool
	var eventError, failure string
	var references types.MessageArtifacts
	result := collaboration.Result{ModelID: saved.modelID()}
	bus.On(event.EventError, func(_ context.Context, e event.Event) error {
		mu.Lock()
		if eventError == "" {
			eventError = "event_error"
			switch data := e.Data.(type) {
			case event.ErrorData:
				eventError += ": " + channelWorkerDetail(data.ErrorCode, data.Error)
			case *event.ErrorData:
				if data != nil {
					eventError += ": " + channelWorkerDetail(data.ErrorCode, data.Error)
				}
			case error:
				eventError += ": " + channelWorkerDetail("", data.Error())
			case string:
				eventError += ": " + channelWorkerDetail("", data)
			}
		}
		mu.Unlock()
		return nil
	})
	bus.On(event.EventAgentComplete, func(_ context.Context, e event.Event) error {
		data, ok := e.Data.(event.AgentCompleteData)
		if !ok {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if completed {
			return nil
		}
		event.BindCompletionEvidence(ctx, data)
		completed = true
		if files, ok := data.Artifacts.(types.MessageArtifacts); ok && len(files) > 0 {
			if data.SessionID != session.ID {
				failure = "artifact_session_mismatch"
			} else if len(files) > 5 {
				failure = "artifact_limit_exceeded"
			} else {
				references = append(types.MessageArtifacts(nil), files...)
			}
		}
		if suspension, ok := data.Suspended.(*types.PromptSuspension); ok && suspension != nil {
			failure = "suspended_not_allowed"
		}
		result.Answer = data.FinalAnswer
		if proof, ok := data.SourceProof.(*types.ResultSourceProof); ok {
			cloned := *proof
			cloned.Sources = append([]types.ResumeSource(nil), proof.Sources...)
			result.SourceProof = &cloned
		}
		if steps, ok := data.AgentSteps.([]types.AgentStep); ok && len(steps) > 0 {
			result.Truncated = steps[len(steps)-1].Truncated
		}
		if data.ModelID != "" {
			result.ModelID = data.ModelID
		}
		if u, ok := data.Usage.(*types.TokenUsage); ok {
			result.Usage = delegatedUsage(u)
		}
		if saved.Inherited.Config.CitationsEnabled() {
			result.Evidence = channelEvidence(data.KnowledgeRefs, saved.Inherited.SearchTargets)
		}
		return nil
	})
	// AgentQA owns the child transcript. It must never pin a second IM
	// sandbox, stage attachments or collect the parent's outputs automatically.
	// attachChannelWorker binds only the selected tools to the admitted pin.
	modelCtx := ctx
	if types.SharedSandboxSessionIDFromContext(ctx) != "" {
		modelCtx = types.WithoutIMSandboxExecution(ctx)
	}
	err := s.sessions.AgentQA(modelCtx, req, bus)
	mu.Lock()
	defer mu.Unlock()
	if ctx.Err() != nil {
		return collaboration.Result{}, ctx.Err()
	}
	fail := func(reason string) (collaboration.Result, error) {
		return collaboration.Result{Usage: result.Usage, ModelID: result.ModelID}, fmt.Errorf("%w: %s", errChannelWorker, reason)
	}
	switch {
	case err != nil:
		detail := "agent_qa_error: " + channelWorkerDetail("", err.Error())
		if eventError != "" {
			detail += " (" + eventError + ")"
		}
		return fail(detail)
	case eventError != "":
		return fail(eventError)
	case failure != "":
		return fail(failure)
	case !completed:
		return fail("not_completed")
	case strings.TrimSpace(result.Answer) == "":
		return fail("empty_answer")
	case event.CheckCompletionEvidence(ctx) != nil:
		return fail("completion_evidence_failed")
	}
	result.ConsumedSequence = b.Seen
	if len(references) != 0 {
		files, err := verifiedChannelFiles(ctx, s.db, w.Scope, session.ID, w.Run.ID, references)
		if err != nil {
			return collaboration.Result{}, err
		}
		if event.CheckCompletionEvidence(ctx) != nil {
			return fail("completion_evidence_failed")
		}
		result.Artifacts = files
		result.MessageID = w.Run.ID
	}
	return result, nil
}

func channelEvidence(refs []any, targets types.SearchTargets) string {
	var evidence strings.Builder
	seen := make(map[string]bool)
	for _, item := range refs {
		ref, ok := item.(*types.SearchResult)
		if !ok || ref == nil || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
			!targetsCoverDocument(targets, ref.KnowledgeBaseID, ref.KnowledgeID) {
			continue
		}
		key := fmt.Sprintf("document %q chunk %d\n", ref.KnowledgeID, ref.ChunkIndex)
		if !seen[key] && len(key) <= 256 {
			seen[key] = true
			evidence.WriteString(key)
		}
		if len(seen) >= 10 {
			break
		}
	}
	return evidence.String()
}

// Worker errors enter the Lead's mailbox and history. Only emit known
// diagnostic fragments, never provider payloads, tool arguments or traces.
func channelWorkerDetail(code, message string) string {
	if issue := types.PublicTeamIssue(code); issue != "" {
		return issue
	}
	message = strings.ToLower(message[:min(len(message), 512)])
	for _, cause := range []string{
		"回答生成失败", "context deadline exceeded", "context canceled", "rate limit exceeded", "rate limit", "quota exceeded",
		"model unavailable", "model not found", "model timeout", "model failed", "provider unavailable",
		"permission denied", "access denied", "authorization failed", "unauthorized", "forbidden",
		"invalid api key", "connection refused", "connection reset", "timed out", "timeout",
		"service unavailable", "context length exceeded", "token limit", "tool execution failed",
		"concurrent", "sandbox", "evidence", "budget", "output limit",
	} {
		if strings.Contains(message, cause) {
			return cause
		}
	}
	return "execution failed"
}
