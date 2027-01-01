package im

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	agenttools "github.com/Tencent/WeKnora/internal/agent/tools"
	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
)

type imArtifactCollector interface {
	SnapshotIM(
		context.Context,
		string,
		string,
		uint64,
		uint64,
		func(string) bool,
	) (*appservice.IMArtifactSnapshot, error)
	CollectIMWithSkipped(
		context.Context,
		*appservice.IMArtifactSnapshot,
		string,
		func(string, bool) appservice.IMArtifactSelection,
	) (types.MessageArtifacts, int, error)
	ValidateIM(context.Context, *appservice.IMArtifactSnapshot, bool) error
}

type imDeliveredTextCollector interface {
	PersistDeliveredText(
		context.Context, string, string, uint64, string, []byte, func(context.Context) error,
	) (types.MessageArtifact, error)
	DiscardDeliveredText(context.Context, string, types.MessageArtifact) error
}

// Save only files actually delivered in this turn, after rechecking the same
// principal and scope. Text delivery also works when the sandbox is unavailable.
func (s *Service) persistIMDeliveredText(ctx context.Context, msg *types.Message) []types.MessageArtifact {
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		return nil
	}
	st := imTurnStateFromContext(ctx)
	if st != nil && st.textOutput != nil {
		// The text sink already persisted the original bytes. A nil return
		// keeps post-send cleanup from reclaiming committed objects.
		if files, _ := textOutputSnapshot(ctx); len(files) > 0 && msg != nil {
			// Even an empty non-nil slice would delete all checkpointed rows.
			if !st.projectOutputCommitted {
				msg.Artifacts = nil
			}
		}
		return nil
	}
	if msg == nil || msg.ID == "" || msg.SessionID == "" {
		return nil
	}
	collector, ok := s.artifactCollector.(imDeliveredTextCollector)
	if !ok {
		return nil
	}
	port := s.businessPort()
	principal, ok := port.PrincipalFromContext(ctx)
	sessionID, sessionOK := types.SessionIDFromContext(ctx)
	if !ok || !sessionOK || sessionID != msg.SessionID || principal.TenantID == 0 {
		return nil
	}
	files, err := port.DeliveredTextFiles(ctx)
	if err != nil {
		return nil
	}
	var persisted []types.MessageArtifact
	for _, file := range files {
		name, content := file.Name, file.Content
		authorize := func(checkCtx context.Context) error {
			current, err := port.DeliveredTextFiles(checkCtx)
			if err != nil {
				return err
			}
			for _, item := range current {
				if item.Name == name && item.Content == content {
					return nil
				}
			}
			return ErrScopeDenied
		}
		artifact, err := collector.PersistDeliveredText(
			ctx, msg.SessionID, msg.ID, principal.TenantID, name, []byte(content), authorize,
		)
		if err != nil {
			logger.Warnf(ctx, "[IM] delivered text artifact was not recorded")
			continue
		}
		msg.Artifacts = append(msg.Artifacts, artifact)
		persisted = append(persisted, artifact)
	}
	// Text tools already have a delivery receipt. Checkpoint standalone text
	// exports before the normal assistant update so losing that update does not
	// also lose the only link to the delivered file.
	if len(persisted) > 0 && len(persisted) == len(msg.Artifacts) && !msg.IsFallback && msg.Role == "assistant" {
		if st != nil && st.outputBinding != nil {
			if err := st.outputBinding.commitOutputs(ctx, msg, persisted, true, true); err != nil {
				logger.Warnf(ctx, "[IM] Text output checkpoint unavailable; falling back to final message persistence")
			}
		}
	}
	return persisted
}

// A failed database write can have committed despite the error. Re-read the
// message before discarding any unreferenced objects; an uncertain read keeps
// them intact for resource reconciliation.
func (s *Service) cleanupIMDeliveredText(ctx context.Context, msg *types.Message, files []types.MessageArtifact) {
	collector, ok := s.artifactCollector.(imDeliveredTextCollector)
	if !ok || s.messageService == nil || len(files) == 0 {
		return
	}
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	stored, err := s.messageService.GetMessage(readCtx, msg.SessionID, msg.ID)
	if err != nil || stored == nil {
		logger.Warnf(ctx, "[IM] delivered artifact persistence outcome uncertain")
		return
	}
	for _, file := range files {
		found := false
		for _, item := range stored.Artifacts {
			if item.URL == file.URL {
				found = true
				break
			}
		}
		if !found && collector.DiscardDeliveredText(readCtx, msg.ID, file) != nil {
			logger.Warnf(ctx, "[IM] unreferenced delivered artifact cleanup failed")
		}
	}
}

// discardIMDeliveredArtifact is the adapter recovery hook for one message-owned
// artifact. It releases the shared resource binding and stored object through
// the same collector used for uncommitted delivered text.
func (s *Service) discardIMDeliveredArtifact(
	ctx context.Context, messageID string, artifact types.MessageArtifact,
) error {
	collector, ok := s.artifactCollector.(imDeliveredTextCollector)
	if !ok || collector == nil {
		return errors.New("IM delivered artifact cleanup unavailable")
	}
	return collector.DiscardDeliveredText(ctx, messageID, artifact)
}

var (
	imSandboxLink        = regexp.MustCompile(`(?i)!?\[([^\]\r\n]+)\]\(sandbox:([^\r\n)]+)\)`)
	imBareSandboxLink    = regexp.MustCompile(`(?i)sandbox:[^\s<>()]+`)
	imAnswerFileName     = regexp.MustCompile(`[\p{L}\p{N}_-][\p{L}\p{N}_.-]*\.[\p{L}\p{N}]{1,16}`)
	imPPTRequest         = regexp.MustCompile(`(?i)\bppt\b|幻灯片`)
	imCompoundClaim      = regexp.MustCompile(`(?:已经|已)(?:为您|为你|帮您|帮你|给您|给你)?(?:成功)?(?:生成|制作|完成)(?:并|后)?(?:已|成功)?(?:为您|为你|帮您|帮你|给您|给你)?(?:发送|投递)(?:了)?(?:文件|附件)?`)
	imGenerationClaim    = regexp.MustCompile(`(?:(?:已经|已)(?:为您|为你|帮您|帮你|给您|给你)?(?:成功)?(?:生成|制作|完成|做好)|(?:生成|制作)(?:成功|完成)|成功(?:为您|为你|帮您|帮你|给您|给你)?(?:生成|制作))`)
	imDownloadBeforeLink = regexp.MustCompile(`(?:请)?点击(?:下方|这里|此处|以下)?(?:链接)?下载[：: ]*$`)
	imDeliveryClaim      = regexp.MustCompile(`(?:文件|附件)(?:(?:已经|已)(?:为您|为你|帮您|帮你|给您|给你)?(?:成功)?(?:发送|投递)(?:成功|完成)?|` +
		`(?:发送|投递)(?:成功|完成)|成功(?:为您|为你|帮您|帮你|给您|给你)?(?:发送|投递))|(?:(?:已经|已)(?:为您|为你|帮您|帮你|给您|给你)?(?:成功)?|成功)(?:为您|为你|帮您|帮你|给您|给你)?(?:发送|投递)(?:了)?(?:文件|附件)`)
)

