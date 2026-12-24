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
)

// ResultProofDigest binds the exact model-visible answer and evidence.
func ResultProofDigest(answer, evidence string) string {
	raw, _ := json.Marshal([]string{answer, evidence})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// SealResultSourceProof fixes the content digest before publication. Human
// takeover text remains explicitly identified as user authority.
func SealResultSourceProof(result *Result) {
	if result == nil || result.SourceProof == nil || result.SourceProof.Authority == types.SourceProofAuthorityUser {
		return
	}
	result.SourceProof.AnswerDigest = ResultProofDigest(result.Answer, result.Evidence)
}

func resultHasReplayableContent(result Result) bool {
	return result.Answer != "" || result.Evidence != "" || len(result.Artifacts) > 0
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
	if proof.AnswerDigest != ResultProofDigest(result.Answer, result.Evidence) {
		return nil, errIncompleteResultProof
	}
	seen := make(map[types.ResumeSource]bool, len(proof.Sources))
	out := make([]types.ResumeSource, 0, len(proof.Sources))
	for _, source := range proof.Sources {
		if !validProofSource(source) {
			return nil, errIncompleteResultProof
		}
		if seen[source] {
			continue
		}
		seen[source] = true
		out = append(out, source)
	}
	return out, nil
}
