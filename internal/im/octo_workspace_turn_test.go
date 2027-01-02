package im

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/application/repository"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

type projectOrderLog struct {
	mu     sync.Mutex
	events []string
}

func (l *projectOrderLog) add(value string) {
	l.mu.Lock()
	l.events = append(l.events, value)
	l.mu.Unlock()
}

func (l *projectOrderLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.events...)
}

type fakeProjectTurnRuntime struct {
	log               *projectOrderLog
	beginCalls        int
	verifyCalls       int
	verifyRevision    string
	verifyMessage     string
	verifyBound       bool
	verifyHeadOnly    bool
	verifyIndependent bool
	verifiedProof     appservice.IMProjectOutputProof
	checkProof        func(context.Context, appservice.IMProjectOutputProof) error
	verifyErr         error
	session           *fakeProjectTurnSession
}

func (r *fakeProjectTurnRuntime) Begin(context.Context, appservice.IMProjectTurnStart) (appservice.IMProjectTurnSession, error) {
	r.beginCalls++
	r.log.add("project-begin")
	if r.session == nil {
		r.session = &fakeProjectTurnSession{log: r.log}
	}
	return r.session, nil
}

func (r *fakeProjectTurnRuntime) VerifyRevision(_ context.Context, revisionID string) error {
	r.verifyCalls++
	r.verifyRevision = revisionID
	return r.verifyErr
}

func (r *fakeProjectTurnRuntime) VerifyOutputRevision(
	ctx context.Context, revisionID, messageID string, projectBound, headOnly bool, proofs ...appservice.IMProjectOutputProof,
) error {
	r.verifyIndependent = len(proofs) == 1 && !headOnly
	if len(proofs) == 1 {
		r.verifiedProof = proofs[0]
	}
	r.verifyCalls++
	r.verifyRevision = revisionID
	r.verifyMessage = messageID
	r.verifyBound = projectBound
	r.verifyHeadOnly = headOnly
	if r.checkProof != nil {
		if len(proofs) != 1 {
			return ErrScopeDenied
		}
		return r.checkProof(ctx, proofs[0])
	}
	return r.verifyErr
}

type fakeProjectTurnSession struct {
	proof           appservice.IMProjectOutputProof
	log             *projectOrderLog
	finishErr       error
	finishReceipt   *appservice.WorkspaceManifest
	finishChanged   bool
	noChange        bool
	headRevision    string
	finished        bool
	aborted         bool
	executed        bool
	bindCalls       int
	bindErr         error
	bindRecords     []projectBindRecord
	verifyCalls     int
	verifyErr       error
	verifyRevisions []string
}

type projectBindRecord struct {
	RevisionID, MessageID, Digest string
	Index                         int
}

func (s *fakeProjectTurnSession) AlreadyExecuted() bool { return s.executed }

func (s *fakeProjectTurnSession) UnchangedProvenance() appservice.IMProjectOutputProof {
	return s.proof
}

func (s *fakeProjectTurnSession) HeadRevision() string { return s.headRevision }

func (s *fakeProjectTurnSession) BindDelivery(
	_ context.Context, revisionID, messageID string, index int, digest string,
) error {
	s.bindCalls++
	s.bindRecords = append(s.bindRecords, projectBindRecord{
		RevisionID: revisionID, MessageID: messageID, Index: index, Digest: digest,
	})
	return s.bindErr
}

func (s *fakeProjectTurnSession) VerifyDelivery(_ context.Context, revisionID string) error {
	s.verifyCalls++
	s.verifyRevisions = append(s.verifyRevisions, revisionID)
	return s.verifyErr
}

func (s *fakeProjectTurnSession) Apply(ctx context.Context) context.Context {
	s.log.add("project-apply")
	return ctx
}

func (s *fakeProjectTurnSession) Finish(context.Context) (*appservice.WorkspaceManifest, bool, error) {
	s.log.add("project-finish")
	if s.finishErr != nil {
		return s.finishReceipt, s.finishChanged, s.finishErr
	}
	s.finished = true
	if s.noChange {
		return nil, false, nil
	}
	if s.finishReceipt != nil {
		return s.finishReceipt, s.finishChanged, nil
	}
	return &appservice.WorkspaceManifest{RevisionID: "revision-1"}, true, nil
}

func (s *fakeProjectTurnSession) Abort(context.Context) error {
	s.log.add("project-abort")
	s.aborted = true
	return nil
}

func projectMainContext() context.Context {
	ctx := types.WithSessionID(context.Background(), "session")
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg", AllowProject: true,
		Revalidate: func(context.Context) error { return nil },
	})
	return types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{
		TenantID: 7, SessionID: "session", AgentID: "agent", Project: true, Delivery: true,
	})
}

func projectNativeContext(ctx context.Context) context.Context {
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	grant.AllowProject = true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	stable := goalDigest([]byte("native"))
	return types.WithIMWorkspaceIdentity(ctx, types.IMWorkspaceIdentity{
		TenantID: grant.TenantID, SessionID: grant.SessionID, AgentID: "agent", Subject: "owner",
		ConnectionID: "channel", MappingID: "native", AccountID: "bot", BotGeneration: "generation",
		ConversationKind: "group", ConversationID: "group", ScopeID: "scope", Revision: stable,
		StableIdentity: stable, Delivery: true, Project: true,
	})
}

func TestIMProjectProhibitPersistenceAndDelivery(t *testing.T) {
	for _, question := range []string{"只在沙箱操作，不要持久化", "只在沙箱操作", "不落盘", "DO NOT PERSIST", "修改 report.md，但不要保存文件", "只给结论，不要发送附件"} {
		t.Run(question, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, _, msg, collector, log := projectOutputContextFor(t, f, question)
			ctx = projectNativeContext(ctx)
			runtime := &fakeProjectTurnRuntime{log: log}
			f.service.projectTurns = runtime
			ctx, turn, _, err := f.service.startIMProjectTurn(ctx, msg.ID)
			require.NoError(t, err)
			if question != "只给结论，不要发送附件" {
				require.Zero(t, runtime.beginCalls)
				require.Nil(t, turn)
				return
			}
			require.NotNil(t, turn)
			sink := f.service.projectAwareReportSink(func(context.Context, *OctoReportArtifact) error {
				t.Fatal("direct send")
				return nil
			})
			require.ErrorIs(t, sink(ctx, &OctoReportArtifact{Name: "report.pdf", Content: "report"}), ErrOctoDenied)
			_, _, err = f.service.finishIMProjectTurn(ctx, turn, msg, "done")
			require.NoError(t, err)
			require.True(t, runtime.session.finished)
			require.Empty(t, f.transport.sent)
			require.Zero(t, collector.stageCalls)
			require.Empty(t, msg.Artifacts)
		})
	}
}

func TestIMProjectFinalizesAuthorizedOriginals(t *testing.T) {
	for _, tc := range []struct {
		name              string
		revision          int64
		noFiles, external bool
	}{
		{name: "member"},
		{name: "retained", revision: 1},
		{name: "external", external: true},
		{name: "no-files", revision: 1, noFiles: true, external: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&types.Message{}, &types.MessageArtifactRecord{}, &collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
			files := &editObjects{resendFiles: f.files}
			f.service.defaultFileSvc = files
			f.service.ConfigureArtifactCollector(appservice.NewArtifactCollector(nil, files, nil, nil, appservice.ArtifactCollectorConfig{}))
			msgs := &editMessages{MessageService: f.service.messageService, repo: repository.NewMessageRepository(db)}
			f.service.messageService = msgs
			question := "请各位专家分别生成并发送报告文件"
			if tc.external && !tc.noFiles {
				question = "请发送文件 report.txt"
			}
			req := f.admit(t, "owner", "group", question, "")
			msg, err := msgs.CreateMessage(req.ctx, &types.Message{SessionID: req.session.ID, Role: "assistant", Content: "draft"})
			require.NoError(t, err)
			ctx := projectNativeContext(f.service.businessContext(req.ctx, req, req.scope))
			ctx = withIMTurnState(ctx, func(st *imTurnState) {
				st.outputBinding = req.octoBinding
				st.textOutput = &textOutputStage{}
				st.externalSources = &externalSources{}
			})
			bindTextOutput(ctx, msg)
			allow := func(context.Context) error { return nil }
			if tc.external {
				req.octoBinding.adapter = &externalFileTestAdapter{&stageTestAdapter{f.transport, func(string) error { return nil }}, true}
				src := imTurnStateFromContext(ctx).externalSources
				ref := src.registerFile(ExternalAgentFile{
					Name: "report.txt", TargetID: "approved", Revision: 3, Proof: "external", Check: allow,
					Read: func(context.Context) ([]byte, error) { return []byte("external"), nil },
				})
				require.NotEmpty(t, ref)
				require.NoError(t, src.SelectFiles([]string{ref}, false))
			}
			if !tc.external || tc.noFiles {
				team := &octoTeamTurn{guarded: true, assistantID: msg.ID, authorize: allow}
				team.status.PlanRevision = tc.revision
				ctx = team.attach(ctx, req.octoBinding)
				c := types.ChannelCollaborationFromContext(ctx)
				p, _ := types.PrincipalFromContext(ctx)
				raw, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.SubareaID, c.ScopeID, c.SessionID, msg.ID})
				require.NoError(t, err)
				scope := collaboration.Scope{TenantID: 7, UserID: "imc:" + goalDigest(raw)[:32], SessionID: c.SessionID, ID: msg.ID}
				require.NoError(t, db.AutoMigrate(&types.Session{}))
				childSess := &types.Session{TenantID: 7, UserID: scope.UserID, Kind: types.SessionKindAgentDelegated}
				require.NoError(t, db.Create(childSess).Error)
				childMsg := &types.Message{SessionID: childSess.ID, Role: "assistant", IsCompleted: true}
				require.NoError(t, db.Create(childMsg).Error)
				body := []byte("retained text")
				srcKey := "child-retained/retained.md"
				files.files[srcKey] = body
				art := types.MessageArtifact{
					URL: srcKey, FileName: "retained.md", FileType: ".md",
					FileSize: int64(len(body)), ContentHash: goalDigest(body),
				}
				rec := types.NewMessageArtifactRecords(childSess.ID, childMsg.ID, types.MessageArtifacts{art})
				require.NoError(t, db.Create(&rec).Error)
				res := collaboration.Result{MessageID: childMsg.ID, Answer: "retained text", Artifacts: types.MessageArtifacts{art}}
				evtPayload, err := json.Marshal(map[string]any{"session_id": childSess.ID, "result": res})
				require.NoError(t, err)
				run := &collaboration.Run{ID: childMsg.ID, State: "succeeded", AcceptedPlanRevision: tc.revision, Result: res}
				member := &collaboration.Member{ID: "worker", Name: "worker", SessionID: childSess.ID, Runs: []*collaboration.Run{run}}
				g := collaboration.Group{
					Scope: scope, Status: "completed", LocalOwner: "worker", PlanRevision: tc.revision, NextSequence: 1,
					Members: []*collaboration.Member{member}, Events: []collaboration.Event{{
						Sequence: 1, From: member.Name, RunID: run.ID, Kind: "succeeded", Content: string(evtPayload),
					}},
				}
				if tc.revision > 0 {
					// Persist the retained input fingerprint exactly as the goal store does.
					input, err := json.Marshal([]any{
						scope, g.OriginDigest, member.ID, member.Name, member.AgentID, member.Target,
						member.SessionID,
						types.CollaborationMember{},
						run.ID, run.Query, run.InputRuns,
					})
					require.NoError(t, err)
					goals, err := json.Marshal(map[string]any{"no_files": tc.noFiles, "keep": map[string]any{
						member.ID: map[string]string{"RunID": run.ID, "Input": goalDigest(input)},
					}})
					require.NoError(t, err)
					require.NoError(t, json.Unmarshal(goals, &g.Goals))
					require.True(t, g.AcceptsRun(member.ID, run.ID))
				}
				row, err := json.Marshal(g)
				require.NoError(t, err)
				require.NoError(t, db.Create(&collaboration.Record{ID: msg.ID, TenantID: 7, UserID: scope.UserID, SessionID: c.SessionID, Data: string(row), Status: g.Status, Version: 1}).Error)
			}
			log := &projectOrderLog{}
			f.service.projectTurns = &fakeProjectTurnRuntime{log: log, session: &fakeProjectTurnSession{
				log: log, noChange: true,
				proof: appservice.IMProjectOutputProof{ProjectSourceDigest: goalDigest([]byte("proof"))},
			}}
			ctx, turn, _, err := f.service.startIMProjectTurn(ctx, msg.ID)
			require.NoError(t, err)
			require.NotNil(t, turn)
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "result")
			require.NoError(t, err)
			require.Empty(t, f.transport.sent)
			answer = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
			if tc.noFiles {
				require.Empty(t, f.transport.sent)
				require.Zero(t, files.writes)
				return
			}
			expected := "retained text"
			if tc.external {
				expected = "external"
			}
			require.Equal(t, [][]byte{[]byte(expected)}, f.transport.sent, answer)
			item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.True(t, item.ProjectIndependent)
			require.Equal(t, []string{"sent"}, item.States)
			f.service.finalizeIMArtifacts(ctx, msg, answer, true)
			require.Len(t, f.transport.sent, 1)
		})
	}
}