const (
	maxDirectIMArtifactFiles = 5
	maxIMBundleZipBytes      = 20 << 20
)

type imSandboxCall struct {
	toolName string
	args     map[string]any
}

type imArtifactTurn struct {
	outputs                   types.MessageArtifacts
	uncertain                 bool
	collector                 imArtifactCollector
	snapshot                  *appservice.IMArtifactSnapshot
	req                       *qaRequest
	fingerprint               string
	admittedScope             *ExecutionScope
	explicitRequest           bool
	initialInstruction        string
	saveOnly                  bool
	pendingMu                 sync.Mutex
	pendingCalls              map[string]imSandboxCall
	sandboxWriteInvoked       atomic.Bool
	sandboxOutputWriteInvoked atomic.Bool
	startErr                  error
}

func isIMSandboxWriteTool(toolName string) bool {
	switch toolName {
	case agenttools.ToolWriteSandboxFile,
		agenttools.ToolEditSandboxFile,
		agenttools.ToolShellExec,
		agenttools.ToolShellExecAsync,
		agenttools.ToolExecuteApprovedSkill:
		return true
	default:
		return false
	}
}

// Shell checks often reference output/ without producing a deliverable.
// Keep unknown commands conservative, and recognize writes in compound probes.
func imShellWritesOutput(cmd string) bool {
	cmd = strings.ReplaceAll(cmd, "2>/dev/null", "")
	cmd = strings.ReplaceAll(cmd, "2>&1", "")
	words := strings.FieldsFunc(cmd, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("\"'<>;|&=()", r)
	})
	if len(words) == 0 {
		return false
	}
	hasOutput := false
	writer := strings.Contains(cmd, ">")
	for _, word := range words {
		if word == "/workspace/output" || strings.HasPrefix(word, "/workspace/output/") ||
			strings.HasPrefix(word, "output/") || strings.HasPrefix(word, "./output/") {
			hasOutput = true
		}
		switch strings.TrimPrefix(strings.TrimPrefix(word, "/usr/bin/"), "/bin/") {
		case "tee", "cp", "mv", "touch", "mkdir", "rm", "python", "python3", "bash", "sh", "node":
			writer = true
		}
	}
	if !hasOutput {
		return false
	}
	switch path.Base(words[0]) {
	case "ls", "stat", "cat", "head", "tail", "wc", "file", "find", "test", "du", "which", "md5sum", "sha256sum":
		return writer
	default:
		return true
	}
}

func isIMSandboxOutputWriteArgs(toolName string, args map[string]interface{}) bool {
	switch toolName {
	case agenttools.ToolWriteSandboxFile, agenttools.ToolEditSandboxFile:
		rawPath, _ := args["path"].(string)
		if rawPath == "" {
			return false
		}
		clean := path.Clean(strings.TrimSpace(rawPath))
		return clean == "/workspace/output" || strings.HasPrefix(clean, "/workspace/output/") ||
			clean == "output" || strings.HasPrefix(clean, "output/")
	case agenttools.ToolShellExec, agenttools.ToolShellExecAsync:
		cmd, _ := args["command"].(string)
		return imShellWritesOutput(cmd)
	default:
		return false
	}
}

func hasIMSandboxWriteToolStep(steps types.AgentSteps) (sandboxWrite, sandboxOutputWrite bool) {
	for _, step := range steps {
		for _, tc := range step.ToolCalls {
			if tc.Result == nil || !tc.Result.Success {
				continue
			}
			name := tc.ExecutionName()
			if isIMSandboxWriteTool(name) {
				sandboxWrite = true
			}
			if isIMSandboxOutputWriteArgs(name, tc.ExecutionArgs()) {
				sandboxOutputWrite = true
			}
		}
	}
	return sandboxWrite, sandboxOutputWrite
}

func markIMSandboxWriteToolCall(ctx context.Context, data event.AgentToolCallData) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.artifactTurn == nil || data.ToolCallID == "" || !isIMSandboxWriteTool(data.ToolName) {
		return
	}
	t := st.artifactTurn
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	if t.pendingCalls == nil {
		t.pendingCalls = make(map[string]imSandboxCall)
	}
	t.pendingCalls[data.ToolCallID] = imSandboxCall{toolName: data.ToolName, args: maps.Clone(data.Arguments)}
}

func markIMSandboxWriteToolResult(ctx context.Context, data event.AgentToolResultData) {
	st := imTurnStateFromContext(ctx)
	if st == nil || st.artifactTurn == nil {
		return
	}
	t := st.artifactTurn
	t.pendingMu.Lock()
	defer t.pendingMu.Unlock()
	call, ok := t.pendingCalls[data.ToolCallID]
	delete(t.pendingCalls, data.ToolCallID)
	if !ok || !data.Success {
		return
	}
	t.sandboxWriteInvoked.Store(true)
	if isIMSandboxOutputWriteArgs(call.toolName, call.args) {
		t.sandboxOutputWriteInvoked.Store(true)
	}
}

// ConfigureArtifactCollector is called before channels start. The collector is
// shared with Web; it is only used for explicitly authorized Octo requests.
func (s *Service) ConfigureArtifactCollector(collector *appservice.ArtifactCollector) {
	if collector != nil {
		s.artifactCollector = collector
	}
}

