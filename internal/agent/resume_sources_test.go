package agent

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/models/chat"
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
				ResultDigest: ToolResultDigest(result),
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

	failedWithPartialOutput := fixture(&types.ToolResult{Success: false, Output: "partial knowledge text"})
	partialEvidence := sourceEvidenceForCall(0, 0, failedWithPartialOutput.CompletedSteps[0].ToolCalls[0])
	require.False(t, partialEvidence.Complete)
	partialEvidence.Complete = true
	failedWithPartialOutput.SourceManifest = []types.StepSourceEvidence{*partialEvidence}
	_, err = failedWithPartialOutput.ResumeSources()
	require.Error(t, err, "failed knowledge calls with partial output need an explicit proof")

	failedWithImages := fixture(&types.ToolResult{Success: false, Images: []string{"data:image/png;base64,knowledge"}})
	imageEvidence := sourceEvidenceForCall(0, 0, failedWithImages.CompletedSteps[0].ToolCalls[0])
	require.False(t, imageEvidence.Complete)
	imageEvidence.Complete = true
	failedWithImages.SourceManifest = []types.StepSourceEvidence{*imageEvidence}
	_, err = failedWithImages.ResumeSources()
	require.Error(t, err, "failed knowledge calls with images cannot claim an empty proof")

	tampered := zeroSnapshot
	tampered.CompletedSteps = append([]types.AgentStep(nil), zeroSnapshot.CompletedSteps...)
	tampered.CompletedSteps[0].ToolCalls = append([]types.ToolCall(nil), zeroSnapshot.CompletedSteps[0].ToolCalls...)
	tampered.CompletedSteps[0].ToolCalls[0].Result = &types.ToolResult{
		Success: true, Output: "replaced after evidence was captured", Data: map[string]interface{}{"count": 0},
	}
	_, err = tampered.ResumeSources()
	require.ErrorContains(t, err, "does not bind the tool result")

	for _, name := range []string{
		agenttools.ToolListDocuments, agenttools.ToolWikiReadPage, agenttools.ToolSourceBrowse,
		agenttools.ToolQueryKnowledgeGraph,
	} {
		call := types.ToolCall{
			ID: "call-1", Name: name,
			Result: &types.ToolResult{Success: true, Output: "knowledge payload"},
		}
		evidence := sourceEvidenceForCall(0, 0, call)
		require.NotNil(t, evidence)
		require.False(t, evidence.Complete)
		unproven := RunSnapshot{
			Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
			CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{call}}},
			SourceManifest: []types.StepSourceEvidence{*evidence},
		}
		_, err = unproven.ResumeSources()
		require.Error(t, err, name+" without a verifiable source proof must fail closed")
	}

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

func TestResumeSourcesValidatesChildResultProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 3, Digest: strings.Repeat("a", 64),
	}
	delivery := func(kind string, result collaboration.Result) CollaborationDelivery {
		content, err := json.Marshal(struct {
			Result    collaboration.Result `json:"result"`
			SessionID string               `json:"session_id"`
		}{Result: result, SessionID: "child-session"})
		require.NoError(t, err)
		return CollaborationDelivery{
			BeforeStep: 0,
			Events: []collaboration.Event{{
				Sequence: 1, From: "research", RunID: "child-run", Kind: kind, Content: string(content),
			}},
		}
	}
	verified := collaboration.Result{
		Answer: "child answer from kb-a", Evidence: "document doc-a chunk 3",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		},
	}
	collaboration.SealResultSourceProof(&verified, "succeeded", "child-session")
	snapshot := RunSnapshot{
		Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
		CollaborationDeliveries: []CollaborationDelivery{delivery("succeeded", verified)},
	}
	sources, err := snapshot.ResumeSources()
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{source}, sources)

	legacy := snapshot
	legacy.SourceManifestVersion = 0
	_, err = legacy.ResumeSources()
	require.ErrorContains(t, err, "legacy wait snapshot")

	missing := snapshot
	missing.CollaborationDeliveries = []CollaborationDelivery{
		delivery("succeeded", collaboration.Result{Answer: "child answer from kb-a"}),
	}
	_, err = missing.ResumeSources()
	require.ErrorContains(t, err, "no verifiable source proof")

	var payload struct {
		Result    collaboration.Result `json:"result"`
		SessionID string               `json:"session_id"`
	}
	require.NoError(t, json.Unmarshal([]byte(snapshot.CollaborationDeliveries[0].Events[0].Content), &payload))
	payload.Result.Answer = "tampered answer"
	tampered := snapshot
	tampered.CollaborationDeliveries = []CollaborationDelivery{delivery("succeeded", payload.Result)}
	_, err = tampered.ResumeSources()
	require.ErrorContains(t, err, "incomplete or does not match")

	incomplete := verified
	incomplete.SourceProof = &types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: false, Sources: []types.ResumeSource{source},
	}
	missing.CollaborationDeliveries = []CollaborationDelivery{delivery("succeeded", incomplete)}
	_, err = missing.ResumeSources()
	require.ErrorContains(t, err, "incomplete or does not match")

	takeover := snapshot
	takeover.CollaborationDeliveries = []CollaborationDelivery{{
		Events: []collaboration.Event{{
			Kind: "succeeded", Content: `{"result":{"answer":"not a takeover"}}`,
		}},
	}}
	_, err = takeover.ResumeSources()
	require.Error(t, err)

	human := collaboration.Result{
		Answer: "owner supplied answer",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityUser,
		},
	}
	collaboration.SealResultSourceProof(&human, "taken_over", "child-session")
	humanSnapshot := snapshot
	humanSnapshot.CollaborationDeliveries = []CollaborationDelivery{delivery("taken_over", human)}
	humanSources, err := humanSnapshot.ResumeSources()
	require.NoError(t, err)
	require.Empty(t, humanSources)
}

func TestResumeSourcesTracksNonChunkKnowledgeTools(t *testing.T) {
	resource := types.ResumeSource{
		Kind: types.ResumeSourceKindResource, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		ResourceID: "res-1", ResourceRef: "resource://AbCdEfGhIjKlMnOpQrStUv",
		ResourceKind: "image", ResourceRelation: types.ResourceRelationExtractedImage,
		Digest: strings.Repeat("b", 64),
	}
	resourceSnapshot := RunSnapshot{
		Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
		CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "read-1", Name: agenttools.ToolReadFile,
			Args: map[string]interface{}{"path": "resource://AbCdEfGhIjKlMnOpQrStUv"},
			Result: &types.ToolResult{
				Success: true, Output: "resource content",
				SourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{resource}},
			},
		}}}},
		SourceManifest: []types.StepSourceEvidence{{
			Step: 0, Call: 0, ToolCallID: "read-1", ToolName: agenttools.ToolReadFile,
			Complete: true, ResultDigest: ToolResultDigest(&types.ToolResult{
				Success: true, Output: "resource content",
				SourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{resource}},
			}),
			Sources: []types.ResumeSource{resource},
		}},
	}
	sources, err := resourceSnapshot.ResumeSources()
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{resource}, sources)

	for _, missing := range []RunSnapshot{
		{
			Version: RunSnapshotVersion,
			CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
				ID: "read-1", Name: agenttools.ToolReadFile,
				Args:   map[string]interface{}{"path": "resource://AbCdEfGhIjKlMnOpQrStUv"},
				Result: &types.ToolResult{Success: true, Output: "=== Knowledge Base Image: resource://AbCdEfGhIjKlMnOpQrStUv ==="},
			}}}},
		},
		{
			Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
			CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
				ID: "doc-1", Name: "octo_knowledge_documents",
				Args:   map[string]interface{}{"action": "get", "knowledge_id": "doc"},
				Result: &types.ToolResult{Success: true, Output: "draft body"},
			}}}},
		},
	} {
		_, err := missing.ResumeSources()
		require.Error(t, err)
	}

	document := types.ResumeSource{
		Kind: types.ResumeSourceKindDocument, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		DocumentRevision: "2026-01-01T00:00:00Z", DocumentState: "draft/disabled/draft",
		Digest: strings.Repeat("c", 64),
	}
	documentSnapshot := RunSnapshot{
		Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
		CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "doc-1", Name: "octo_knowledge_documents",
			Args: map[string]interface{}{"action": "get", "knowledge_id": "doc"},
			Result: &types.ToolResult{
				Success: true, Output: "draft body",
				SourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{document}},
			},
		}}}},
		SourceManifest: []types.StepSourceEvidence{{
			Step: 0, Call: 0, ToolCallID: "doc-1", ToolName: "octo_knowledge_documents",
			Complete: true, ResultDigest: ToolResultDigest(&types.ToolResult{
				Success: true, Output: "draft body",
				SourceProof: &types.ToolSourceProof{Complete: true, Sources: []types.ResumeSource{document}},
			}),
			Sources: []types.ResumeSource{document},
		}},
	}
	sources, err = documentSnapshot.ResumeSources()
	require.NoError(t, err)
	require.Equal(t, []types.ResumeSource{document}, sources)
}

