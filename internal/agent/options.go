package agent

import (
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appconfig "github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

// EngineOption configures optional per-turn dependencies on an AgentEngine
// at construction time instead of mutating it via sequential Set* calls.
type EngineOption func(*AgentEngine)

// NewAgentEngineWithOptions constructs an AgentEngine and applies all provided
// functional options before returning.
func NewAgentEngineWithOptions(
	config *types.AgentConfig,
	chatModel chat.Chat,
	toolRegistry *agenttools.ToolRegistry,
	eventBus *event.EventBus,
	knowledgeBasesInfo []*KnowledgeBaseInfo,
	selectedDocs []*SelectedDocumentInfo,
	sessionID string,
	systemPromptTemplate string,
	opts ...EngineOption,
) *AgentEngine {
	engine := NewAgentEngine(
		config,
		chatModel,
		toolRegistry,
		eventBus,
		knowledgeBasesInfo,
		selectedDocs,
		sessionID,
		systemPromptTemplate,
	)
	if engine == nil {
		return nil
	}
	for _, opt := range opts {
		if opt != nil {
			opt(engine)
		}
	}
	return engine
}

// WithQuestionOrigin attaches the knowledge origin of a picked suggested question.
func WithQuestionOrigin(origin *QuestionOriginInfo) EngineOption {
	return func(e *AgentEngine) { e.SetQuestionOrigin(origin) }
}

// WithPageContext attaches the currently open page context for the turn.
func WithPageContext(page *PageContextInfo) EngineOption {
	return func(e *AgentEngine) { e.SetPageContext(page) }
}

// WithAssistantName sets the workspace display name for the built-in assistant.
func WithAssistantName(name string) EngineOption {
	return func(e *AgentEngine) { e.SetAssistantName(name) }
}

// WithPinnedMentions sets per-turn @mentioned MCP services and skills.
func WithPinnedMentions(mcpServices []*PinnedMCPServiceInfo, pinnedSkills []*PinnedSkillInfo) EngineOption {
	return func(e *AgentEngine) { e.SetPinnedMentions(mcpServices, pinnedSkills) }
}

// WithAppConfig injects the application configuration for prompt template resolution.
func WithAppConfig(cfg *appconfig.Config) EngineOption {
	return func(e *AgentEngine) { e.appConfig = cfg }
}

// WithImageDescriber sets the VLM describer used for images returned by tools.
func WithImageDescriber(fn ImageDescriberFunc) EngineOption {
	return func(e *AgentEngine) { e.SetImageDescriber(fn) }
}
