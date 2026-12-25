package im

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

type textOutputKey struct{}

type turnAssistantBindingKey struct{}

type turnAssistantBinder interface {
	BindTurnAssistant(ctx context.Context, msg *IncomingMessage, sessionID, assistantID string) error
}

func withTurnAssistantBinding(ctx context.Context, binding *octoExecutionBinding) context.Context {
	if ctx == nil || binding == nil {
		return ctx
	}
	return context.WithValue(ctx, turnAssistantBindingKey{}, binding)
}

// persistTurnAssistant binds a created assistant row to the durable channel
// receipt before the run can write a completed answer. Recovery can then
// locate and withhold an unconfirmed completed answer after a crash.
func persistTurnAssistant(ctx context.Context, msg *types.Message) error {
	if msg == nil || msg.Role != "assistant" || msg.ID == "" || msg.SessionID == "" {
		return nil
	}
	binding, _ := ctx.Value(turnAssistantBindingKey{}).(*octoExecutionBinding)
	if binding == nil {
		if team, _ := ctx.Value(octoTeamTurnKey{}).(*octoTeamTurn); team != nil {
			binding = team.binding
		}
	}
	if binding == nil || binding.adapter == nil {
		return nil
	}
	binder, ok := binding.adapter.(turnAssistantBinder)
	if !ok {
		return nil
	}
	if err := binder.BindTurnAssistant(ctx, &binding.msg, msg.SessionID, msg.ID); err != nil {
		return fmt.Errorf("bind IM assistant recovery: %w", err)
	}
	return nil
}

// Each execution owns a private append cursor, never reconstructed from a
// persisted pointer. A second execution cannot extend an interrupted turn.
type textOutputStage struct {
	mu                            sync.Mutex
	message                       types.Message
	files                         types.MessageArtifacts
	attempted                     []string
	pendingVersions               []int64
	unverified                    []string
	closed, uncertain, saveFailed bool
}

func bindTextOutput(ctx context.Context, msg *types.Message) {
	if team, _ := ctx.Value(octoTeamTurnKey{}).(*octoTeamTurn); team != nil && msg != nil && msg.Role == "assistant" {
		team.mu.Lock()
		team.assistantID = msg.ID
		team.mu.Unlock()
	}
	stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage)
	if stage == nil || msg == nil || msg.Role != "assistant" || msg.IsFallback || len(msg.Artifacts) != 0 {
		return
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	if !stage.closed && stage.message.ID == "" {
		stage.message = types.Message{ID: msg.ID, SessionID: msg.SessionID, Role: msg.Role}
	}
}

func textOutputSnapshot(ctx context.Context) (types.MessageArtifacts, bool) {
	stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage)
	if stage == nil {
		return nil, false
	}
	stage.mu.Lock()
	defer stage.mu.Unlock()
	return slices.Clone(stage.files), stage.uncertain
}

// The file tool holds its own mutex until the sink returns. Validate the
// original operation directly; DeliveredTextFiles would re-enter that mutex.
func (s *Service) stageTextDelivery(send octobusiness.ReportSink) octobusiness.ReportSink {
	return func(ctx context.Context, file *octobusiness.ReportArtifact) error {
		stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage)
		saveOnly, _ := ctx.Value(imSaveOnlyKey{}).(bool)
		deferDelivery, _ := ctx.Value(imProjectDeferredDeliveryKey{}).(bool)
		plan, planErr := currentTeamPlan(ctx)
		if planErr != nil {
			return planErr
		}
		if stage == nil {
			if saveOnly || plan != nil {
				return ErrScopeDenied
			}
			return send(ctx, file)
		}
		stage.mu.Lock()
		defer stage.mu.Unlock()
		b, _ := ctx.Value(outputBindingKey{}).(*octoExecutionBinding)
		collector, ok := s.artifactCollector.(imDeliveredTextCollector)
		if stage.closed || !ok || file == nil || b == nil || stage.message.ID == "" ||
			stage.message.SessionID != b.sessionID || ctx.Err() != nil {
			return ErrScopeDenied
		}
		if saveOnly {
			p, ok := octobusiness.PrincipalFromContext(ctx)
			if !ok || p.TenantID != b.tenantID || p.UserID != b.msg.UserID || p.MessageID != b.msg.MessageID ||
				!octobusiness.WantsFileSaveOnly(p.MessageText) {
				return ErrScopeDenied
			}
		}
		validate := func(check context.Context) error {
			if check.Err() != nil || event.CheckCompletionEvidence(check) != nil ||
				octobusiness.ValidateFileDeliveryAuthority(check) != nil {
				return ErrScopeDenied
			}
			_, err := b.recheck(check)
			return err
		}
		if err := validate(ctx); err != nil {
			return err
		}
		// A failed text request must not select a different sandbox file
		// with the same name during finalization.
		stage.attempted = append(stage.attempted, file.Name)
		if projectStage, ok := ctx.Value(imProjectOutputStageKey{}).(*imProjectOutputStage); ok {
			// Project visibility is gated by the sealed project commit. Keep
			// only the raw bytes until turn.Finish succeeds. Even a save-only
			// tool call stays explicitly deferred: the model must not receive
			// a committed "saved" receipt before the project revision exists.
			projectStage.addText(*file)
			return teamFileDeferred{}
		}
		fail := func(reason string) error {
			if saveOnly {
				// The save-only receipt lists failures separately from saved files.
				stage.unverified = append(stage.unverified, safeIMOutputName(file.Name))
			} else {
				stage.saveFailed = true
			}
			reportOutput(ctx, OutputProgress{SaveFailed: true})
			return errors.New(reason)
		}
		data := []byte(file.Content)
		artifact, err := collector.PersistDeliveredText(ctx, b.sessionID, stage.message.ID, b.tenantID, file.Name, data, validate)
		if err != nil {
			return fail("原件未保存，本次未发送文本附件")
		}
		saved, err := s.readIMArtifact(ctx, artifact)
		if err != nil || !bytes.Equal(saved, data) || artifact.FileName != file.Name || validate(ctx) != nil {
			return fail("原件校验未完成，本次未发送文本附件")
		}
		batch := append(slices.Clone(stage.files), artifact)
		if b.commitOutputBatch(ctx, &stage.message, batch, true, true, len(stage.files)) != nil {
			return fail("原件登记未确认，本次未发送文本附件")
		}
		stage.files = batch
		reportOutput(ctx, savedProgress(1, saveOnly, false))
		if saveOnly || deferDelivery {
			return nil
		}
		if plan != nil {
			stage.pendingVersions = append(stage.pendingVersions, plan.revision)
			return teamFileDeferred{}
		}
		if err := validate(ctx); err != nil {
			if event.CheckCompletionEvidence(ctx) != nil || ctx.Err() != nil {
				return ErrScopeDenied
			}
			stage.uncertain = true
			reportOutput(ctx, OutputProgress{Uncertain: 1})
			return err
		}
		if event.CheckCompletionEvidence(ctx) != nil || ctx.Err() != nil {
			return ErrScopeDenied
		}
		err = send(ctx, file)
		if err != nil || validate(ctx) != nil {
			stage.uncertain = true
			reportOutput(ctx, OutputProgress{Uncertain: 1})
			if err == nil {
				return ErrScopeDenied
			}
		} else {
			reportOutput(ctx, OutputProgress{Sent: 1})
		}
		return err
	}
}