func (s *Service) beginIMArtifactTurn(ctx context.Context, req *qaRequest) context.Context {
	ctx = withOctoBusinessPort(ctx, s.octoBusiness)
	if req == nil || req.channel == nil || req.channel.Platform != "octo" {
		return ctx
	}
	if req.msg == nil {
		return withIMTurnState(ctx, func(s *imTurnState) {
			s.octoArtifactGuard = true
		})
	}
	if req.scope != nil {
		ctx = types.WithIMAttachmentLimit(ctx, req.scope.EffectiveMaxAttachmentBytes())
	}
	if req.scope != nil && req.scope.AllowFileDelivery && req.teamFollowup == nil && hasOutputBinding(req) {
		// The sandbox admission carries execution capabilities. Bind the
		// independent delivery bit here only for the original parent turn,
		// using its server-issued scope and the exact admission barrier.
		if grant, ok := types.IMSandboxGrantFromContext(ctx); ok && req.ctx != nil {
			initial, issued := types.IMSandboxGrantFromContext(req.ctx)
			st := imTurnStateFromContext(ctx)
			if issued && st != nil && st.outputBinding == req.octoBinding &&
				initial.TurnBarrier == grant.TurnBarrier && initial.AllowFileDelivery == grant.AllowFileDelivery &&
				grant.SessionID == req.octoBinding.sessionID && grant.TenantID == req.octoBinding.tenantID &&
				grant.AgentID == req.octoBinding.agentID && grant.Revalidate(ctx) == nil {
				grant.AllowFileDelivery = req.scope.AllowFileDelivery
				ctx = types.WithIMSandboxGrant(ctx, grant)
			}
		}
		ctx = appservice.WithIMSessionArtifactVerifier(ctx, func(call context.Context, row types.MessageArtifactRecord) error {
			return s.verifyIMArtifactRead(call, req, row)
		})
	}
	requestText := imPPTRequest.ReplaceAllString(imQuestionText(req.msg), "pptx")
	prohibited := types.ExplicitlyProhibitsFileDelivery(requestText) || req.msg.PrivateOriginalReply()
	ctx = withIMTurnState(ctx, func(st *imTurnState) {
		st.hasProhibitPersistence = true
		st.prohibitPersistence = st.prohibitPersistence || types.ExplicitlyProhibitsPersistence(requestText)
		st.prohibitFileDelivery = st.prohibitFileDelivery || prohibited
		if req.channel != nil && req.channel.isOcto() && st.richMedia == nil {
			st.richMedia = &imRichMediaPending{}
		}
	})
	saveOnly := types.WantsFileSaveOnly(requestText)
	explicitRequest := saveOnly || types.WantsFileDelivery(requestText)
	if req.scope == nil || !req.scope.AllowFileDelivery || req.session == nil ||
		req.agent == nil || (prohibited && !saveOnly) {
		return withIMTurnState(ctx, func(s *imTurnState) {
			s.octoArtifactGuard = true
			s.saveOnly = saveOnly
			s.hasSaveOnly = true
			s.fileRequest = explicitRequest
		})
	}
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	hasSandbox := ok && grant.SessionID == req.session.ID && grant.TenantID == req.session.TenantID
	if !hasSandbox && !saveOnly {
		// Text delivery does not require a sandbox; do not turn a successful
		// text export into a misleading sandbox error when no grant exists.
		return withIMTurnState(ctx, func(s *imTurnState) {
			s.octoArtifactGuard = true
			s.saveOnly = saveOnly
			s.hasSaveOnly = true
			s.fileRequest = explicitRequest
		})
	}
	var instruction string
	// Project-only turns can stage text but never collect sandbox outputs.
	collectOutputs := hasSandbox && (!grant.AllowProject || grant.AllowShell || grant.AllowSkills)
	if explicitRequest && collectOutputs && !saveOnly {
		instruction = "文件请求：使用已授权的工具实际生成全部用户要求的文件，所有成品文件统一放入 /workspace/output/（不要留在 /workspace 根目录或 /tmp）；" +
			"若需要生成多个文件或复杂文档（如 HTML + PPTX），优先编写生成脚本通过 shell_exec 一次性产出，并在结束前核对 /workspace/output/ 中每个成品均存在且非空。" +
			"在最终答复中列出准确文件名。系统将在本轮按授权自动收集并投递（Octo 服务端不直接支持的格式会自动打包为 ZIP 投递），sandbox: 链接不是 Octo 下载地址。" +
			"不得把计划、命令或未确认的投递说成成功；如生成失败请说明实际工具结果。"
	} else if saveOnly {
		instruction = "文件请求：用 deliver_text_file 逐个暂存文本文件。本轮禁止发送、上传分享或生成下载链接，保存结果由系统确认。"
		if collectOutputs {
			instruction += "沙箱生成的成品放入 /workspace/output/ 并核对文件非空，不要重复生成已暂存的文件。"
		}
	} else if collectOutputs {
		instruction = "若本轮经多轮上下文确认需生成文件交付，请将成品统一放入 /workspace/output/ 并在结束前核对非空，切勿虚报投递结果。"
	}
	admittedScope, scopeErr := req.scope.ValidateAndClone()
	t := &imArtifactTurn{
		collector:          s.artifactCollector,
		req:                req,
		admittedScope:      admittedScope,
		fingerprint:        scopeFingerprint(req.scope),
		explicitRequest:    explicitRequest,
		initialInstruction: instruction,
		saveOnly:           saveOnly,
	}
	if scopeErr != nil {
		t.startErr = scopeErr
	} else if hasSandbox {
		if t.collector == nil {
			t.startErr = errors.New("artifact collection unavailable")
		} else if err := t.authorize(ctx); err != nil {
			t.startErr = err
		} else {
			t.snapshot, t.startErr = t.collector.SnapshotIM(
				ctx, req.session.ID, grant.ConfigID, req.session.TenantID, grant.TenantID,
				func(relative string) bool {
					return types.MentionsArtifactName(req.msg.Content, relative) ||
						types.MentionsArtifactName(req.msg.Content, path.Base(relative))
				},
			)
		}
	}
	return withIMTurnState(ctx, func(s *imTurnState) {
		s.octoArtifactGuard = true
		s.saveOnly = saveOnly
		s.hasSaveOnly = true
		s.fileRequest = explicitRequest
		if instruction != "" {
			s.executionContext = strings.TrimSpace(s.executionContext + "\n\n" + instruction)
		}
		s.artifactTurn = t
	})
}

// Only a successful Begin establishes persistence. Preserve other channel
// guidance appended before or after the initial output instruction.
func (st *imTurnState) useProjectDeliveryInstruction(ctx context.Context, grant types.IMSandboxGrant, legacyLayout bool) {
	t := st.artifactTurn
	if t == nil || !grant.AllowFileDelivery || st.saveOnly || st.prohibitPersistence || st.prohibitFileDelivery || st.privateOriginalTurn {
		return
	}
	location := "直接在 /workspace/"
	if legacyLayout {
		location = "在 /workspace/project/"
	}
	maxProj, maxFile := effectiveIMProjectLimits(ctx)
	maxAttach := effectiveIMAttachmentBytes(ctx)
	instruction := fmt.Sprintf(
		"会话工作区启用时，%s 编辑和保存持久化文件（单文件 %d MiB，总计 %d MiB（受持久化策略约束），模型直读 8 MiB），Shell 和技能也遵循本轮布局。"+
			"/workspace/input/ 只读，输入、.skills/、/tmp/ 和 /workspace/tmp/ 不跨轮保留。"+
			"仅在用户明确要求发送时使用 deliver_artifact(workspace_path=...)，历史版本先用 list_sandbox_files(path=文件路径, include_versions=true) 查询准确的 workspace_revision，找不到时不可改发最新版。"+
			"单附件上限 %d MiB，超限文件保存后可登录网页版会话工作区下载，或拆分、压缩后再发送。暂存后等待系统回执，勿重复投递。",
		location, maxFile>>20, maxProj>>20, maxAttach>>20,
	)
	if grant.AllowShell || grant.AllowSkills {
		instruction += "旧技能仍可使用 /workspace/output/ 自动收集。"
	}
	if t.initialInstruction != "" {
		if i := strings.LastIndex(st.executionContext, t.initialInstruction); i >= 0 {
			st.executionContext = st.executionContext[:i] + instruction + st.executionContext[i+len(t.initialInstruction):]
			return
		}
	}
	st.executionContext = strings.TrimSpace(st.executionContext + "\n\n" + instruction)
}

func (t *imArtifactTurn) authorize(ctx context.Context) error {
	if err := authorizeOctoTaskSideEffect(ctx); err != nil {
		return ErrScopeDenied
	}
	if event.CheckCompletionEvidence(ctx) != nil {
		return ErrScopeDenied
	}
	if err := types.CheckOriginalInputs(ctx); err != nil {
		return ErrScopeDenied
	}
	if t.req.octoBinding != nil {
		if _, err := t.req.octoBinding.recheck(ctx); err != nil {
			return err
		}
		if t.admittedScope != nil && !t.admittedScope.AllowFileDelivery {
			return ErrScopeDenied
		}
		return nil
	}
	current, err := authorizeExecution(ctx, t.req.adapter, t.req.channel, t.req.msg)
	if err != nil || current == nil || !current.AllowFileDelivery ||
		!current.coversAdmission(t.admittedScope, t.fingerprint) {
		return ErrScopeDenied
	}
	return nil
}

