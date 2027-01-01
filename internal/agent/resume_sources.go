package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// RunSourceManifestVersion versions the server-generated provenance stored
	// beside a replayable wait snapshot. Version 0 is a pre-manifest snapshot
	// and version 1 lacked result digests.
	RunSourceManifestVersion = 2
	maxResumeSourceEntries   = 4096
)

var (
	errLegacyResumeSourceManifest  = errors.New("legacy wait snapshot has knowledge history without source provenance")
	errInvalidResumeSourceManifest = errors.New("wait snapshot has invalid or incomplete source provenance")
)

type legacyCollaborationReplayKey struct{}

type legacyCollaborationReplayAuthorization struct {
	seen   int64
	digest string
}

func legacyCollaborationEventsDigest(events []collaboration.Event) string {
	raw, _ := json.Marshal(events)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// WithValidatedLegacyCollaborationReplay marks the exact mailbox prefix that
// ChannelWaitResume reauthorized before the engine may synthesize its missing
// delivery ledger. The marker never grants scope by itself.
func WithValidatedLegacyCollaborationReplay(
	ctx context.Context, seen int64, events []collaboration.Event,
) context.Context {
	return context.WithValue(ctx, legacyCollaborationReplayKey{}, legacyCollaborationReplayAuthorization{
		seen: seen, digest: legacyCollaborationEventsDigest(events),
	})
}

func legacyCollaborationReplayAuthorized(ctx context.Context, seen int64, events []collaboration.Event) bool {
	mark, ok := ctx.Value(legacyCollaborationReplayKey{}).(legacyCollaborationReplayAuthorization)
	return ok && mark.seen == seen && mark.digest == legacyCollaborationEventsDigest(events)
}

// ValidateCollaborationEvents verifies only server-generated event proofs and
// returns the sources that require live authorization.
func ValidateCollaborationEvents(events []collaboration.Event) ([]types.ResumeSource, error) {
	var sources []types.ResumeSource
	seen := make(map[types.ResumeSource]bool)
	for _, event := range events {
		eventSources, required, err := collaboration.ValidateCollaborationEventProof(event)
		if err != nil {
			return nil, err
		}
		if !required {
			continue
		}
		for _, source := range eventSources {
			if !validResumeSource(source) {
				return nil, errInvalidResumeSourceManifest
			}
			if seen[source] {
				continue
			}
			if len(sources) >= maxResumeSourceEntries {
				return nil, errInvalidResumeSourceManifest
			}
			seen[source] = true
			sources = append(sources, source)
		}
	}
	return sources, nil
}

type resumeSourceKey struct {
	step int
	call int
}

func isKnowledgeToolCall(call types.ToolCall) bool {
	if IsKnowledgeHistoryTool(call.Name) {
		return true
	}
	if call.Target != nil && (IsKnowledgeHistoryTool(call.Target.Name) || IsKnowledgeHistoryTool(call.Target.ToolName)) {
		return true
	}
	name := call.Name
	if name == "" && call.Target != nil {
		name = call.Target.Name
	}
	if name == agenttools.ToolReadFile {
		path, _ := call.ExecutionArgs()["path"].(string)
		if call.Result == nil {
			return strings.HasPrefix(strings.TrimSpace(path), "original://") ||
				strings.HasPrefix(strings.TrimSpace(path), "resource://")
		}
		if call.Result.SourceProof != nil {
			return true
		}
		if strings.HasPrefix(strings.TrimSpace(path), "original://") ||
			strings.HasPrefix(strings.TrimSpace(path), "resource://") &&
				(strings.Contains(call.Result.Output, "=== Knowledge Base ") ||
					strings.Contains(call.Result.Output, "=== Knowledge Resource:")) {
			return true
		}
	}
	if name == "octo_knowledge_documents" {
		return true
	}
	return call.Result != nil && call.Result.SourceProof != nil
}

// HasKnowledgeSourceHistory includes resource/document tools whose output is
// not represented in RunSnapshot.KnowledgeRefs.
func HasKnowledgeSourceHistory(steps []types.AgentStep) bool {
	for _, step := range steps {
		for _, call := range step.ToolCalls {
			if isKnowledgeToolCall(call) {
				return true
			}
		}
	}
	return false
}

func resumeSourceFromRef(ref *types.SearchResult) (types.ResumeSource, bool) {
	if ref == nil || ref.ID == "" || ref.KnowledgeID == "" || ref.KnowledgeBaseID == "" ||
		ref.Content == "" || ref.ContentRevision < 0 {
		return types.ResumeSource{}, false
	}
	sum := sha256.Sum256([]byte(ref.Content))
	return types.ResumeSource{
		Kind:            types.ResumeSourceKindChunk,
		KnowledgeBaseID: ref.KnowledgeBaseID,
		KnowledgeID:     ref.KnowledgeID,
		ChunkID:         ref.ID,
		ContentRevision: ref.ContentRevision,
		Digest:          hex.EncodeToString(sum[:]),
	}, true
}

// ResumeSourceFromReference converts one freshly verified chunk reference
// into the durable source shape carried by a new-turn proof.
func ResumeSourceFromReference(ref *types.SearchResult) (types.ResumeSource, bool) {
	return resumeSourceFromRef(ref)
}

func validResumeSource(source types.ResumeSource) bool {
	if source.KnowledgeBaseID == "" || source.KnowledgeID == "" || source.ContentRevision < 0 {
		return false
	}
	switch source.Kind {
	case "", types.ResumeSourceKindChunk:
		if source.ChunkID == "" {
			return false
		}
	case types.ResumeSourceKindResource:
		if source.ResourceRef == "" {
			return false
		}
	case types.ResumeSourceKindDocument:
		if source.DocumentRevision == "" {
			return false
		}
	default:
		return false
	}
	digest, err := hex.DecodeString(source.Digest)
	return err == nil && len(digest) == sha256.Size
}

func numericToolResultCount(value any) (int64, bool) {
	switch n := value.(type) {
	case int:
		return int64(n), true
	case int32:
		return int64(n), true
	case int64:
		return n, true
	case uint:
		return int64(n), true
	case uint64:
		if n > uint64(^uint64(0)>>1) {
			return 0, false
		}
		return int64(n), true
	case float64:
		if n < 0 || n != float64(int64(n)) {
			return 0, false
		}
		return int64(n), true
	default:
		return 0, false
	}
}

func searchKnowledgeReturnedNoRows(result *types.ToolResult) bool {
	if result == nil || !result.Success || result.Data == nil {
		return false
	}
	if count, ok := numericToolResultCount(result.Data["count"]); ok {
		return count == 0
	}
	if rows, ok := result.Data["results"]; ok {
		switch list := rows.(type) {
		case []any:
			return len(list) == 0
		case []map[string]any:
			return len(list) == 0
		case nil:
			return true
		}
	}
	return false
}

// ToolResultDigest binds the persisted, model-visible tool result fields
// (success, output, public data, error and images) after JSON normalization.
func ToolResultDigest(result *types.ToolResult) string {
	raw, err := json.Marshal(result)
	if err != nil {
		return ""
	}
	var normalized any
	if err := json.Unmarshal(raw, &normalized); err != nil {
		return ""
	}
	raw, err = json.Marshal(normalized)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// sourceEvidenceForCall captures only server-attached ResultSources. It never
// derives provenance from model text, tool arguments or rendered excerpts.
func sourceEvidenceForCall(step, index int, call types.ToolCall) *types.StepSourceEvidence {
	toolName := call.Name
	if toolName == "" && call.Target != nil {
		toolName = call.Target.Name
	}
	knowledgeTool := isKnowledgeToolCall(call)
	digest := ToolResultDigest(call.Result)
	if call.Result == nil {
		if !knowledgeTool {
			return nil
		}
		return &types.StepSourceEvidence{
			Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName,
			Complete: false, ResultDigest: digest,
		}
	}
	refs := call.Result.ResultSources
	if call.Result.SourceProof != nil {
		evidence := &types.StepSourceEvidence{
			Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName,
			Complete: call.Result.SourceProof.Complete, ResultDigest: digest,
		}
		if len(call.Result.SourceProof.Sources) > maxResumeSourceEntries {
			evidence.Complete = false
			return evidence
		}
		seen := make(map[types.ResumeSource]bool, len(call.Result.SourceProof.Sources))
		for _, source := range call.Result.SourceProof.Sources {
			if !validResumeSource(source) {
				evidence.Complete = false
				evidence.Sources = nil
				return evidence
			}
			if seen[source] {
				continue
			}
			seen[source] = true
			evidence.Sources = append(evidence.Sources, source)
		}
		return evidence
	}
	if len(refs) == 0 && !knowledgeTool {
		return nil
	}
	evidence := &types.StepSourceEvidence{
		Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName,
		Complete: true, ResultDigest: digest,
	}
	if len(refs) > maxResumeSourceEntries {
		evidence.Complete = false
		return evidence
	}
	seen := make(map[types.ResumeSource]bool, len(refs))
	for _, ref := range refs {
		source, ok := resumeSourceFromRef(ref)
		if !ok {
			evidence.Complete = false
			evidence.Sources = nil
			return evidence
		}
		if seen[source] {
			continue
		}
		seen[source] = true
		evidence.Sources = append(evidence.Sources, source)
	}
	if knowledgeTool && call.Result.Success && len(evidence.Sources) == 0 {
		// A successful search with zero rows is a complete proof of "no
		// knowledge returned". Every other knowledge tool must attach sources.
		evidence.Complete = call.Name == agenttools.ToolSearchKnowledge && searchKnowledgeReturnedNoRows(call.Result)
	}
	if knowledgeTool && call.Result != nil && !call.Result.Success && len(evidence.Sources) == 0 {
		// Failed tools may replay only a content-free error. Partial output or
		// images without a server SourceProof stay fail-closed.
		evidence.Complete = strings.TrimSpace(call.Result.Output) == "" && len(call.Result.Images) == 0 &&
			len(call.Result.ResultSources) == 0
	}
	return evidence
}

func cloneStepSourceEvidence(evidence types.StepSourceEvidence) types.StepSourceEvidence {
	evidence.Sources = append([]types.ResumeSource(nil), evidence.Sources...)
	return evidence
}

// sourceManifestLocked builds one record per knowledge-bearing or
// source-bearing call. It is called with turnProgress.mu held.
func (p *turnProgress) sourceManifestLocked(completed []types.AgentStep, pending types.AgentStep) []types.StepSourceEvidence {
	var manifest []types.StepSourceEvidence
	addStep := func(stepIndex int, step types.AgentStep) {
		for callIndex, call := range step.ToolCalls {
			key := resumeSourceKey{step: stepIndex, call: callIndex}
			if evidence, ok := p.sourceRecords[key]; ok {
				manifest = append(manifest, cloneStepSourceEvidence(evidence))
				continue
			}
			if evidence := sourceEvidenceForCall(stepIndex, callIndex, call); evidence != nil {
				manifest = append(manifest, *evidence)
			}
		}
	}
	for i, step := range completed {
		addStep(i, step)
	}
	addStep(len(completed), pending)
	return manifest
}

func (e *AgentEngine) sourceManifest(completed []types.AgentStep, pending types.AgentStep) []types.StepSourceEvidence {
	e.progress.mu.Lock()
	defer e.progress.mu.Unlock()
	return e.progress.sourceManifestLocked(completed, pending)
}

func (e *AgentEngine) restoreSourceRecords(records []types.StepSourceEvidence) {
	e.progress.mu.Lock()
	defer e.progress.mu.Unlock()
	if e.progress.sourceRecords == nil {
		e.progress.sourceRecords = make(map[resumeSourceKey]types.StepSourceEvidence)
	}
	for _, record := range records {
		if record.Step < 0 || record.Call < 0 {
			continue
		}
		e.progress.sourceRecords[resumeSourceKey{step: record.Step, call: record.Call}] = cloneStepSourceEvidence(record)
	}
}

// resultSourceProof certifies one completed model turn. It includes every
// knowledge-bearing tool call and every child delivery that entered this
// engine's context. Any incomplete proof stays explicitly incomplete so a
// parent never mistakes missing provenance for an empty source set.
func buildResultSourceProof(
	records []types.StepSourceEvidence, deliveries []CollaborationDelivery, historySources []types.ResumeSource,
) *types.ResultSourceProof {
	proof := &types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true,
		Authority: types.SourceProofAuthorityRuntime,
	}
	seen := make(map[types.ResumeSource]bool)
	add := func(sources []types.ResumeSource) bool {
		for _, source := range sources {
			if !validResumeSource(source) {
				proof.Complete = false
				proof.Sources = nil
				return false
			}
			if !seen[source] {
				if len(proof.Sources) >= maxResumeSourceEntries {
					proof.Complete = false
					proof.Sources = nil
					return false
				}
				seen[source] = true
				proof.Sources = append(proof.Sources, source)
			}
		}
		return true
	}
	if !add(historySources) {
		proof.Complete = false
		proof.Sources = nil
		return proof
	}
	for _, record := range records {
		if !record.Complete || !add(record.Sources) {
			proof.Complete = false
			proof.Sources = nil
			return proof
		}
	}
	for _, delivery := range deliveries {
		for _, evt := range delivery.Events {
			sources, required, err := collaboration.ValidateCollaborationEventProof(evt)
			if err != nil {
				proof.Complete = false
				proof.Sources = nil
				return proof
			}
			if !required {
				continue
			}
			if !add(sources) {
				proof.Complete = false
				proof.Sources = nil
				return proof
			}
		}
	}
	return proof
}

func cloneCollaborationDeliveriesForProof(deliveries []CollaborationDelivery) []CollaborationDelivery {
	if len(deliveries) == 0 {
		return nil
	}
	out := make([]CollaborationDelivery, len(deliveries))
	for i, delivery := range deliveries {
		out[i] = delivery
		out[i].Events = append([]collaboration.Event(nil), delivery.Events...)
	}
	return out
}

func (e *AgentEngine) deliverySnapshot() []CollaborationDelivery {
	e.progress.mu.Lock()
	defer e.progress.mu.Unlock()
	return cloneCollaborationDeliveriesForProof(e.progress.collaborationDeliveries)
}

func (e *AgentEngine) resultSourceProof(steps []types.AgentStep) *types.ResultSourceProof {
	e.progress.mu.Lock()
	history := append([]types.ResumeSource(nil), e.progress.historySources...)
	e.progress.mu.Unlock()
	return buildResultSourceProof(e.sourceManifest(steps, types.AgentStep{}), e.deliverySnapshot(), history)
}

// extractCollaborationEventSources pulls any valid ResumeSource records carried
// by a collaboration event or embedded child result, even when the child's
// strict resume proof was marked incomplete (e.g., because the child called
// Wiki/list/read/graph or external consultation tools).
func extractCollaborationEventSources(evt collaboration.Event) []types.ResumeSource {
	if evt.SourceProof != nil && len(evt.SourceProof.Sources) > 0 {
		return evt.SourceProof.Sources
	}
	if !collaboration.IsResultEventKind(evt.Kind) || strings.TrimSpace(evt.Content) == "" {
		return nil
	}
	var payload struct {
		Result *struct {
			SourceProof *types.ResultSourceProof `json:"source_proof"`
		} `json:"result"`
	}
	if json.Unmarshal([]byte(evt.Content), &payload) != nil || payload.Result == nil || payload.Result.SourceProof == nil {
		return nil
	}
	return payload.Result.SourceProof.Sources
}

// buildProjectSourceProof constructs the supplementary ResumeSource proof for
// IM project commits and exports. Unlike buildResultSourceProof (which keeps
// strict completeness for RunSnapshot wait-resume replay), IM project turns
// enforce authorization at the KB + published-document visibility boundary.
// Therefore buildProjectSourceProof collects all valid observed sources across
// history, tool calls, and child collaboration deliveries on a best-effort
// basis without ever flipping Complete=false or discarding collected sources
// when a tool or child agent omits a strict chunk-level proof.
func buildProjectSourceProof(
	records []types.StepSourceEvidence, deliveries []CollaborationDelivery, historySources []types.ResumeSource,
) *types.ResultSourceProof {
	proof := &types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true,
		Authority: types.SourceProofAuthorityRuntime,
	}
	type projectSourceKey struct {
		kind, kb, doc, resourceID string
	}
	seen := make(map[projectSourceKey]bool)
	add := func(sources []types.ResumeSource) {
		for _, source := range sources {
			if !validResumeSource(source) {
				continue
			}
			kind := source.Kind
			if kind == "" {
				kind = types.ResumeSourceKindChunk
			}
			key := projectSourceKey{
				kind:       kind,
				kb:         source.KnowledgeBaseID,
				doc:        source.KnowledgeID,
				resourceID: source.ResourceID,
			}
			if seen[key] {
				continue
			}
			if len(proof.Sources) >= maxResumeSourceEntries {
				return
			}
			seen[key] = true
			proof.Sources = append(proof.Sources, source)
		}
	}
	add(historySources)
	for _, record := range records {
		add(record.Sources)
	}
	for _, delivery := range deliveries {
		for _, evt := range delivery.Events {
			sources, required, err := collaboration.ValidateCollaborationEventProof(evt)
			if err == nil {
				if required {
					add(sources)
				}
				continue
			}
			add(extractCollaborationEventSources(evt))
		}
	}
	return proof
}