func TestIMProjectTeamGoalsFenceOutputs(t *testing.T) {
	for _, tc := range []struct {
		name     string
		revision int64
		noFiles  bool
	}{{"forbidden", 1, true}, {"revised", 1, false}, {"original", 0, false}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, collector, log := projectDeliveryContext(t, f)
			team := &octoTeamTurn{guarded: true, assistantID: msg.ID, authorize: func(context.Context) error { return nil }}
			team.status.PlanRevision = tc.revision
			ctx = team.attach(ctx, req.octoBinding)
			c := types.ChannelCollaborationFromContext(ctx)
			p, ok := types.PrincipalFromContext(ctx)
			require.True(t, ok)
			raw, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.SubareaID, c.ScopeID, c.SessionID, msg.ID})
			require.NoError(t, err)
			scope := collaboration.Scope{ID: msg.ID, SessionID: c.SessionID, TenantID: c.TenantID, UserID: "imc:" + goalDigest(raw)[:32]}
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
			store := collaboration.NewStore(db)
			require.NoError(t, store.Ensure(ctx, scope))
			require.NoError(t, store.Change(ctx, scope, func(g *collaboration.Group) error {
				g.LocalOwner, g.Status = "owner", "completed"
				g.PlanRevision = tc.revision
				g.Goals = &collaboration.GoalPlan{NoFiles: tc.noFiles}
				return nil
			}))
			plan, allowed, err := projectOutputPlan(ctx, msg)
			require.NoError(t, err)
			require.NotNil(t, plan)
			require.Equal(t, tc.revision == 0, allowed)
			session := &fakeProjectTurnSession{log: log}
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "已发送文件 [report](sandbox:/workspace/output/report.pdf)")
			require.NoError(t, err)
			require.True(t, session.finished)
			group, err := plan.read(ctx)
			require.NoError(t, err)
			if tc.revision == 0 {
				require.Len(t, f.transport.sent, 1)
				require.Len(t, group.Goals.Delivery, 1)
				require.Equal(t, "sent", group.Goals.Delivery[0].State)
			} else {
				require.Zero(t, collector.stageCalls)
				require.Empty(t, msg.Artifacts)
				require.Empty(t, f.transport.sent)
				require.NotContains(t, answer, "sandbox:")
			}
		})
	}
}

func TestIMProjectIndependentPointerRequiresBoundedEvidence(t *testing.T) {
	runtime := &fakeProjectTurnRuntime{}
	s := &Service{projectTurns: runtime}
	pointer := outputPointer{ProjectIndependent: true, Message: "export"}
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	pointer.ProjectSourceDigest = goalDigest([]byte("proof"))
	pointer.ProjectSourceRefs = make([]types.WorkspaceSourceRef, 4097)
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	pointer.ProjectSourceRefs = nil
	pointer.ProjectSources = []types.KnowledgeOriginalRef{{Name: string(make([]byte, 64<<10))}}
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	pointer.ProjectSources = nil
	pointer.ProjectBound = true
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	pointer.ProjectBound = false
	pointer.ProjectHeadOnly = true
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	pointer.ProjectHeadOnly = false
	pointer.ProjectRevision = "other"
	require.ErrorIs(t, s.verifyProjectOutputPointer(t.Context(), pointer), ErrScopeDenied)
	require.Zero(t, runtime.verifyCalls)
}

func TestIMProjectIndependentDocumentAcrossRetrievalPaths(t *testing.T) {
	db := newResolutionService(t).db
	require.NoError(t, db.Create(&types.KnowledgeBase{ID: "kb", TenantID: 7, Name: "reports", Type: "document"}).Error)
	published, err := types.NewManualKnowledgeMetadata("source", types.ManualKnowledgeStatusPublish, 1).ToJSON()
	require.NoError(t, err)
	draft, err := types.NewManualKnowledgeMetadata("source", types.ManualKnowledgeStatusDraft, 2).ToJSON()
	require.NoError(t, err)
	require.NoError(t, db.Create(&types.Knowledge{
		ID: "doc", TenantID: 7, KnowledgeBaseID: "kb",
		Type: types.KnowledgeTypeManual, Title: "source", Metadata: published, EnableStatus: "enabled",
	}).Error)
	for _, path := range []string{"command", "spoken", "tools", "head-only"} {
		for _, revoked := range []bool{false, true} {
			name := path + "/published"
			if revoked {
				name = path + "/withdrawn"
			}
			t.Run(name, func(t *testing.T) {
				setState := func(meta types.JSON) {
					require.NoError(t, db.Model(&types.Knowledge{}).Where("id=?", "doc").UpdateColumn("metadata", meta).Error)
				}
				setState(published)
				var doc types.Knowledge
				require.NoError(t, db.Where("id=?", "doc").Take(&doc).Error)
				ref := types.WorkspaceSourceRef{
					TenantID: 7, KnowledgeBaseID: "kb", KnowledgeID: "doc",
					Kind: types.WorkspaceSourceDocument, Version: types.KnowledgeDistributionFingerprint(&doc), Digest: types.KnowledgeFingerprint(&doc),
				}
				proof := appservice.IMProjectOutputProof{ProjectSourceRefs: []types.WorkspaceSourceRef{ref}, ProjectSourceDigest: goalDigest([]byte("sealed"))}
				f := newResendFixture(t)
				ctx, req, msg, collector, log := projectOutputContextFor(t, f, "生成报告并保存，不要发送文件")
				ctx = projectNativeContext(ctx)
				grant, _ := types.IMSandboxGrantFromContext(ctx)
				grant.AllowShell, grant.AllowSkills = false, false
				ctx = types.WithIMSandboxGrant(ctx, grant)
				require.True(t, imTurnStateFromContext(ctx).saveOnly)
				collector.stageErr = errors.New("project-only turn must not list output")
				session := &fakeProjectTurnSession{log: log, noChange: true, proof: proof}
				headOnly := path == "head-only"
				if headOnly {
					session.headRevision = "revision-1"
				}
				scope := appservice.WorkspaceScope{
					Channel: "im", TenantID: 7, SessionID: req.session.ID, ProjectID: "project", Subject: "owner",
					AgentID: "agent", Generation: "generation", ConnectionID: "channel", BotID: "bot", BotGeneration: "generation",
					ConversationKind: "group", ConversationID: "group",
				}
				runtime := &fakeProjectTurnRuntime{session: session, log: log, checkProof: func(call context.Context, p appservice.IMProjectOutputProof) error {
					if len(p.ProjectSourceRefs) != 1 || p.ProjectSourceDigest != proof.ProjectSourceDigest {
						return ErrScopeDenied
					}
					return appservice.VerifyWorkspaceSource(call, db, scope, p.ProjectSourceRefs[0])
				}}
				f.service.projectTurns = runtime
				ctx, turn, _, err := f.service.startIMProjectTurn(ctx, msg.ID)
				require.NoError(t, err)
				require.Same(t, session, turn)
				result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
				require.NoError(t, err)
				require.True(t, result.Success, result.Error)
				ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
				require.NoError(t, err)
				require.Zero(t, collector.stageCalls)
				_, _, _, stageErr := imTurnStateFromContext(ctx).projectOutputStage.snapshotOutputs()
				require.NoError(t, stageErr)
				require.Contains(t, answer, "已保存 1 份原件")
				require.NotContains(t, answer, "部分成品未能确认保存")
				require.Empty(t, f.transport.sent)
				msg.IsCompleted = true
				recordOctoOutputs(ctx, msg, nil)
				item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
				require.NoError(t, err)
				require.Equal(t, !headOnly, item.ProjectIndependent)
				require.Equal(t, headOnly, item.ProjectHeadOnly)
				require.Equal(t, session.headRevision, item.ProjectRevision)
				require.Equal(t, proof, item.IMProjectOutputProof)
				f.messages.saved = msg
				runtime.verifyIndependent = false
				runtime.verifiedProof = appservice.IMProjectOutputProof{}
				req.cancel()
				question := "把上次的文件发给我"
				if path == "command" || headOnly {
					question = "重发文件"
				}
				next := f.admit(t, "owner", "group", question, "1")
				if path == "tools" {
					call := f.service.businessContext(next.ctx, next, next.scope)
					tools, listed := listNativeOriginals(call, t)
					require.NotEmpty(t, listed.Selection)
					if revoked {
						setState(draft)
					}
					got, err := tools[1].Execute(call, originalSelectionArgs(t, listed.Selection))
					require.NoError(t, err)
					require.Equal(t, !revoked, got.Success, got.Error)
					if revoked {
						require.False(t, f.service.canListSessionArtifacts(call, next))
					}
				} else {
					if revoked {
						setState(draft)
					}
					f.service.executeQARequest(next)
				}
				require.Equal(t, !headOnly, runtime.verifyIndependent)
				require.Equal(t, headOnly, runtime.verifyHeadOnly)
				require.Equal(t, proof, runtime.verifiedProof)
				if revoked {
					require.Zero(t, f.transport.attempts)
				} else {
					require.Equal(t, [][]byte{[]byte("hello")}, f.transport.sent)
				}
			})
		}
	}
}