// Report the same verified prefix and suffix that recordOctoOutputs will finalize.
// Never derive a saved name, count or expiry from the model's answer.
func savedOutputAnswer(ctx context.Context, msg *types.Message, partial bool, unverified ...string) string {
	failed := func() string {
		reportOutput(ctx, OutputProgress{SaveFailed: true})
		return "未能确认本轮成品已安全保存，未发送附件。"
	}
	st := imTurnStateFromContext(ctx)
	var b *octoExecutionBinding
	if st != nil {
		b = st.outputBinding
	}
	files, uncertain := currentOctoOutputs(ctx)
	if b == nil || msg == nil || msg.SessionID != b.sessionID || msg.IsFallback || msg.Role != "assistant" ||
		uncertain || len(files) == 0 {
		return failed()
	}
	item, err := b.findOutput(ctx, b.msg.MessageID)
	if err != nil || item.Message != msg.ID || item.Version != outputVersion(files) || !item.Staged {
		return failed()
	}
	if _, err := b.recheck(ctx); err != nil {
		return failed()
	}
	names := make([]string, 0, len(files))
	for _, file := range files {
		names = append(names, safeIMOutputName(file.FileName))
	}
	result := fmt.Sprintf("已保存 %d 份原件，按要求未发送附件：%s。原会话取件期限至%s。",
		len(files), strings.Join(names, "、"), time.Unix(item.Expires, 0).UTC().Format("2006-01-02 15:04 UTC"))
	if st != nil && st.projectDeferredDelivery {
		if !st.saveOnly {
			result = fmt.Sprintf("项目已保存；本轮暂未外发 %d 份成品原件：%s。原会话取件期限至%s。",
				len(files), strings.Join(names, "、"), time.Unix(item.Expires, 0).UTC().Format("2006-01-02 15:04 UTC"))
		}
		result += "如需发送，请回复“重发文件”。"
	}
	if st != nil && st.textOutput != nil {
		stage := st.textOutput
		stage.mu.Lock()
		unverified = append(unverified, stage.unverified...)
		stage.mu.Unlock()
	}
	if partial {
		reportOutput(ctx, OutputProgress{SaveFailed: true})
	}
	if len(unverified) > 0 {
		result += "未能确认保存：" + strings.Join(unverified, "、") + "。"
	} else if partial {
		result += "部分成品未能确认保存。"
	}
	return result
}

