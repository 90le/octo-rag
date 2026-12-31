package im

import (
	"context"
	"sync"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

// Text-only plans can be claimed before sandbox preparation. One standalone
// attachment cannot fan out (a report team needs two complete documents).
// Quoted and mixed input may affect the plan, so hold those stages until
// admission. Never promote an ordinary card to a team stop capability.
func octoPreparationRoute(req *qaRequest) (early, singleFile, hasFiles bool) {
	if req.octoBinding == nil || req.scope == nil || req.msg == nil || req.msg.Platform != platformOcto {
		return false, false, false
	}
	msg := req.msg
	standalone := msg.MessageType == MessageTypeFile || msg.MessageType == MessageTypeImage
	quoted := quotedAttachmentMessage(msg) != nil
	if standalone || quoted {
		return false, standalone && !quoted && req.teamFollowup == nil, true
	}
	if provider, ok := req.adapter.(InlineImageProvider); ok {
		items, err := provider.InlineImages(msg)
		if err != nil || len(items) > 0 {
			return false, false, true
		}
	}
	return true, false, false
}

type turnProgress struct {
	card       ProcessingProgress
	started    bool
	cancel     context.CancelFunc
	unregister func()
	pending    []string
	showTools  bool
	service    *Service
	session    *types.Session
}

func (d *turnProgress) start(ctx *context.Context, req *qaRequest, team *octoTeamTurn) {
	if d.started {
		return
	}
	d.started = true
	notifier, ok := req.adapter.(ProcessingProgressNotifier)
	if !ok || (team != nil && !team.policy.ProgressCard) {
		return
	}
	d.showTools = req.octoBinding != nil
	if req.scope != nil && req.scope.TeamPolicy != nil {
		if !req.scope.TeamPolicy.ProgressCard {
			return
		}
		d.showTools = d.showTools && req.scope.TeamPolicy.ShowTools
	}
	cardCtx := *ctx
	if team != nil {
		// Stop cancels the parent immediately. Keep the card alive through its terminal edit.
		cardCtx, d.cancel = context.WithCancel(context.WithoutCancel(cardCtx))
		d.showTools = d.showTools && team.policy.ShowTools
	}
	msg := cloneOctoIncoming(req.msg)
	d.card = notifier.StartProcessingProgress(cardCtx, &msg)
	if d.card != nil {
		if d.service != nil && d.session != nil {
			d.unregister = d.service.registerSessionProgress(d.session, d.card)
		}
		hideTools := !d.showTools
		*ctx = withIMTurnState(*ctx, func(s *imTurnState) {
			s.processingProgress = d.card
			if hideTools {
				s.progressToolsHidden = true
			}
		})
		for _, stage := range d.pending {
			d.report(stage)
		}
	}
	d.pending = nil
}

func (d *turnProgress) report(stage string) {
	if !d.started {
		d.pending = append(d.pending, stage)
		return
	}
	if d.showTools && d.card != nil {
		d.card.Report(stage)
	}
}

func (d *turnProgress) finish(result ProcessingResult) {
	if d.unregister != nil {
		d.unregister()
		d.unregister = nil
	}
	if d.cancel != nil {
		defer d.cancel()
	}
	if d.card != nil {
		d.card.Finish(result)
	}
}

// IDs are correlation keys only, never rendered. A timer alone is not evidence
// that a background job is still running.
func watchToolProgress(bus *event.EventBus, p ProcessingProgress, showTools bool) {
	var mu sync.Mutex
	finished := false
	var answerID string
	answering := false
	bus.On(event.EventAgentComplete, func(_ context.Context, _ event.Event) error {
		mu.Lock()
		finished = true
		mu.Unlock()
		return nil
	})
	if showTools {
		type call struct {
			name, stage string
			seq         int
			done        bool
		}
		calls := map[string]call{}
		bus.On(event.EventAgentToolCall, func(_ context.Context, e event.Event) error {
			data, ok := e.Data.(event.AgentToolCallData)
			if !ok || data.ToolCallID == "" {
				return nil
			}
			stage := safeProgressToolStage(data.ToolName)
			if stage == "" {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if _, seen := calls[data.ToolCallID]; finished || seen {
				return nil
			}
			calls[data.ToolCallID] = call{name: data.ToolName, stage: stage, seq: len(calls) + 1}
			answering = false
			p.Report(stage)
			return nil
		})
		bus.On(event.EventAgentToolResult, func(_ context.Context, e event.Event) error {
			data, ok := e.Data.(event.AgentToolResultData)
			if !ok || data.ToolCallID == "" {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			c, seen := calls[data.ToolCallID]
			if finished || c.done || (seen && c.name != data.ToolName) {
				return nil
			}
			if !seen {
				// A late start must never revive an already settled invocation.
				calls[data.ToolCallID] = call{done: true}
				return nil
			}
			c.done = true
			calls[data.ToolCallID] = c
			if data.Success {
				p.Report(c.stage + ":done")
			} else {
				p.Report(c.stage + ":failed")
			}
			var active call
			for _, other := range calls {
				if !other.done && other.seq > active.seq {
					active = other
				}
			}
			if active.seq > 0 {
				p.Report(active.stage)
			}
			return nil
		})
	}
	bus.On(event.EventAgentFinalAnswer, func(_ context.Context, e event.Event) error {
		data, ok := e.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return nil
		}
		// A provider may stream a preamble before deciding to call tools.
		// Only retract the matching stream, never a subsequent response.
		if data.Replace && answering && e.ID == answerID {
			answering = false
			p.Report("answer:retract")
		}
		if data.Content != "" && (!answering || answerID != e.ID) {
			answering, answerID = true, e.ID
			p.Report("answer")
		}
		return nil
	})
}
