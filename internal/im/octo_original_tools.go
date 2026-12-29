package im

import (
	"context"
	"crypto/rand"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/types"
)

type originalRequest struct {
	requested bool
	count     int
	pick      outputSelection
}

// Match a full request for existing files. Editing, generation, captions,
// quoted text and questions about how to send must never confer send intent.
const originalNumber = `([0-9]+|[一二两三四五六七八九十]+)`

var (
	priorFile = regexp.MustCompile(`^(?:请|麻烦)?(?:帮我)?把(?:上次|上轮|之前|刚才|刚刚|暂存|保存)(?:暂存|保存)?的?` +
		`(?:那?` + originalNumber + `[个份件](?:文件|附件|原件)?(?:中的?)?|那[个份件]|那几[个份件])?` +
		`(?:第\s*` + originalNumber + `\s*[个份件])?(?:文件|附件|原件)?(?:全部|都)?(?:再|重新)?(?:发来|发我|发给我|发出来|传给我)(?:一次|一遍|一下)?$`)
	failedOriginals = regexp.MustCompile(`^(?:请)?(?:只|仅)?(?:重发|补发)(?:发送|投递)?失败(?:的)?(?:文件|附件|原件|件|项|那一份|的)$`)
)

func spokenOriginal(msg *IncomingMessage) originalRequest {
	if msg == nil || msg.Platform != platformOcto || msg.MessageType != MessageTypeText || msg.FileKey != "" || msg.octoOutputCommand != "" {
		return originalRequest{}
	}
	text := strings.TrimRight(strings.TrimSpace(imQuestionText(msg)), "。！!?？.，,、… \t\r\n")
	switch {
	case failedOriginals.MatchString(text):
		return originalRequest{requested: true, pick: outputSelection{all: true, failedOnly: true}}
	case text == "把未收的都发" || text == "把未收的都发给我" || text == "把还没收到的文件都发我":
		return originalRequest{requested: true, pick: outputSelection{all: true, unsentOnly: true}}
	}
	m := priorFile.FindStringSubmatch(text)
	if m == nil {
		return originalRequest{}
	}
	explicit := m[1] != "" || m[2] != "" || strings.Contains(text, "文件") || strings.Contains(text, "附件") || strings.Contains(text, "原件")
	if !explicit {
		return originalRequest{}
	}
	request := originalRequest{requested: true}
	if strings.Contains(text, "那份") || strings.Contains(text, "那个") || strings.Contains(text, "那件") {
		request.count = 1
	}
	if m[1] != "" {
		request.count = originalCount(m[1])
		if request.count == 0 {
			request.count = -1
			return request
		}
	}
	if m[2] != "" {
		request.pick.number = originalCount(m[2])
		if request.pick.number == 0 {
			request.pick.number = -1
		}
	} else if request.count > 1 || strings.Contains(text, "都") || strings.Contains(text, "全部") || strings.Contains(text, "那几") {
		request.pick.all = true
	} else {
		request.count = 1
		request.pick.number = 1
	}
	return request
}

// The single-use handle is bound to this request object, not to a model-
// supplied file ID. Reopening the dialog or changing an authorization does
// not transfer the handle to a new conversation or a new turn.
type sessionOriginals struct {
	service   *Service
	req       *qaRequest
	sender    generatedFileSender
	blockSend bool
	canList   bool
	mu        sync.Mutex
	item      outputPointer
	selection outputSelection
	token     string
	until     time.Time
	consumed  bool
}

// canListSessionArtifacts performs a non-mutating turn authorization and
// output-batch eligibility check before exposing list_session_artifacts or
// session-artifact deliver_artifact to the model.
func (s *Service) canListSessionArtifacts(ctx context.Context, req *qaRequest) bool {
	if s == nil || s.messageService == nil || ctx == nil || ctx.Err() != nil ||
		req == nil || req.scope == nil || !req.scope.AllowFileDelivery ||
		req.teamFollowup != nil || !hasOutputBinding(req) {
		return false
	}
	// Quoted deterministic resend commands are intercepted by handleOctoResend
	// before AgentQA and never consult LLM session-artifact tools; avoid a
	// redundant OriginalArtifactInput lookup on those synchronous turns.
	if req.msg.Quote != nil && resendCommand(req.msg) != "" {
		return false
	}
	b := req.octoBinding
	p, ok := s.businessPort().PrincipalFromContext(ctx)
	if !ok || !p.AllowFileDelivery ||
		p.MessageID != b.msg.MessageID || p.UserID != b.msg.UserID || p.TenantID != b.tenantID ||
		p.AccountID != b.accountID || p.ChannelID != b.channelID || p.ScopeID != b.scopeID {
		return false
	}
	if _, err := b.recheck(ctx); err != nil {
		return false
	}
	source, err := outputSource(ctx, req)
	if err != nil {
		return false
	}
	request := spokenOriginal(&b.msg)
	item, err := b.findRequestedOutput(ctx, source, request.pick)
	if err != nil {
		return errors.Is(err, errAmbiguousOutput)
	}
	return s.verifyProjectOutputPointer(withOutputVerification(ctx, b, item), item) == nil
}

