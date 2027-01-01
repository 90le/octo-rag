package im

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/answerevidence"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
)

type generatedFileSender interface {
	SendGeneratedFile(context.Context, *IncomingMessage, string, []byte, string) error
}

// Pass this optional capability through WithPrincipal without importing the
// business implementation into IM. Only the tool call has the live turn grant.
type workspaceDraftContext struct {
	context.Context
	service *Service
}

func (c workspaceDraftContext) ReadWorkspaceDraft(ctx context.Context, path, revision string) (string, string, string, string, error) {
	s := c.service
	// A preview persists the verified body in the proposal before confirmation.
	if st := imTurnStateFromContext(ctx); st != nil && st.prohibitPersistence {
		return "", "", "", "", ErrOctoDenied
	}
	if p, ok := s.businessPort().PrincipalFromContext(ctx); ok && types.ExplicitlyProhibitsPersistence(p.MessageText) {
		return "", "", "", "", ErrOctoDenied
	}
	if !types.IsIMSandboxTurn(ctx) || !types.HasIMKnowledgeScope(ctx) {
		return "", "", "", "", ErrOctoDenied
	}
	file, err := appservice.ResolveWorkspaceDraftContent(ctx, s.db, s.defaultFileSvc, s.storageResolver, path, revision)
	if errors.Is(err, appservice.ErrInvalidWorkspaceDraft) {
		return "", "", "", "", fs.ErrInvalid
	}
	if err != nil {
		return "", "", "", "", ErrOctoDenied
	}
	return file.RelPath, file.Title, file.Content, file.RevisionID, nil
}