func TestIMProjectIndependentOutputResend(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectOutputContext(t, f)
	runtime := &fakeProjectTurnRuntime{log: log}
	f.service.projectTurns = runtime
	result, err := octobusiness.NewFileDeliveryTool().Execute(ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`))
	require.NoError(t, err)
	require.True(t, result.Success)
	ctx, _, err = f.service.finishIMProjectTurn(ctx, &fakeProjectTurnSession{
		log: log, noChange: true,
		proof: appservice.IMProjectOutputProof{ProjectSourceDigest: goalDigest([]byte("proof"))},
	}, msg, "done")
	require.NoError(t, err)
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.ProjectIndependent)
	require.False(t, item.ProjectBound || item.ProjectHeadOnly)
	require.True(t, item.savedBatch())
	require.Empty(t, f.transport.sent)
	f.messages.saved = msg
	req.cancel()
	next := f.admit(t, "owner", "group", "重发文件", "1")
	f.service.executeQARequest(next)
	require.True(t, runtime.verifyIndependent)
	require.Len(t, f.transport.sent, 2)
}

func TestArtifactNonProjectFormatSelection(t *testing.T) {
	for prompt, want := range map[string][]string{
		"帮我生成一份公司介绍PPT发我":       {"deck.html"},
		"帮我生成流程图发我":             {"deck.html"},
		"请生成 PDF 文件并发送给我":       nil,
		"生成 deck.html、表格等文件发给我": {"deck.html", "summary.csv"},
	} {
		t.Run(prompt, func(t *testing.T) {
			scope := &ExecutionScope{AccountID: "a", ScopeID: "s", Revision: "r", KnowledgeBaseIDs: []string{"kb"}, AllowFileDelivery: true}
			adapter := &artifactTestAdapter{scopeTestAdapter: &scopeTestAdapter{scope: scope}}
			req := &qaRequest{
				msg:     &IncomingMessage{UserID: "u", MessageID: "m", Content: prompt, ChatType: ChatTypeGroup, Extra: map[string]string{}},
				channel: &IMChannel{TenantID: 7, Platform: "octo"}, channelID: "channel",
				session: &types.Session{ID: "session", TenantID: 7}, agent: &types.CustomAgent{TenantID: 7}, adapter: adapter, scope: scope,
			}
			files := map[string][]byte{"deck.html": []byte("<html>deck</html>"), "summary.csv": []byte("a,b"), "draft.html": []byte("draft")}
			collector := &fakeIMArtifactCollector{}
			for _, name := range []string{"deck.html", "summary.csv", "draft.html"} {
				file := makeTestArtifact(name, files[name])
				if name == "draft.html" {
					file.SourcePath = "/workspace/output/tmp/draft.html"
				}
				collector.artifacts = append(collector.artifacts, file)
			}
			s := wireTestOctoService(&Service{artifactCollector: collector, defaultFileSvc: &memoryIMArtifactFiles{files: files}})
			ctx := s.beginIMArtifactTurn(imArtifactTestGrant(s.businessContext(t.Context(), req, scope)), req)
			s.finishIMArtifactTurn(ctx, &types.Message{ID: "answer"}, "已生成文件。")
			require.Equal(t, 1, collector.collects)
			require.Equal(t, want, adapter.sent)
		})
	}
}

func TestOctoWorkspacePresentationSelection(t *testing.T) {
	for prompt, want := range map[string][]string{
		"帮我创建一份12页介绍PPT":        {"deck.ppt", "deck.pptx", "deck.pdf", "deck.html", "deck.htm"},
		"生成 pptx 格式的演示文稿":       {"deck.pptx"},
		"make a PDF slide deck": {"deck.pdf"},
	} {
		t.Run(prompt, func(t *testing.T) {
			ctx, f, _, _, _ := workspaceDeliveryFor(t, prompt)
			st := imTurnStateFromContext(ctx)
			_, selectFile := f.service.imProjectArtifactSelector(ctx, st.artifactTurn, st.projectOutputStage)
			var selected []string
			for _, name := range []string{"deck.ppt", "deck.pptx", "deck.pdf", "deck.html", "deck.htm", "notes.txt", "data.csv", "data.json"} {
				if selectFile(name, false) == appservice.IMArtifactCurrentTurn {
					selected = append(selected, name)
				}
			}
			require.Equal(t, want, selected)
		})
	}
}

func TestOctoWorkspaceLargeFileLink(t *testing.T) {
	t.Setenv("FRONTEND_BASE_URL", "https://example.org/octo/")
	ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
	link := "https://example.org/octo/platform/chat/" + msg.SessionID
	turn.old = make([]byte, 21<<20)
	result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
	require.NoError(t, err)
	require.False(t, result.Success)
	require.Contains(t, result.Error, link)
	turn.current = turn.old
	result, err = tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md"}`))
	require.NoError(t, err)
	require.NotContains(t, result.Error, link)
	require.NotContains(t, result.Error, "已保存")
	require.Empty(t, f.transport.sent)

	turn.finishReceipt.Files = []appservice.WorkspaceFile{{Path: "notes.md", Size: 21 << 20}}
	_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, link)
	require.Contains(t, answer, "已保存")
	require.Empty(t, f.transport.sent)
	require.NotContains(t, workspaceLimitNotice(21<<20, ""), "https://")
	for _, origin := range []string{"", "http://example.org", "https://example.org/?q=x", "https://user@example.org", "bad"} {
		t.Setenv("FRONTEND_BASE_URL", origin)
		notice := workspaceLimitNotice(21<<20, msg.SessionID)
		require.NotContains(t, notice, "://")
		require.Contains(t, notice, "登录网页版")
	}
}

func TestIMProjectAutomaticQuestionDoesNotAddNotice(t *testing.T) {
	log := &projectOrderLog{}
	session := &fakeProjectTurnSession{log: log, noChange: true}
	runtime := &fakeProjectTurnRuntime{log: log, session: session}
	s := &Service{projectTurns: runtime}
	ctx := projectMainContext()
	identity, _ := types.IMWorkspaceIdentityFromContext(ctx)
	grant, _ := types.IMSandboxGrantFromContext(ctx)
	grant.AllowShell = true
	ctx = types.WithIMSandboxGrant(ctx, grant)
	identity.MappingID = "native"
	identity.StableIdentity = hex.EncodeToString(make([]byte, sha256.Size))
	ctx = types.WithIMWorkspaceIdentity(ctx, identity)
	ctx, turn, replay, err := s.startIMProjectTurn(ctx, "assistant-1")
	require.NoError(t, err)
	require.False(t, replay)
	require.Same(t, session, turn)
	// An available collector must not probe a never-started container.
	// A probe here would also expose the deliberately injected staging error.
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.artifactTurn = &imArtifactTurn{
			snapshot: &appservice.IMArtifactSnapshot{}, startErr: errors.New("unexpected staging"),
		}
		st.octoArtifactGuard = true
	})
	const answer = "Just a text answer."
	msg := &types.Message{ID: "assistant-1", Content: answer}
	ctx, got, err := s.finishIMProjectTurn(ctx, turn, msg, answer)
	require.NoError(t, err)
	require.True(t, session.finished)
	require.Equal(t, answer, got)
	require.Empty(t, msg.Artifacts)
	require.Empty(t, imTurnStateFromContext(ctx).projectOutputRevision)
	_, _, _, stageErr := imTurnStateFromContext(ctx).projectOutputStage.snapshotOutputs()
	require.NoError(t, stageErr)
	require.Zero(t, session.verifyCalls)
}