// finishIMArtifactTurn delivers selected files verified as changed during this turn.
func (s *Service) finishIMArtifactTurn(ctx context.Context, msg *types.Message, answer string) string {
	st := imTurnStateFromContext(ctx)
	if st != nil && st.knowledgeDelivery != nil {
		if status := st.knowledgeDelivery.status(); status != "" {
			return status
		}
	}
	var t *imArtifactTurn
	var saveOnly bool
	if st != nil {
		t = st.artifactTurn
		saveOnly = st.saveOnly
		if stage := st.textOutput; stage != nil && !saveOnly {
			stage.mu.Lock()
			held := stage.heldByTool
			stage.mu.Unlock()
			if held {
				saveOnly = true
				if t != nil {
					t.saveOnly = true
				}
				ctx = withHeldOutputReceipt(ctx)
			}
		}
	}
	scope := imTurnClaimScope(st != nil && st.fileRequest)
	if t != nil {
		scope = imTurnClaimScope(t.explicitRequest)
	}
	unconfirmed := func() string {
		return renderIMArtifactAnswer(sanitizeArtifactClaims(answer, scope), nil, false)
	}
	if ctx.Err() != nil && !saveOnly {
		if st != nil && st.octoArtifactGuard {
			return unconfirmed()
		}
		return answer
	}
	if saveOnly {
		var binding *octoExecutionBinding
		if st != nil {
			binding = st.outputBinding
		}
		if ctx.Err() != nil || t == nil || t.snapshot == nil || msg == nil || binding == nil {
			return savedOutputAnswer(ctx, msg, t != nil && t.startErr != nil)
		}
	}
	port := s.businessPort()
	if t == nil || msg == nil {
		if st == nil || !st.octoArtifactGuard {
			return answer
		}
		if port.HasDeliveredFile(ctx) {
			return s.renderConfirmedTextDelivery(ctx, answer)
		}
		if imSandboxLink.MatchString(answer) || imBareSandboxLink.MatchString(answer) ||
			len(affirmativeArtifactClaims(answer, scope)) > 0 {
			reportMissingSandboxOutput(ctx)
			return unconfirmed() + "\n\n文件未确认生成或发送，请检查工具执行结果后重试。"
		}
		return answer
	}
	textFiles, _ := textOutputSnapshot(ctx)
	alreadyDeliveredText := map[string]bool{}
	if st != nil && st.textOutput != nil {
		stage := st.textOutput
		stage.mu.Lock()
		for _, name := range stage.attempted {
			alreadyDeliveredText[name] = true
		}
		stage.mu.Unlock()
	}
	if port.HasDeliveredFile(ctx) {
		if deliveredFiles, err := port.DeliveredTextFiles(ctx); err == nil {
			for _, f := range deliveredFiles {
				alreadyDeliveredText[f.Name] = true
			}
		}
	}
	hasSandboxLink := imSandboxLink.MatchString(answer) || imBareSandboxLink.MatchString(answer)
	_, stepOutputWrite := hasIMSandboxWriteToolStep(msg.AgentSteps)
	succeededOutputWrite := t.sandboxOutputWriteInvoked.Load() || stepOutputWrite
	if t.startErr != nil || t.authorize(ctx) != nil {
		if t.saveOnly {
			return savedOutputAnswer(ctx, msg, true)
		}

		if port.HasDeliveredFile(ctx) {
			return s.renderConfirmedTextDelivery(ctx, answer)
		}
		if !hasSandboxLink && len(affirmativeArtifactClaims(answer, scope)) == 0 && !succeededOutputWrite {
			return answer
		}
		reportMissingSandboxOutput(ctx)
		return unconfirmed() + "\n\n文件发送未完成：无法安全读取本次会话的产物。"
	}
	callCtx := port.WithFileDeliveryExtraCheck(ctx, func(checkCtx context.Context) error {
		if err := t.authorize(checkCtx); err != nil {
			return err
		}
		return t.collector.ValidateIM(checkCtx, t.snapshot, false)
	})
	text := t.req.msg.Content
	if principal, ok := port.PrincipalFromContext(ctx); ok {
		text = principal.MessageText
	}
	selected := imArtifactSelector(text, func(name string) bool { return alreadyDeliveredText[name] })
	// The sandbox may not exist until the first command. CollectIM checks the
	// unpinned case separately; the strict extra check is for actual delivery.
	artifacts, selectedSkippedCurrentTurn, collectErr := t.collector.CollectIMWithSkipped(ctx, t.snapshot, msg.ID, selected)
	if len(artifacts) == 0 {
		if t.saveOnly {
			return savedOutputAnswer(ctx, msg, collectErr != nil)
		}

		if port.HasDeliveredFile(ctx) {
			return s.renderConfirmedTextDelivery(ctx, answer)
		}
		missingOutput := hasSandboxLink || len(affirmativeArtifactClaims(answer, scope)) > 0 ||
			selectedSkippedCurrentTurn > 0 || (succeededOutputWrite && !imReportsArtifactFailure(answer))
		if collectErr == nil && !missingOutput {
			return answer
		}
		reportMissingSandboxOutput(ctx)
		clean := unconfirmed()
		if collectErr != nil {
			return clean + "\n\n文件未能收集，请检查文件大小或沙箱状态后重试。"
		}
		names := slices.Sorted(maps.Keys(imArtifactLinkNames(answer)))
		if len(names) > 0 {
			return clean + "\n\n未发送文件：未找到本轮生成的目标文件（" + strings.Join(names, "、") + "），请确认生成结果后重试。"
		}
		if selectedSkippedCurrentTurn > 0 {
			return clean + "\n\n未发送文件：输出目录中存在文件，但与本轮要求的文件名或路径不匹配，请明确目标文件名后重试。"
		}
		return clean + "\n\n未发送文件：本轮未检测到可投递的成品文件，请检查生成结果后重试。"
	}
	callCtx, err := port.WithCurrentFileDeliveryAuthority(callCtx, true)
	if err != nil {
		if t.saveOnly {
			return savedOutputAnswer(ctx, msg, true)
		}

		reportMissingSandboxOutput(ctx)
		return unconfirmed() + "\n\n文件发送未完成：当前会话的授权已变化。"
	}
	var single []byte
	var unverified []string
	// Before the first network send, checkpoint a verified version together
	// with its original question. A crash leaves a confirmation-only pointer.
	if st != nil && st.outputBinding != nil {
		binding := st.outputBinding
		const failed = "\n\n原件保存未确认，本次未发送沙箱附件。"
		verified := make(types.MessageArtifacts, 0, len(artifacts))
		for _, file := range artifacts {
			data, readErr := s.readIMArtifact(callCtx, file)
			if readErr != nil {
				collectErr = readErr
				if t.saveOnly {
					unverified = append(unverified, safeIMOutputName(file.FileName))
				}
				continue
			}
			if len(artifacts) == 1 {
				single = data
			}
			verified = append(verified, file)
		}
		artifacts = verified
		if len(artifacts) == 0 || len(msg.Artifacts) != 0 || msg.IsFallback || msg.Role != "assistant" ||
			port.ValidateFileDeliveryAuthority(callCtx) != nil ||
			binding.commitOutputBatch(callCtx, msg, append(textFiles, artifacts...), true, true, len(textFiles)) != nil {
			if t.saveOnly {
				return savedOutputAnswer(ctx, msg, true, unverified...)
			}
			reportOutput(ctx, OutputProgress{SaveFailed: true})
			return unconfirmed() + failed
		}
		reportOutput(ctx, savedProgress(len(artifacts), t.saveOnly, collectErr != nil))
	}
	if len(artifacts) > 0 {
		// Never replace the durable text prefix with the sandbox suffix
		// during the normal assistant update. Nil skips attachment writes.
		if len(textFiles) == 0 {
			msg.Artifacts = append(msg.Artifacts, artifacts...)
		}
		t.outputs = artifacts
	}
	if t.saveOnly {
		return savedOutputAnswer(ctx, msg, collectErr != nil, unverified...)
	}
	sender, ok := t.req.adapter.(generatedFileSender)
	if !ok {
		reportOutput(ctx, OutputProgress{Failed: len(artifacts)})
		return unconfirmed() + "\n\n文件发送未完成：当前渠道不支持附件投递。"
	}
	plan, planErr := currentTeamPlan(ctx)
	if planErr != nil || (plan != nil && (plan.revision != 0 || msg.ID != plan.message)) {
		return unconfirmed()
	}
	sendOne := func(fileName string, data []byte, contentType string) (string, error) {
		if reporting, ok := sender.(interface {
			SendGeneratedFileWithResult(context.Context, *IncomingMessage, string, []byte, string) (string, error)
		}); ok {
			return reporting.SendGeneratedFileWithResult(callCtx, t.req.msg, fileName, data, contentType)
		}
		return fileName, sender.SendGeneratedFile(callCtx, t.req.msg, fileName, data, contentType)
	}
	var sent, sentDisplay, failed, unknown []string
	report := outputReceipts(ctx, len(artifacts))
	receipt := func(i int, state string) {
		report(i, state)
		if plan != nil {
			if state != "sent" {
				plan.markPartial()
			}
			if plan.binding.noteTeamReceipt(ctx, msg.ID, append(slices.Clone(textFiles), artifacts...), len(textFiles)+i, state) != nil {
				t.uncertain = true
				plan.markPartial()
			}
		}
	}
	deliver := func(i int, files types.MessageArtifacts, name string, data []byte, contentType string) (string, error) {
		var display string
		err := plan.sendFiles(callCtx, originalReceipts(len(textFiles)+i, files), func() error {
			if t.authorize(callCtx) != nil || port.ValidateFileDeliveryAuthority(callCtx) != nil {
				return ErrScopeDenied
			}
			var err error
			display, err = sendOne(name, data, contentType)
			return err
		})
		return display, err
	}
	bundled := false
	// When a single-agent Octo full-output turn produces 1..4 small supported
	// images and no separate text files, stage them for combined type:14
	// rich-media delivery at SendReply time (which seamlessly falls back to
	// type:2/type:8 + type:1 if budget/format/platform constraints require it).
	if st != nil && st.richMedia != nil && plan == nil &&
		len(artifacts) >= 1 && len(artifacts) <= maxRichMediaInlineImages &&
		len(textFiles) == 0 && !t.saveOnly && collectErr == nil && !port.HasDeliveredFile(ctx) &&
		!st.prohibitFileDelivery && !st.privateOriginalTurn && !st.projectTurnActive &&
		(st.octoTeamTurn == nil || !st.octoTeamTurn.hasMembers()) &&
		t.req != nil && t.req.channel != nil && t.req.channel.isOcto() &&
		t.req.channel.OutputMode == "full" && t.req.teamFollowup == nil &&
		t.req.scope != nil && t.req.scope.AllowFileDelivery {
		if _, supportsRichMedia := t.req.adapter.(richMediaReplySender); supportsRichMedia {
			if staged, names, ok := s.stageRichMediaImages(callCtx, t, artifacts, single); ok {
				st.richMedia.images = staged
				st.richMedia.sentNames = names
				st.richMedia.authorize = func(checkCtx context.Context) error {
					if err := t.authorize(checkCtx); err != nil {
						return err
					}
					return t.collector.ValidateIM(checkCtx, t.snapshot, false)
				}
				answer = sanitizeArtifactClaims(answer, imDeliveryOnly)
				answer = renderDeliveredArtifactNames(answer, names)
				return renderIMArtifactAnswer(answer, nil, false)
			}
		}
	}
	if len(artifacts) > maxDirectIMArtifactFiles {
		if zipData, memberNames, bundleErr := s.buildIMArtifactBundleZip(callCtx, t, artifacts); bundleErr == nil {
			bundled = true
			deliveredName, deliveryErr := deliver(0, artifacts, "outputs-bundle.zip", zipData, "application/zip")
			state := outputDeliveryState(deliveryErr)
			for i := range artifacts {
				receipt(i, state)
			}
			if deliveryErr != nil {
				if state == "failed" {
					failed = append(failed, "outputs-bundle.zip")
				} else {
					unknown = append(unknown, "outputs-bundle.zip")
				}
			} else {
				sent = append(sent, memberNames...)
				if deliveredName == "" {
					deliveredName = "outputs-bundle.zip"
				}
				sentDisplay = append(sentDisplay, deliveredName+"（包含 "+strings.Join(memberNames, "、")+"）")
			}
		} else {
			logger.Warnf(ctx,
				"[IM] multi-file bundle zip skipped (%v); delivering first %d files individually",
				bundleErr, maxDirectIMArtifactFiles)
		}
	}
	if !bundled {
		for idx, artifact := range artifacts {
			if idx >= maxDirectIMArtifactFiles {
				receipt(idx, "failed")
				failed = append(failed, artifact.FileName+"（超出单次直发上限）")
				continue
			}
			if t.authorize(callCtx) != nil || port.ValidateFileDeliveryAuthority(callCtx) != nil {
				receipt(idx, "failed")
				failed = append(failed, artifact.FileName)
				continue
			}
			data := single
			if data == nil {
				var readErr error
				data, readErr = s.readIMArtifact(callCtx, artifact)
				if readErr != nil {
					receipt(idx, "failed")
					failed = append(failed, artifact.FileName)
					continue
				}
			}
			contentType := mime.TypeByExtension(strings.ToLower(path.Ext(artifact.FileName)))
			if contentType == "" {
				contentType = "application/octet-stream"
			}
			deliveredName, deliveryErr := deliver(idx, artifacts[idx:idx+1], artifact.FileName, data, contentType)
			state := outputDeliveryState(deliveryErr)
			receipt(idx, state)
			if deliveryErr != nil {
				if state == "failed" {
					failed = append(failed, artifact.FileName)
				} else {
					unknown = append(unknown, artifact.FileName)
				}
				continue
			}
			sent = append(sent, artifact.FileName)
			if deliveredName != "" && deliveredName != artifact.FileName {
				sentDisplay = append(sentDisplay, deliveredName+"（包含 "+artifact.FileName+"）")
			} else {
				sentDisplay = append(sentDisplay, artifact.FileName)
			}
		}
	}
	// Only the receipt below can assert delivery. Preserve truthful generation
	// claims when delivery succeeded, but never leave them on a zero-send turn.
	if len(sent) == 0 {
		answer = sanitizeArtifactClaims(answer, scope)
	} else {
		answer = sanitizeArtifactClaims(answer, imDeliveryOnly)
	}
	if len(sent) > 0 {
		for range sentDisplay {
			recordTeamFile(ctx)
		}
		answer = renderDeliveredArtifactNames(answer, sent)
		answer += "\n\n已发送文件：" + strings.Join(sentDisplay, "、") + "。"
		for _, display := range sentDisplay {
			if strings.Contains(display, "（包含 ") &&
				strings.HasSuffix(strings.ToLower(strings.SplitN(display, "（", 2)[0]), ".zip") {
				answer += "\n请下载 ZIP 压缩包并解压后查看其中的文件。"
				break
			}
		}
	}
	if len(failed) > 0 {
		answer = renderIMArtifactAnswer(answer, failed, false)
		answer += "\n\n文件发送失败：" + strings.Join(failed, "、") + "。"
	}
	if len(unknown) > 0 {
		t.uncertain = true
		answer = renderIMArtifactAnswer(answer, unknown, false)
		answer += "\n\n文件发送状态未知，请先检查会话再重试：" + strings.Join(unknown, "、") + "。"
	}
	if collectErr != nil {
		answer += "\n\n部分文件未能收集，请检查文件大小或沙箱状态后重试。"
	}
	return renderIMArtifactAnswer(answer, nil, false)
}

