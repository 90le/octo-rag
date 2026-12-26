package service

import (
	"context"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
)

type dataURIImageDescriber interface {
	DescribeDataURIImages(context.Context, []string) []string
}

func agentImageDescriber(engine any) func(context.Context, []string) []string {
	describer, ok := engine.(dataURIImageDescriber)
	if !ok || describer == nil {
		return nil
	}
	return func(ctx context.Context, urls []string) []string {
		imageCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		return describer.DescribeDataURIImages(imageCtx, urls)
	}
}

// composeAgentImageQuery keeps images on the query when the chat model can
// see them. Otherwise it uses an existing description, or asks the VLM
// describer, so a text-only agent still receives the upload.
func composeAgentImageQuery(
	ctx context.Context,
	query, description string,
	vision bool,
	urls []string,
	describe func(context.Context, []string) []string,
) (string, []string) {
	if vision && len(urls) > 0 {
		return query, urls
	}
	text := strings.TrimSpace(description)
	if text == "" && len(urls) > 0 && describe != nil {
		var kept []string
		for _, part := range describe(ctx, urls) {
			if part = strings.TrimSpace(part); part != "" {
				kept = append(kept, part)
			}
		}
		text = strings.Join(kept, "\n")
	}
	if text != "" {
		return query + "\n\n[用户上传图片内容]\n" + text, nil
	}
	return query, nil
}

// buildAgentModelInput fixes the evidence policy from the original user turn.
// Neither generated image descriptions nor attachments can broaden it.
func buildAgentModelInput(
	ctx context.Context, req *types.QARequest, supportsVision bool,
	describe func(context.Context, []string) []string,
) (context.Context, string, []string) {
	// Preserve any classification by Octo ingress after mention normalization.
	ctx = answerevidence.WithContract(ctx, req.Query)
	agentQuery, agentImageURLs := composeAgentImageQuery(
		ctx, req.Query, req.ImageDescription, supportsVision, req.ImageURLs, describe,
	)
	if len(req.ImageURLs) > 0 && len(agentImageURLs) == 0 && agentQuery == req.Query {
		logger.Warnf(ctx, "Agent model cannot view %d image(s) and no description was produced", len(req.ImageURLs))
	}
	if req.QuotedContext != "" {
		agentQuery += "\n\n" + req.QuotedContext
	}
	if len(req.Attachments) > 0 {
		agentQuery += req.Attachments.BuildAgentPrompt()
	}
	return ctx, agentQuery, agentImageURLs
}

// agentChatModel reuses exactly the model row that constructed this client.
// Alternate service implementations retain the original two-call fallback.
func (s *sessionService) agentChatModel(ctx context.Context, id string) (chat.Chat, *types.Model, error) {
	if source, ok := s.modelService.(interface {
		chatModelWithInfo(context.Context, string) (chat.Chat, *types.Model, error)
	}); ok {
		model, info, err := source.chatModelWithInfo(ctx, id)
		// GetChatModel accepts a backend still being provisioned. Preserve
		// GetModelByID's active-only gate for capability metadata.
		if info != nil && info.Status != types.ModelStatusActive {
			info = nil
		}
		return model, info, err
	}
	model, err := s.modelService.GetChatModel(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	info, infoErr := s.modelService.GetModelByID(ctx, id)
	if infoErr != nil {
		info = nil
	}
	return model, info, nil
}

type agentImageAnalysis struct {
	request  *types.QARequest
	describe func() string
}

// WithAgentImageAnalysis lets the HTTP handler delay question-specific image
// analysis until AgentQA knows the actual chat model (including overrides).
// A nested or delegated request must never inherit the caller's images.
func WithAgentImageAnalysis(ctx context.Context, req *types.QARequest, describe func() string) context.Context {
	return withServiceTurnState(ctx, func(s *serviceTurnState) {
		s.agentImageAnalysis = agentImageAnalysis{request: req, describe: describe}
	})
}

func analyzeAgentImages(ctx context.Context, req *types.QARequest, vision bool) {
	if vision || ctx.Err() != nil {
		return
	}
	s := serviceTurnStateFromContext(ctx)
	if s == nil {
		return
	}
	pending := s.agentImageAnalysis
	if pending.request == req && pending.describe != nil {
		req.ImageDescription = pending.describe()
	}
}