func TestIMProjectStartUsesExplicitIntentOnly(t *testing.T) {
	for _, tc := range []struct {
		name        string
		marker      bool
		saveOnly    bool
		fileRequest bool
		want        bool
	}{
		{name: "ordinary question", want: false},
		{name: "ordinary edit-looking question", want: false},
		{name: "sandbox only", want: false},
		{name: "explicit save only", saveOnly: true, fileRequest: true, want: true},
		{name: "explicit file delivery", fileRequest: true, want: true},
		{name: "explicit server request", marker: true, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &projectOrderLog{}
			runtime := &fakeProjectTurnRuntime{log: log}
			service := &Service{projectTurns: runtime}
			ctx := projectMainContext()
			if tc.marker {
				ctx = WithIMProjectTurnRequest(ctx)
			}
			if tc.saveOnly || tc.fileRequest {
				saveOnly := tc.saveOnly
				fileReq := tc.fileRequest
				ctx = withIMTurnState(ctx, func(s *imTurnState) {
					if saveOnly {
						s.saveOnly = true
						s.hasSaveOnly = true
					}
					if fileReq {
						s.fileRequest = true
					}
				})
			}
			_, turn, executed, err := service.startIMProjectTurn(ctx, "assistant-1")
			require.NoError(t, err)
			require.False(t, executed)
			if tc.want {
				require.NotNil(t, turn)
				require.Equal(t, 1, runtime.beginCalls)
			} else {
				require.Nil(t, turn)
				require.Zero(t, runtime.beginCalls, "ordinary/sandbox-only turns must stay on the old path")
			}
		})
	}
}

func TestIMProjectStartReportsAlreadyExecuted(t *testing.T) {
	log := &projectOrderLog{}
	session := &fakeProjectTurnSession{log: log, executed: true}
	runtime := &fakeProjectTurnRuntime{log: log, session: session}
	service := &Service{projectTurns: runtime}
	ctx := WithIMProjectTurnRequest(projectMainContext())
	started, turn, executed, err := service.startIMProjectTurn(ctx, "assistant-1")
	require.NoError(t, err)
	require.True(t, executed)
	require.Nil(t, turn)
	require.True(t, started == ctx)
	require.Equal(t, 1, runtime.beginCalls)
	require.NotContains(t, log.snapshot(), "project-apply")
	require.False(t, session.aborted)
}

type orderedProjectStreamSender struct {
	recordingStreamSender
	log *projectOrderLog
}

func (s *orderedProjectStreamSender) FinalizeStream(
	ctx context.Context, msg *IncomingMessage, streamID, content string,
) error {
	s.log.add("platform-send")
	return s.recordingStreamSender.FinalizeStream(ctx, msg, streamID, content)
}

func projectAnswerRun(log *projectOrderLog) func(context.Context, *event.EventBus) error {
	return func(ctx context.Context, bus *event.EventBus) error {
		log.add("agent-qa")
		if err := bus.Emit(ctx, event.Event{
			Type: event.EventAgentFinalAnswer,
			Data: event.AgentFinalAnswerData{Content: "完成", Done: true},
		}); err != nil {
			return err
		}
		return bus.Emit(ctx, event.Event{
			Type: event.EventAgentComplete,
			Data: event.AgentCompleteData{FinalAnswer: "完成"},
		})
	}
}

func TestIMProjectSoftCommandFailuresKeepAgentReply(t *testing.T) {
	log := &projectOrderLog{}
	runtime := &fakeProjectTurnRuntime{log: log}
	const answer = "已生成报告。后续检查超时，仍可使用已生成的文件。"
	run := func(ctx context.Context, bus *event.EventBus) error {
		step := func(success bool, flag string) types.AgentStep {
			result := &types.ToolResult{Success: success, Data: map[string]any{flag: true, "workspace_intact": true}}
			return types.AgentStep{ToolCalls: []types.ToolCall{{Name: "shell_exec", Result: result}}}
		}
		steps := []types.AgentStep{step(false, "timed_out"), step(true, "truncated")}
		if err := bus.Emit(ctx, event.Event{Type: event.EventAgentFinalAnswer, Data: event.AgentFinalAnswerData{Content: answer, Done: true}}); err != nil {
			return err
		}
		return bus.Emit(ctx, event.Event{Type: event.EventAgentComplete, Data: event.AgentCompleteData{AgentSteps: steps, FinalAnswer: answer}})
	}
	service := &Service{
		sessionService: &exitSessionService{run: run},
		messageService: &fullOutputMessageService{},
		streamManager:  &fullOutputStreamManager{},
		projectTurns:   runtime,
	}
	ctx := WithIMFailure(WithIMProjectTurnRequest(projectMainContext()), nil)
	agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
	reply, err := service.runQA(ctx, &types.Session{ID: "session", TenantID: 7}, "继续", agent, nil, nil, nil, "user", nil)
	require.NoError(t, err)
	require.True(t, runtime.session.finished)
	require.False(t, runtime.session.aborted)
	require.Empty(t, FailureCodeFromContext(ctx))
	require.Equal(t, answer, reply)
	require.NotContains(t, reply, "隔离工作区暂时不可用，请稍后重试。")
}

func TestIMProjectMainPathFinishesBeforeExternalSend(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "runQA"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			log := &projectOrderLog{}
			runtime := &fakeProjectTurnRuntime{log: log}
			messageService := &fullOutputMessageService{}
			service := &Service{
				sessionService: &exitSessionService{run: projectAnswerRun(log)},
				messageService: messageService,
				streamManager:  &fullOutputStreamManager{},
				projectTurns:   runtime,
			}
			ctx := WithIMProjectTurnRequest(projectMainContext())
			session := &types.Session{ID: "session", TenantID: 7}
			agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			if stream {
				sender := &orderedProjectStreamSender{log: log}
				err := service.handleMessageStream(
					ctx, &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "继续"},
					session, agent, nil, nil, nil, sender, nil, "user", nil,
				)
				require.NoError(t, err)
			} else {
				_, err := service.runQA(ctx, session, "继续", agent, nil, nil, nil, "user", nil)
				require.NoError(t, err)
			}
			events := log.snapshot()
			require.Contains(t, events, "project-begin")
			require.Contains(t, events, "project-finish")
			require.Contains(t, events, "agent-qa")
			require.Less(t, indexOfEvent(events, "project-begin"), indexOfEvent(events, "agent-qa"))
			if stream {
				require.Contains(t, events, "platform-send")
				require.Less(t, indexOfEvent(events, "project-finish"), indexOfEvent(events, "platform-send"))
			}
			require.True(t, runtime.session.finished)
			require.False(t, runtime.session.aborted)
		})
	}
}

func TestIMProjectAlreadyExecutedNeverRerunsMainPathQA(t *testing.T) {
	for _, stream := range []bool{true, false} {
		name := "runQA"
		if stream {
			name = "stream"
		}
		t.Run(name, func(t *testing.T) {
			log := &projectOrderLog{}
			projectSession := &fakeProjectTurnSession{log: log, executed: true}
			runtime := &fakeProjectTurnRuntime{log: log, session: projectSession}
			service := &Service{
				sessionService: &exitSessionService{run: projectAnswerRun(log)},
				messageService: &fullOutputMessageService{},
				streamManager:  &fullOutputStreamManager{},
				projectTurns:   runtime,
			}
			ctx := WithIMProjectTurnRequest(projectMainContext())
			session := &types.Session{ID: "session", TenantID: 7}
			agent := &types.CustomAgent{Config: types.CustomAgentConfig{AgentMode: types.AgentModeSmartReasoning}}
			var err error
			if stream {
				err = service.handleMessageStream(
					ctx, &IncomingMessage{Platform: PlatformFeishu, UserID: "user", Content: "继续"},
					session, agent, nil, nil, nil, &orderedProjectStreamSender{log: log}, nil, "user", nil,
				)
			} else {
				_, err = service.runQA(ctx, session, "继续", agent, nil, nil, nil, "user", nil)
			}
			require.ErrorIs(t, err, ErrIMProjectTurnAlreadyExecuted)
			events := log.snapshot()
			require.Equal(t, 1, runtime.beginCalls)
			require.NotContains(t, events, "agent-qa", "a committed turn identity must never rerun the model")
			require.NotContains(t, events, "project-finish")
			require.NotContains(t, events, "platform-send")
			require.False(t, projectSession.aborted)
		})
	}
}

func indexOfEvent(events []string, want string) int {
	for i, event := range events {
		if event == want {
			return i
		}
	}
	return -1
}

func TestIMProjectFailureAbortsAndPreservesOldRevision(t *testing.T) {
	log := &projectOrderLog{}
	session := &fakeProjectTurnSession{log: log, finishErr: errors.New("frozen project missing")}
	runtime := &fakeProjectTurnRuntime{log: log, session: session}
	service := &Service{projectTurns: runtime}
	ctx := WithIMProjectTurnRequest(projectMainContext())
	turn, err := runtime.Begin(ctx, appservice.IMProjectTurnStart{})
	require.NoError(t, err)
	_, answer, err := service.finishIMProjectTurn(ctx, turn, nil, "answer")
	require.NoError(t, err)
	require.Contains(t, answer, "answer")
	require.Contains(t, answer, "项目保存未确认")
	require.True(t, session.aborted)
	require.False(t, session.finished)
	require.Contains(t, log.snapshot(), "project-abort")
}

type projectOutputCollector struct {
	*deliveredIMArtifactCollector
	stage             []appservice.StagedIMArtifact
	stageCalls        int
	persistText       int
	persistBinary     int
	persistErr        error
	persistSandboxErr error
	stageErr          error
}

func (c *projectOutputCollector) StageIM(
	_ context.Context, _ *appservice.IMArtifactSnapshot, _ string,
	_ func(string, bool) appservice.IMArtifactSelection,
) ([]appservice.StagedIMArtifact, error) {
	c.stageCalls++
	return append([]appservice.StagedIMArtifact(nil), c.stage...), c.stageErr
}

func (c *projectOutputCollector) PersistIMStaged(
	_ context.Context, _ *appservice.IMArtifactSnapshot, _ string, staged []appservice.StagedIMArtifact,
) (types.MessageArtifacts, error) {
	c.persistBinary++
	if c.persistSandboxErr != nil {
		return nil, c.persistSandboxErr
	}
	if c.persistErr != nil {
		return nil, c.persistErr
	}
	out := make(types.MessageArtifacts, 0, len(staged))
	for _, item := range staged {
		out = append(out, makeTestArtifact(item.FileName, item.Data))
	}
	return out, nil
}

func (c *projectOutputCollector) PersistDeliveredText(
	ctx context.Context, sessionID, messageID string, tenant uint64, name string, data []byte,
	authorize func(context.Context) error,
) (types.MessageArtifact, error) {
	c.persistText++
	if c.persistErr != nil {
		return types.MessageArtifact{}, c.persistErr
	}
	return c.deliveredIMArtifactCollector.PersistDeliveredText(ctx, sessionID, messageID, tenant, name, data, authorize)
}

