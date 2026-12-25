package im

import (
	"bytes"
	"context"
	"errors"
	"mime"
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
	projectOutputRevisionKey     struct{}
	projectOutputPointerKey      struct{}
	projectOutputHeadOnlyKey     struct{}
	projectOutputReceiptStateKey struct{}
	imProjectOutputUncertainKey  struct{}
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
	VerifyRevision(context.Context, string) error
	VerifyOutputRevision(context.Context, string, string, bool, bool) error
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

func withIMProjectProofCheck(ctx context.Context) context.Context {
	if proof := imSourceProofFromContext(ctx); proof != nil {
		return appservice.WithIMProjectSourceCheck(ctx, proof.check)
	}
	return ctx
}

// imProjectResumeSourcesFromMessage reads only the server-generated
// ResultSourceProof attached to the completed agent message. Model text and
// client-supplied fields never enter this path. An incomplete or malformed
// proof blocks the project commit instead of silently dropping provenance.
func imProjectResumeSourcesFromMessage(msg *types.Message) ([]types.ResumeSource, error) {
	if msg == nil || msg.ExecutionContext.ResultSourceProof == nil {
		return nil, nil
	}
	proof := msg.ExecutionContext.ResultSourceProof
	if proof.Version != types.ResultSourceProofVersion || !proof.Complete ||
		proof.Authority != types.SourceProofAuthorityRuntime || len(proof.Sources) > 4096 {
		return nil, ErrScopeDenied
	}
	return append([]types.ResumeSource(nil), proof.Sources...), nil
}

func (s *Service) validateIMProjectResumeSources(
	ctx context.Context, sources []types.ResumeSource,
) error {
	if len(sources) == 0 {
		return nil
	}
	if s == nil || s.sessionService == nil || ctx == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	turn, _ := ctx.Value(imArtifactTurnKey{}).(*imArtifactTurn)
	if turn == nil || turn.req == nil || turn.req.scope == nil {
		return ErrScopeDenied
	}
	scope := turn.req.scope
	kbIDs := append([]string(nil), scope.KnowledgeBaseIDs...)
	for _, group := range [][]string{scope.ManageKnowledgeBaseIDs, scope.ReadIssueKnowledgeBaseIDs} {
		for _, id := range group {
			if id != "" && !containsString(kbIDs, id) {
				kbIDs = append(kbIDs, id)
			}
		}
	}
	req := &types.QARequest{
		Session: turn.req.session, CustomAgent: turn.req.agent,
		KnowledgeBaseIDs: kbIDs,
	}
	// The project layer requires published reference documents only. A
	// management-only draft can still be used by the ordinary tools, but it
	// cannot enter long-lived project provenance.
	if validator, ok := s.sessionService.(interface {
		ValidateIMProjectResumeSources(context.Context, *types.QARequest, []types.ResumeSource) error
	}); ok {
		if err := validator.ValidateIMProjectResumeSources(ctx, req, sources); err != nil {
			return ErrScopeDenied
		}
		return nil
	}
	// Never claim that a generic validator proved project eligibility when it
	// cannot distinguish drafts from published reference documents.
	for _, source := range sources {
		if source.Kind == types.ResumeSourceKindDocument {
			return ErrScopeDenied
		}
	}
	validator, ok := s.sessionService.(interface {
		ValidateResumeSources(context.Context, *types.QARequest, []types.ResumeSource) error
	})
	if !ok {
		return ErrScopeDenied
	}
	if err := validator.ValidateResumeSources(ctx, req, sources); err != nil {
		return ErrScopeDenied
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// verifyProjectOutputRevision rechecks the exact committed project revision
// before a saved project output (member or derived) is disclosed again. A
// legacy pointer without ProjectRevision is resolved only through the durable
// assistant-message-to-project-turn receipt; ambiguous or unprovable project
// outputs fail closed while non-project legacy outputs remain unchanged.
func (s *Service) verifyProjectOutputRevision(
	ctx context.Context, revisionID, messageID string, projectBound, headOnly bool,
) error {
	if s == nil || ctx == nil || ctx.Err() != nil {
		return ErrScopeDenied
	}
	if s.projectTurns == nil {
		if revisionID == "" && !projectBound {
			return nil
		}
		return ErrScopeDenied
	}
	if err := s.projectTurns.VerifyOutputRevision(
		ctx, revisionID, messageID, projectBound, headOnly,
	); err != nil {
		return ErrScopeDenied
	}
	return nil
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
	ctx = withIMProjectProofCheck(turn.Apply(ctx))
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

// finishIMProjectTurn first stages raw outputs while the sandbox is still
// open, then seals project writes, reads a frozen snapshot, commits the
// project revision, and finally stops the container through SealProject.
// Visible artifact rows, delivery bindings and external sends happen only
// after the project commit succeeds.
func (s *Service) finishIMProjectTurn(
	ctx context.Context,
	turn appservice.IMProjectTurnSession,
	msg *types.Message,
	answer string,
) (context.Context, string, error) {
	if turn == nil {
		return ctx, answer, nil
	}
	proof := imSourceProofFromContext(ctx)
	if proof != nil {
		if err := proof.check(ctx); err != nil {
			s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
			return ctx, answer, ErrScopeDenied
		}
	}
	originals, err := types.RegisteredOriginalInputs(ctx)
	if err != nil {
		s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
		return ctx, answer, ErrScopeDenied
	}
	resumeSources, err := imProjectResumeSourcesFromMessage(msg)
	if err != nil || s.validateIMProjectResumeSources(ctx, resumeSources) != nil {
		s.abortIMProjectTurn(context.WithoutCancel(ctx), turn)
		return ctx, answer, ErrScopeDenied
	}
	if proof != nil || len(originals) > 0 || len(resumeSources) > 0 {
		refs, quality := proof.snapshot()
		ctx = appservice.WithIMProjectSourceEvidence(ctx, appservice.IMProjectSourceEvidence{
			Originals: originals, References: refs, QualityJSON: quality, ResumeSources: resumeSources,
			ValidateResumeSources: func(checkCtx context.Context, sources []types.ResumeSource) error {
				return s.validateIMProjectResumeSources(checkCtx, sources)
			},
		})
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
	revisionID := ""
	if changed && manifest != nil {
		revisionID = manifest.RevisionID
	}
	if revisionID == "" {
		revisionID = turn.HeadRevision()
	}
	if revisionID != "" {
		ctx = context.WithValue(ctx, projectOutputRevisionKey{}, revisionID)
	}
	ctx = context.WithValue(ctx, projectOutputPointerKey{}, true)
	if !changed {
		ctx = context.WithValue(ctx, projectOutputHeadOnlyKey{}, true)
	}
	autoDelivery := imProjectAutoDeliveryAllowed(ctx, stopUnconfirmed)
	receiptState := "saved"
	if autoDelivery {
		receiptState = "unknown"
	}
	ctx = context.WithValue(ctx, projectOutputReceiptStateKey{}, receiptState)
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
			if autoDelivery {
				ctx, answer = s.deliverIMProjectOutputs(ctx, turn, msg, manifest, artifacts, partial, answer)
			} else {
				answer = savedOutputAnswer(ctx, msg, partial)
			}
			ctx = context.WithValue(ctx, imProjectOutputCommittedKey{}, true)
		} else if partial {
			notice := savedOutputAnswer(ctx, msg, true)
			answer = appendIMProjectAnswer(answer, notice)
		}
	}
	if stopUnconfirmed {
		answer = appendIMProjectAnswer(answer, "项目已保存，但沙箱停止未确认；系统会隔离核验，且不会重放项目提交。")
	}
	return ctx, answer, nil
}

func appendIMProjectAnswer(answer, notice string) string {
	if strings.TrimSpace(notice) == "" {
		return answer
	}
	if strings.TrimSpace(answer) == "" {
		return notice
	}
	return answer + "\n\n" + notice
}

func imProjectAutoDeliveryAllowed(ctx context.Context, stopUnconfirmed bool) bool {
	if ctx == nil || ctx.Err() != nil || stopUnconfirmed || event.CheckCompletionEvidence(ctx) != nil {
		return false
	}
	if saveOnly, _ := ctx.Value(imSaveOnlyKey{}).(bool); saveOnly {
		return false
	}
	binding, _ := ctx.Value(outputBindingKey{}).(*octoExecutionBinding)
	if binding == nil || binding.adapter == nil {
		return false
	}
	if _, ok := binding.adapter.(generatedFileSender); !ok {
		return false
	}
	principal, ok := octobusiness.PrincipalFromContext(ctx)
	return ok && principal.AllowFileDelivery
}

func imProjectRevisionMember(
	manifest *appservice.WorkspaceManifest, messageID string, artifact types.MessageArtifact,
) bool {
	if manifest == nil || manifest.RevisionID == "" || manifest.TurnID != messageID {
		return false
	}
	for _, file := range manifest.Files {
		if file.Resource == artifact.URL && file.SHA256 == artifact.ContentHash && file.Size == artifact.FileSize {
			return true
		}
	}
	return false
}

func markIMProjectOutputUncertain(ctx context.Context) context.Context {
	if ctx == nil {
		return context.WithValue(context.Background(), imProjectOutputUncertainKey{}, true)
	}
	if turn, _ := ctx.Value(imArtifactTurnKey{}).(*imArtifactTurn); turn != nil {
		turn.uncertain = true
	}
	return context.WithValue(ctx, imProjectOutputUncertainKey{}, true)
}

// markIMProjectOutputRange persists known delivery states for positions that
// were not externally sent. It stops at the first durable receipt failure so
// every remaining position stays unresolved instead of being guessed.
func (s *Service) markIMProjectOutputRange(
	ctx context.Context,
	binding *octoExecutionBinding,
	msg *types.Message,
	artifacts types.MessageArtifacts,
	from int,
	state string,
	names []string,
) (context.Context, []string, bool) {
	if binding == nil || msg == nil {
		return markIMProjectOutputUncertain(ctx), names, true
	}
	for i := from; i < len(artifacts); i++ {
		if err := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, state); err != nil {
			return markIMProjectOutputUncertain(ctx), names, true
		}
		names = append(names, artifacts[i].FileName)
	}
	return ctx, names, false
}

func (s *Service) blockIMProjectOutputDelivery(
	ctx context.Context,
	binding *octoExecutionBinding,
	msg *types.Message,
	artifacts types.MessageArtifacts,
	partial bool,
	answer string,
	notice string,
) (context.Context, string) {
	ctx, _, _ = s.markIMProjectOutputRange(ctx, binding, msg, artifacts, 0, "saved", nil)
	answer = appendIMProjectAnswer(answer, savedOutputAnswer(ctx, msg, partial))
	answer = appendIMProjectAnswer(answer, notice)
	return ctx, answer
}

// deliverIMProjectOutputs is the only automatic project-output sender. Exact
// revision members are bound and revalidated; derived or independent exports
// keep their existing file-delivery authorization path without a false
// revision association. Any binding or revision/source verification failure
// blocks every automatic send. Each channel result is persisted before the
// next send and an unknown result stops the batch for reconciliation only.
func (s *Service) deliverIMProjectOutputs(
	ctx context.Context,
	turn appservice.IMProjectTurnSession,
	msg *types.Message,
	manifest *appservice.WorkspaceManifest,
	artifacts types.MessageArtifacts,
	partial bool,
	answer string,
) (context.Context, string) {
	binding, _ := ctx.Value(outputBindingKey{}).(*octoExecutionBinding)
	if binding == nil || msg == nil || turn == nil {
		return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
			"项目已保存，但交付关联未确认，未发送附件。")
	}
	sender, ok := binding.adapter.(generatedFileSender)
	if !ok {
		return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
			"当前渠道不支持附件投递，未发送附件。")
	}
	revisionID, _ := ctx.Value(projectOutputRevisionKey{}).(string)
	if revisionID == "" && manifest != nil {
		revisionID = manifest.RevisionID
	}
	if revisionID != "" {
		for index, artifact := range artifacts {
			if !imProjectRevisionMember(manifest, msg.ID, artifact) {
				continue
			}
			if err := turn.BindDelivery(ctx, revisionID, msg.ID, index, artifact.ContentHash); err != nil {
				return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
					"项目已保存，但成品与当前修订的交付关联未确认，未发送附件。")
			}
		}
		if err := turn.VerifyDelivery(ctx, revisionID); err != nil {
			return s.blockIMProjectOutputDelivery(ctx, binding, msg, artifacts, partial, answer,
				"项目来源、租约或交付授权复核未通过，未发送附件。")
		}
	}
	check := func(checkCtx context.Context) error {
		if checkCtx == nil || checkCtx.Err() != nil || event.CheckCompletionEvidence(checkCtx) != nil {
			return ErrScopeDenied
		}
		if _, err := binding.recheck(checkCtx); err != nil {
			return err
		}
		if revisionID != "" {
			if err := turn.VerifyDelivery(checkCtx, revisionID); err != nil {
				return err
			}
		}
		return nil
	}
	report := outputReceipts(ctx, len(artifacts))
	var sent, failed, unknown []string
	for i, artifact := range artifacts {
		callCtx, err := octobusiness.WithCurrentFileDeliveryAuthority(
			octobusiness.WithFileDeliveryExtraCheck(ctx, check), true,
		)
		if err != nil || octobusiness.ValidateFileDeliveryAuthority(callCtx) != nil {
			from := i
			ctx, failed, _ = s.markIMProjectOutputRange(ctx, binding, msg, artifacts, from, "failed", failed)
			for j := from; j < len(artifacts); j++ {
				report(j, "failed")
			}
			break
		}
		data, readErr := s.readIMArtifact(callCtx, artifact)
		if readErr != nil || check(callCtx) != nil || octobusiness.ValidateFileDeliveryAuthority(callCtx) != nil {
			report(i, "failed")
			if receiptErr := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, "failed"); receiptErr != nil {
				ctx = markIMProjectOutputUncertain(ctx)
				break
			}
			failed = append(failed, artifact.FileName)
			continue
		}
		contentType := mime.TypeByExtension(strings.ToLower(path.Ext(artifact.FileName)))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		var sendErr error
		if reporting, ok := sender.(interface {
			SendGeneratedFileWithResult(context.Context, *IncomingMessage, string, []byte, string) (string, error)
		}); ok {
			_, sendErr = reporting.SendGeneratedFileWithResult(callCtx, &binding.msg, artifact.FileName, data, contentType)
		} else {
			sendErr = sender.SendGeneratedFile(callCtx, &binding.msg, artifact.FileName, data, contentType)
		}
		state := outputDeliveryState(sendErr)
		report(i, state)
		switch state {
		case "sent":
			recordTeamFile(ctx)
			sent = append(sent, artifact.FileName)
		case "failed":
			failed = append(failed, artifact.FileName)
		default:
			unknown = append(unknown, artifact.FileName)
		}
		if err := binding.noteTeamReceipt(ctx, msg.ID, artifacts, i, state); err != nil {
			ctx = markIMProjectOutputUncertain(ctx)
			break
		}
		if state == "unknown" {
			ctx = markIMProjectOutputUncertain(ctx)
			if len(artifacts) > i+1 {
				ctx, _, _ = s.markIMProjectOutputRange(ctx, binding, msg, artifacts, i+1, "saved", nil)
			}
			break
		}
	}
	if len(failed) > 0 || len(unknown) > 0 {
		answer = imDeliveryClaim.ReplaceAllString(answer, "文件发送状态待确认")
	}
	if len(sent) > 0 {
		answer = renderDeliveredArtifactNames(answer, sent)
		answer = appendIMProjectAnswer(answer, "已发送文件："+strings.Join(sent, "、")+"。")
	}
	if len(failed) > 0 {
		answer = renderIMArtifactAnswer(answer, failed, false)
		answer = appendIMProjectAnswer(answer, "原件已保存，本次文件发送失败："+strings.Join(failed, "、")+"。")
	}
	if len(unknown) > 0 {
		answer = renderIMArtifactAnswer(answer, unknown, false)
		answer = appendIMProjectAnswer(answer, "原件已保存；文件发送状态未知，请先检查会话再重试："+strings.Join(unknown, "、")+"。")
	}
	if partial {
		answer = appendIMProjectAnswer(answer, "部分成品未能确认保存。")
	}
	return ctx, answer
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
	msg.Artifacts = append(types.MessageArtifacts(nil), all...)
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
