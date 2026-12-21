package agent

import (
	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/skills"
	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appconfig "github.com/Tencent/WeKnora/internal/config"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/sandbox"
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

// WithWorkspaceLayout injects the session's resolved sandbox workspace layout.
func WithWorkspaceLayout(layout sandbox.WorkspaceLayout) EngineOption {
	return func(e *AgentEngine) { e.SetWorkspaceLayout(layout) }
}

// WithDesktopEnabled records whether the session sandbox exposes a graphical desktop.
func WithDesktopEnabled(enabled bool) EngineOption {
	return func(e *AgentEngine) { e.SetDesktopEnabled(enabled) }
}

// WithMemoryPrompt sets the long-term memory prompt envelope for the turn.
func WithMemoryPrompt(prompt string) EngineOption {
	return func(e *AgentEngine) { e.memoryPrompt = prompt }
}

// WithRunNote records how this turn was initiated.
func WithRunNote(note string) EngineOption {
	return func(e *AgentEngine) { e.runNote = note }
}

// WithSkillsManager attaches the progressive-disclosure skills manager.
func WithSkillsManager(mgr *skills.Manager) EngineOption {
	return func(e *AgentEngine) { e.skillsManager = mgr }
}

// WithAppConfig injects the application configuration for prompt template resolution.
func WithAppConfig(cfg *appconfig.Config) EngineOption {
	return func(e *AgentEngine) { e.appConfig = cfg }
}

// WithImageDescriber sets the VLM describer used for images returned by tools.
func WithImageDescriber(fn ImageDescriberFunc) EngineOption {
	return func(e *AgentEngine) { e.SetImageDescriber(fn) }
}

// WithCheckpointSink configures persistence for cross-turn compaction checkpoints.
func WithCheckpointSink(sink types.ContextCheckpointSink) EngineOption {
	return func(e *AgentEngine) { e.checkpointSink = sink }
}

// WithSteerSink enables mid-run user message injection at round boundaries.
func WithSteerSink(sink types.SteerSink) EngineOption {
	return func(e *AgentEngine) { e.steerSink = sink }
}

// WithBackgroundRun attaches background-work notices and reminders for the turn.
func WithBackgroundRun(run BackgroundRun) EngineOption {
	return func(e *AgentEngine) { e.backgroundRun = run }
}

// WithCollaborationBinding binds the turn to a multi-agent collaboration session.
func WithCollaborationBinding(binding *collaboration.Binding) EngineOption {
	return func(e *AgentEngine) { e.collaboration = binding }
}

// WithModelFallbacks configures ordered fallback models for team execution.
func WithModelFallbacks(fallbacks []TeamFallback) EngineOption {
	return func(e *AgentEngine) { e.modelFallbacks = fallbacks }
}

// WithModelBudget attaches a shared model-call budget for collaboration runs.
func WithModelBudget(budget *collaboration.ModelBudget, isEntry bool) EngineOption {
	return func(e *AgentEngine) {
		e.modelBudget = budget
		e.modelBudgetEntry = isEntry
	}
}

// WithRunMode sets whether the caller can render and answer interactive prompt cards.
func WithRunMode(mode types.RunMode) EngineOption {
	return func(e *AgentEngine) { e.mode = mode }
}
