package collaboration

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestResultSourceProofSealAndTakeoverAuthority(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		ChunkID: "chunk", ContentRevision: 1, Digest: strings.Repeat("a", 64),
	}
	result := Result{
		Answer: "answer from knowledge", Evidence: "document doc",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		},
	}
	SealResultSourceProof(&result, "succeeded")
	require.Equal(t, ResultProofDigest(result, "succeeded"), result.SourceProof.AnswerDigest)
	sources, err := ValidateResultSourceProof(result, "succeeded")
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{source}, sources)

	result.Answer = "changed after seal"
	_, err = ValidateResultSourceProof(result, "succeeded")
	require.ErrorIs(t, err, errIncompleteResultProof)

	missing := Result{Answer: "no proof"}
	_, err = ValidateResultSourceProof(missing, "succeeded")
	require.ErrorIs(t, err, errMissingResultProof)

	sealedFailure := Result{
		Error: "provider failed",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		},
	}
	SealResultSourceProof(&sealedFailure, "failed")
	sources, err = ValidateResultSourceProof(sealedFailure, "failed")
	require.NoError(t, err)
	require.Empty(t, sources)
	_, err = ValidateResultSourceProof(Result{Error: "provider failed"}, "failed")
	require.ErrorIs(t, err, errMissingResultProof)

	human := Result{
		Answer: "operator answer",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityUser,
		},
	}
	sources, err = ValidateResultSourceProof(human, "taken_over")
	require.NoError(t, err)
	require.Empty(t, sources)
	_, err = ValidateResultSourceProof(human, "succeeded")
	require.ErrorIs(t, err, errIncompleteResultProof)
}

func TestResultSourceProofBindsEveryModelVisibleField(t *testing.T) {
	result := Result{
		Answer: "visible answer", Evidence: "visible evidence", Error: "visible error",
		Truncated: true,
		Artifacts: types.MessageArtifacts{{
			FileName: "report.pdf", URL: "resource://AbCdEfGhIjKlMnOpQrStUv",
		}},
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		},
	}
	SealResultSourceProof(&result, "failed")
	_, err := ValidateResultSourceProof(result, "failed")
	require.NoError(t, err)

	for name, mutate := range map[string]func(*Result){
		"error":     func(r *Result) { r.Error = "changed error" },
		"truncated": func(r *Result) { r.Truncated = false },
		"artifact":  func(r *Result) { r.Artifacts[0].URL = "resource://changed" },
		"filename":  func(r *Result) { r.Artifacts[0].FileName = "changed.pdf" },
	} {
		t.Run(name, func(t *testing.T) {
			changed := result
			changed.Artifacts = append(types.MessageArtifacts(nil), result.Artifacts...)
			mutate(&changed)
			_, err := ValidateResultSourceProof(changed, "failed")
			require.ErrorIs(t, err, errIncompleteResultProof)
		})
	}
	_, err = ValidateResultSourceProof(result, "succeeded")
	require.ErrorIs(t, err, errIncompleteResultProof, "delivery state controls which fields are rendered")
}

func TestEventSourceProofBindsMessageAndFollowup(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 1, Digest: strings.Repeat("a", 64),
	}
	for _, kind := range []string{"message", "followup"} {
		event := Event{
			Sequence: 7, From: "research", RunID: "run-1", Kind: kind,
			Content: "answer derived from kb-a",
		}
		event.SourceProof = SealEventSourceProof(&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		}, event)
		sources, required, err := ValidateCollaborationEventProof(event)
		require.NoError(t, err)
		require.True(t, required)
		require.Equal(t, []types.ResumeSource{source}, sources)

		changed := event
		changed.Content = "tampered content"
		_, _, err = ValidateCollaborationEventProof(changed)
		require.ErrorIs(t, err, errInvalidEventProof)

		changed = event
		changed.From = "spoofed"
		_, _, err = ValidateCollaborationEventProof(changed)
		require.ErrorIs(t, err, errInvalidEventProof)

		missing := event
		missing.SourceProof = nil
		_, _, err = ValidateCollaborationEventProof(missing)
		require.ErrorIs(t, err, errMissingEventProof)
	}
}

func TestPublishedFailedResultDigestMatchesSanitizedPayload(t *testing.T) {
	payload := Result{
		Answer: "partial", Error: "truncated", Truncated: true,
		Artifacts: types.MessageArtifacts{{FileName: "unsafe.pdf", URL: "resource://AbCdEfGhIjKlMnOpQrStUv"}},
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime,
		},
	}
	// publish removes files that cannot be delivered before sealing the payload.
	payload.Artifacts = nil
	SealResultSourceProof(&payload, "failed")
	raw, err := json.Marshal(struct {
		Result Result `json:"result"`
	}{Result: payload})
	require.NoError(t, err)
	var decoded struct {
		Result Result `json:"result"`
	}
	require.NoError(t, json.Unmarshal(raw, &decoded))
	_, err = ValidateResultSourceProof(decoded.Result, "failed")
	require.NoError(t, err)
}
