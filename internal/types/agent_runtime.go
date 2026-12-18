package types

// TurnRuntimeContext holds per-turn, non-persisted execution state and
// server-resolved authorization snapshots. Keeping these fields grouped
// separates immutable agent configuration from request-scoped grants.
type TurnRuntimeContext struct {
	SearchTargets                 SearchTargets
	WritableKBIDs                 []string
	TenantSkills                  []*TenantSkillEntity
	PinnedMCPServiceIDs           []string
	PinnedSkillNames              []string
	QuestionOrigin                *QuestionOrigin
	PageContext                   *PageContext
	SharedAgentReadOnly           bool
	OperationsAgentID             string
	AssistantAccess               AssistantAccessLevel
	Collaboration                 *CollaborationConfig
	AssistantName                 string
	ProductDocs                   bool
	ChatModelSupportsVision       bool
	VLMModelID                    string
	SandboxConfigID               string
	LocalBrowserEnabled           bool
	AttachmentParseWaitTimeoutSec int
	AttachmentSandboxCopies       map[string]string
	ModelMaxOutputTokens          int
	ContextTokenScale             float64
}

// RuntimeContext extracts the per-turn runtime state currently attached to AgentConfig.
func (c *AgentConfig) RuntimeContext() TurnRuntimeContext {
	if c == nil {
		return TurnRuntimeContext{}
	}
	return TurnRuntimeContext{
		SearchTargets:                 c.SearchTargets,
		WritableKBIDs:                 c.WritableKBIDs,
		TenantSkills:                  c.TenantSkills,
		PinnedMCPServiceIDs:           c.PinnedMCPServiceIDs,
		PinnedSkillNames:              c.PinnedSkillNames,
		QuestionOrigin:                c.QuestionOrigin,
		PageContext:                   c.PageContext,
		SharedAgentReadOnly:           c.SharedAgentReadOnly,
		OperationsAgentID:             c.OperationsAgentID,
		AssistantAccess:               c.AssistantAccess,
		Collaboration:                 c.Collaboration,
		AssistantName:                 c.AssistantName,
		ProductDocs:                   c.ProductDocs,
		ChatModelSupportsVision:       c.ChatModelSupportsVision,
		VLMModelID:                    c.VLMModelID,
		SandboxConfigID:               c.SandboxConfigID,
		LocalBrowserEnabled:           c.LocalBrowserEnabled,
		AttachmentParseWaitTimeoutSec: c.AttachmentParseWaitTimeoutSec,
		AttachmentSandboxCopies:       c.AttachmentSandboxCopies,
		ModelMaxOutputTokens:          c.ModelMaxOutputTokens,
		ContextTokenScale:             c.ContextTokenScale,
	}
}

// ApplyRuntimeContext populates the runtime-only fields of AgentConfig from a
// TurnRuntimeContext snapshot.
func (c *AgentConfig) ApplyRuntimeContext(rt TurnRuntimeContext) {
	if c == nil {
		return
	}
	c.SearchTargets = rt.SearchTargets
	c.WritableKBIDs = rt.WritableKBIDs
	c.TenantSkills = rt.TenantSkills
	c.PinnedMCPServiceIDs = rt.PinnedMCPServiceIDs
	c.PinnedSkillNames = rt.PinnedSkillNames
	c.QuestionOrigin = rt.QuestionOrigin
	c.PageContext = rt.PageContext
	c.SharedAgentReadOnly = rt.SharedAgentReadOnly
	c.OperationsAgentID = rt.OperationsAgentID
	c.AssistantAccess = rt.AssistantAccess
	c.Collaboration = rt.Collaboration
	c.AssistantName = rt.AssistantName
	c.ProductDocs = rt.ProductDocs
	c.ChatModelSupportsVision = rt.ChatModelSupportsVision
	c.VLMModelID = rt.VLMModelID
	c.SandboxConfigID = rt.SandboxConfigID
	c.LocalBrowserEnabled = rt.LocalBrowserEnabled
	c.AttachmentParseWaitTimeoutSec = rt.AttachmentParseWaitTimeoutSec
	c.AttachmentSandboxCopies = rt.AttachmentSandboxCopies
	c.ModelMaxOutputTokens = rt.ModelMaxOutputTokens
	c.ContextTokenScale = rt.ContextTokenScale
}