func TestHistoryRedactsResourceAndManagedDocumentResults(t *testing.T) {
	messages := redactHistoryKBResults([]chat.Message{
		{Role: "tool", Name: agenttools.ToolReadFile, Content: "=== Knowledge Base Image: resource://AbCdEfGhIjKlMnOpQrStUv ==="},
		{Role: "tool", Name: agenttools.ToolReadFile, Content: `{"staged_path":"/workspace/input/x","source_sha256":"abc"}`},
		{Role: "tool", Name: agenttools.ToolReadFile, Content: "ordinary sandbox file text"},
		{Role: "tool", Name: "octo_knowledge_documents", Content: `{"knowledge_id":"doc","content":"draft body"}`},
	})
	require.Contains(t, messages[0].Content, "omitted")
	require.Contains(t, messages[1].Content, "omitted")
	require.Equal(t, "ordinary sandbox file text", messages[2].Content)
	require.Contains(t, messages[3].Content, "omitted")
}

func TestResumeSourcesRejectsOversizedProofsInsteadOfTruncating(t *testing.T) {
	oversizedManifest := RunSnapshot{
		Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
		SourceManifest: make([]types.StepSourceEvidence, maxResumeSourceEntries+1),
	}
	_, err := oversizedManifest.ResumeSources()
	require.ErrorContains(t, err, "manifest too large")

	sources := make([]types.ResumeSource, maxResumeSourceEntries+1)
	for i := range sources {
		sources[i] = types.ResumeSource{
			Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc",
			ChunkID: fmt.Sprintf("chunk-%d", i), ContentRevision: 1, Digest: fmt.Sprintf("%064x", i+1),
		}
	}
	oversizedCall := RunSnapshot{
		Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
		CompletedSteps: []types.AgentStep{{ToolCalls: []types.ToolCall{{
			ID: "search-1", Name: agenttools.ToolSearchKnowledge,
			Result: &types.ToolResult{Success: true, Output: "rows"},
		}}}},
		SourceManifest: []types.StepSourceEvidence{{
			Step: 0, Call: 0, ToolCallID: "search-1", ToolName: agenttools.ToolSearchKnowledge,
			Complete: true, ResultDigest: ToolResultDigest(&types.ToolResult{Success: true, Output: "rows"}),
			Sources: sources,
		}},
	}
	_, err = oversizedCall.ResumeSources()
	require.ErrorContains(t, err, "too many sources in record")
}

