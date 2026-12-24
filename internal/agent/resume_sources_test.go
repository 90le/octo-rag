package agent

import (
	"testing"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestResumeSourceManifestRequiresProofForKnowledgeCalls(t *testing.T) {
	fixture := func(result *types.ToolResult) RunSnapshot {
		return RunSnapshot{
			Version:               RunSnapshotVersion,
			SourceManifestVersion: RunSourceManifestVersion,
			CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
				ID: "search-1", Name: agenttools.ToolSearchKnowledge, Result: result,
			}}}},
			SourceManifest: []types.StepSourceEvidence{{
				Step: 0, Call: 0, ToolCallID: "search-1",
				ToolName: agenttools.ToolSearchKnowledge, Complete: true,
			}},
		}
	}

	successful := fixture(&types.ToolResult{Success: true, Output: "kb-a secret"})
	_, err := successful.ResumeSources()
	require.Error(t, err, "a successful search with rows cannot claim an empty source set")

	missing := successful
	missing.SourceManifest = nil
	_, err = missing.ResumeSources()
	require.Error(t, err, "a completed knowledge call requires a manifest record")

	incomplete := successful
	incomplete.SourceManifest = append([]types.StepSourceEvidence(nil), successful.SourceManifest...)
	incomplete.SourceManifest[0].Complete = false
	_, err = incomplete.ResumeSources()
	require.Error(t, err)

	zeroSnapshot := fixture(&types.ToolResult{
		Success: true, Output: "no results", Data: map[string]interface{}{"count": 0},
	})
	zeroRows, err := zeroSnapshot.ResumeSources()
	require.NoError(t, err)
	require.Empty(t, zeroRows)

	failedSnapshot := fixture(&types.ToolResult{Success: false, Error: "denied"})
	failed, err := failedSnapshot.ResumeSources()
	require.NoError(t, err)
	require.Empty(t, failed)

	legacy := RunSnapshot{
		Version: RunSnapshotVersion,
		CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "search-1", Name: agenttools.ToolSearchKnowledge,
			Result: &types.ToolResult{Success: true, Output: "kb-a secret"},
		}}}},
	}
	_, err = legacy.ResumeSources()
	require.Error(t, err, "pre-manifest knowledge history must fail closed")
}