func (s *Service) stageRichMediaImages(
	callCtx context.Context,
	t *imArtifactTurn,
	artifacts types.MessageArtifacts,
	single []byte,
) ([]RichMediaAttachment, []string, bool) {
	if len(artifacts) == 0 || len(artifacts) > maxRichMediaInlineImages {
		return nil, nil, false
	}
	maxBytes := min(int64(maxRichMediaInlineImageBytes), effectiveIMAttachmentBytes(callCtx))
	images := make([]RichMediaAttachment, 0, len(artifacts))
	names := make([]string, 0, len(artifacts))
	for i, artifact := range artifacts {
		if !isSupportedRichMediaImageExt(artifact.FileName) {
			return nil, nil, false
		}
		var data []byte
		if len(artifacts) == 1 && single != nil {
			data = single
		} else {
			var err error
			data, err = s.readIMArtifact(callCtx, artifact)
			if err != nil {
				return nil, nil, false
			}
		}
		if len(data) == 0 || int64(len(data)) > maxBytes {
			return nil, nil, false
		}
		contentType := mime.TypeByExtension(strings.ToLower(path.Ext(artifact.FileName)))
		if contentType == "" {
			contentType = "application/octet-stream"
		}
		images = append(images, RichMediaAttachment{
			Name:        artifact.FileName,
			Data:        data,
			ContentType: contentType,
		})
		names = append(names, artifact.FileName)
		_ = i
	}
	return images, names, true
}

func (s *Service) buildIMArtifactBundleZip(
	callCtx context.Context, t *imArtifactTurn, artifacts types.MessageArtifacts,
) ([]byte, []string, error) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	usedNames := map[string]int{}
	memberNames := make([]string, 0, len(artifacts))
	for _, artifact := range artifacts {
		if t.authorize(callCtx) != nil || s.businessPort().ValidateFileDeliveryAuthority(callCtx) != nil {
			_ = zw.Close()
			return nil, nil, ErrScopeDenied
		}
		data, err := s.readIMArtifact(callCtx, artifact)
		if err != nil {
			_ = zw.Close()
			return nil, nil, err
		}
		entryName := artifact.FileName
		if count := usedNames[entryName]; count > 0 {
			ext := path.Ext(entryName)
			stem := strings.TrimSuffix(entryName, ext)
			entryName = fmt.Sprintf("%s_%d%s", stem, count+1, ext)
		}
		usedNames[artifact.FileName]++
		w, err := zw.CreateHeader(&zip.FileHeader{Name: entryName, Method: zip.Deflate})
		if err != nil {
			_ = zw.Close()
			return nil, nil, err
		}
		if _, err := w.Write(data); err != nil {
			_ = zw.Close()
			return nil, nil, err
		}
		memberNames = append(memberNames, entryName)
	}
	if err := zw.Close(); err != nil {
		return nil, nil, err
	}
	if buf.Len() == 0 || int64(buf.Len()) > effectiveIMAttachmentBytes(callCtx) {
		return nil, nil, errors.New("bundle zip exceeds size limit")
	}
	return buf.Bytes(), memberNames, nil
}