func TestResultSourceProofPropagatesNestedChildSources(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb", KnowledgeID: "doc",
		ChunkID: "chunk", ContentRevision: 4, Digest: strings.Repeat("d", 64),
	}
	child := collaboration.Result{
		Answer: "nested child answer",
		SourceProof: &types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		},
	}
	collaboration.SealResultSourceProof(&child, "succeeded", "nested-child")
	content, err := json.Marshal(struct {
		Result    collaboration.Result `json:"result"`
		SessionID string               `json:"session_id"`
	}{Result: child, SessionID: "nested-child"})
	require.NoError(t, err)
	engine := &AgentEngine{}
	engine.progress.collaborationDeliveries = []CollaborationDelivery{{
		Events: []collaboration.Event{{
			Sequence: 1, From: "nested", RunID: "nested-run", Kind: "succeeded", Content: string(content),
		}},
	}}
	proof := engine.resultSourceProof(nil)
	require.True(t, proof.Complete)
	require.Equal(t, []types.ResumeSource{source}, proof.Sources)

	engine.progress.collaborationDeliveries = []CollaborationDelivery{{
		Events: []collaboration.Event{{
			Sequence: 1, From: "legacy", RunID: "legacy-run", Kind: "succeeded",
			Content: `{"result":{"answer":"unproven nested answer"}}`,
		}},
	}}
	proof = engine.resultSourceProof(nil)
	require.False(t, proof.Complete)
	require.Empty(t, proof.Sources)
}

func TestResumeSourcesRequiresMessageAndFollowupProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 2, Digest: strings.Repeat("e", 64),
	}
	for _, kind := range []string{"message", "followup"} {
		event := collaboration.Event{
			Sequence: 1, From: "research", RunID: "child-run", Kind: kind,
			Content: "child progress from kb-a",
		}
		event.SourceProof = collaboration.SealEventSourceProof(&types.ResultSourceProof{
			Version: types.ResultSourceProofVersion, Complete: true,
			Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
		}, event)
		snapshot := RunSnapshot{
			Version: RunSnapshotVersion, SourceManifestVersion: RunSourceManifestVersion,
			CollaborationDeliveries: []CollaborationDelivery{{Events: []collaboration.Event{event}}},
		}
		sources, err := snapshot.ResumeSources()
		require.NoError(t, err)
		require.Equal(t, []types.ResumeSource{source}, sources)

		missing := snapshot
		missing.CollaborationDeliveries = []CollaborationDelivery{{
			Events: []collaboration.Event{{Sequence: 1, From: "research", Kind: kind, Content: event.Content}},
		}}
		_, err = missing.ResumeSources()
		require.ErrorContains(t, err, "no verifiable source proof")

		legacy := snapshot
		legacy.SourceManifestVersion = 0
		_, err = legacy.ResumeSources()
		require.ErrorContains(t, err, "legacy wait snapshot")
	}
}

func TestCurrentResultSourceProofIncludesRecordedCallsAndMessages(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 2, Digest: strings.Repeat("f", 64),
	}
	event := collaboration.Event{
		Sequence: 2, From: "child", RunID: "child-run", Kind: "message", Content: "finding",
	}
	event.SourceProof = collaboration.SealEventSourceProof(&types.ResultSourceProof{
		Version: types.ResultSourceProofVersion, Complete: true,
		Authority: types.SourceProofAuthorityRuntime, Sources: []types.ResumeSource{source},
	}, event)
	engine := &AgentEngine{}
	engine.progress.sourceRecords = map[resumeSourceKey]types.StepSourceEvidence{
		{step: 0, call: 0}: {Complete: true, Sources: []types.ResumeSource{}},
	}
	engine.progress.collaborationDeliveries = []CollaborationDelivery{{Events: []collaboration.Event{event}}}
	proof := engine.currentResultSourceProof()
	require.True(t, proof.Complete)
	require.Equal(t, []types.ResumeSource{source}, proof.Sources)

	engine.progress.sourceRecords[resumeSourceKey{step: 0, call: 1}] = types.StepSourceEvidence{Complete: false}
	proof = engine.currentResultSourceProof()
	require.False(t, proof.Complete)
	require.Empty(t, proof.Sources)
}

