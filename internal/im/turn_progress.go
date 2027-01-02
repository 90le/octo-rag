package im

import (
	"context"
	"sync"
	"time"
	"unicode/utf8"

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
	startedAt := time.Now()
	observer, _ := p.(ProgressDetailObserver)
	step := 0
	var thoughtBurstStart time.Time
	var thoughtElapsed time.Duration
	thoughtBurstIter := 0
	thoughtChars := 0
	var ttft time.Duration
	outputChars := 0

	closeThoughtBurst := func(now time.Time) bool {
		if thoughtBurstStart.IsZero() {
			return false
		}
		if delta := now.Sub(thoughtBurstStart); delta > 0 {
			thoughtElapsed += delta
		}
		thoughtBurstStart = time.Time{}
		thoughtBurstIter = 0
		return true
	}

	advanceStep := func(iter int) {
		if observer == nil || iter <= step {
			return
		}
		step = iter
		observer.ReportStep(step)
	}

	bus.On(event.EventAgentComplete, func(_ context.Context, _ event.Event) error {
		mu.Lock()
		if !finished {
			finished = true
			if observer != nil && closeThoughtBurst(time.Now()) && thoughtChars > 0 {
				observer.ReportThoughtStats(thoughtChars, thoughtElapsed)
			}
		}
		mu.Unlock()
		return nil
	})
	if observer != nil {
		bus.On(event.EventAgentThought, func(_ context.Context, e event.Event) error {
			data, ok := e.Data.(event.AgentThoughtData)
			if !ok {
				return nil
			}
			// Count runes only; raw chain-of-thought text is never stored or forwarded.
			n := utf8.RuneCountInString(data.Content)
			now := time.Now()
			mu.Lock()
			defer mu.Unlock()
			if finished {
				return nil
			}
			advanceStep(data.Iteration)
			if data.Iteration > 0 && thoughtBurstIter > 0 && data.Iteration != thoughtBurstIter {
				closeThoughtBurst(now)
			}
			if n > 0 {
				if thoughtBurstStart.IsZero() {
					thoughtBurstStart = now
					thoughtBurstIter = data.Iteration
				}
				thoughtChars += n
				dur := thoughtElapsed + now.Sub(thoughtBurstStart)
				if data.Done {
					closeThoughtBurst(now)
					dur = thoughtElapsed
				}
				observer.ReportThoughtStats(thoughtChars, dur)
			} else if data.Done && closeThoughtBurst(now) && thoughtChars > 0 {
				observer.ReportThoughtStats(thoughtChars, thoughtElapsed)
			}
			return nil
		})
		// Pause thinking timer as soon as a tool call starts, even when showTools
		// is false, so tool execution wait is never billed as model thinking time.
		bus.On(event.EventAgentToolCall, func(_ context.Context, _ event.Event) error {
			now := time.Now()
			mu.Lock()
			defer mu.Unlock()
			if finished {
				return nil
			}
			if closeThoughtBurst(now) && thoughtChars > 0 {
				observer.ReportThoughtStats(thoughtChars, thoughtElapsed)
			}
			return nil
		})
	}
	if showTools {
		type call struct {
			name, stage string
			seq         int
			startedAt   time.Time
			done        bool
		}
		calls := map[string]call{}
		bus.On(event.EventAgentToolCall, func(_ context.Context, e event.Event) error {
			data, ok := e.Data.(event.AgentToolCallData)
			if !ok || data.ToolCallID == "" {
				return nil
			}
			stage := safeProgressToolStage(data.ToolName)
			safeTool := stage != "" || (observer != nil && isSafeProgressToolName(data.ToolName))
			if !safeTool {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			if _, seen := calls[data.ToolCallID]; finished || seen {
				return nil
			}
			advanceStep(data.Iteration)
			calls[data.ToolCallID] = call{
				name:      data.ToolName,
				stage:     stage,
				seq:       len(calls) + 1,
				startedAt: time.Now(),
			}
			answering = false
			if observer != nil {
				observer.ReportToolStart(data.ToolCallID, data.ToolName)
			}
			if stage != "" {
				p.Report(stage)
			}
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
			if observer != nil {
				dur := time.Duration(data.Duration) * time.Millisecond
				if dur <= 0 && !c.startedAt.IsZero() {
					dur = time.Since(c.startedAt)
				}
				observer.ReportToolFinish(data.ToolCallID, data.ToolName, data.Success, dur)
			}
			if c.stage != "" {
				if data.Success {
					p.Report(c.stage + ":done")
				} else {
					p.Report(c.stage + ":failed")
				}
				var active call
				for _, other := range calls {
					if !other.done && other.stage != "" && other.seq > active.seq {
						active = other
					}
				}
				if active.seq > 0 {
					p.Report(active.stage)
				}
			}
			return nil
		})
	}
	bus.On(event.EventAgentFinalAnswer, func(_ context.Context, e event.Event) error {
		data, ok := e.Data.(event.AgentFinalAnswerData)
		if !ok {
			return nil
		}
		// Count runes only; answer text is never stored or forwarded to progress cards.
		n := utf8.RuneCountInString(data.Content)
		mu.Lock()
		defer mu.Unlock()
		if finished {
			return nil
		}
		// A provider may stream a preamble before deciding to call tools.
		// Only retract the matching stream, never a subsequent response.
		if data.Replace && answering && e.ID == answerID {
			answering = false
			outputChars = 0
			p.Report("answer:retract")
			if observer != nil {
				observer.ReportOutputRetract()
			}
		}
		if n > 0 {
			now := time.Now()
			if observer != nil && closeThoughtBurst(now) && thoughtChars > 0 {
				observer.ReportThoughtStats(thoughtChars, thoughtElapsed)
			}
			if ttft == 0 {
				ttft = max(time.Millisecond, now.Sub(startedAt))
			}
			if !answering || answerID != e.ID {
				if answerID != "" && answerID != e.ID {
					outputChars = 0
				}
				answering, answerID = true, e.ID
				p.Report("answer")
			}
			outputChars += n
			if observer != nil {
				observer.ReportOutputStats(outputChars, ttft)
			}
		}
		return nil
	})
}
