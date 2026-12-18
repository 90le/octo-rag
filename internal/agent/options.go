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

// AgentEngineOption configures optional per-turn dependencies on an AgentEngine
// at construction time instead of mutating it via sequential Set* calls.
type AgentEngineOption func(*AgentEngine)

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
	opts ...AgentEngineOption,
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

func WithQuestionOrigin(origin *QuestionOriginInfo) AgentEngineOption {
	return func(e *AgentEngine) { e.SetQuestionOrigin(origin) }
}

func WithPageContext(page *PageContextInfo) AgentEngineOption {
	return func(e *AgentEngine) { e.SetPageContext(page) }
}

func WithAssistantName(name string) AgentEngineOption {
	return func(e *AgentEngine) { e.SetAssistantName(name) }
}

func WithPinnedMentions(mcpServices []*PinnedMCPServiceInfo, pinnedSkills []*PinnedSkillInfo) AgentEngineOption {
	return func(e *AgentEngine) { e.SetPinnedMentions(mcpServices, pinnedSkills) }
}

func WithWorkspaceLayout(layout sandbox.WorkspaceLayout) AgentEngineOption {
	return func(e *AgentEngine) { e.SetWorkspaceLayout(layout) }
}

func WithDesktopEnabled(enabled bool) AgentEngineOption {
	return func(e *AgentEngine) { e.SetDesktopEnabled(enabled) }
}

func WithMemoryPrompt(prompt string) AgentEngineOption {
	return func(e *AgentEngine) { e.memoryPrompt = prompt }
}

func WithRunNote(note string) AgentEngineOption {
	return func(e *AgentEngine) { e.runNote = note }
}

func WithSkillsManager(mgr *skills.Manager) AgentEngineOption {
	return func(e *AgentEngine) { e.skillsManager = mgr }
}

func WithAppConfig(cfg *appconfig.Config) AgentEngineOption {
	return func(e *AgentEngine) { e.appConfig = cfg }
}

func WithImageDescriber(fn ImageDescriberFunc) AgentEngineOption {
	return func(e *AgentEngine) { e.imageDescriber = fn }
}

func WithCheckpointSink(sink types.ContextCheckpointSink) AgentEngineOption {
	return func(e *AgentEngine) { e.checkpointSink = sink }
}

func WithSteerSink(sink types.SteerSink) AgentEngineOption {
	return func(e *AgentEngine) { e.steerSink = sink }
}

func WithBackgroundRun(run BackgroundRun) AgentEngineOption {
	return func(e *AgentEngine) { e.backgroundRun = run }
}

func WithCollaborationBinding(binding *collaboration.Binding) AgentEngineOption {
	return func(e *AgentEngine) { e.collaboration = binding }
}

func WithModelFallbacks(fallbacks []TeamFallback) AgentEngineOption {
	return func(e *AgentEngine) { e.modelFallbacks = fallbacks }
}

func WithModelBudget(budget *collaboration.ModelBudget, isEntry bool) AgentEngineOption {
	return func(e *AgentEngine) {
		e.modelBudget = budget
		e.modelBudgetEntry = isEntry
	}
}

func WithRunMode(mode types.RunMode) AgentEngineOption {
	return func(e *AgentEngine) { e.mode = mode }
}