func projectOutputContext(t *testing.T, f *resendFixture) (context.Context, *qaRequest, *types.Message, *projectOutputCollector, *projectOrderLog) {
	t.Helper()
	return projectOutputContextFor(t, f, "创建文件，先不要发我")
}

func projectDeliveryContext(t *testing.T, f *resendFixture) (context.Context, *qaRequest, *types.Message, *projectOutputCollector, *projectOrderLog) {
	t.Helper()
	return projectOutputContextFor(t, f, "生成 draft.txt 和 report.pdf 并发送给我")
}

func projectOutputContextFor(t *testing.T, f *resendFixture, question string) (context.Context, *qaRequest, *types.Message, *projectOutputCollector, *projectOrderLog) {
	t.Helper()
	req := f.admit(t, "owner", "group", question, "")
	require.NoError(t, f.service.db.AutoMigrate(&types.MessageArtifactRecord{}))
	require.NoError(t, f.service.db.Exec("CREATE TABLE messages (id TEXT PRIMARY KEY, session_id TEXT, role TEXT, is_fallback BOOLEAN, deleted_at DATETIME)").Error)
	reportHash := sha256.Sum256([]byte("report"))
	collector := &projectOutputCollector{
		deliveredIMArtifactCollector: &deliveredIMArtifactCollector{},
		stage: []appservice.StagedIMArtifact{{
			FileName: "report.pdf", SourcePath: "/workspace/output/report.pdf",
			ContentHash: hex.EncodeToString(reportHash[:]), FileSize: int64(len("report")), Data: []byte("report"),
		}},
	}
	f.service.artifactCollector = collector
	f.files.files["draft.txt"] = []byte("hello")
	f.files.files["report.pdf"] = []byte("report")
	ctx := withIMTurnState(req.ctx, func(s *imTurnState) {
		s.outputBinding = req.octoBinding
		s.textOutput = &textOutputStage{}
	})
	ctx = f.service.businessContext(ctx, req, req.scope)
	ctx = f.service.beginIMArtifactTurn(ctx, req)
	msg := &types.Message{ID: "answer", SessionID: req.session.ID, Role: "assistant"}
	require.NoError(t, f.service.db.Exec("INSERT INTO messages VALUES (?,?,'assistant',false,NULL)", msg.ID, msg.SessionID).Error)
	bindTextOutput(ctx, msg)
	ctx = withIMTurnState(ctx, func(s *imTurnState) {
		s.projectOutputStage = &imProjectOutputStage{}
		s.projectDeferredDelivery = true
		s.projectTurnActive = true
	})
	log := &projectOrderLog{}
	t.Cleanup(req.cancel)
	return ctx, req, msg, collector, log
}

func TestIMProjectCommitFailureHasNoVisibleArtifacts(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	session := &fakeProjectTurnSession{log: log, finishErr: errors.New("project commit failed")}
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	answer = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	require.Contains(t, answer, "done")
	require.Contains(t, answer, "项目保存未确认")
	require.NotContains(t, answer, "project commit failed")
	require.Zero(t, collector.persistText)
	require.Zero(t, collector.persistBinary)
	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows, "a failed project commit must not publish visible artifacts")
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err, "a failed project commit must not leave a resend pointer")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectCommittedStopFailureKeepsReceiptAndPersistsOutputs(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	receipt := &appservice.WorkspaceManifest{RevisionID: "revision-saved"}
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: receipt, finishChanged: true,
		finishErr: errors.New("docker stop unconfirmed"),
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err, "a committed project is not a failed turn when only stop is unconfirmed")
	require.False(t, session.aborted, "a committed revision must never be aborted")
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "沙箱停止未确认")
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	require.Empty(t, f.transport.sent, "the first slice persists saved outputs without external send")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 2, "committed outputs remain visible and resendable")
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
}

func TestIMProjectCommittedOutputFailureDoesNotFailSavedProject(t *testing.T) {
	for _, stopUnconfirmed := range []bool{false, true} {
		name := "artifact-failure"
		if stopUnconfirmed {
			name = "artifact-and-stop-failure"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, collector, log := projectOutputContext(t, f)
			result, err := octobusiness.NewFileDeliveryTool().Execute(
				ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
			)
			require.NoError(t, err)
			require.True(t, result.Success, result.Error)
			collector.persistErr = errors.New("artifact registry unavailable")
			runtime := &fakeProjectTurnRuntime{log: log}
			f.service.projectTurns = runtime
			session := &fakeProjectTurnSession{
				log: log, finishReceipt: &appservice.WorkspaceManifest{RevisionID: "revision-saved"},
				finishChanged: true,
			}
			if stopUnconfirmed {
				session.finishErr = errors.New("docker stop unconfirmed")
			}

			ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
			require.NoError(t, err, "a saved project must not be reported as a failed turn")
			require.False(t, session.aborted, "a saved revision must never be aborted")
			require.Equal(t, "revision-saved", runtime.verifyRevision)
			require.Contains(t, answer, "done")
			require.Contains(t, answer, "项目已保存")
			require.Contains(t, answer, "成品登记未确认")
			require.Contains(t, answer, "未发送附件")
			if stopUnconfirmed {
				require.Contains(t, answer, "沙箱停止未确认")
			}
			require.Equal(t, 1, collector.persistText)
			require.Empty(t, f.transport.sent)
			var rows []types.MessageArtifactRecord
			require.NoError(t, f.service.db.Find(&rows).Error)
			require.Empty(t, rows, "failed artifact registration must not publish partial visible outputs")
			_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.Error(t, err, "failed artifact registration must not create a resend pointer")
		})
	}
}

func TestIMProjectSandboxPersistenceFailureLeavesNoPointerOrRows(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	collector.persistSandboxErr = errors.New("sandbox artifact registry failed")
	f.service.projectTurns = &fakeProjectTurnRuntime{log: log}
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "成品登记未确认")
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)

	// The main path would now finalize artifacts and index current outputs.
	// Since registration never committed, neither the index nor a resend pointer
	// may claim the prematurely persisted text artifact.
	_ = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	msg.IsCompleted = true
	textArtifacts := f.service.persistIMDeliveredText(ctx, msg)
	recordOctoOutputs(ctx, msg, textArtifacts)

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows)
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err, "an uncommitted registration must not leave a resend pointer")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectStageFailureWithoutArtifactsNotifiesUser(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	collector.stage = nil
	collector.stageErr = errors.New("sandbox stage failed")
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Equal(t, 1, collector.stageCalls)
	require.Contains(t, answer, "未能确认本轮成品已安全保存")
	require.Contains(t, answer, "未发送附件")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Empty(t, rows)
	_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.Error(t, err)
	require.Empty(t, f.transport.sent)
}

func TestIMProjectPartialStageFailureCommitsOnlyVerifiedOutputs(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	collector.stage = nil
	collector.stageErr = errors.New("sandbox stage failed")
	ctx, answer, err := f.service.finishIMProjectTurn(
		ctx, &fakeProjectTurnSession{log: log}, msg, "done",
	)
	require.NoError(t, err)
	require.Contains(t, answer, "已保存 1 份原件")
	require.Contains(t, answer, "部分成品未能确认保存")

	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 1)
	_ = f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	msg.IsCompleted = true
	textArtifacts := f.service.persistIMDeliveredText(ctx, msg)
	recordOctoOutputs(ctx, msg, textArtifacts)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.savedBatch(), "only the verified text artifact becomes resendable")
	require.Empty(t, f.transport.sent)
}

func TestIMProjectCommitSuccessPersistsThenAllowsResend(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success)
	session := &fakeProjectTurnSession{log: log}
	ctx, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	require.Zero(t, session.bindCalls, "save-only outputs must not be bound or sent")
	require.Zero(t, session.verifyCalls)
	staged, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, "revision-1", staged.ProjectRevision,
		"the output pointer must be bound to the committed project revision before finalization")
	var rows []types.MessageArtifactRecord
	require.NoError(t, f.service.db.Find(&rows).Error)
	require.Len(t, rows, 2)
	require.Empty(t, f.transport.sent, "first slice persists and offers resend without external send")
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.savedBatch(), "after finalization the saved project outputs are resendable")
	require.False(t, item.Staged)
	require.Equal(t, "revision-1", item.ProjectRevision)
}

func projectReportManifest(t *testing.T, messageID string) *appservice.WorkspaceManifest {
	t.Helper()
	hash := sha256.Sum256([]byte("report"))
	return &appservice.WorkspaceManifest{
		RevisionID: "revision-1",
		WorkspaceCommit: appservice.WorkspaceCommit{
			TurnID: messageID,
			Files: []appservice.WorkspaceFile{{
				FileID: "pf-report", Path: "report.pdf", Kind: "file",
				Resource: "report.pdf", SHA256: hex.EncodeToString(hash[:]), Size: int64(len("report")),
			}},
		},
	}
}

func TestIMProjectAutoDeliveryBindsExactMembersThenFinalizes(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	manifest := projectReportManifest(t, msg.ID)
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: manifest, finishChanged: true,
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)
	require.Equal(t, 1, session.bindCalls,
		"only the exact revision member report.pdf may be bound")
	require.Len(t, session.bindRecords, 1)
	bind := session.bindRecords[0]
	require.Equal(t, "revision-1", bind.RevisionID)
	require.Equal(t, msg.ID, bind.MessageID)
	require.Equal(t, 1, bind.Index, "text artifact precedes the sandbox artifact")
	require.Equal(t, manifest.Files[0].SHA256, bind.Digest)
	require.GreaterOrEqual(t, session.verifyCalls, 1)
	require.Len(t, f.transport.sent, 2, "the exact member and the derived text both deliver")
	require.Equal(t, []string{
		req.msg.MessageID + "/draft.txt", req.msg.MessageID + "/report.pdf",
	}, f.transport.target)
	require.Contains(t, answer, "已发送文件")
	require.Len(t, msg.Artifacts, 2)

	staged, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, staged.ProjectBound)
	require.Equal(t, "revision-1", staged.ProjectRevision)
	require.Equal(t, []string{"sent", "sent"}, staged.States)
	require.True(t, staged.Staged)

	finalized := f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	require.Equal(t, answer, finalized)
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.False(t, item.Staged)
	require.False(t, item.Uncertain)
	require.True(t, item.ProjectBound)
	require.Equal(t, "revision-1", item.ProjectRevision)
	require.Equal(t, []string{"sent", "sent"}, item.States)
	require.Len(t, f.transport.sent, 2, "final message persistence must not resend")
}

