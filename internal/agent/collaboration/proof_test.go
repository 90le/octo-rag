package collaboration

import (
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
	SealResultSourceProof(&result)
	require.Equal(t, ResultProofDigest(result.Answer, result.Evidence), result.SourceProof.AnswerDigest)
	sources, err := ValidateResultSourceProof(result, "succeeded")
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{source}, sources)

	result.Answer = "changed after seal"
	_, err = ValidateResultSourceProof(result, "succeeded")
	require.ErrorIs(t, err, errIncompleteResultProof)

	missing := Result{Answer: "no proof"}
	_, err = ValidateResultSourceProof(missing, "succeeded")
	require.ErrorIs(t, err, errMissingResultProof)

	emptyFailure := Result{Error: "provider failed"}
	sources, err = ValidateResultSourceProof(emptyFailure, "failed")
	require.NoError(t, err)
	require.Empty(t, sources)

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
