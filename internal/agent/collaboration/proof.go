package collaboration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/Tencent/WeKnora/internal/types"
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
	Answer    string
	Evidence  string
	Error     string
	State     string
	Truncated bool
	Suspended bool
	Artifacts []resultArtifactProof
}

// ResultProofDigest binds every field rendered to the parent model, including
// errors, truncation, delivery state and visible file references.
func ResultProofDigest(result Result, state string) string {
	view := resultProofView{
		Answer: result.Answer, Evidence: result.Evidence, Error: result.Error, State: state,
		Truncated: result.Truncated, Suspended: result.Suspended,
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

// EventProofDigest binds every model-visible field of a mailbox message.
func EventProofDigest(event Event) string {
	event.SourceProof = nil
	raw, _ := json.Marshal(event)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func cloneSourceProof(proof *types.ResultSourceProof) *types.ResultSourceProof {
	if proof == nil {
		return nil
	}
	cloned := *proof
	cloned.Sources = append([]types.ResumeSource(nil), proof.Sources...)
	return &cloned
}

// SealEventSourceProof fixes the exact event content and metadata. Nil proof
// stays nil so legacy or unprovable content fails closed on resume.
func SealEventSourceProof(proof *types.ResultSourceProof, event Event) *types.ResultSourceProof {
	cloned := cloneSourceProof(proof)
	if cloned == nil {
		return nil
	}
	cloned.Authority = types.SourceProofAuthorityRuntime
	cloned.AnswerDigest = EventProofDigest(event)
	return cloned
}

// SealResultSourceProof fixes the content digest before publication. Human
// takeover text remains explicitly identified as user authority.
func SealResultSourceProof(result *Result, state string) {
	if result == nil || result.SourceProof == nil || result.SourceProof.Authority == types.SourceProofAuthorityUser {
		return
	}
	result.SourceProof.AnswerDigest = ResultProofDigest(*result, state)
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
func ValidateResultSourceProof(result Result, state string) ([]types.ResumeSource, error) {
	if !resultHasReplayableContent(result) {
		return nil, nil
	}
	proof := result.SourceProof
	if proof == nil {
		return nil, errMissingResultProof
	}
	if proof.Version != types.ResultSourceProofVersion || !proof.Complete ||
		len(proof.Sources) > 4096 {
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
	if proof.AnswerDigest != ResultProofDigest(result, state) {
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
// or a terminal result event. required=false means the event is trusted user
// or runtime metadata rather than model-authored knowledge-bearing content.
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
	}
	if !IsResultEventKind(event.Kind) {
		return nil, false, nil
	}
	var payload struct {
		Result Result `json:"result"`
	}
	if err := json.Unmarshal([]byte(event.Content), &payload); err != nil {
		return nil, true, errIncompleteResultProof
	}
	childSources, err := ValidateResultSourceProof(payload.Result, event.Kind)
	if err != nil {
		return nil, true, err
	}
	return childSources, resultHasReplayableContent(payload.Result), nil
}