// Business identity is built from adapter-verified native facts, never tool
// arguments. Every operation resolves current scope and membership again.
func (s *Service) businessContext(ctx context.Context, req *qaRequest, scope *ExecutionScope) context.Context {
	if s != nil {
		ctx = withOctoPorts(ctx, s.businessPort(), s.integrationPort())
	}
	if req == nil || req.channel == nil || req.channel.Platform != "octo" {
		return ctx
	}
	// The answer-evidence contract applies to every Octo turn, including a
	// direct message without a group binding. It only changes classified
	// source/release questions and leaves ordinary conversation untouched.
	if scope == nil {
		if req.msg == nil {
			return ctx
		}
		return answerevidence.WithContract(ctx, imQuestionText(req.msg))
	}
	if req.msg.PrivateOriginalReply() {
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.privateOriginalTurn = true
		})
	}
	principal := func(current *ExecutionScope) OctoPrincipal {
		text := req.msg.Content
		// Transcribed voice audio must never carry privileged command or
		// confirmation text into business tools.
		if isVoiceTranscribed(req.msg) {
			text = ""
		} else if commandText, ok := req.msg.Extra["octo_command_text"]; ok {
			// A mention label is display text only. Removing the exact Bot label
			// cannot grant a role; confirmation remains tied to the native sender.
			text = commandText
		} else if req.msg.Extra["octo_addressed"] == "true" {
			for _, prefix := range []string{"@" + req.channel.Name, "@" + GetStringFromChannel(req.channel, "bot_uid")} {
				if strings.HasPrefix(text, prefix) {
					text = strings.TrimSpace(strings.TrimPrefix(text, prefix))
					break
				}
			}
		}
		subarea, _ := octoCanonicalSubarea(req.msg)
		p := OctoPrincipal{
			CanCreateKnowledgeBase: current.AllowKnowledgeCreation, AllowGeneratedFiles: current.AllowGeneratedFiles,
			AllowOriginalDelivery: current.AllowOriginalDelivery,
			AllowFileDelivery:     current.AllowFileDelivery,
			TenantID:              req.channel.TenantID, AccountID: current.AccountID, ChannelID: req.channelID,
			ScopeID: current.ScopeID, ScopeName: current.ScopeName, GroupID: req.msg.Extra["octo_group_id"],
			SubareaID: subarea, UserID: req.msg.UserID, UserName: current.SenderName,
			MessageID: req.msg.MessageID, MessageText: text, IsDirect: req.msg.ChatType == ChatTypeDirect,
			KnowledgeBaseIDs: slices.Clone(current.KnowledgeBaseIDs), ManageKnowledgeBaseIDs: slices.Clone(current.ManageKnowledgeBaseIDs),
			CanManageScope: current.CanManageScope, ReadIssueScopeIDs: slices.Clone(current.ReadIssueScopeIDs),
			ReadIssueKnowledgeBaseIDs: slices.Clone(current.ReadIssueKnowledgeBaseIDs),
		}
		if req.msg.FileKey != "" {
			p.Attachments = []OctoAttachment{{Name: req.msg.FileName, URL: req.msg.FileKey, Type: string(req.msg.MessageType)}}
		}
		if quote := req.msg.Quote; quote != nil && quote.IsBotMessage {
			p.QuotedReplyID = quote.MessageID
		}
		return p
	}
	// Live checks may withdraw a grant, but business tools must never see
	// libraries or delivery capabilities acquired after this turn began.
	admitted, scopeErr := scope.ValidateAndClone()
	if scopeErr != nil {
		// Keep the native confirmation text available without granting rights.
		admitted = &ExecutionScope{}
	}
	p := principal(admitted)
	intentText := p.MessageText
	if _, ok := req.msg.Extra[OctoQuestionTextKey]; ok {
		// Retrieval uses the clean question; exact maintenance confirmation
		// still uses only the raw message or an existing native leading command.
		intentText = imQuestionText(req.msg)
	}
	if req.teamFollowup != nil {
		intentText = req.teamFollowup.question
	}
	ctx = answerevidence.WithContract(ctx, intentText)
	p.Validate = func(callCtx context.Context) (OctoPrincipal, error) {
		if scopeErr != nil {
			return OctoPrincipal{}, ErrScopeDenied
		}
		checkChannel := req.channel
		if req.octoBinding != nil {
			fresh, err := req.octoBinding.liveChannel(callCtx)
			if err != nil {
				return OctoPrincipal{}, err
			}
			checkChannel = fresh
			callCtx = withIMTurnState(callCtx, func(st *imTurnState) {
				st.liveOctoChannel = fresh
				st.admittedOctoScope = admitted
			})
		}
		current, err := authorizeExecution(callCtx, req.adapter, checkChannel, req.msg)
		if err != nil {
			return OctoPrincipal{}, err
		}
		if !current.MonotonicallyCovers(admitted) {
			return OctoPrincipal{}, ErrScopeDenied
		}
		return principal(admitted), nil
	}
	port := s.businessPort()
	ctx = port.WithPrincipal(workspaceDraftContext{ctx, s}, p)
	if scopeErr != nil {
		return ctx
	}
	if !req.msg.PrivateOriginalReply() {
		if provider, ok := req.adapter.(interface {
			ScopedMessageSearchTool(*IncomingMessage) types.Tool
		}); ok {
			if searchTool := provider.ScopedMessageSearchTool(req.msg); searchTool != nil {
				ctx = types.WithIMTurnTools(ctx, searchTool)
			}
		}
	}
	ctx = port.WithRetrievalTrace(ctx)
	question := imQuestionText(req.msg)
	prohibitSend := types.ExplicitlyProhibitsFileDelivery(question) ||
		types.ExplicitlyProhibitsFileDelivery(p.MessageText) || req.msg.PrivateOriginalReply()
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.hasProhibitPersistence = true
		st.prohibitPersistence = st.prohibitPersistence || types.ExplicitlyProhibitsPersistence(question) ||
			types.ExplicitlyProhibitsPersistence(p.MessageText) || types.ExplicitlyProhibitsPersistence(intentText)
		st.prohibitFileDelivery = st.prohibitFileDelivery || prohibitSend
	})
	if sender, ok := req.adapter.(generatedFileSender); ok {
		ctx = withIMTurnState(ctx, func(s *imTurnState) {
			s.saveOnly = types.WantsFileSaveOnly(question)
			s.hasSaveOnly = true
		})
		sink := func(callCtx context.Context, file *OctoReportArtifact) error {
			if prohibitSend || req.msg.PrivateOriginalReply() {
				return ErrOctoDenied
			}
			if plan, err := currentTeamPlan(callCtx); err != nil || plan != nil {
				// The immediate report sink has no versioned original. A
				// collaboration must use the staged file tool instead.
				return ErrOctoDenied
			}
			if reporting, ok := sender.(interface {
				SendGeneratedFileWithResult(context.Context, *IncomingMessage, string, []byte, string) (string, error)
			}); ok {
				name, err := reporting.SendGeneratedFileWithResult(
					callCtx, req.msg, file.Name, []byte(file.Content), file.ContentType,
				)
				if err == nil {
					recordTeamFile(callCtx)
					if name != "" {
						file.Name = name
					}
				}
				return err
			}
			err := sender.SendGeneratedFile(callCtx, req.msg, file.Name, []byte(file.Content), file.ContentType)
			if err == nil {
				recordTeamFile(callCtx)
			}
			return err
		}
		report := s.projectAwareReportSink(sink)
		ctx = port.WithReportSink(ctx, func(callCtx context.Context, file *OctoReportArtifact) error {
			if prohibitSend || req.msg.PrivateOriginalReply() {
				return ErrOctoDenied
			}
			return report(callCtx, file)
		})
		if admitted.AllowGeneratedFiles || admitted.AllowFileDelivery || admitted.AllowOriginalDelivery {
			validate := func(callCtx context.Context) error {
				if event.CheckCompletionEvidence(callCtx) != nil {
					return ErrScopeDenied
				}
				if _, err := p.Validate(callCtx); err != nil {
					return ErrScopeDenied
				}
				return nil
			}
			ctx = port.WithFileDeliverySink(ctx, s.stageTextDelivery(sink), validate)
			if (admitted.AllowFileDelivery || admitted.AllowOriginalDelivery) && req.teamFollowup == nil && hasOutputBinding(req) && s.messageService != nil {
				canList := s.canListSessionArtifacts(ctx, req)
				hasOriginals := admitted.AllowOriginalDelivery && admitted.OpenOriginals != "" && types.OriginalCatalog(ctx) != nil
				if canList || hasOriginals {
					turn := &sessionOriginals{service: s, req: req, sender: sender, blockSend: prohibitSend, canList: canList}
					ctx = port.WithSessionArtifactsTurn(ctx, turn.lookup, canList)
					if hasOriginals {
						ctx = withIMTurnState(ctx, func(s *imTurnState) {
							s.knowledgeDelivery = &knowledgeDeliveryState{}
						})
					}
				}
			}
		}
	}
	return ctx
}

// projectAwareReportSink keeps direct report-file delivery behind the project
// commit gate while leaving every non-project conversation on its old path.
func (s *Service) projectAwareReportSink(direct OctoReportSink) OctoReportSink {
	staged := s.stageTextDelivery(direct)
	return func(callCtx context.Context, file *OctoReportArtifact) error {
		if plan, err := currentTeamPlan(callCtx); err != nil || plan != nil {
			return ErrOctoDenied
		}
		if st := imTurnStateFromContext(callCtx); st != nil && st.projectOutputStage != nil {
			if st.privateOriginalTurn || (st.prohibitFileDelivery && !st.saveOnly) {
				return ErrOctoDenied
			}
			return staged(callCtx, file)
		}
		return direct(callCtx, file)
	}
}

func GetStringFromChannel(channel *IMChannel, key string) string {
	config, err := ParseCredentials(channel.Credentials)
	if err != nil {
		return ""
	}
	return GetString(config, key)
}

// An explicit save-only request must stay local even before artifact setup.
func octoSaveOnly(ctx context.Context, question string) bool {
	st := imTurnStateFromContext(ctx)
	return (st != nil && st.saveOnly) || types.WantsFileSaveOnly(question)
}
