package collaboration

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

var (
	errMissingResultProof    = errors.New("child result has no verifiable source proof")
	errIncompleteResultProof = errors.New("child result source proof is incomplete or does not match its content")
	errMissingEventProof     = errors.New("collaboration message has no verifiable source proof")
	errInvalidEventProof     = errors.New("collaboration message source proof is incomplete or does not match its content")
)

type resultArtifactProof struct {
	FileName string
	URL      string
}

type resultProofView struct {
	Answer    string                `json:"answer"`
	Evidence  string                `json:"evidence"`
	Error     string                `json:"error"`
	SessionID string                `json:"session_id"`
	State     string                `json:"state"`
	Truncated bool                  `json:"truncated"`
	Suspended bool                  `json:"suspended"`
	Artifacts []resultArtifactProof `json:"artifacts,omitempty"`
	Sources   []types.ResumeSource  `json:"sources,omitempty"`
}

func canonicalProofSources(sources []types.ResumeSource) []types.ResumeSource {
	if len(sources) == 0 {
		return nil
	}
	out := make([]types.ResumeSource, len(sources))
	for i, source := range sources {
		if source.Kind == "" {
			source.Kind = types.ResumeSourceKindChunk
		}
		out[i] = source
	}
	return out
}

// ResultProofDigest binds every field rendered to the parent model, the
// conversation binding and the exact ordered source list.
func ResultProofDigest(result Result, state, sessionID string) string {
	view := resultProofView{
		Answer: result.Answer, Evidence: result.Evidence, Error: result.Error,
		SessionID: sessionID, State: state,
		Truncated: result.Truncated, Suspended: result.Suspended,
	}
	if result.SourceProof != nil {
		view.Sources = canonicalProofSources(result.SourceProof.Sources)
	}
	for _, artifact := range result.Artifacts.Live() {
		view.Artifacts = append(view.Artifacts, resultArtifactProof{
			FileName: artifact.FileName, URL: artifact.URL,
		})
	}
	raw, _ := json.Marshal(view)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func eventProofDigest(event Event, sources []types.ResumeSource) string {
	event.SourceProof = nil
	raw, _ := json.Marshal(struct {
		Event   Event                `json:"event"`
		Sources []types.ResumeSource `json:"sources,omitempty"`
	}{Event: event, Sources: canonicalProofSources(sources)})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// EventProofDigest binds every model-visible field of a mailbox message and
// its exact ordered source list.
func EventProofDigest(event Event) string {
	var sources []types.ResumeSource
	if event.SourceProof != nil {
		sources = event.SourceProof.Sources
	}
	return eventProofDigest(event, sources)
}

func cloneSourceProof(proof *types.ResultSourceProof) *types.ResultSourceProof {
	if proof == nil {
		return nil
	}
	cloned := *proof
	cloned.Sources = append([]types.ResumeSource(nil), proof.Sources...)
	return &cloned
}

// CloneResultSourceProof returns an isolated copy for durable message
// persistence.
func CloneResultSourceProof(proof *types.ResultSourceProof) *types.ResultSourceProof {
	return cloneSourceProof(proof)
}

type storedResultProofView struct {
	Answer  string               `json:"answer"`
	Sources []types.ResumeSource `json:"sources,omitempty"`
}

func storedResultProofDigest(proof *types.ResultSourceProof, answer string) string {
	var sources []types.ResumeSource
	if proof != nil {
		sources = canonicalProofSources(proof.Sources)
	}
	raw, _ := json.Marshal(storedResultProofView{Answer: answer, Sources: sources})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SealStoredResultSourceProof binds a persisted assistant answer to its exact
// source list. The proof is stored with the message rather than reconstructed
// from citations, so a turn that inherited sources without calling tools keeps
// those sources when it becomes history for a later turn.
func SealStoredResultSourceProof(proof *types.ResultSourceProof, answer string) *types.ResultSourceProof {
	cloned := cloneSourceProof(proof)
	if cloned == nil {
		return nil
	}
	if cloned.Authority == "" {
		cloned.Authority = types.SourceProofAuthorityRuntime
	}
	cloned.Sources = canonicalProofSources(cloned.Sources)
	cloned.AnswerDigest = storedResultProofDigest(cloned, answer)
	return cloned
}

// ValidateStoredResultSourceProof verifies the integrity of a proof persisted
// with an assistant message. Callers still reauthorize every returned source.
func ValidateStoredResultSourceProof(proof *types.ResultSourceProof, answer string) ([]types.ResumeSource, error) {
	if proof == nil {
		return nil, errMissingResultProof
	}
	if proof.Version != types.ResultSourceProofVersion || !proof.Complete ||
		proof.Authority != types.SourceProofAuthorityRuntime ||
		len(proof.Sources) > 4096 || proof.AnswerDigest == "" ||
		proof.AnswerDigest != storedResultProofDigest(proof, answer) {
		return nil, errIncompleteResultProof
	}
	sources, ok := validatedProofSources(proof)
	if !ok {
		return nil, errIncompleteResultProof
	}
	return sources, nil
}

// FinalizeMessageSourceProof seals a completed assistant message once its
// persisted Content is final. Incomplete messages and edited already-sealed
// content never gain a new proof.
func FinalizeMessageSourceProof(message *types.Message) {
	if message == nil || message.Role != "assistant" {
		return
	}
	proof := message.ExecutionContext.ResultSourceProof
	if proof == nil {
		return
	}
	if !message.IsCompleted || message.RunState != "" {
		message.ExecutionContext.ResultSourceProof = nil
		return
	}
	if proof.AnswerDigest != "" {
		return
	}
	message.ExecutionContext.ResultSourceProof = SealStoredResultSourceProof(proof, message.Content)
}

// SealEventSourceProof fixes the exact event content and metadata. Nil proof
// stays nil so legacy or unprovable content fails closed on resume.
func SealEventSourceProof(proof *types.ResultSourceProof, event Event) *types.ResultSourceProof {
	cloned := cloneSourceProof(proof)
	if cloned == nil {
		return nil
	}
	cloned.Authority = types.SourceProofAuthorityRuntime
	cloned.Sources = canonicalProofSources(cloned.Sources)
	cloned.AnswerDigest = eventProofDigest(event, cloned.Sources)
	return cloned
}

// SealResultSourceProof fixes the content digest before publication. Human
// takeover text remains explicitly identified as user authority.
func SealResultSourceProof(result *Result, state, sessionID string) {
	if result == nil || result.SourceProof == nil {
		return
	}
	result.SourceProof.Sources = canonicalProofSources(result.SourceProof.Sources)
	result.SourceProof.AnswerDigest = ResultProofDigest(*result, state, sessionID)
}

func resultHasReplayableContent(result Result) bool {
	return result.Answer != "" || result.Evidence != "" || result.Error != "" ||
		result.Truncated || result.Suspended || len(result.Artifacts) > 0
}

func validProofSource(source types.ResumeSource) bool {
	if source.Digest == "" || source.KnowledgeBaseID == "" || source.KnowledgeID == "" {
		return false
	}
	switch source.Kind {
	case "", types.ResumeSourceKindChunk:
		return source.ChunkID != "" && source.ContentRevision >= 0
	case types.ResumeSourceKindResource:
		return source.ResourceRef != "" && source.ContentRevision >= 0
	case types.ResumeSourceKindDocument:
		return source.DocumentRevision != ""
	default:
		return false
	}
}

// ValidateResultSourceProof verifies integrity of one delivered child result.
// Authorization of each source is checked against the parent's live scope.
func ValidateResultSourceProof(result Result, state, sessionID string) ([]types.ResumeSource, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errIncompleteResultProof
	}
	proof := result.SourceProof
	if proof == nil {
		return nil, errMissingResultProof
	}
	if proof.Version != types.ResultSourceProofVersion || !proof.Complete ||
		len(proof.Sources) > 4096 {
		return nil, errIncompleteResultProof
	}
	if proof.AnswerDigest != ResultProofDigest(result, state, sessionID) {
		return nil, errIncompleteResultProof
	}
	if proof.Authority == types.SourceProofAuthorityUser {
		if state != "taken_over" {
			return nil, errIncompleteResultProof
		}
		return nil, nil
	}
	if proof.Authority != "" && proof.Authority != types.SourceProofAuthorityRuntime {
		return nil, errIncompleteResultProof
	}
	sources, ok := validatedProofSources(proof)
	if !ok {
		return nil, errIncompleteResultProof
	}
	return sources, nil
}

func validatedProofSources(proof *types.ResultSourceProof) ([]types.ResumeSource, bool) {
	seen := make(map[types.ResumeSource]bool, len(proof.Sources))
	out := make([]types.ResumeSource, 0, len(proof.Sources))
	for _, source := range proof.Sources {
		if !validProofSource(source) {
			return nil, false
		}
		if seen[source] {
			continue
		}
		seen[source] = true
		out = append(out, source)
	}
	return out, true
}

// IsResultEventKind reports the terminal mailbox states that carry a Result.
func IsResultEventKind(kind string) bool {
	switch kind {
	case "succeeded", "failed", "interrupted", "cancelled", "needs_attention", "timed_out", "taken_over":
		return true
	default:
		return false
	}
}

// ValidateCollaborationEventProof verifies either an agent-authored message
// or a terminal result event. required=false is limited to explicit trusted
// user supplements and structured runtime notices; unknown kinds fail closed.
func ValidateCollaborationEventProof(event Event) (sources []types.ResumeSource, required bool, err error) {
	switch event.Kind {
	case "message", "followup":
		if event.SourceProof == nil {
			return nil, true, errMissingEventProof
		}
		proof := event.SourceProof
		if proof.Version != types.ResultSourceProofVersion || !proof.Complete ||
			proof.Authority != types.SourceProofAuthorityRuntime ||
			proof.AnswerDigest != EventProofDigest(event) || len(proof.Sources) > 4096 {
			return nil, true, errInvalidEventProof
		}
		sources, ok := validatedProofSources(proof)
		if !ok {
			return nil, true, errInvalidEventProof
		}
		return sources, true, nil
	case "supplement":
		if event.From != "user" || event.RunID != "" {
			return nil, true, errInvalidEventProof
		}
		return nil, false, nil
	case "waiting", "resumed":
		var notice RuntimeNotice
		if !decodeStrictJSON([]byte(event.Content), &notice) || !validRuntimeNotice(event, notice) {
			return nil, true, errInvalidEventProof
		}
		return nil, false, nil
	case "recovered":
		const (
			prefix = "Recovered an unfinished delegation. Original task: "
			suffix = ". Review its durable results and current states before continuing. Uncertain " +
				"executions must be checked before repeating actions."
		)
		if event.From != "runtime" || event.Sequence != 0 ||
			!strings.HasPrefix(event.Content, prefix) || !strings.HasSuffix(event.Content, suffix) {
			return nil, true, errInvalidEventProof
		}
		return nil, false, nil
	}
	if !IsResultEventKind(event.Kind) {
		return nil, true, errInvalidEventProof
	}
	var payload struct {
		Result    json.RawMessage `json:"result"`
		SessionID *string         `json:"session_id"`
	}
	if err := json.Unmarshal([]byte(event.Content), &payload); err != nil {
		return nil, true, errIncompleteResultProof
	}
	resultJSON := bytes.TrimSpace(payload.Result)
	if len(resultJSON) == 0 || bytes.Equal(resultJSON, []byte("null")) ||
		payload.SessionID == nil || strings.TrimSpace(*payload.SessionID) == "" {
		return nil, true, errIncompleteResultProof
	}
	var result Result
	if err := json.Unmarshal(resultJSON, &result); err != nil {
		return nil, true, errIncompleteResultProof
	}
	childSources, err := ValidateResultSourceProof(result, event.Kind, *payload.SessionID)
	if err != nil {
		return nil, true, err
	}
	return childSources, true, nil
}

func decodeStrictJSON(raw []byte, dst any) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(dst) != nil {
		return false
	}
	var extra any
	return decoder.Decode(&extra) == io.EOF
}

// Runtime prompt notices are trusted only when they match the exact
// server-generated schema and the event they claim to describe.
func validRuntimeNotice(event Event, notice RuntimeNotice) bool {
	if notice.Source != "runtime" || notice.Task != event.From || notice.RunID != event.RunID ||
		notice.Sequence != event.Sequence || notice.Message != "" {
		return false
	}
	if uuid.Validate(notice.PromptID) != nil || !validRuntimeToken(notice.ToolCallID, 255, false) ||
		!validRuntimeToken(notice.Service, 128, false) || !validRuntimeToken(notice.Tool, 255, false) {
		return false
	}
	switch notice.PromptKind {
	case "ask_user", "mcp_oauth", "page_action":
		if notice.Service != "" || notice.Tool != "" {
			return false
		}
	case "tool_approval":
	default:
		return false
	}
	switch event.Kind {
	case "waiting":
		if notice.ExecutionState != "waiting" || !validRuntimeDecision(event.Kind, notice.PromptKind, notice.Decision) {
			return false
		}
		if notice.PromptKind == "tool_approval" {
			return notice.Type == "approval_required"
		}
		return notice.Type == "prompt_required"
	case "resumed":
		if notice.ExecutionState != "queued" || !validRuntimeDecision(event.Kind, notice.PromptKind, notice.Decision) {
			return false
		}
		if notice.PromptKind == "tool_approval" {
			return notice.Type == "approval_resolved"
		}
		return notice.Type == "prompt_resolved"
	default:
		return false
	}
}

func validRuntimeDecision(kind, promptKind, decision string) bool {
	if kind == "waiting" {
		return decision == ""
	}
	if promptKind != "tool_approval" {
		return decision == ""
	}
	switch decision {
	case "", "approved", "rejected":
		return true
	default:
		return false
	}
}

func validRuntimeToken(value string, limit int, required bool) bool {
	if value == "" {
		return !required
	}
	if len(value) > limit {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '_', '-', '.', ':', '/', '@', '+':
			continue
		default:
			return false
		}
	}
	return true
}
