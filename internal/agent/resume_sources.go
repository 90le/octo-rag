package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
)

const (
	// RunSourceManifestVersion versions the server-generated provenance stored
	// beside a replayable wait snapshot. Version 0 is a pre-manifest snapshot.
	RunSourceManifestVersion = 1
	maxResumeSourceEntries   = 4096
)

var (
	errLegacyResumeSourceManifest  = errors.New("legacy wait snapshot has knowledge history without source provenance")
	errInvalidResumeSourceManifest = errors.New("wait snapshot has invalid or incomplete source provenance")
)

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
		ref.Content == "" || ref.ContentRevision < 0 ||
		len(ref.SubChunkID) > 0 || len(ref.MatchedImages) > 0 || len(ref.EvidenceHandles) > 0 {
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

// sourceEvidenceForCall captures only server-attached ResultSources. It never
// derives provenance from model text, tool arguments or rendered excerpts.
func sourceEvidenceForCall(step, index int, call types.ToolCall) *types.StepSourceEvidence {
	toolName := call.Name
	if toolName == "" && call.Target != nil {
		toolName = call.Target.Name
	}
	knowledgeTool := isKnowledgeToolCall(call)
	if call.Result == nil {
		if !knowledgeTool {
			return nil
		}
		return &types.StepSourceEvidence{
			Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName, Complete: false,
		}
	}
	refs := call.Result.ResultSources
	if call.Result.SourceProof != nil {
		evidence := &types.StepSourceEvidence{
			Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName,
			Complete: call.Result.SourceProof.Complete,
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
		Step: step, Call: index, ToolCallID: call.ID, ToolName: toolName, Complete: true,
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
func (e *AgentEngine) resultSourceProof(steps []types.AgentStep) *types.ResultSourceProof {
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
	for _, record := range e.sourceManifest(steps, types.AgentStep{}) {
		if !record.Complete || !add(record.Sources) {
			proof.Complete = false
			proof.Sources = nil
			return proof
		}
	}
	e.progress.mu.Lock()
	deliveries := append([]CollaborationDelivery(nil), e.progress.collaborationDeliveries...)
	e.progress.mu.Unlock()
	for _, delivery := range deliveries {
		for _, evt := range delivery.Events {
			if !isCollaborationResult(evt.Kind) {
				continue
			}
			var payload struct {
				Result collaboration.Result `json:"result"`
			}
			if json.Unmarshal([]byte(evt.Content), &payload) != nil {
				proof.Complete = false
				proof.Sources = nil
				return proof
			}
			sources, err := collaboration.ValidateResultSourceProof(payload.Result, evt.Kind)
			if err != nil || !add(sources) {
				proof.Complete = false
				proof.Sources = nil
				return proof
			}
		}
	}
	return proof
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
		if isKnowledgeToolCall(call) && len(record.Sources) == 0 {
			targetSearch := call.Target != nil && (call.Target.Name == agenttools.ToolSearchKnowledge ||
				call.Target.ToolName == agenttools.ToolSearchKnowledge)
			emptyAllowed := call.Result != nil && (!call.Result.Success ||
				(call.Name == agenttools.ToolSearchKnowledge || targetSearch) &&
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
	// Child answers are model context too. Their server proof is validated
	// against the exact delivered Answer/Evidence before its sources inherit
	// the parent's current authorization check.
	for _, delivery := range s.CollaborationDeliveries {
		for _, evt := range delivery.Events {
			if !isCollaborationResult(evt.Kind) {
				continue
			}
			var payload struct {
				Result collaboration.Result `json:"result"`
			}
			if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
				return nil, fmt.Errorf("%w: malformed collaboration delivery", errInvalidResumeSourceManifest)
			}
			childSources, err := collaboration.ValidateResultSourceProof(payload.Result, evt.Kind)
			if err != nil {
				return nil, fmt.Errorf("%w: %v", errInvalidResumeSourceManifest, err)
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
			if !isCollaborationResult(evt.Kind) {
				continue
			}
			var payload struct {
				Result collaboration.Result `json:"result"`
			}
			if json.Unmarshal([]byte(evt.Content), &payload) != nil {
				return true
			}
			if payload.Result.Answer != "" || payload.Result.Evidence != "" ||
				len(payload.Result.Artifacts) > 0 {
				return true
			}
		}
	}
	return false
}