// Resolve the persisted message, never the latest batch or a filename chosen
// by the model. Reuse resend's live scope, provenance and deletion checks.
func (s *Service) verifyIMArtifactRead(ctx context.Context, req *qaRequest, row types.MessageArtifactRecord) error {
	if !hasOutputBinding(req) || !req.scope.AllowFileDelivery || req.teamFollowup != nil ||
		s.db == nil || s.messageService == nil || row.SessionID != req.session.ID || row.Position < 0 {
		return ErrScopeDenied
	}
	b := req.octoBinding
	p, ok := s.businessPort().PrincipalFromContext(ctx)
	if !ok || !p.AllowFileDelivery || p.MessageID != b.msg.MessageID || p.UserID != b.msg.UserID ||
		p.TenantID != b.tenantID || p.AccountID != b.accountID || p.ChannelID != b.channelID || p.ScopeID != b.scopeID {
		return ErrScopeDenied
	}
	var mapping ChannelSession
	if b.outputMapping(s.db.WithContext(ctx)).First(&mapping).Error != nil {
		return ErrScopeDenied
	}
	_, list, err := outputPointers(mapping, b.stableOwnerIdentity(), b.scopeDigest)
	if err != nil {
		return ErrScopeDenied
	}
	for _, item := range list {
		if item.Message != row.MessageID || item.Staged || item.Input == "" {
			continue
		}
		// External target authorization cannot be represented in project
		// provenance. Even mixed batches remain resend-only.
		if len(item.External) != 0 {
			return ErrScopeDenied
		}
		_, files, err := s.outputManifest(withOutputVerification(ctx, b, item), req, &item, outputSelection{number: row.Position + 1})
		if err != nil || row.Position >= len(files) {
			return ErrScopeDenied
		}
		file := files[row.Position]
		if file.Deleted() || file.URL != row.URL || file.FileName != row.FileName ||
			file.ContentHash != row.ContentHash || file.FileSize != row.FileSize {
			return ErrScopeDenied
		}
		if item.ProjectIndependent || item.ProjectHeadOnly {
			appservice.CaptureIMOutputProof(ctx, item.IMProjectOutputProof)
		}
		return nil
	}
	return ErrScopeDenied
}

// The command path keeps its established quote and confirmation requirements.
// Tools cannot confirm an uncertain delivery, enter edit mode, or choose an
// ordinal other than the one the sender explicitly requested.
func permittedOriginal(msg *IncomingMessage, item outputPointer) (outputSelection, bool) {
	request := spokenOriginal(msg)
	pick := request.pick
	if !request.requested {
		cmd := resendCommand(msg)
		if selected, ok := parseOutputSelection(cmd); ok {
			if selected.confirm || selected.edit != nil || msg.Quote == nil || msg.Quote.SenderID != msg.UserID {
				return outputSelection{}, false
			}
			pick = selected
		} else if cmd == "重发文件" || batchRequest.MatchString(cmd) {
			if n, ok := requestedBatchSize(cmd); ok && n != len(item.Hashes) {
				return outputSelection{}, false
			}
			if item.savedBatch() {
				pick.all = true
			} else if len(item.Hashes) == 1 {
				pick.number = 1
			}
		}
	}
	if item.Staged || (request.count != 0 && request.count != len(item.Hashes)) {
		return pick, false
	}
	states := item.deliveryStates()
	if pick.all {
		if first := slices.Index(states, "failed"); pick.failedOnly && first >= 0 && strings.Contains(imQuestionText(msg), "那一份") && slices.Contains(states[first+1:], "failed") {
			return pick, false
		}
		if slices.ContainsFunc(states, func(s string) bool { return !knownOutputState(s) }) ||
			(pick.failedOnly && !slices.Contains(states, "failed")) ||
			(pick.unsentOnly && !hasUnsentOutputs(states)) {
			return pick, false
		}
		pick.firstDelivery = msg.Quote == nil && !pick.failedOnly && !pick.unsentOnly
		if pick.firstDelivery && !item.savedBatch() {
			return pick, false
		}
		return pick, true
	}
	return pick, pick.number > 0 && pick.number <= len(states) && knownOutputState(states[pick.number-1])
}

