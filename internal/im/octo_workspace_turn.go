package im

import (
	"bytes"
	"context"
	"errors"
	"path"
	"strings"
	"sync"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

type (
	imProjectTurnActiveKey       struct{}
	imProjectTurnFinishedKey     struct{}
	imProjectDeferredDeliveryKey struct{}
	imProjectTurnRequestedKey    struct{}
	imProjectOutputStageKey      struct{}
	imProjectOutputCommittedKey  struct{}
)

type imProjectOutputStage struct {
	mu       sync.Mutex
	text     []octobusiness.ReportArtifact
	sandbox  []appservice.StagedIMArtifact
	snapshot *appservice.IMArtifactSnapshot
	stageErr error
}

func (s *imProjectOutputStage) addText(file octobusiness.ReportArtifact) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file.Content = string([]byte(file.Content))
	s.text = append(s.text, file)
}

func (s *imProjectOutputStage) snapshotOutputs() (
	[]octobusiness.ReportArtifact, []appservice.StagedIMArtifact,
	*appservice.IMArtifactSnapshot, error,
) {
	if s == nil {
		return nil, nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]octobusiness.ReportArtifact(nil), s.text...),
		append([]appservice.StagedIMArtifact(nil), s.sandbox...),
		s.snapshot, s.stageErr
}

type imArtifactStager interface {
	StageIM(context.Context, *appservice.IMArtifactSnapshot, string, func(string, bool) appservice.IMArtifactSelection) ([]appservice.StagedIMArtifact, error)
}

type imStagedArtifactPersister interface {
	PersistIMStaged(context.Context, *appservice.IMArtifactSnapshot, string, []appservice.StagedIMArtifact) (types.MessageArtifacts, error)
}

type imArtifactDiscarder interface {
	DiscardDeliveredText(context.Context, string, types.MessageArtifact) error
}

type imProjectTurnRuntime interface {
	Begin(context.Context, appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error)
}

// ErrIMProjectTurnAlreadyExecuted means the assistant turn already owns a
// committed project receipt. Re-entering the turn stops before the model
// runs and never creates a second revision or retries external delivery.
var ErrIMProjectTurnAlreadyExecuted = errors.New("IM project turn already committed")

// ConfigureIMProjectTurns installs the production project turn manager. The
// manager is shared with Web only through the existing workspace service; the
// IM side reaches it solely through this server-owned runtime.
func (s *Service) ConfigureIMProjectTurns(runtime imProjectTurnRuntime) {
	if s != nil {
		s.projectTurns = runtime
	}
}

// WithIMProjectTurnRequest marks an explicit server-owned project action, such
// as a confirmed project control or a future structured tool call. It is not
// parsed from user text and is never inferred from Shell or Skills.
func WithIMProjectTurnRequest(ctx context.Context) context.Context {
	if ctx == nil {
		return ctx
	}
	return context.WithValue(ctx, imProjectTurnRequestedKey{}, true)
}

func imProjectTurnWanted(ctx context.Context) bool {
	if requested, _ := ctx.Value(imProjectTurnRequestedKey{}).(bool); requested {
		return true
	}
	if saveOnly, _ := ctx.Value(imSaveOnlyKey{}).(bool); saveOnly {
		return true
	}
	if fileRequested, _ := ctx.Value(imFileRequestKey{}).(bool); fileRequested {
		return true
	}
	// Ordinary questions do not take the project path. There is no fixed
	// verb/noun classifier here; other callers must use an explicit
	// server-owned request state instead.
	return false
}

func imProjectFence(check context.Context) error {
	if check == nil {
		return types.ErrIMSandboxDenied
	}
	if err := check.Err(); err != nil {
		return err
	}
	if err := event.CheckCompletionEvidence(check); err != nil {
		return err
	}
	grant, ok := types.IMSandboxGrantFromContext(check)
	if !ok || !grant.AllowProject {
		return types.ErrIMSandboxDenied
	}
	if err := types.CheckOriginalInputs(check); err != nil {
		return err
	}
	return grant.Revalidate(check)
}

