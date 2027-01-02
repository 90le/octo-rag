package im

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"mime"
	"path"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	appservice "github.com/Tencent/WeKnora/internal/application/service"
	"github.com/Tencent/WeKnora/internal/event"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
)

// ExternalAgentFile is a native, turn-scoped capability. No model-supplied
// path, object key, sender or URL is accepted.
type ExternalAgentFile struct {
	Name, TargetID, Proof string
	Size, Revision        int64
	Check                 func(context.Context) error
	Read                  func(context.Context) ([]byte, error)
}

type externalFileSelection struct {
	offers           map[string]ExternalAgentFile
	selected         []string
	saveOnly, closed bool
	outputs          types.MessageArtifacts
}

func externalOriginalNameAllowed(q, name string) bool {
	if teamFileNameAllowed(name) {
		return !types.HasNamedArtifact(q) || types.MentionsArtifactName(q, name)
	}
	if !slices.Contains([]string{".json", ".tsv", ".doc", ".xls", ".ppt"}, strings.ToLower(path.Ext(name))) || len(name) > 255 || name != strings.TrimSpace(name) || path.Base(name) != name || imTemporaryArtifact(name) {
		return false
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune(" ._-（）()", r) {
			return false
		}
	}
	return !types.HasNamedArtifact(q) || types.MentionsArtifactName(q, name)
}