// One successful text delivery cannot confirm other file names in the answer.
func (s *Service) renderConfirmedTextDelivery(ctx context.Context, answer string) string {
	var port OctoBusinessPort
	if s != nil && s.octoBusiness != nil {
		port = s.octoBusiness
	} else {
		port = octoBusinessPortFromContext(ctx)
	}
	return renderConfirmedTextDeliveryWithPort(ctx, port, answer)
}

func renderConfirmedTextDelivery(ctx context.Context, answer string) string {
	return renderConfirmedTextDeliveryWithPort(ctx, octoBusinessPortFromContext(ctx), answer)
}

func renderConfirmedTextDeliveryWithPort(ctx context.Context, port OctoBusinessPort, answer string) string {
	var (
		files []OctoReportArtifact
		err   = ErrOctoDenied
	)
	if port != nil {
		files, err = port.DeliveredTextFiles(ctx)
	}
	remaining := answer
	for _, file := range files {
		remaining = strings.ReplaceAll(remaining, file.Name, "")
	}
	other := imSandboxLink.MatchString(remaining) || imBareSandboxLink.MatchString(remaining) ||
		imAnswerFileName.MatchString(remaining)
	if err != nil || other {
		return imUnconfirmedArtifactAnswer(answer) + "\n\n其他文件是否已生成或发送，请以实际投递结果为准。"
	}
	return renderIMArtifactAnswer(answer, nil, false)
}

func imContainsPhrase(text string, phrases ...string) bool {
	for _, phrase := range phrases {
		if strings.Contains(text, phrase) {
			return true
		}
	}
	return false
}

func imReportsArtifactFailure(answer string) bool {
	if imContainsPhrase(answer, "做不到", "没有文件读写", "没有写入权限", "没有文件写入权限") {
		return true
	}
	// Tie the failure to a file operation. An unrelated error or a clean
	// diagnostic ("未发现异常") says nothing about the missing output.
	for _, action := range []string{"生成", "制作", "创建", "写入", "保存", "导出", "编辑", "发送", "投递", "提供", "产出"} {
		if imContainsPhrase(answer, action+"失败", "无法"+action, "不能"+action, "未能"+action,
			"未"+action, "没有"+action, "没能"+action, "未能成功"+action, "未成功"+action, "不支持"+action) {
			return true
		}
	}
	return false
}

func imHasDeliverableCue(clause string) bool {
	return imContainsPhrase(strings.ToLower(clause), "文件", "附件", "文档", "报告", "表格", "幻灯片",
		"ppt", "pdf", "html", "markdown", ".md", ".docx", ".xlsx", ".zip", ".csv", ".txt",
		"压缩包", "图表", "图片", "音频", "视频", "成品", "产物")
}

const imClaimBoundaries = "，。！？；\n,!;?"

func imClaimQualified(prefix string) bool {
	start := len(prefix)
	for n := 0; n < 16 && start > 0; n++ {
		r, size := utf8.DecodeLastRuneInString(prefix[:start])
		if strings.ContainsRune(imClaimBoundaries, r) {
			break
		}
		start -= size
	}
	// 未 and 没 include longer forms such as 尚未, 未能 and 没有.
	return imContainsPhrase(prefix[start:], "未", "没", "无法", "不能", "不可", "并非", "不是",
		"不会", "不代表", "做不到", "是否", "如果", "若", "假如")
}

type imClaimMatch struct {
	start, end  int
	replacement string
}

type imClaimScope uint8

const (
	imDeliveryOnly imClaimScope = iota
	imFileGeneration
	imAllGeneration
)

func imTurnClaimScope(explicitRequest bool) imClaimScope {
	if explicitRequest {
		return imAllGeneration
	}
	return imFileGeneration
}

// Resolve overlaps on the original text. A compound claim takes precedence
// over the shorter generation or delivery phrase nested inside it.
func affirmativeArtifactClaims(answer string, scope imClaimScope) []imClaimMatch {
	var claims []imClaimMatch
	add := func(matches [][]int, replacement string) {
		for _, m := range matches {
			claims = append(claims, imClaimMatch{m[0], m[1], replacement})
		}
	}
	add(imCompoundClaim.FindAllStringIndex(answer, -1), "生成和发送状态未确认")
	add(imDeliveryClaim.FindAllStringIndex(answer, -1), "文件发送状态待确认")
	if scope != imDeliveryOnly {
		clauseEnd := 0
		var hasDeliverable bool
		for _, m := range imGenerationClaim.FindAllStringIndex(answer, -1) {
			start, end := m[0], m[1]
			phrase := answer[start:end]
			generic := strings.HasPrefix(phrase, "已") && (strings.HasSuffix(phrase, "完成") || strings.HasSuffix(phrase, "做好"))
			if generic || scope == imFileGeneration {
				if start >= clauseEnd {
					left := max(0, strings.LastIndexAny(answer[:start], imClaimBoundaries))
					clauseEnd = len(answer)
					if i := strings.IndexAny(answer[end:], imClaimBoundaries); i >= 0 {
						clauseEnd = end + i
					}
					hasDeliverable = imHasDeliverableCue(answer[left:clauseEnd])
				}
				if !hasDeliverable {
					continue
				}
			}
			claims = append(claims, imClaimMatch{start, end, "生成状态未确认"})
		}
	}
	slices.SortFunc(claims, func(a, b imClaimMatch) int {
		if a.start != b.start {
			return a.start - b.start
		}
		return b.end - a.end
	})
	affirmative := claims[:0]
	last := 0
	for _, claim := range claims {
		if claim.start < last {
			continue
		}
		last = claim.end
		if !imClaimQualified(answer[:claim.start]) {
			affirmative = append(affirmative, claim)
		}
	}
	return affirmative
}

func hasAffirmativeArtifactClaim(answer string, includeGeneration bool) bool {
	scope := imDeliveryOnly
	if includeGeneration {
		scope = imAllGeneration
	}
	return len(affirmativeArtifactClaims(answer, scope)) > 0
}

func sanitizeArtifactClaims(answer string, scope imClaimScope) string {
	var result strings.Builder
	last := 0
	for _, claim := range affirmativeArtifactClaims(answer, scope) {
		result.WriteString(answer[last:claim.start])
		result.WriteString(claim.replacement)
		last = claim.end
	}
	if last == 0 {
		return answer
	}
	result.WriteString(answer[last:])
	return result.String()
}

func sanitizeAffirmativeArtifactClaims(answer string) string {
	return sanitizeArtifactClaims(answer, imAllGeneration)
}

func imUnconfirmedArtifactAnswer(answer string) string {
	return renderIMArtifactAnswer(answer, nil, true)
}

// Only display safe, path-free names in the missing-file notice.
func imArtifactLinkNames(answer string) map[string]bool {
	names := map[string]bool{}
	addName := func(raw string) {
		name, err := url.PathUnescape(strings.TrimSpace(raw))
		if err != nil || name == "" || name == "." || name == ".." ||
			name != path.Base(name) || len(name) > 255 || strings.ContainsAny(name, "\\/:") {
			return
		}
		unsafe := false
		for _, r := range name {
			unsafe = unsafe || unicode.IsControl(r)
		}
		if !unsafe {
			names[name] = true
		}
	}
	for _, parts := range imSandboxLink.FindAllStringSubmatch(answer, -1) {
		addName(parts[2])
	}
	replaceBareSandboxLinks(imSandboxLink.ReplaceAllString(answer, ""), addName)
	return names
}