func TestHistorySourcesEnterFollowupTurnProof(t *testing.T) {
	source := types.ResumeSource{
		Kind: types.ResumeSourceKindChunk, KnowledgeBaseID: "kb-a", KnowledgeID: "doc-a",
		ChunkID: "chunk-a", ContentRevision: 5, Digest: strings.Repeat("9", 64),
	}
	engine := &AgentEngine{}
	engine.SetHistorySourceProof([]types.ResumeSource{source})
	engine.beginTurn("followup using only prior child history", nil, &types.AgentState{})
	proof := engine.currentResultSourceProof()
	require.True(t, proof.Complete, "validated prior-turn refs must be part of the new turn proof")
	require.Equal(t, []types.ResumeSource{source}, proof.Sources)

	// The staged history proof is consumed once; a different turn on the same
	// engine must not inherit it implicitly.
	engine.beginTurn("unrelated turn", nil, &types.AgentState{})
	require.Empty(t, engine.currentResultSourceProof().Sources)

	engine.SetHistorySourceProof([]types.ResumeSource{{KnowledgeBaseID: "kb-a"}})
	engine.beginTurn("invalid inherited history", nil, &types.AgentState{})
	require.False(t, engine.currentResultSourceProof().Complete,
		"malformed historical proof must not produce Complete=true")
}

func TestBuildProjectSourceProofCollectsBestEffortSourcesAcrossToolsAndChildren(t *testing.T) {
	docSource := types.ResumeSource{
		Kind:             types.ResumeSourceKindDocument,
		KnowledgeBaseID:  "kb-a",
		KnowledgeID:      "doc-draft",
		DocumentRevision: "rev-1",
		DocumentState:    "draft/disabled/draft",
		Digest:           strings.Repeat("a", 64),
	}
	resSource := types.ResumeSource{
		Kind:            types.ResumeSourceKindResource,
		KnowledgeBaseID: "kb-a",
		KnowledgeID:     "doc-1",
		ResourceRef:     "resource://kb-a/file-1",
		Digest:          strings.Repeat("b", 64),
	}
	childChunkSource := types.ResumeSource{
		Kind:            types.ResumeSourceKindChunk,
		KnowledgeBaseID: "kb-a",
		KnowledgeID:     "doc-2",
		ChunkID:         "chunk-2",
		ContentRevision: 3,
		Digest:          strings.Repeat("c", 64),
	}

	allTools := []string{
		agenttools.ToolSearchKnowledge,
		agenttools.ToolReadDocument,
		agenttools.ToolListDocuments,
		agenttools.ToolQueryKnowledgeGraph,
		agenttools.ToolWikiSearch,
		agenttools.ToolWikiReadPage,
		"octo_knowledge_documents",
		agenttools.ToolWikiReadIssue,
		agenttools.ToolSourceBrowse,
		agenttools.ToolGitHubReleaseLookup,
		agenttools.ToolReadFile,
	}
	for _, toolName := range allTools {
		t.Run("incomplete-tool-"+toolName, func(t *testing.T) {
			records := []types.StepSourceEvidence{
				{Step: 0, Call: 0, ToolName: toolName, Complete: false},
				{Step: 0, Call: 1, ToolName: "octo_knowledge_documents", Complete: true, Sources: []types.ResumeSource{docSource}},
				{Step: 0, Call: 2, ToolName: agenttools.ToolReadFile, Complete: true, Sources: []types.ResumeSource{resSource}},
			}
			// Strict resume proof stays incomplete for RunSnapshot wait-resume replay.
			strictProof := buildResultSourceProof(records, nil, nil)
			require.False(t, strictProof.Complete)
			require.Empty(t, strictProof.Sources)

			// Project proof stays complete and preserves all recorded sources so
			// downstream KB/document visibility checks still reject drafts/revoked KBs.
			projectProof := buildProjectSourceProof(records, nil, nil)
			require.True(t, projectProof.Complete)
			require.Equal(t, []types.ResumeSource{docSource, resSource}, projectProof.Sources)
		})
	}

	t.Run("multi-agent children with Complete=false preserve project proof and extract child sources", func(t *testing.T) {
		childPayloadWithSources, err := json.Marshal(map[string]any{
			"session_id": "child-sess-1",
			"result": map[string]any{
				"answer": "company summary",
				"source_proof": map[string]any{
					"version":   types.ResultSourceProofVersion,
					"complete":  false,
					"authority": types.SourceProofAuthorityRuntime,
					"sources":   []types.ResumeSource{childChunkSource},
				},
			},
		})
		require.NoError(t, err)
		childPayloadWikiOnly, err := json.Marshal(map[string]any{
			"session_id": "child-sess-2",
			"result": map[string]any{
				"answer": "wiki-only summary",
				"source_proof": map[string]any{
					"version":   types.ResultSourceProofVersion,
					"complete":  false,
					"authority": types.SourceProofAuthorityRuntime,
				},
			},
		})
		require.NoError(t, err)
		delivery := CollaborationDelivery{
			Events: []collaboration.Event{
				{Sequence: 1, From: "deck_company", RunID: "run-1", Kind: "succeeded", Content: string(childPayloadWithSources)},
				{Sequence: 2, From: "deck_social", RunID: "run-2", Kind: "succeeded", Content: string(childPayloadWikiOnly)},
				{Sequence: 3, From: "deck_media", RunID: "run-3", Kind: "message", Content: "unproven finding"},
			},
		}
		// Strict RunSnapshot proof still marks incomplete on unproven child events.
		strictProof := buildResultSourceProof(nil, []CollaborationDelivery{delivery}, nil)
		require.False(t, strictProof.Complete)

		// IM ProjectSourceProof stays complete and retains extracted child sources.
		projectProof := buildProjectSourceProof(nil, []CollaborationDelivery{delivery}, nil)
		require.True(t, projectProof.Complete)
		require.Equal(t, []types.ResumeSource{childChunkSource}, projectProof.Sources)
	})
}