func TestIMProjectStopUnconfirmedSuppressesAutoDelivery(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: projectReportManifest(t, msg.ID), finishChanged: true,
		finishErr: errors.New("docker stop unconfirmed"),
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "沙箱停止未确认")
	require.Contains(t, answer, "暂未外发")
	require.Zero(t, session.bindCalls)
	require.Zero(t, session.verifyCalls)
	require.Zero(t, f.transport.attempts)
	require.Len(t, f.transport.sent, 0)
	require.Equal(t, 1, collector.persistText)
	require.Equal(t, 1, collector.persistBinary)

	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"saved", "saved"}, item.States)
	require.Equal(t, "revision-1", item.ProjectRevision)
	require.True(t, item.savedBatch())
}

func TestIMProjectBindFailureBlocksAllAutoDelivery(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: projectReportManifest(t, msg.ID), finishChanged: true,
		bindErr: errors.New("delivery association unavailable"),
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "结论保留。文件已发送。[下载](sandbox:report.pdf)")
	require.NoError(t, err)
	require.Contains(t, answer, "结论保留")
	require.NotContains(t, answer, "sandbox:")
	require.NotContains(t, answer, "已发送")
	require.Contains(t, answer, "项目已保存")
	require.Contains(t, answer, "未发送附件")
	require.Equal(t, 1, session.bindCalls)
	require.Zero(t, f.transport.attempts)
	require.Empty(t, f.transport.sent)

	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"saved", "saved"}, item.States)
	require.True(t, item.savedBatch())
}

func TestIMProjectVerifyDeliveryFailureBlocksAllAutoDelivery(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: projectReportManifest(t, msg.ID), finishChanged: true,
		verifyErr: errors.New("project source revoked"),
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Contains(t, answer, "复核未通过")
	require.Contains(t, answer, "未发送附件")
	require.Equal(t, 1, session.bindCalls)
	require.GreaterOrEqual(t, session.verifyCalls, 1)
	require.Zero(t, f.transport.attempts)
	require.Empty(t, f.transport.sent)

	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, []string{"saved", "saved"}, item.States)
	require.True(t, item.savedBatch())
}

func TestIMProjectUnknownReceiptStopsAndNeverReplays(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	f.transport.sendErr = errors.New("network outcome unknown")
	session := &fakeProjectTurnSession{
		log: log, finishReceipt: projectReportManifest(t, msg.ID), finishChanged: true,
	}

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "分析结果。[下载](sandbox:draft.txt) [下载](sandbox:report.pdf) sandbox:report.pdf")
	require.NoError(t, err)
	require.NotContains(t, answer, "sandbox:")
	require.Contains(t, answer, "分析结果")
	require.Contains(t, answer, "其余 1 份附件")
	require.Contains(t, answer, "发送状态未知")
	require.Equal(t, 1, f.transport.attempts, "an unknown receipt must stop the remaining batch")
	require.Empty(t, f.transport.sent)

	msg.IsCompleted = true
	finalized := f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	require.Equal(t, answer, finalized)
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.Uncertain)
	require.Equal(t, []string{"unknown", "saved"}, item.States)
	require.False(t, item.savedBatch())

	// Re-running finalization or output indexing after the unknown outcome
	// must reconcile the durable pointer without producing another send.
	f.service.finalizeIMArtifacts(ctx, msg, answer, true)
	recordOctoOutputs(ctx, msg, nil)
	require.Equal(t, 1, f.transport.attempts)
	require.Empty(t, f.transport.sent)
}

func TestIMProjectNoChangeAssociatesDerivedOutputsWithCurrentHead(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectDeliveryContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	session := &fakeProjectTurnSession{
		log: log, noChange: true, headRevision: "revision-head",
		proof: appservice.IMProjectOutputProof{
			ProjectSourceDigest: goalDigest([]byte("turn-2")),
			ProjectSourceRefs:   []types.WorkspaceSourceRef{{KnowledgeID: "new-doc"}},
		},
	}
	runtime := &fakeProjectTurnRuntime{log: log}
	f.service.projectTurns = runtime

	ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Zero(t, session.bindCalls, "no new revision means no new member binding")
	require.GreaterOrEqual(t, session.verifyCalls, 1)
	require.NotEmpty(t, session.verifyRevisions)
	for _, revision := range session.verifyRevisions {
		require.Equal(t, "revision-head", revision)
	}
	require.Len(t, f.transport.sent, 2)
	require.Contains(t, answer, "已发送文件")

	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.ProjectBound)
	require.Equal(t, "revision-head", item.ProjectRevision)
	require.True(t, item.ProjectHeadOnly)
	require.Equal(t, session.proof, item.IMProjectOutputProof)
	require.NoError(t, f.service.verifyProjectOutputPointer(ctx, item))
	require.Equal(t, session.proof, runtime.verifiedProof)
	item.ProjectSourceDigest = ""
	require.ErrorIs(t, f.service.verifyProjectOutputPointer(ctx, item), ErrScopeDenied)
	require.Equal(t, []string{"sent", "sent"}, item.States)
}

func TestIMProjectNoRevisionOutputsExplicitlyRejectResend(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, _, log := projectOutputContext(t, f)
	result, err := octobusiness.NewFileDeliveryTool().Execute(
		ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
	)
	require.NoError(t, err)
	require.True(t, result.Success, result.Error)
	session := &fakeProjectTurnSession{log: log, noChange: true, headRevision: ""}

	ctx, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
	require.NoError(t, err)
	require.Empty(t, f.transport.sent)
	msg.IsCompleted = true
	recordOctoOutputs(ctx, msg, nil)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.True(t, item.ProjectBound)
	require.Empty(t, item.ProjectRevision)
	require.False(t, item.savedBatch(), "a project output with no provable head must not be resendable")
	require.ErrorIs(t, f.service.verifyProjectOutputRevision(ctx, "", msg.ID, true, false), ErrScopeDenied)
}

func TestIMProjectLegacyPointerWithoutRevisionVerifiesOrBlocks(t *testing.T) {
	log := &projectOrderLog{}
	runtime := &fakeProjectTurnRuntime{log: log}
	service := &Service{projectTurns: runtime}
	ctx := projectMainContext()
	require.NoError(t, service.verifyProjectOutputRevision(ctx, "", "assistant-old", false, false))
	require.Equal(t, 1, runtime.verifyCalls)
	require.Equal(t, "assistant-old", runtime.verifyMessage)
	require.False(t, runtime.verifyBound)
	require.False(t, runtime.verifyHeadOnly)

	runtime.verifyErr = errors.New("no committed project receipt")
	require.ErrorIs(t, service.verifyProjectOutputRevision(ctx, "", "assistant-old", false, false), ErrScopeDenied)
	require.ErrorIs(t, service.verifyProjectOutputRevision(ctx, "", "assistant-new", true, true), ErrScopeDenied)
	require.True(t, runtime.verifyBound)
	require.True(t, runtime.verifyHeadOnly)
}

func TestIMProjectReportSinkDoesNotSendBeforeCommit(t *testing.T) {
	for _, saveOnly := range []bool{true, false} {
		name := "deferred"
		if saveOnly {
			name = "save-only"
		}
		t.Run(name, func(t *testing.T) {
			f := newResendFixture(t)
			setup := projectDeliveryContext
			if saveOnly {
				setup = projectOutputContext
			}
			ctx, _, _, collector, _ := setup(t, f)
			directSends := 0
			sink := f.service.projectAwareReportSink(func(context.Context, *OctoReportArtifact) error {
				directSends++
				return nil
			})
			err := sink(ctx, &OctoReportArtifact{
				Name: "issues.md", Content: "project report", ContentType: "text/markdown",
			})
			var deferred teamFileDeferred
			require.ErrorAs(t, err, &deferred,
				"a project turn must not report a committed save before the revision exists")
			require.Zero(t, directSends, "a project turn must not send a report before project save")
			require.Empty(t, f.transport.sent)
			require.Zero(t, collector.persistText)
			require.Zero(t, collector.persistBinary)

			var stage *imProjectOutputStage
			if st := imTurnStateFromContext(ctx); st != nil {
				stage = st.projectOutputStage
			}
			require.NotNil(t, stage)
			stage.mu.Lock()
			require.Len(t, stage.text, 1)
			require.Equal(t, "issues.md", stage.text[0].Name)
			require.Equal(t, "project report", stage.text[0].Content)
			stage.mu.Unlock()
			var rows []types.MessageArtifactRecord
			require.NoError(t, f.service.db.Find(&rows).Error)
			require.Empty(t, rows, "report bytes must stay in memory until the project commits")
		})
	}
}