func (s *externalSources) registerFile(file ExternalAgentFile) string {
	if s == nil || file.TargetID == "" || file.Revision < 1 || file.Check == nil || file.Read == nil || file.Proof == "" || file.Size < 0 || file.Size > 20<<20 || !externalOriginalNameAllowed("", file.Name) {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files.closed {
		return ""
	}
	for ref, f := range s.files.offers {
		if f.Proof == file.Proof && f.TargetID == file.TargetID && f.Revision == file.Revision && f.Name == file.Name && f.Size == file.Size {
			return ref
		}
	}
	if len(s.files.offers) >= 50 {
		return ""
	}
	if s.files.offers == nil {
		s.files.offers = map[string]ExternalAgentFile{}
	}
	ref := uuid.NewString()
	// A preview and later delivery must use the same bytes even when
	// the native attachment URL still resolves to a different revision.
	read := file.Read
	var lock sync.Mutex
	var pinned *[sha256.Size]byte
	file.Read = func(ctx context.Context) ([]byte, error) {
		data, err := read(ctx)
		if err != nil || len(data) == 0 || len(data) > 20<<20 {
			return nil, ErrScopeDenied
		}
		sum := sha256.Sum256(data)
		lock.Lock()
		defer lock.Unlock()
		if pinned == nil {
			pinned = &sum
		} else if *pinned != sum {
			return nil, ErrScopeDenied
		}
		return data, nil
	}
	s.files.offers[ref] = file
	return ref
}

// SelectFiles stages the decision. Only finalization may perform a native write.
func (s *externalSources) SelectFiles(refs []string, saveOnly bool) error {
	if s == nil || len(refs) == 0 || len(refs) > maxDirectIMArtifactFiles {
		return ErrScopeDenied
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files.closed || len(s.files.selected) > 0 {
		return ErrScopeDenied
	}
	for i, ref := range refs {
		if _, ok := s.files.offers[ref]; !ok || slices.Contains(refs[:i], ref) {
			return ErrScopeDenied
		}
	}
	s.files.selected = slices.Clone(refs)
	s.files.saveOnly = saveOnly
	return nil
}

func (f ExternalAgentFile) bytes(ctx context.Context) ([]byte, error) {
	if f.Check == nil || f.Read == nil || ctx.Err() != nil || f.Check(ctx) != nil {
		return nil, ErrScopeDenied
	}
	data, err := f.Read(ctx)
	if err != nil || len(data) == 0 || len(data) > 20<<20 || (f.Size > 0 && int64(len(data)) != f.Size) || f.Check(ctx) != nil || ctx.Err() != nil {
		return nil, ErrScopeDenied
	}
	return data, nil
}

// ReadFile returns bounded text evidence only, never a file locator.
func (s *externalSources) ReadFile(ctx context.Context, ref string) (string, error) {
	if s == nil {
		return "", ErrScopeDenied
	}
	s.mu.Lock()
	f, ok := s.files.offers[ref]
	closed := s.files.closed
	s.mu.Unlock()
	if !ok || closed {
		return "", ErrScopeDenied
	}
	ext := strings.ToLower(path.Ext(f.Name))
	text := slices.Contains([]string{".md", ".txt", ".csv", ".json", ".tsv"}, ext)
	if !text && (s.parse == nil || !slices.Contains([]string{".pdf", ".xlsx", ".pptx", ".docx", ".xls", ".doc", ".ppt", ".png", ".jpg", ".jpeg"}, ext)) {
		return "", ErrScopeDenied
	}
	data, err := f.bytes(ctx)
	if err != nil {
		return "", err
	}
	var content string
	if text {
		if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return "", ErrScopeDenied
		}
		content = string(data)
	} else {
		result, err := s.parse(ctx, &types.ReadRequest{FileContent: data, FileName: f.Name, FileType: strings.TrimPrefix(ext, ".")})
		if err != nil || result == nil || f.Check(ctx) != nil || ctx.Err() != nil {
			return "", ErrScopeDenied
		}
		content = result.MarkdownContent
	}
	if strings.TrimSpace(content) == "" {
		return "", ErrScopeDenied
	}
	var attachment types.MessageAttachment
	applyIMAttachmentTruncation(content, &attachment)
	if attachment.IsTruncated {
		return attachment.Content + "\n（仅预览部分内容，原件保留完整。）", nil
	}
	return attachment.Content, nil
}

type (
	externalFileOrigin struct {
		Target   string
		Revision int64
	}
	externalFileVerifier interface {
		CheckExternalOriginal(context.Context, string, string, string, string, string, int64) error
	}
)

func (b *octoExecutionBinding) checkExternalOriginals(ctx context.Context, p outputPointer) error {
	if len(p.External) == 0 {
		return nil
	}
	verifier, ok := b.adapter.(externalFileVerifier)
	if !ok || len(p.External) > len(p.Hashes) || !b.ownerMatches(p.Owner) {
		return ErrScopeDenied
	}
	live, err := b.recheck(ctx)
	policy := OctoTeamPolicyFor(live)
	if err != nil || policy.Mode == types.CollaborationModeOff ||
		(b.msg.ChatType == ChatTypeDirect && (!policy.AllowDMExternalRelay || b.scopeID != "dm:"+b.msg.UserID || b.msg.Extra["octo_group_id"] != "")) {
		return ErrScopeDenied
	}
	for _, v := range p.External {
		if verifier.CheckExternalOriginal(ctx, b.agentID, b.scopeID, b.msg.Extra["octo_group_id"], b.msg.UserID, v.Target, v.Revision) != nil {
			return ErrScopeDenied
		}
	}
	return nil
}

func (s *Service) deliverExternalFiles(ctx context.Context, msg *types.Message, plan *teamPlan) (string, bool) {
	st := imTurnStateFromContext(ctx)
	var src *externalSources
	if st != nil {
		src = st.externalSources
	}
	if src == nil {
		return "", false
	}
	src.mu.Lock()
	if len(src.files.selected) == 0 || src.files.closed {
		src.mu.Unlock()
		return "", false
	}
	src.files.closed = true
	var candidates []ExternalAgentFile
	for _, ref := range src.files.selected {
		candidates = append(candidates, src.files.offers[ref])
	}
	saveOnly := src.files.saveOnly
	src.mu.Unlock()

	const unavailable = "未能核实外部原件或交付授权，未发送附件。"
	b := st.outputBinding
	stage := st.textOutput
	collector, ok := s.artifactCollector.(*appservice.ArtifactCollector)
	if !ok || b == nil || stage == nil || msg == nil || msg.Role != "assistant" || msg.IsFallback || msg.SessionID != b.sessionID || msg.ID == "" || (plan != nil && plan.revision > 0) {
		return unavailable, true
	}
	port := s.businessPort()
	sender, ok := b.adapter.(generatedFileSender)
	principal, valid := port.PrincipalFromContext(ctx)
	if !ok || !valid || principal.TenantID != b.tenantID || principal.UserID != b.msg.UserID || principal.MessageID != b.msg.MessageID || !principal.AllowFileDelivery {
		return unavailable, true
	}
	q := principal.MessageText
	if types.ExplicitlyProhibitsPersistence(q) || st.prohibitPersistence {
		return unavailable, true
	}
	stage.mu.Lock()
	toolHeld := stage.heldByTool
	stage.mu.Unlock()
	hold := types.WantsFileSaveOnly(q)
	if hold || toolHeld {
		saveOnly = true
	}
	if !hold && !toolHeld && types.ExplicitlyProhibitsFileDelivery(q) {
		return unavailable, true
	}
	existing, _ := currentOctoOutputs(ctx)
	if len(msg.Artifacts) != 0 && len(existing) == 0 {
		return unavailable, true
	}
	var total int64
	for _, f := range existing {
		total += f.FileSize
	}
	maxAttachBytes := effectiveIMAttachmentBytes(ctx)
	var added types.MessageArtifacts
	var origins []externalFileOrigin
	var checks []func(context.Context) error
	var notes []string
	for _, candidate := range candidates {
		if len(existing)+len(added) >= maxDirectIMArtifactFiles || !externalOriginalNameAllowed(q, candidate.Name) ||
			!types.MatchesRequestedArtifactType(q, candidate.Name) || candidate.Size > maxAttachBytes-total {
			continue
		}
		check := func(c context.Context) error {
			if event.CheckCompletionEvidence(c) != nil {
				return ErrScopeDenied
			}
			if _, e := b.recheck(c); e != nil {
				return e
			}
			return candidate.Check(c)
		}
		call, err := port.WithCurrentFileDeliveryAuthority(port.WithFileDeliveryExtraCheck(ctx, check), true)
		if err != nil || port.ValidateFileDeliveryAuthority(call) != nil {
			continue
		}
		data, err := candidate.bytes(call)
		if err != nil || int64(len(data)) > maxAttachBytes-total {
			continue
		}
		file, err := collector.PersistExternalOriginal(call, msg.SessionID, msg.ID, b.tenantID, candidate.Name, data, port.ValidateFileDeliveryAuthority)
		if err != nil {
			continue
		}
		saved, err := s.readIMArtifact(call, file)
		if err != nil || !bytes.Equal(saved, data) || check(call) != nil {
			_ = collector.DiscardDeliveredText(call, msg.ID, file)
			continue
		}
		total += file.FileSize
		added = append(added, file)
		checks = append(checks, check)
		origins = append(origins, externalFileOrigin{Target: candidate.TargetID, Revision: candidate.Revision})
	}
	if len(added) == 0 {
		plan.markPartial()
		return unavailable, true
	}
	batch := append(slices.Clone(existing), added...)
	commitCtx := withIMTurnState(ctx, func(s *imTurnState) {
		s.externalFileOrigins = slices.Clone(origins)
		s.hasExternalFileOrigins = true
	})
	if toolHeld {
		commitCtx = withHeldOutputReceipt(commitCtx)
	}
	if b.commitOutputBatch(commitCtx, msg, batch, true, true, len(existing)) != nil {
		plan.markPartial()
		return "外部原件登记未确认，未发送附件。", true
	}
	src.mu.Lock()
	src.files.outputs = slices.Clone(added)
	src.mu.Unlock()
	msg.Artifacts = nil
	reportOutput(ctx, OutputProgress{Saved: len(added), SaveFailed: len(added) < len(candidates)})
	if len(added) < len(candidates) {
		plan.markPartial()
		notes = append(notes, fmt.Sprintf("所选 %d 件外部原件中仅保存了 %d 件。", len(candidates), len(added)))
	}
	report := outputReceipts(ctx, len(added))
	for j, file := range added {
		i := len(existing) + j
		state := "saved"
		if !saveOnly {
			state = "failed"
			call, err := port.WithCurrentFileDeliveryAuthority(port.WithFileDeliveryExtraCheck(ctx, checks[j]), true)
			if err == nil && port.ValidateFileDeliveryAuthority(call) == nil {
				if data, e := s.readIMArtifact(call, file); e == nil {
					sendErr := plan.sendFiles(call, originalReceipts(i, batch[i:i+1]), func() error {
						if e := port.ValidateFileDeliveryAuthority(call); e != nil {
							return e
						}
						return sender.SendGeneratedFile(call, &b.msg, file.FileName, data, mime.TypeByExtension(path.Ext(file.FileName)))
					})
					state = outputDeliveryState(sendErr)
					if state == "sent" {
						recordTeamFile(ctx)
					} else {
						plan.markPartial()
					}
				}
			}
			report(j, state)
		}
		if b.noteTeamReceipt(ctx, msg.ID, batch, i, state) != nil {
			plan.markPartial()
			notes = append(notes, "外部附件回执未确认，已停止后续发送。")
			break
		}
		label := teamReceiptLabel(state)
		if state == "saved" {
			label = "已保存未发送"
		}
		notes = append(notes, fmt.Sprintf("%d. %s（%s）", i+1, safeIMOutputName(file.FileName), label))
	}
	notes = append(notes, "可引用本人原提问回复「查看文件」核对原件。")
	return strings.Join(notes, "\n"), true
}