func (e *AgentEngine) projectSourceProof(steps []types.AgentStep) *types.ResultSourceProof {
	e.progress.mu.Lock()
	history := append([]types.ResumeSource(nil), e.progress.historySources...)
	e.progress.mu.Unlock()
	return buildProjectSourceProof(e.sourceManifest(steps, types.AgentStep{}), e.deliverySnapshot(), history)
}

// currentResultSourceProof is sampled while a child tool is executing, so a
// send_message event carries exactly the knowledge sources observed so far.
func (e *AgentEngine) currentResultSourceProof() *types.ResultSourceProof {
	e.progress.mu.Lock()
	records := make([]types.StepSourceEvidence, 0, len(e.progress.sourceRecords))
	keys := make([]resumeSourceKey, 0, len(e.progress.sourceRecords))
	for key := range e.progress.sourceRecords {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].step != keys[j].step {
			return keys[i].step < keys[j].step
		}
		return keys[i].call < keys[j].call
	})
	for _, key := range keys {
		records = append(records, cloneStepSourceEvidence(e.progress.sourceRecords[key]))
	}
	deliveries := cloneCollaborationDeliveriesForProof(e.progress.collaborationDeliveries)
	history := append([]types.ResumeSource(nil), e.progress.historySources...)
	e.progress.mu.Unlock()
	return buildResultSourceProof(records, deliveries, history)
}

