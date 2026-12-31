package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIMSandboxAgentDigestIgnoresPromptAndInferenceOnly(t *testing.T) {
	citationTrue := true
	citationFalse := false
	thinkingOn := true
	deptA, deptB := "dept-a", "dept-b"
	base := CustomAgentConfig{
		AgentMode:           AgentModeSmartReasoning,
		ModelID:             "model-a",
		DeepTaskModelID:     "deep-a",
		RerankModelID:       "rerank-a",
		Temperature:         0.5,
		MaxCompletionTokens: 4096,
		ReasoningEffort:     "medium",
		Thinking:            &thinkingOn,
		CitationEnabled:     &citationTrue,
		MaxIterations:       20,
		LLMCallTimeout:      60,
		SystemPrompt:        "prompt v1",
		SystemPromptID:      "tpl-1",
		ContextTemplate:     "ctx v1",
		ContextTemplateID:   "ctx-tpl-1",
		AgentType:           "hybrid-rag-wiki",
		DepartmentTag:       &deptA,
		SandboxConfigID:     "cfg-1",
		SkillsSelectionMode: "selected",
		SelectedSkills:      []string{"deck-ppt"},
		AllowedTools:        []string{"search_knowledge"},
		KBSelectionMode:     "selected",
		KnowledgeBases:      []string{"kb-1"},
	}
	baseDigest, err := IMSandboxAgentDigest(base)
	require.NoError(t, err)

	// Changing prompt, inference or presentation settings takes effect next turn
	// and must not invalidate an active sandbox digest.
	tuned := base
	tuned.ModelID = "model-b"
	tuned.DeepTaskModelID = "deep-b"
	tuned.RerankModelID = "rerank-b"
	tuned.Temperature = 0.2
	tuned.MaxCompletionTokens = 16384
	tuned.ReasoningEffort = "high"
	tuned.Thinking = nil
	tuned.CitationEnabled = &citationFalse
	tuned.MaxIterations = -1
	tuned.LLMCallTimeout = 180
	tuned.SystemPrompt = "prompt v2"
	tuned.SystemPromptID = "tpl-2"
	tuned.ContextTemplate = "ctx v2"
	tuned.ContextTemplateID = "ctx-tpl-2"
	tuned.AgentType = "custom"
	tuned.DepartmentTag = &deptB
	tunedDigest, err := IMSandboxAgentDigest(tuned)
	require.NoError(t, err)
	require.Equal(t, baseDigest, tunedDigest)

	// Security-relevant capability, sandbox, skill, and scope fields MUST change the digest.
	for name, mutate := range map[string]func(*CustomAgentConfig){
		"sandbox_config_id":     func(c *CustomAgentConfig) { c.SandboxConfigID = "cfg-2" },
		"skills_selection_mode": func(c *CustomAgentConfig) { c.SkillsSelectionMode = "all" },
		"selected_skills":       func(c *CustomAgentConfig) { c.SelectedSkills = []string{"other"} },
		"allowed_tools":         func(c *CustomAgentConfig) { c.AllowedTools = []string{"shell_exec"} },
		"kb_selection_mode":     func(c *CustomAgentConfig) { c.KBSelectionMode = "all" },
		"knowledge_bases":       func(c *CustomAgentConfig) { c.KnowledgeBases = []string{"kb-2"} },
		"access_level":          func(c *CustomAgentConfig) { c.AccessLevel = AssistantAccessReadOnly },
		"agent_mode":            func(c *CustomAgentConfig) { c.AgentMode = AgentModeQuickAnswer },
	} {
		changed := base
		mutate(&changed)
		got, err := IMSandboxAgentDigest(changed)
		require.NoError(t, err, name)
		require.NotEqual(t, baseDigest, got, "field %s must affect IMSandboxAgentDigest", name)
	}
}