// startIMProjectTurn is the single launch point used by both streaming and
// blocking IM paths after the assistant message ID has been persisted and
// before AgentQA. A legacy mapping without a server project keeps its previous
// behavior; malformed or revoked bindings fail closed.
func (s *Service) startIMProjectTurn(
	ctx context.Context,
	assistantID string,
) (context.Context, appservice.IMProjectTurnSession, bool, error) {
	if s == nil || ctx == nil || assistantID == "" {
		return ctx, nil, false, nil
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowProject {
		return ctx, nil, false, nil
	}
	if !imProjectTurnWanted(ctx) {
		return ctx, nil, false, nil
	}
	if grant.TurnBarrier == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	if s.projectTurns == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	identity, ok := types.IMWorkspaceIdentityFromContext(ctx)
	if !ok || !identity.Project || identity.SessionID != grant.SessionID || identity.TenantID != grant.TenantID {
		return ctx, nil, false, ErrScopeDenied
	}
	turn, err := s.projectTurns.Begin(ctx, appservice.IMProjectTurnStart{
		TurnID: assistantID, LeaseID: uuid.NewString(), Fence: imProjectFence,
	})
	if errors.Is(err, appservice.ErrWorkspaceNoProject) {
		return ctx, nil, false, nil
	}
	if err != nil {
		return ctx, nil, false, err
	}
	if turn == nil {
		return ctx, nil, false, ErrScopeDenied
	}
	if turn.AlreadyExecuted() {
		return ctx, nil, true, nil
	}
	ctx = turn.Apply(ctx)
	ctx = context.WithValue(ctx, imProjectTurnActiveKey{}, true)
	ctx = context.WithValue(ctx, imProjectDeferredDeliveryKey{}, true)
	ctx = context.WithValue(ctx, imProjectOutputStageKey{}, &imProjectOutputStage{})
	return ctx, turn, false, nil
}

func withIMProjectOutputStage(base, project context.Context) context.Context {
	if base == nil {
		return project
	}
	if stage, ok := project.Value(imProjectOutputStageKey{}).(*imProjectOutputStage); ok {
		base = context.WithValue(base, imProjectOutputStageKey{}, stage)
	}
	return base
}

// finishIMProjectTurn first collects/persists outputs while the sandbox is
// still open, then seals project writes, reads a frozen snapshot, commits the
// project revision, and finally stops the container through SealProject. No
// external file send occurs before the project commit.
func (s *Service) finishIMProjectTurn(
	ctx context.Context,
	turn appservice.IMProjectTurnSession,
	msg *types.Message,
	answer string,
) (context.Context, string, error) {
	if turn == nil {
		return ctx, answer, nil
	}
	stage, _ := ctx.Value(imProjectOutputStageKey{}).(*imProjectOutputStage)
	s.stageIMProjectOutputs(ctx, msg, answer, stage)
	manifest, changed, finishErr := turn.Finish(ctx)
	stopUnconfirmed := false
	if finishErr != nil {
		if !changed || manifest == nil {
			s.abortIMProjectTurn(ctx, turn)
			return ctx, answer, finishErr
		}
		// A committed revision is never rolled back or retried because the
		// post-commit container stop was not confirmed. The outer turn lock
		// retains/quarantines that stop and reconciles it.
		stopUnconfirmed = true
	}
	ctx = context.WithValue(ctx, imProjectTurnFinishedKey{}, true)
	if stage != nil && msg != nil {
		artifacts, partial, err := s.commitIMProjectOutputs(ctx, msg, stage)
		if err != nil {
			if changed {
				// The project revision is already durable. Output registration
				// failure is reported without turning the saved project into
				// a failed/retryable commit.
				notice := "项目已保存，但成品登记未确认，未发送附件。"
				if stopUnconfirmed {
					notice += "沙箱停止未确认，系统会隔离核验，且不会重放项目提交。"
				}
				return ctx, answer + "\n\n" + notice, nil
			}
			return ctx, answer, err
		}
		if len(artifacts) > 0 {
			answer = savedOutputAnswer(ctx, msg, partial)
			// The staged pointer is finalized after the assistant message is
			// marked completed; keep the same saved-not-sent semantics.
			ctx = context.WithValue(ctx, imSaveOnlyKey{}, true)
			ctx = context.WithValue(ctx, imProjectOutputCommittedKey{}, true)
		} else if partial {
			notice := savedOutputAnswer(ctx, msg, true)
			if strings.TrimSpace(answer) == "" {
				answer = notice
			} else {
				answer += "\n\n" + notice
			}
		}
	}
	if stopUnconfirmed {
		answer += "\n\n项目已保存，但沙箱停止未确认；系统会隔离核验，且不会重放项目提交。"
	}
	return ctx, answer, nil
}

func imProjectArtifactSelector(
	ctx context.Context, t *imArtifactTurn, _ string,
) func(string, bool) appservice.IMArtifactSelection {
	alreadyDeliveredText := map[string]bool{}
	if stage, _ := ctx.Value(textOutputKey{}).(*textOutputStage); stage != nil {
		stage.mu.Lock()
		for _, name := range stage.attempted {
			alreadyDeliveredText[name] = true
		}
		stage.mu.Unlock()
	}
	if deliveredFiles, err := octobusiness.DeliveredTextFiles(ctx); err == nil {
		for _, f := range deliveredFiles {
			alreadyDeliveredText[f.Name] = true
		}
	}
	text := t.req.msg.Content
	if principal, ok := octobusiness.PrincipalFromContext(ctx); ok {
		text = principal.MessageText
	}
	return func(relative string, ambiguous bool) appservice.IMArtifactSelection {
		name := path.Base(relative)
		if alreadyDeliveredText[name] {
			return appservice.IMArtifactNotSelected
		}
		explicit := octobusiness.MentionsArtifactName(text, relative)
		if ambiguous && !strings.Contains(relative, "/") {
			explicit = octobusiness.MentionsArtifactName(text, "./"+relative)
		}
		if imTemporaryArtifact(relative) {
			if strings.Contains(relative, "/") {
				if !explicit {
					return appservice.IMArtifactNotSelected
				}
			} else if !octobusiness.MentionsArtifactName(text, "./"+relative) {
				return appservice.IMArtifactNotSelected
			}
		}
		if ambiguous && !explicit {
			return appservice.IMArtifactNotSelected
		}
		if explicit || (!ambiguous && octobusiness.MentionsArtifactName(text, name)) {
			return appservice.IMArtifactCurrentTurn
		}
		if ambiguous || imTemporaryArtifact(relative) {
			return appservice.IMArtifactNotSelected
		}
		if octobusiness.HasNamedArtifact(text) && !octobusiness.IsOpenEndedMultiFileRequest(text) {
			return appservice.IMArtifactNotSelected
		}
		return appservice.IMArtifactCurrentTurn
	}
}

// stageIMProjectOutputs reads selected sandbox outputs into memory before the
// project seal. It creates no provider object, MessageArtifactRecord or resend
// pointer; those remain unavailable if the project commit fails.
func (s *Service) stageIMProjectOutputs(
	ctx context.Context, msg *types.Message, answer string, stage *imProjectOutputStage,
) {
	if stage == nil || msg == nil {
		return
	}
	t, _ := ctx.Value(imArtifactTurnKey{}).(*imArtifactTurn)
	if t == nil || t.snapshot == nil {
		return
	}
	if t.startErr != nil || t.authorize(ctx) != nil {
		stage.mu.Lock()
		stage.stageErr = errors.Join(stage.stageErr, ErrScopeDenied)
		stage.mu.Unlock()
		return
	}
	stager, ok := s.artifactCollector.(imArtifactStager)
	if !ok {
		return
	}
	staged, err := stager.StageIM(ctx, t.snapshot, msg.ID, imProjectArtifactSelector(ctx, t, answer))
	stage.mu.Lock()
	stage.sandbox = staged
	stage.snapshot = t.snapshot
	stage.stageErr = errors.Join(stage.stageErr, err)
	stage.mu.Unlock()
}

// commitIMProjectOutputs runs only after the project revision has committed.
// It persists staged bytes, records visible MessageArtifactRecord rows and a
// staged resend pointer. The existing post-message finalization converts that
// pointer to a saved batch that can be retrieved with “重发文件”; no external
// send happens in this first slice.
func (s *Service) commitIMProjectOutputs(
	ctx context.Context, msg *types.Message, stage *imProjectOutputStage,
) (types.MessageArtifacts, bool, error) {
	texts, sandbox, snapshot, stageErr := stage.snapshotOutputs()
	if len(texts) == 0 && len(sandbox) == 0 {
		return nil, stageErr != nil, nil
	}
	binding, _ := ctx.Value(outputBindingKey{}).(*octoExecutionBinding)
	if binding == nil {
		return nil, stageErr != nil, ErrScopeDenied
	}
	validate := func(check context.Context) error {
		if check.Err() != nil || event.CheckCompletionEvidence(check) != nil {
			return ErrScopeDenied
		}
		_, err := binding.recheck(check)
		return err
	}
	var persisted types.MessageArtifacts
	discard := func(artifacts types.MessageArtifacts) {
		cleaner, ok := s.artifactCollector.(imArtifactDiscarder)
		if !ok || len(artifacts) == 0 {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		for _, artifact := range artifacts {
			_ = cleaner.DiscardDeliveredText(cleanup, msg.ID, artifact)
		}
	}
	var textArtifacts types.MessageArtifacts
	if len(texts) > 0 {
		collector, ok := s.artifactCollector.(imDeliveredTextCollector)
		if !ok {
			return nil, true, errors.New("text artifact collector unavailable")
		}
		for _, file := range texts {
			data := []byte(file.Content)
			artifact, err := collector.PersistDeliveredText(
				ctx, binding.sessionID, msg.ID, binding.tenantID, file.Name, data, validate,
			)
			if err != nil {
				discard(persisted)
				return nil, true, err
			}
			persisted = append(persisted, artifact)
			saved, err := s.readIMArtifact(ctx, artifact)
			if err != nil || !bytes.Equal(saved, data) || artifact.FileName != file.Name {
				discard(persisted)
				return nil, true, errors.New("text artifact verification failed")
			}
			textArtifacts = append(textArtifacts, artifact)
		}
	}
	var sandboxArtifacts types.MessageArtifacts
	if len(sandbox) > 0 {
		persister, ok := s.artifactCollector.(imStagedArtifactPersister)
		if !ok || snapshot == nil {
			discard(persisted)
			return nil, true, errors.New("staged artifact persistence unavailable")
		}
		artifacts, err := persister.PersistIMStaged(ctx, snapshot, msg.ID, sandbox)
		if err != nil {
			discard(persisted)
			return nil, true, err
		}
		sandboxArtifacts = artifacts
		persisted = append(persisted, sandboxArtifacts...)
	}
	all := append(append(types.MessageArtifacts(nil), textArtifacts...), sandboxArtifacts...)
	if len(all) == 0 {
		return nil, stageErr != nil, nil
	}
	if err := binding.commitOutputBatch(ctx, msg, all, true, true, 0); err != nil {
		discard(persisted)
		return nil, true, err
	}
	// Mutate turn-local collections only after visible rows and the resend
	// pointer commit together. A later failure must leave the post-finalize
	// output index empty rather than writing a pointer with no artifact rows.
	if len(textArtifacts) > 0 {
		if textStage, _ := ctx.Value(textOutputKey{}).(*textOutputStage); textStage != nil {
			textStage.mu.Lock()
			textStage.files = append(textStage.files, textArtifacts...)
			textStage.mu.Unlock()
		}
	}
	if len(sandboxArtifacts) > 0 {
		if t, _ := ctx.Value(imArtifactTurnKey{}).(*imArtifactTurn); t != nil {
			t.outputs = append(t.outputs, sandboxArtifacts...)
		}
	}
	return all, stageErr != nil, nil
}

func (s *Service) abortIMProjectTurn(ctx context.Context, turn appservice.IMProjectTurnSession) {
	if turn == nil {
		return
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_ = turn.Abort(cleanup)
}