// ExecutionSourceProof returns the same server proof emitted on completion,
// allowing embedded coordinators and message tools to reuse it.
func (e *AgentEngine) ExecutionSourceProof(steps []types.AgentStep) *types.ResultSourceProof {
	return e.resultSourceProof(steps)
}

// SetHistorySourceProof records sources from history that the caller has
// freshly validated and will include in this turn's model context.
func (e *AgentEngine) SetHistorySourceProof(sources []types.ResumeSource) {
	if e == nil {
		return
	}
	e.pendingHistorySources = append([]types.ResumeSource(nil), sources...)
}

// ResumeSources validates the server-generated manifest for a wait snapshot
// and returns the exact sources that must still be authorized at resume.
// Snapshots created before the manifest existed fail closed whenever they
// contain knowledge history or knowledge references.
func (s *RunSnapshot) ResumeSources() ([]types.ResumeSource, error) {
	steps := s.DisplaySteps()
	hasHistory := HasKnowledgeSourceHistory(steps)
	if s.SourceManifestVersion == 0 {
		if hasHistory || len(s.KnowledgeRefs) > 0 || snapshotHasCollaborationContent(s.CollaborationDeliveries) {
			return nil, errLegacyResumeSourceManifest
		}
		return nil, nil
	}
	if s.SourceManifestVersion != RunSourceManifestVersion {
		return nil, fmt.Errorf("%w: unsupported version %d", errInvalidResumeSourceManifest, s.SourceManifestVersion)
	}
	if len(s.SourceManifest) > maxResumeSourceEntries {
		return nil, fmt.Errorf("%w: manifest too large", errInvalidResumeSourceManifest)
	}
	type callKey struct {
		step, call int
	}
	records := make(map[callKey]types.StepSourceEvidence, len(s.SourceManifest))
	totalSources := 0
	for _, record := range s.SourceManifest {
		key := callKey{record.Step, record.Call}
		if record.Step < 0 || record.Step >= len(steps) || record.Call < 0 ||
			record.Call >= len(steps[record.Step].ToolCalls) {
			return nil, fmt.Errorf("%w: source record points outside completed calls", errInvalidResumeSourceManifest)
		}
		if _, duplicate := records[key]; duplicate {
			return nil, fmt.Errorf("%w: duplicate source record", errInvalidResumeSourceManifest)
		}
		call := steps[record.Step].ToolCalls[record.Call]
		toolName := call.Name
		if toolName == "" && call.Target != nil {
			toolName = call.Target.Name
		}
		if record.ToolCallID != call.ID || record.ToolName != toolName || !record.Complete {
			return nil, fmt.Errorf("%w: source record does not match completed call", errInvalidResumeSourceManifest)
		}
		if call.Result == nil || record.ResultDigest == "" ||
			record.ResultDigest != ToolResultDigest(call.Result) {
			return nil, fmt.Errorf("%w: source record does not bind the tool result", errInvalidResumeSourceManifest)
		}
		if isKnowledgeToolCall(call) && len(record.Sources) == 0 {
			targetSearch := call.Target != nil && (call.Target.Name == agenttools.ToolSearchKnowledge ||
				call.Target.ToolName == agenttools.ToolSearchKnowledge)
			emptyAllowed := (!call.Result.Success && strings.TrimSpace(call.Result.Output) == "" &&
				len(call.Result.Images) == 0) ||
				(call.Result.Success && (call.Name == agenttools.ToolSearchKnowledge || targetSearch) &&
					searchKnowledgeReturnedNoRows(call.Result))
			if !emptyAllowed {
				return nil, fmt.Errorf("%w: successful knowledge call has no proven sources", errInvalidResumeSourceManifest)
			}
		}
		if len(record.Sources) > maxResumeSourceEntries {
			return nil, fmt.Errorf("%w: too many sources in record", errInvalidResumeSourceManifest)
		}
		totalSources += len(record.Sources)
		if totalSources > maxResumeSourceEntries {
			return nil, fmt.Errorf("%w: too many sources in manifest", errInvalidResumeSourceManifest)
		}
		for _, source := range record.Sources {
			if !validResumeSource(source) {
				return nil, fmt.Errorf("%w: invalid source proof", errInvalidResumeSourceManifest)
			}
		}
		records[key] = record
	}
	for stepIndex, step := range steps {
		for callIndex, call := range step.ToolCalls {
			if !isKnowledgeToolCall(call) {
				continue
			}
			if _, ok := records[callKey{stepIndex, callIndex}]; !ok {
				return nil, fmt.Errorf("%w: completed knowledge call has no source proof", errInvalidResumeSourceManifest)
			}
		}
	}
	var sources []types.ResumeSource
	seen := make(map[types.ResumeSource]bool)
	for _, record := range s.SourceManifest {
		for _, source := range record.Sources {
			if seen[source] {
				continue
			}
			seen[source] = true
			sources = append(sources, source)
		}
	}
	// KnowledgeRefs is normally empty during a wait, but if a checkpoint does
	// contain references they must prove the same current bytes too. After
	// JSON decoding ContentRevision is zero, so an edited chunk fails closed
	// rather than inheriting authority from the old answer.
	for _, ref := range s.KnowledgeRefs {
		source, ok := resumeSourceFromRef(ref)
		if !ok {
			return nil, fmt.Errorf("%w: invalid knowledge reference proof", errInvalidResumeSourceManifest)
		}
		if seen[source] {
			continue
		}
		if len(sources) >= maxResumeSourceEntries {
			return nil, fmt.Errorf("%w: too many sources across references", errInvalidResumeSourceManifest)
		}
		seen[source] = true
		sources = append(sources, source)
	}
	// Child messages and answers are model context too. Their server proof is
	// validated against exact event content before its sources inherit the
	// parent's current authorization check.
	for _, delivery := range s.CollaborationDeliveries {
		for _, evt := range delivery.Events {
			childSources, required, err := collaboration.ValidateCollaborationEventProof(evt)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errInvalidResumeSourceManifest, err)
			}
			if !required {
				continue
			}
			if len(childSources) > maxResumeSourceEntries ||
				totalSources+len(childSources) > maxResumeSourceEntries {
				return nil, fmt.Errorf("%w: too many sources across child deliveries", errInvalidResumeSourceManifest)
			}
			totalSources += len(childSources)
			for _, source := range childSources {
				if !validResumeSource(source) {
					return nil, fmt.Errorf("%w: invalid child source proof", errInvalidResumeSourceManifest)
				}
				if seen[source] {
					continue
				}
				if len(sources) >= maxResumeSourceEntries {
					return nil, fmt.Errorf("%w: too many sources in manifest", errInvalidResumeSourceManifest)
				}
				seen[source] = true
				sources = append(sources, source)
			}
		}
	}
	return sources, nil
}

func snapshotHasCollaborationContent(deliveries []CollaborationDelivery) bool {
	for _, delivery := range deliveries {
		for _, evt := range delivery.Events {
			_, required, err := collaboration.ValidateCollaborationEventProof(evt)
			if required || err != nil {
				return true
			}
		}
	}
	return false
}