func TestResumeSourceFromRefAcceptsMultimodalAndMergedChunks(t *testing.T) {
	ref := &types.SearchResult{
		ID:              "chunk-1",
		KnowledgeID:     "doc-1",
		KnowledgeBaseID: "kb-1",
		Content:         "chunk body with matched chart image",
		ContentRevision: 7,
		SubChunkID:      []string{"sub-1", "sub-2"},
		MatchedImages: []types.MatchedImage{{
			ChunkID:         "img-chunk-1",
			KnowledgeBaseID: "kb-1",
			URL:             "resource://img-1",
		}},
		EvidenceHandles: []string{"resource://ev-1"},
	}
	source, ok := ResumeSourceFromReference(ref)
	require.True(t, ok, "chunks carrying MatchedImages/SubChunkID/EvidenceHandles must produce valid chunk resume sources")
	require.Equal(t, types.ResumeSourceKindChunk, source.Kind)
	require.Equal(t, "kb-1", source.KnowledgeBaseID)
	require.Equal(t, "doc-1", source.KnowledgeID)
	require.Equal(t, "chunk-1", source.ChunkID)
	require.Equal(t, 7, source.ContentRevision)
	require.Len(t, source.Digest, 64)

	call := types.ToolCall{
		ID:   "search-1",
		Name: agenttools.ToolSearchKnowledge,
		Result: &types.ToolResult{
			Success:       true,
			Output:        ref.Content,
			ResultSources: []*types.SearchResult{ref},
		},
	}
	evidence := sourceEvidenceForCall(0, 0, call)
	require.NotNil(t, evidence)
	require.True(t, evidence.Complete)
	require.Equal(t, []types.ResumeSource{source}, evidence.Sources)
}