func TestFinishIMProjectTurnIncompleteResumeProof(t *testing.T) {
	incompleteProof := func() *types.ResultSourceProof {
		return &types.ResultSourceProof{
			Version:   types.ResultSourceProofVersion,
			Complete:  false,
			Authority: types.SourceProofAuthorityRuntime,
		}
	}

	t.Run("text-only unchanged turn succeeds without aborting answer", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectOutputContextFor(t, f, "请根据知识库和 Wiki 说明该标签的适用范围")
		ctx = projectNativeContext(ctx)
		msg.ExecutionContext.ResultSourceProof = incompleteProof()
		session := &fakeProjectTurnSession{log: log, noChange: true}

		_, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "完整回答内容")
		require.NoError(t, err)
		require.Equal(t, "完整回答内容", answer)
		require.True(t, session.finished)
		require.False(t, session.aborted)
	})

	t.Run("staged output turn succeeds when ResultSourceProof is incomplete (e.g. multi-agent Wiki children)", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectDeliveryContext(t, f)
		msg.ExecutionContext.ResultSourceProof = incompleteProof()
		result, err := octobusiness.NewFileDeliveryTool().Execute(
			ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
		)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		session := &fakeProjectTurnSession{
			log:           log,
			finishReceipt: projectReportManifest(t, msg.ID),
			finishChanged: true,
		}

		_, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
		require.NoError(t, err)
		require.True(t, session.finished)
		require.False(t, session.aborted)
	})

	t.Run("tampered non-runtime authority proof still fails closed", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectDeliveryContext(t, f)
		msg.ExecutionContext.ResultSourceProof = &types.ResultSourceProof{
			Version:   types.ResultSourceProofVersion,
			Complete:  true,
			Authority: types.SourceProofAuthorityUser,
		}
		result, err := octobusiness.NewFileDeliveryTool().Execute(
			ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
		)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		session := &fakeProjectTurnSession{log: log, noChange: true}

		_, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
		require.ErrorIs(t, err, ErrScopeDenied)
		require.True(t, session.aborted)
		require.False(t, session.finished)
		require.Empty(t, f.transport.sent)
	})

	t.Run("mutation turn receives finish revocation error and fails closed", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectOutputContextFor(t, f, "请帮我检查并说明情况")
		ctx = projectNativeContext(ctx)
		msg.ExecutionContext.ResultSourceProof = incompleteProof()
		session := &fakeProjectTurnSession{
			log:       log,
			finishErr: errors.Join(appservice.ErrWorkspaceUnavailable, ErrScopeDenied),
		}

		_, _, err := f.service.finishIMProjectTurn(ctx, session, msg, "draft answer")
		require.ErrorIs(t, err, ErrScopeDenied)
		require.ErrorIs(t, err, appservice.ErrWorkspaceUnavailable)
		require.True(t, session.aborted)
		require.False(t, session.finished)
	})

	t.Run("text-only unchanged turn still honors revoked source proof check", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectOutputContextFor(t, f, "查一下知识库")
		ctx = projectNativeContext(ctx)
		msg.ExecutionContext.ResultSourceProof = incompleteProof()
		ctx, _ = withIMSourceProof(ctx, func(context.Context, types.References, string) error {
			return errors.New("source revoked")
		})
		session := &fakeProjectTurnSession{log: log, noChange: true}

		_, _, err := f.service.finishIMProjectTurn(ctx, session, msg, "完整回答内容")
		require.ErrorIs(t, err, ErrScopeDenied)
		require.True(t, session.aborted)
		require.False(t, session.finished)
	})

	t.Run("staged output turn succeeds when ProjectSourceProof is complete despite incomplete ResultSourceProof", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectDeliveryContext(t, f)
		ctx, srcProof := withIMSourceProof(ctx, func(context.Context, types.References, string) error {
			return nil
		})
		msg.ExecutionContext.ResultSourceProof = incompleteProof()
		srcProof.recordProjectProof(&types.ResultSourceProof{
			Version:   types.ResultSourceProofVersion,
			Complete:  true,
			Authority: types.SourceProofAuthorityRuntime,
		})
		result, err := octobusiness.NewFileDeliveryTool().Execute(
			ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
		)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		session := &fakeProjectTurnSession{
			log:           log,
			finishReceipt: projectReportManifest(t, msg.ID),
			finishChanged: true,
		}

		_, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
		require.NoError(t, err)
		require.True(t, session.finished)
		require.False(t, session.aborted)
	})

	t.Run("staged output turn succeeds when ProjectSourceProof has Complete=false without revoked sources", func(t *testing.T) {
		f := newResendFixture(t)
		ctx, _, msg, _, log := projectDeliveryContext(t, f)
		ctx, srcProof := withIMSourceProof(ctx, func(context.Context, types.References, string) error {
			return nil
		})
		msg.ExecutionContext.ResultSourceProof = &types.ResultSourceProof{
			Version:   types.ResultSourceProofVersion,
			Complete:  true,
			Authority: types.SourceProofAuthorityRuntime,
		}
		srcProof.recordProjectProof(incompleteProof())
		result, err := octobusiness.NewFileDeliveryTool().Execute(
			ctx, json.RawMessage(`{"name":"draft.txt","content":"hello"}`),
		)
		require.NoError(t, err)
		require.True(t, result.Success, result.Error)
		session := &fakeProjectTurnSession{
			log:           log,
			finishReceipt: projectReportManifest(t, msg.ID),
			finishChanged: true,
		}

		_, _, err = f.service.finishIMProjectTurn(ctx, session, msg, "done")
		require.NoError(t, err)
		require.True(t, session.finished)
		require.False(t, session.aborted)
	})
}

func TestOctoWorkspaceTurnSaveAndRevocation(t *testing.T) {
	for _, tc := range []struct {
		name    string
		failure error
		notice  string
	}{
		{"capacity", sandbox.ErrIMProjectCapacity, "容量"},
		{"conflict", appservice.ErrWorkspaceConflict, "冲突"},
		{"scope", ErrScopeDenied, ""},
		{"sandbox", types.ErrIMSandboxDenied, ""},
		{"source", errors.Join(appservice.ErrWorkspaceUnavailable, appservice.ErrWorkspaceSourceProvenance), ""},
		{"completion", event.ErrCompletionEvidence, ""},
		{"stop", context.Canceled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, _, msg, collector, log := projectDeliveryContext(t, f)
			session := &fakeProjectTurnSession{log: log, finishErr: tc.failure}
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "已完成分析。")
			if tc.notice != "" {
				require.NoError(t, err)
				require.Contains(t, answer, "已完成分析。")
				require.Contains(t, answer, tc.notice)
				require.Contains(t, answer, "未发送附件")
				require.True(t, imTurnStateFromContext(ctx).projectDeliveryBlocked)
			} else {
				require.ErrorIs(t, err, tc.failure)
			}
			require.True(t, session.aborted)
			require.Zero(t, collector.persistBinary)
			require.Zero(t, f.transport.attempts)
		})
	}
}

func TestOctoWorkspaceTurnMirrorConflictAndPartialDelivery(t *testing.T) {
	f := newResendFixture(t)
	ctx, req, msg, collector, log := projectDeliveryContext(t, f)
	second := makeTestArtifact("other.pdf", []byte("second"))
	collector.stage = append(collector.stage, appservice.StagedIMArtifact{FileName: second.FileName, FileSize: second.FileSize, SourcePath: "/workspace/output/other.pdf", ContentHash: second.ContentHash, Data: []byte("second")})
	f.files.files["other.pdf"] = []byte("second")
	delete(f.files.files, "report.pdf")
	turn := newContinuityTurn(log, msg.ID, "rev")
	turn.fail = true
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "分析结论保留")
	require.NoError(t, err)
	require.Contains(t, answer, "分析结论保留")
	require.Contains(t, answer, "项目副本")
	require.Contains(t, answer, "发送失败：report.pdf")
	require.Contains(t, answer, "已发送文件：other.pdf")
	require.Equal(t, 1, f.transport.attempts)
	item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
	require.NoError(t, err)
	require.Equal(t, "rev", item.ProjectRevision)
	require.Equal(t, []string{"failed", "sent"}, item.States)
}

func TestOctoWorkspaceTurnDeniedAtRegistrationOrSend(t *testing.T) {
	for _, stage := range []string{"evidence", "registration", "verification", "send"} {
		t.Run(stage, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, _, msg, collector, log := projectDeliveryContext(t, f)
			session := &fakeProjectTurnSession{log: log}
			switch stage {
			case "evidence":
				ctx = event.WithCompletionEvidence(ctx)
				event.DenyCompletionEvidence(ctx)
			case "registration":
				collector.persistSandboxErr = types.ErrIMSandboxDenied
			case "verification":
				session.verifyErr = appservice.ErrWorkspaceSourceProvenance
			case "send":
				f.transport.sendErr = ErrScopeDenied
			}
			_, _, err := f.service.finishIMProjectTurn(ctx, session, msg, "private")
			require.Error(t, err)
			require.Empty(t, f.transport.sent)
			if stage != "send" {
				require.Zero(t, f.transport.attempts)
			}
			if stage == "evidence" {
				require.False(t, session.finished)
			}
		})
	}
}

// TestOctoWorkspaceTurnCopyDenialClosesRun covers both an explicit denial
// and an opaque authorization failure inside the registration transaction.
func TestOctoWorkspaceTurnCopyDenialClosesRun(t *testing.T) {
	for _, denial := range []error{ErrScopeDenied, appservice.ErrWorkspaceUnavailable} {
		t.Run(denial.Error(), func(t *testing.T) {
			ctx, f, turn, msg, tool := unifiedDeliveryContext(t)
			ctx = event.WithCompletionEvidence(ctx)
			result, err := tool.Execute(ctx, json.RawMessage(`{"workspace_path":"notes.md","workspace_revision":"revision-1"}`))
			require.NoError(t, err)
			require.True(t, result.Success)
			turn.bindErr = denial
			msg.Content = "private"
			out, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, msg.Content)
			require.NoError(t, err)
			require.Contains(t, answer, "成品登记未确认")
			require.NotContains(t, answer, "private")
			require.NotContains(t, msg.Content, "private")
			require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
			require.ErrorIs(t, event.CheckCompletionEvidence(out), event.ErrCompletionEvidence)
			require.Equal(t, 1, turn.bindCalls)
			require.Empty(t, msg.Artifacts)
			require.Zero(t, f.transport.attempts)
			b := imTurnStateFromContext(out).outputBinding
			_, err = b.findOutput(out, b.msg.MessageID)
			require.Error(t, err, "failed registration cannot expose a saved batch")
		})
	}
}

func TestOctoWorkspaceTurnSaveFailureRechecksInheritedSources(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, _, log := projectDeliveryContext(t, f)
	session := &fakeProjectTurnSession{log: log, headRevision: "prior", finishErr: appservice.ErrWorkspaceUnavailable}
	runtime := &fakeProjectTurnRuntime{log: log, verifyErr: appservice.ErrWorkspaceUnavailable}
	f.service.projectTurns = runtime
	_, answer, err := f.service.finishIMProjectTurn(ctx, session, msg, "private")
	require.ErrorIs(t, err, ErrScopeDenied)
	require.Empty(t, answer)
	require.Equal(t, "prior", runtime.verifyRevision)
	require.Empty(t, f.transport.sent)
}