func (t *sessionOriginals) lookup(ctx context.Context, token string) (OctoSessionArtifactResult, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var result OctoSessionArtifactResult
	req := t.req
	b := req.octoBinding
	port := t.service.businessPort()
	p, ok := port.PrincipalFromContext(ctx)
	isOriginal := strings.HasPrefix(token, "original://")
	if !hasOutputBinding(req) || ctx.Err() != nil || !ok || (!isOriginal && (!t.canList || !p.AllowFileDelivery || !req.scope.AllowFileDelivery)) ||
		p.MessageID != b.msg.MessageID || p.UserID != b.msg.UserID || p.TenantID != b.tenantID ||
		p.AccountID != b.accountID || p.ChannelID != b.channelID || p.ScopeID != b.scopeID {
		return result, ErrScopeDenied
	}
	if _, err := b.recheck(ctx); err != nil {
		return result, ErrScopeDenied
	}
	if isOriginal {
		var state *knowledgeDeliveryState
		if st := imTurnStateFromContext(ctx); st != nil {
			state = st.knowledgeDelivery
		}
		if state == nil {
			return result, ErrScopeDenied
		}
		if !req.scope.AllowOriginalDelivery || !p.AllowOriginalDelivery || t.blockSend || req.scope.OpenOriginals == "" || types.OriginalCatalog(ctx) == nil || req.teamFollowup != nil {
			state.record(result, ErrScopeDenied)
			return result, ErrScopeDenied
		}
		sender, ok := req.adapter.(knowledgeOriginalSender)
		if !ok {
			return result, ErrScopeDenied
		}
		ctx = port.WithFileDeliveryExtraCheck(ctx, func(check context.Context) error {
			plan, err := currentTeamPlan(check)
			if err != nil || plan != nil && plan.revision != 0 {
				return ErrScopeDenied
			}
			if plan != nil {
				group, e := plan.read(check)
				if e != nil || group == nil || !group.FilesAllowed() {
					return ErrScopeDenied
				}
			}
			return nil
		})
		live, err := port.WithKnowledgeOriginalAuthority(ctx)
		if err != nil {
			return result, err
		}
		result, err = sender.DeliverKnowledgeOriginal(live, &b.msg, token)
		state.record(result, err)
		return result, err
	}
	source, err := outputSource(ctx, req)
	if err != nil {
		return result, ErrScopeDenied
	}
	request := spokenOriginal(&b.msg)
	item, err := b.findRequestedOutput(ctx, source, request.pick)
	if token == "" && errors.Is(err, errAmbiguousOutput) {
		return OctoSessionArtifactResult{Message: "有多批文件可选，请引用原提问并回复「查看文件」确认清单。未发送附件。"}, nil
	}
	if err != nil {
		return result, err
	}
	if token != "" {
		// Resends are separate user operations. A member or the active
		// parent cannot substitute an older task's original for a new file.
		if plan, e := currentTeamPlan(ctx); e != nil || plan != nil {
			return result, ErrScopeDenied
		}
		if t.consumed || token != t.token || !time.Now().Before(t.until) || t.blockSend || item.Input != t.item.Input {
			return result, ErrScopeDenied
		}
		// Revalidate the pinned manifest and receipt snapshot, not a newer
		// version that happens to have the same display name.
		t.consumed = true
		if !sameProjectProof(item, t.item) {
			return result, ErrScopeDenied
		}
		item = t.item
		ctx = withOutputVerification(ctx, b, item)
		result.Accepted = t.service.handleOutputSelection(ctx, req, t.sender, &item, t.selection, func(text string) { result.Message = text })
		if result.Message == "" {
			return OctoSessionArtifactResult{}, ErrScopeDenied
		}
	}
	_, files, err := t.service.outputManifest(withOutputVerification(ctx, b, item), req, &item, outputSelection{})
	if err != nil {
		return OctoSessionArtifactResult{}, ErrScopeDenied
	}
	if token == "" && !item.Staged && len(item.External) == 0 {
		appservice.SetIMArtifactReadPaths(ctx, files)
	}
	result.ExpiresAt = item.Expires
	states := item.deliveryStates()
	for i, file := range files {
		row := OctoSessionArtifact{Number: i + 1, State: states[i]}
		if file.Deleted() {
			row.State = "deleted"
		} else {
			row.Name = safeIMOutputName(file.FileName)
			row.Bytes = file.FileSize
		}
		result.Files = append(result.Files, row)
	}
	if token == "" {
		t.token = ""
		pick, ok := permittedOriginal(&b.msg, item)
		if ok && !t.blockSend && !t.consumed && (!pick.all || distinctOriginalNames(files)) &&
			!slices.ContainsFunc(files, func(f types.MessageArtifact) bool { return f.Deleted() }) {
			t.item = item
			t.selection = pick
			t.token = rand.Text()
			t.until = time.Now().Add(2 * time.Minute)
			result.Selection = t.token
			result.SelectionUntil = min(t.until.Unix(), item.Expires)
		} else {
			if request.count != 0 && request.count != len(files) {
				result.Message = "原任务的文件数量不符，未发送。\n"
			}
			result.Message += originalArtifactList(files, item.Expires, item.Staged || slices.ContainsFunc(states, func(state string) bool { return !knownOutputState(state) }), states...)
		}
	}
	return result, nil
}

// A complete, unambiguous oral request uses the same two operations as the
// tool extension before any sandbox, knowledge search or product dispatch.
func handleSpokenOriginal(ctx context.Context, reply func(string)) {
	result, err := resolveOctoBusinessPortFromContext(ctx).RunSessionArtifactTools(ctx)
	if err != nil || result.Message == "" {
		reply("无法确认原件或投递状态。请先检查会话，引用原提问查看文件清单。未重新生成。")
		return
	}
	reply(result.Message)
}