// A bare URL may run directly into Chinese punctuation and the next clause.
// Keep that prose intact, and use the same URL boundary for the footer.
func replaceBareSandboxLinks(answer string, addName func(string)) string {
	var out strings.Builder
	for {
		m := imBareSandboxLink.FindStringIndex(answer)
		if m == nil {
			if out.Len() == 0 {
				return answer
			}
			out.WriteString(answer)
			break
		}
		start, end := m[0], m[1]
		if i := strings.IndexAny(answer[start:end], "，。！？；、"); i >= 0 {
			end = start + i
		}
		if addName != nil {
			addName(strings.TrimRight(answer[start+len("sandbox:"):end], ".,!?;"))
		}
		out.WriteString(answer[:start])
		out.WriteString("文件地址不可用")
		answer = answer[end:]
	}
	return out.String()
}

// Project and non-project collectors share format, filename and scratch
// rules. Each caller owns its delivery budget and duplicate tracking.
func imArtifactSelector(text string, handled func(string) bool) func(string, bool) appservice.IMArtifactSelection {
	target := types.FileDeliveryTargetText(text)
	openEnded := types.IsOpenEndedMultiFileRequest(text)
	return func(relative string, ambiguous bool) appservice.IMArtifactSelection {
		name := path.Base(relative)
		if handled(name) {
			return appservice.IMArtifactAlreadyHandled
		}
		if !openEnded && !types.MatchesRequestedArtifactType(target, name) {
			return appservice.IMArtifactNotSelected
		}
		explicit := types.MentionsArtifactName(text, relative)
		if ambiguous && !strings.Contains(relative, "/") {
			explicit = types.MentionsArtifactName(text, "./"+relative)
		}
		if imTemporaryArtifact(relative) {
			if strings.Contains(relative, "/") {
				if !explicit {
					return appservice.IMArtifactNotSelected
				}
			} else if !types.MentionsArtifactName(text, "./"+relative) {
				return appservice.IMArtifactNotSelected
			}
		}
		if ambiguous && !explicit {
			return appservice.IMArtifactNotSelected
		}
		if explicit || (!ambiguous && types.MentionsArtifactName(text, name)) {
			return appservice.IMArtifactCurrentTurn
		}
		if ambiguous || imTemporaryArtifact(relative) {
			return appservice.IMArtifactNotSelected
		}
		if types.HasNamedArtifact(text) && !openEnded {
			return appservice.IMArtifactNotSelected
		}
		return appservice.IMArtifactCurrentTurn
	}
}

func imTemporaryArtifact(relative string) bool {
	for _, component := range strings.Split(strings.ToLower(relative), "/") {
		if component == "tmp" || component == "temp" || component == "scratch" ||
			component == "intermediate" || strings.HasPrefix(component, ".") ||
			strings.HasPrefix(component, "~") || strings.HasSuffix(component, ".tmp") ||
			strings.HasSuffix(component, ".part") {
			return true
		}
	}
	return false
}

// A sandbox: URL is meaningful in Web but not in Octo. Once the actual file
// was delivered, show its label as text rather than a broken download link.
func renderDeliveredArtifactNames(answer string, sent []string) string {
	return renderIMArtifactAnswer(answer, sent, false)
}

// A nil name list removes all sandbox links without claiming they were sent.
func renderIMArtifactAnswer(answer string, names []string, uncertain bool) string {
	if uncertain {
		answer = sanitizeAffirmativeArtifactClaims(answer)
	}
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	var result strings.Builder
	last := 0
	for _, indexes := range imSandboxLink.FindAllStringSubmatchIndex(answer, -1) {
		name, err := url.PathUnescape(strings.TrimSpace(answer[indexes[4]:indexes[5]]))
		if err != nil || (names != nil && !allowed[name]) {
			continue
		}
		prefix := answer[last:indexes[0]]
		prefix = imDownloadBeforeLink.ReplaceAllString(prefix, "")
		result.WriteString(prefix)
		label := answer[indexes[2]:indexes[3]]
		if strings.Contains(label, "下载") || strings.Contains(label, "点击") {
			label = name
		}
		result.WriteString(label)
		last = indexes[1]
	}
	result.WriteString(answer[last:])
	if names == nil {
		return replaceBareSandboxLinks(result.String(), nil)
	}
	return result.String()
}

func (s *Service) readIMArtifact(ctx context.Context, artifact types.MessageArtifact) ([]byte, error) {
	maxBytes := effectiveIMAttachmentBytes(ctx)
	if s.defaultFileSvc == nil || artifact.FileSize <= 0 || artifact.FileSize > maxBytes ||
		artifact.ContentHash == "" {
		return nil, errors.New("invalid captured artifact")
	}
	reader, err := s.defaultFileSvc.GetFile(ctx, artifact.URL)
	if err != nil || reader == nil {
		return nil, errors.New("captured artifact unavailable")
	}
	defer func() { _ = reader.Close() }()
	data, err := io.ReadAll(io.LimitReader(reader, maxBytes+1))
	if err != nil || int64(len(data)) != artifact.FileSize {
		return nil, errors.New("captured artifact size changed")
	}
	digest := sha256.Sum256(data)
	if hex.EncodeToString(digest[:]) != artifact.ContentHash {
		return nil, fmt.Errorf("captured artifact hash mismatch")
	}
	return data, nil
}

// Each saved batch is delivered serially. Publish each position at most once,
// including when one ZIP acknowledgement covers several saved originals.
// Unknown outcomes stay uncertain. There is no asynchronous receipt stream.
func outputReceipts(ctx context.Context, count int) func(int, string) {
	seen := make([]bool, count)
	return func(index int, state string) {
		if index < 0 || index >= len(seen) || seen[index] {
			return
		}
		seen[index] = true
		switch state {
		case "sent":
			reportOutput(ctx, OutputProgress{Sent: 1})
		case "failed":
			reportOutput(ctx, OutputProgress{Failed: 1})
		default:
			reportOutput(ctx, OutputProgress{Uncertain: 1})
		}
	}
}

func outputDeliveryState(err error) string {
	if err == nil {
		return "sent"
	}
	var outcome interface{ DeliveryOutcome() string }
	if errors.As(err, &outcome) && outcome.DeliveryOutcome() == "failed" {
		return "failed"
	}
	return "unknown"
}

// A missing parent output is expected when child originals are selected
// during the following team handoff.
func reportMissingSandboxOutput(ctx context.Context) {
	if st := imTurnStateFromContext(ctx); st != nil && st.octoTeamTurn != nil {
		team := st.octoTeamTurn
		b := st.outputBinding
		if b != nil && wantsTeamOutputs(imQuestionText(&b.msg)) && team.mayExport(ctx) {
			return
		}
	}
	reportOutput(ctx, OutputProgress{SaveFailed: true})
}
