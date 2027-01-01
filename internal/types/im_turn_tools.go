package types

import "context"

type imTurnToolsKey struct{}

// WithIMTurnTools attaches server-constructed, live-scope-bound read-only IM
// tools (such as octo_message_search) to the current turn context.
// It is deliberately excluded from ContextKeysClonedAcrossDetach so detached
// background tasks never inherit conversation-scoped tools.
func WithIMTurnTools(ctx context.Context, tools ...Tool) context.Context {
	if ctx == nil || len(tools) == 0 {
		return ctx
	}
	existing := IMTurnToolsFromContext(ctx)
	combined := make([]Tool, 0, len(existing)+len(tools))
	combined = append(combined, existing...)
	for _, tool := range tools {
		if tool != nil {
			combined = append(combined, tool)
		}
	}
	if len(combined) == 0 {
		return ctx
	}
	return context.WithValue(ctx, imTurnToolsKey{}, combined)
}

// IMTurnToolsFromContext returns any server-constructed IM turn tools attached to ctx.
func IMTurnToolsFromContext(ctx context.Context) []Tool {
	if ctx == nil {
		return nil
	}
	tools, _ := ctx.Value(imTurnToolsKey{}).([]Tool)
	if len(tools) == 0 {
		return nil
	}
	out := make([]Tool, len(tools))
	copy(out, tools)
	return out
}
