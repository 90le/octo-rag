package service

import (
	"context"

	"github.com/Tencent/WeKnora/internal/types"
)

// AgentToolExtensions is fixed during container construction. The zero value
// keeps only the core tools. Providers return tools, never the live registry,
// so registration order and deferred visibility stay under the engine's control.
type AgentToolExtensions struct {
	// These tools require a knowledge scope and pass through the same
	// confirmation and tracking steps as the built-in document readers.
	knowledge map[string]func(types.SearchTargets) types.Tool
	groups    map[string]func() []types.Tool
	decorate  func(types.Tool) types.Tool
	forTurn   func(context.Context) (visible, deferred []types.Tool)
}

type agentToolRegistrar interface {
	RegisterTool(types.Tool)
	RegisterDeferredTool(types.Tool)
}

// registerGroup runs only for a name remaining in the filtered allowlist
// that the built-in switch did not handle.
func (e AgentToolExtensions) registerGroup(registry agentToolRegistrar, name string) bool {
	build := e.groups[name]
	if build == nil {
		return false
	}
	for _, tool := range build() {
		registry.RegisterTool(tool)
	}
	return true
}

// decorateBuiltin runs after the access and confirmation policy is applied.
func (e AgentToolExtensions) decorateBuiltin(tool types.Tool) types.Tool {
	if e.decorate == nil {
		return tool
	}
	return e.decorate(tool)
}

func (e AgentToolExtensions) registerTurnTools(ctx context.Context, registry agentToolRegistrar) {
	if e.forTurn == nil {
		return
	}
	visible, deferred := e.forTurn(ctx)
	for _, tool := range visible {
		registry.RegisterTool(tool)
	}
	for _, tool := range deferred {
		registry.RegisterDeferredTool(tool)
	}
}
