package service

import (
	"context"
	"sync"

	agenttoken "github.com/Tencent/WeKnora/internal/agent/token"
	"github.com/Tencent/WeKnora/internal/models/chat"
	modelruntime "github.com/Tencent/WeKnora/internal/models/runtime"
	"github.com/Tencent/WeKnora/internal/types"
)

var wikiEstimator = sync.OnceValue(func() *agenttoken.Estimator {
	estimator, _ := agenttoken.NewEstimator()
	return estimator
})

type wikiTokenBudget struct {
	input, output int
	fallback      bool
}

// Use an alias so the embedded field does not shadow the Chat method.
type wikiChatClient = chat.Chat

type wikiBudgetChat struct {
	wikiChatClient
	budget wikiTokenBudget
}

func (s *wikiIngestService) wikiChatModel(ctx context.Context, id string) (chat.Chat, error) {
	source, ok := s.modelService.(interface {
		chatModelWithInfo(context.Context, string) (chat.Chat, *types.Model, error)
	})
	if !ok {
		return s.modelService.GetChatModel(ctx, id)
	}
	client, m, err := source.chatModelWithInfo(ctx, id)
	if err != nil {
		return nil, err
	}
	return &wikiBudgetChat{client, wikiModelBudget(m)}, nil
}

func wikiBudgetFor(model chat.Chat) wikiTokenBudget {
	if wrapped, ok := model.(*wikiBudgetChat); ok {
		return wrapped.budget
	}
	return wikiModelBudget(nil)
}

func wikiModelBudget(m *types.Model) wikiTokenBudget {
	window, maxOutput := 0, 0
	if m != nil {
		p := m.Parameters
		window, maxOutput = p.ContextWindow, p.MaxOutputTokens
		if m.Source == types.ModelSourceRemote && (window <= 0 || maxOutput <= 0) {
			resolved, err := modelruntime.Resolve(modelruntime.Ref{Provider: p.Provider, Model: m.Name, BaseURL: p.BaseURL, ModelType: types.ModelTypeKnowledgeQA, Extra: p.ExtraConfig, Override: p.Spec})
			if err == nil {
				caps := resolved.Capabilities()
				if window <= 0 {
					window = caps.ContextWindow
				}
				if maxOutput <= 0 {
					maxOutput = caps.MaxOutputTokens
				}
			}
		}
	}
	fallback := window <= 0
	if fallback {
		window = 32768
	}
	// Reserve a quarter for output (bounded by provider and Wiki caps) and
	// another 10% for tokenizer differences and provider framing.
	output := min(wikiLLMMaxTokens, max(1, window/4))
	if maxOutput > 0 {
		output = min(output, maxOutput)
	}
	return wikiTokenBudget{input: max(0, window-output-max(1, window/10)), output: output, fallback: fallback}
}