// TestOctoWorkspaceTurnUnavailableBind checks direct and mirrored revision
// members. Both start with an unresolved receipt and must never become saved.
func TestOctoWorkspaceTurnUnavailableBind(t *testing.T) {
	for _, kind := range []string{"direct", "mirror"} {
		t.Run(kind, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, _, log := projectDeliveryContext(t, f)
			session := &fakeProjectTurnSession{log: log, finishReceipt: projectReportManifest(t, msg.ID), finishChanged: true}
			var turn appservice.IMProjectTurnSession = session
			if kind == "mirror" {
				mirror := newContinuityTurn(log, msg.ID, "revision-1")
				session = mirror.fakeProjectTurnSession
				turn = mirror
			}
			session.bindErr = errors.Join(errors.New("bind failed"), appservice.ErrWorkspaceUnavailable)
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "private")
			require.ErrorIs(t, err, appservice.ErrWorkspaceUnavailable)
			require.Empty(t, answer)
			require.Equal(t, 1, session.bindCalls)
			require.Zero(t, f.transport.attempts)
			item, err := req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.NoError(t, err)
			require.Equal(t, []string{"unknown"}, item.States)
			require.True(t, item.Staged)
			require.False(t, item.savedBatch())
		})
	}
}

// TestOctoWorkspaceTurnRegistrationRechecksText rejects an opaque permit
// failure and detects revocations masked by an otherwise ordinary write error.
func TestOctoWorkspaceTurnRegistrationRechecksText(t *testing.T) {
	for _, reason := range []string{"unavailable", "revision", "source", "grant"} {
		t.Run(reason, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, collector, log := projectDeliveryContext(t, f)
			runtime := &fakeProjectTurnRuntime{log: log}
			f.service.projectTurns = runtime
			collector.persistSandboxErr = errors.New("storage temporarily unavailable")
			switch reason {
			case "unavailable":
				collector.persistSandboxErr = appservice.ErrWorkspaceUnavailable
			case "revision":
				runtime.verifyErr = appservice.ErrWorkspaceUnavailable
			case "source":
				ctx, _ = withIMSourceProof(ctx, func(context.Context, types.References, string) error {
					if collector.persistBinary > 0 {
						return ErrScopeDenied
					}
					return nil
				})
			case "grant":
				grant, ok := types.IMSandboxGrantFromContext(ctx)
				require.True(t, ok)
				grant.Revalidate = func(context.Context) error {
					if collector.persistBinary > 0 {
						return types.ErrIMSandboxDenied
					}
					return nil
				}
				ctx = types.WithIMSandboxGrant(ctx, grant)
			}
			ctx, answer, err := f.service.finishIMProjectTurn(ctx, &fakeProjectTurnSession{log: log}, msg, "private")
			require.Equal(t, 1, collector.persistBinary)
			require.ErrorIs(t, err, ErrScopeDenied)
			require.Empty(t, answer)
			require.Zero(t, f.transport.attempts)
			_, err = req.octoBinding.findOutput(ctx, req.msg.MessageID)
			require.Error(t, err)
		})
	}
}

// TestOctoWorkspaceTurnRegistrationRechecksSelection revokes an explicit
// workspace selection while its registration is failing.
func TestOctoWorkspaceTurnRegistrationRechecksSelection(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, collector, log := projectDeliveryContext(t, f)
	collector.stage = nil
	f.service.projectTurns = &fakeProjectTurnRuntime{log: log}
	turn := &batchDeliveryFixture{newContinuityTurn(log, msg.ID, "revision"), map[string]int{}, "selected.md"}
	turn.bindErr = errors.New("registration interrupted")
	st := imTurnStateFromContext(ctx)
	require.NoError(t, st.projectOutputStage.addWorkspace(false, st.artifactTurn.snapshot, "selected.md", "", []byte("file")))
	ctx, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "private")
	require.NoError(t, err)
	require.Equal(t, 1, turn.bindCalls)
	require.Equal(t, 2, turn.checks["selected.md"])
	require.NotContains(t, answer, "private")
	require.ErrorIs(t, event.CheckCompletionEvidence(ctx), event.ErrCompletionEvidence)
	require.Zero(t, f.transport.attempts)
}

type matchingBaseMirror struct {
	*continuityTurn
	hash string
}

// HasBaseFile compares against a file that already existed before the turn.
func (m matchingBaseMirror) HasBaseFile(name, hash string) bool {
	return name == "report.pdf" && hash == m.hash
}

// TestOctoWorkspaceTurnUnchangedMirror trusts only an exact base match.
func TestOctoWorkspaceTurnUnchangedMirror(t *testing.T) {
	for _, matches := range []bool{true, false} {
		f := newResendFixture(t)
		ctx, _, msg, collector, log := projectDeliveryContext(t, f)
		turn := matchingBaseMirror{newContinuityTurn(log, msg.ID, "revision"), "different"}
		if matches {
			turn.hash = collector.stage[0].ContentHash
		}
		turn.noChange = true
		turn.headRevision = "base"
		turn.proof = appservice.IMProjectOutputProof{ProjectSourceDigest: goalDigest([]byte("proof"))}
		f.service.projectTurns = &fakeProjectTurnRuntime{log: log}
		_, answer, err := f.service.finishIMProjectTurn(ctx, turn, msg, "done")
		require.NoError(t, err)
		require.Equal(t, "report", turn.saved["report.pdf"])
		require.Len(t, f.transport.sent, 1)
		if matches {
			require.NotContains(t, answer, "项目副本未确认保存")
		} else {
			require.Contains(t, answer, "1 份成品的项目副本未确认保存")
		}
	}
}

func TestMirrorIMProjectOutputsPreservesCauseAndSkipsNonRevocationSandboxReject(t *testing.T) {
	f := newResendFixture(t)
	ctx, _, msg, _, log := projectDeliveryContext(t, f)
	files := []appservice.StagedIMArtifact{{FileName: "presentation.html", Data: []byte("<html>ok</html>")}}

	// Container loss must surface ErrIMWorkspaceContainerLost, never ErrScopeDenied.
	lostTurn := newContinuityTurn(log, msg.ID, "revision")
	lostTurn.mirrorErr = types.ErrIMWorkspaceContainerLost
	mirrored, err := mirrorIMProjectOutputs(ctx, lostTurn, nil, files)
	require.Nil(t, mirrored)
	require.ErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
	require.NotErrorIs(t, err, ErrScopeDenied)

	// Bare ErrIMSandboxDenied while live authorization holds must skip mirroring
	// that file instead of aborting the turn as scope_revoked.
	skipTurn := newContinuityTurn(log, msg.ID, "revision")
	skipTurn.mirrorErr = types.ErrIMSandboxDenied
	mirrored, err = mirrorIMProjectOutputs(ctx, skipTurn, nil, files)
	require.NoError(t, err)
	require.NotNil(t, mirrored)
	require.Empty(t, mirrored)

	// Real ErrScopeDenied must still fail closed.
	deniedTurn := newContinuityTurn(log, msg.ID, "revision")
	deniedTurn.mirrorErr = ErrScopeDenied
	mirrored, err = mirrorIMProjectOutputs(ctx, deniedTurn, nil, files)
	require.Nil(t, mirrored)
	require.ErrorIs(t, err, ErrScopeDenied)
}

func TestTeamPlanReadDistinguishesInternalCancelFromRealRevocation(t *testing.T) {
	cases := []struct {
		name       string
		stopReason string
		wantErr    error
	}{
		{name: "interrupted_is_not_revocation", stopReason: "interrupted", wantErr: errTeamPlanNotReady},
		{name: "deadline_is_not_revocation", stopReason: "deadline", wantErr: errTeamPlanNotReady},
		{name: "access_changed_is_revocation", stopReason: "access_changed", wantErr: ErrScopeDenied},
		{name: "user_stop_is_denied", stopReason: "user_stop", wantErr: ErrScopeDenied},
		{name: "admin_stop_is_denied", stopReason: "admin_stop", wantErr: ErrScopeDenied},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newResendFixture(t)
			ctx, req, msg, _, _ := projectDeliveryContext(t, f)
			team := &octoTeamTurn{guarded: true, assistantID: msg.ID, authorize: func(context.Context) error { return nil }}
			ctx = team.attach(ctx, req.octoBinding)
			c := types.ChannelCollaborationFromContext(ctx)
			p, ok := types.PrincipalFromContext(ctx)
			require.True(t, ok)
			raw, err := json.Marshal([]string{p.ID, c.Platform, c.ChannelID, c.SenderID, c.AccountID, c.ChatID, c.SubareaID, c.ScopeID, c.SessionID, msg.ID})
			require.NoError(t, err)
			scope := collaboration.Scope{ID: msg.ID, SessionID: c.SessionID, TenantID: c.TenantID, UserID: "imc:" + goalDigest(raw)[:32]}
			db := f.service.db
			require.NoError(t, db.AutoMigrate(&collaboration.Record{}, &collaboration.PayloadRecord{}, &collaboration.ChildRecord{}))
			store := collaboration.NewStore(db)
			require.NoError(t, store.Ensure(ctx, scope))
			require.NoError(t, store.Change(ctx, scope, func(g *collaboration.Group) error {
				g.LocalOwner = "owner"
				g.Status = "cancelled"
				g.StopReason = tc.stopReason
				return nil
			}))

			plan := &teamPlan{
				turn:    team,
				binding: req.octoBinding,
				message: msg.ID,
			}
			_, err = plan.read(ctx)
			require.ErrorIs(t, err, tc.wantErr)

			// For solo turns (0 subagents) whose unused group was internally
			// cancelled, projectDeliveryPlan must still allow delivery instead of
			// aborting with ErrScopeDenied ("相关资料或会话权限已变更").
			if errors.Is(tc.wantErr, errTeamPlanNotReady) {
				_, allowed, planErr := projectDeliveryPlan(ctx, msg)
				require.NoError(t, planErr)
				require.True(t, allowed)
			} else {
				_, allowed, planErr := projectDeliveryPlan(ctx, msg)
				require.ErrorIs(t, planErr, ErrScopeDenied)
				require.False(t, allowed)
			}
		})
	}
}