// RAGConfigView exposes the subset of CustomAgentConfig relevant to quick-answer RAG pipelines.
type RAGConfigView struct {
	ContextTemplate          string
	ContextTemplateID        string
	HistoryTurns             int
	MultiTurnEnabled         bool
	EnableQueryExpansion     bool
	EnableRewrite            bool
	RewritePromptSystem      string
	RewritePromptUser        string
	QueryUnderstandModelID   string
	FallbackStrategy         string
	FallbackResponse         string
	FallbackPrompt           string
	FAQPriorityEnabled       bool
	FAQDirectAnswerThreshold float64
	FAQScoreBoost            float64
	EmbeddingTopK            int
	KeywordThreshold         float64
	VectorThreshold          float64
	RerankTopK               int
	RerankThreshold          float64
	DataAnalysisEnabled      bool
}

// ReActConfigView exposes the subset of CustomAgentConfig relevant to smart-reasoning ReAct agents.
type ReActConfigView struct {
	AgentType              string
	MaxIterations          int
	LLMCallTimeout         int
	AllowedTools           []string
	MCPSelectionMode       string
	MCPServices            []string
	MCPAuthWaitTimeout     int
	AccessLevel            AssistantAccessLevel
	SkillsSelectionMode    string
	SelectedSkills         []string
	RetainRetrievalHistory bool
}

// SandboxConfigView exposes the sandbox-related configuration of a custom agent.
type SandboxConfigView struct {
	SandboxConfigID string
	ManagedSandbox  *ManagedSandboxSelection
}

// RAGConfigView returns a read-only projection of quick-answer RAG fields.
func (c CustomAgentConfig) RAGConfigView() RAGConfigView {
	return RAGConfigView{
		ContextTemplate:          c.ContextTemplate,
		ContextTemplateID:        c.ContextTemplateID,
		HistoryTurns:             c.HistoryTurns,
		MultiTurnEnabled:         c.MultiTurnEnabled,
		EnableQueryExpansion:     c.EnableQueryExpansion,
		EnableRewrite:            c.EnableRewrite,
		RewritePromptSystem:      c.RewritePromptSystem,
		RewritePromptUser:        c.RewritePromptUser,
		QueryUnderstandModelID:   c.QueryUnderstandModelID,
		FallbackStrategy:         c.FallbackStrategy,
		FallbackResponse:         c.FallbackResponse,
		FallbackPrompt:           c.FallbackPrompt,
		FAQPriorityEnabled:       c.FAQPriorityEnabled,
		FAQDirectAnswerThreshold: c.FAQDirectAnswerThreshold,
		FAQScoreBoost:            c.FAQScoreBoost,
		EmbeddingTopK:            c.EmbeddingTopK,
		KeywordThreshold:         c.KeywordThreshold,
		VectorThreshold:          c.VectorThreshold,
		RerankTopK:               c.RerankTopK,
		RerankThreshold:          c.RerankThreshold,
		DataAnalysisEnabled:      c.DataAnalysisEnabled,
	}
}

// ReActConfigView returns a read-only projection of smart-reasoning ReAct fields.
func (c CustomAgentConfig) ReActConfigView() ReActConfigView {
	return ReActConfigView{
		AgentType:              c.AgentType,
		MaxIterations:          c.MaxIterations,
		LLMCallTimeout:         c.LLMCallTimeout,
		AllowedTools:           c.AllowedTools,
		MCPSelectionMode:       c.MCPSelectionMode,
		MCPServices:            c.MCPServices,
		MCPAuthWaitTimeout:     c.MCPAuthWaitTimeout,
		AccessLevel:            c.AccessLevel,
		SkillsSelectionMode:    c.SkillsSelectionMode,
		SelectedSkills:         c.SelectedSkills,
		RetainRetrievalHistory: c.RetainRetrievalHistory,
	}
}

// SandboxConfigView returns a read-only projection of sandbox fields.
func (c CustomAgentConfig) SandboxConfigView() SandboxConfigView {
	return SandboxConfigView{
		SandboxConfigID: c.SandboxConfigID,
		ManagedSandbox:  c.ManagedSandbox,
	}
}
