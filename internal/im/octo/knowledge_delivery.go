package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
)

type originalStage struct{ bytes.Buffer }

func (s *originalStage) Write(data []byte) (int, error) {
	if len(data) > maxGeneratedFileBytes-s.Len() {
		return 0, io.ErrShortBuffer
	}
	return s.Buffer.Write(data)
}

// originalOrder is a restrictive authorization check AFTER the entry model
// chose the delivery tool. It cannot start an action, pick a document or
// resolve an address from model output. Unsupported forms need clarification.
type originalOrder struct {
	channelKind    string
	groupID        string
	direct         bool
	label          string
	name           string
	attachmentOnly bool
}

func parseOriginalOrder(raw, name string, dm bool) (originalOrder, bool) {
	if raw == "" || name == "" || octobusiness.ExplicitlyProhibitsFileDelivery(raw) {
		return originalOrder{}, false
	}
	text := strings.TrimSpace(strings.TrimRight(strings.TrimSpace(raw), "。！!."))
	// Require the whole unquoted user instruction. A quoted command or an
	// injected sentence next to an ordinary search request is not consent.
	for _, prefix := range []string{"麻烦你", "麻烦", "请帮我", "请", "請", "帮我", "Please ", "please "} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimSpace(strings.TrimPrefix(text, prefix))
			break
		}
	}
	for _, prefix := range []string{"把", "将", "將"} {
		if strings.HasPrefix(text, prefix) {
			text = strings.TrimSpace(strings.TrimPrefix(text, prefix))
			break
		}
	}
	if strings.ContainsAny(name, "\r\n@") || strings.ContainsAny(text, "\r\n") {
		return originalOrder{}, false
	}
	for _, n := range []string{name, strings.TrimSuffix(name, path.Ext(name))} {
		if n == "" {
			continue
		}
		for _, selector := range []string{n, n + "原件", n + "的原件", "《" + n + "》原件", n + "原文件", n + "原檔"} {
			if !strings.HasPrefix(text, selector) {
				continue
			}
			tail := strings.TrimSpace(strings.TrimPrefix(text, selector))
			order := originalOrder{name: n}
			for _, marker := range []string{"必须以附件", "只用附件", "作为附件", "以附件形式", "仅以附件", "用附件", "以附件", "附件"} {
				if strings.HasPrefix(tail, marker) {
					order.attachmentOnly = true
					tail = strings.TrimSpace(strings.TrimPrefix(tail, marker))
					break
				}
			}
			switch tail {
			case "发到这里", "发送到这里", "发到当前会话", "發到這裡", "发送至当前会话":
				return order, true
			case "发到本群", "发送到本群", "发到群里", "發到本群":
				order.channelKind = "2"
				return order, !dm
			case "发到本子区", "发送到本子区":
				order.channelKind = "5"
				return order, !dm
			case "发给我", "发送给我", "发我", "傳給我", "發給我":
				return order, dm
			case "只发给我", "只私发给我", "仅私发给我", "私发给我", "私信给我", "只发我", "单独发给我", "只私發給我":
				order.direct = true
				return order, true
			}
			for _, prefix := range []string{"发到内部群[", "发送到内部群["} {
				if strings.HasPrefix(tail, prefix) && strings.HasSuffix(tail, "]") {
					id := strings.TrimSuffix(strings.TrimPrefix(tail, prefix), "]")
					if _, err := wire.ParseScope(id, 2); err != nil || id == "." || id == ".." || strings.ContainsAny(id, "[]@") {
						return originalOrder{}, false
					}
					order.groupID = id
					return order, true
				}
			}
			for _, prefix := range []string{"发给", "发送给", "發給", "私发给"} {
				if strings.HasPrefix(tail, prefix) {
					label := strings.TrimSpace(strings.TrimPrefix(tail, prefix))
					if strings.HasPrefix(label, "@") && len(label) > 1 && !strings.Contains(label[1:], "@") {
						order.direct = true
						order.label = label
						return order, true
					}
				}
			}
		}
		for _, verb := range []string{"send ", "send the original ", "deliver "} {
			switch strings.ToLower(text) {
			case verb + strings.ToLower(n) + " here":
				return originalOrder{name: n}, true
			case verb + strings.ToLower(n) + " to me privately":
				return originalOrder{name: n, direct: true}, true
			}
		}
	}
	return originalOrder{}, false
}

// recipientUID refuses plain names and UID-shaped strings. The platform must
// supply one exact mention span, confirmed against the current profile.
func (a *Adapter) recipientUID(ctx context.Context, in *im.IncomingMessage, label string) string {
	if label == "" {
		return in.UserID
	}
	var p wire.Payload
	if json.Unmarshal([]byte(in.Extra["octo_original_payload"]), &p) != nil || p.Type != 1 {
		return ""
	}
	units := utf16.Encode([]rune(p.Text()))
	var id string
	for _, e := range p.Mention.Entities {
		if e.UID == a.uid {
			continue
		}
		if id != "" || e.UID == "" || e.Offset < 0 || e.Offset >= len(units) || e.Length < 2 || e.Length > len(units)-e.Offset {
			return ""
		}
		if string(utf16.Decode(units[e.Offset:e.Offset+e.Length])) != label {
			return ""
		}
		id = e.UID
	}
	if id == "" || !slices.Contains(p.Mention.UIDs, id) || "@"+a.profileDisplayName(ctx, id) != label {
		return ""
	}
	return id
}

func (a *Adapter) originalTarget(ctx context.Context, in *im.IncomingMessage, order originalOrder) (*im.IncomingMessage, error) {
	if order.channelKind != "" && order.channelKind != in.Extra["octo_channel_type"] {
		return nil, im.ErrScopeDenied
	}
	target := *in
	target.Extra = map[string]string{}
	if order.groupID != "" {
		// The native group ID is taken only from the user's whole instruction.
		// Never quote a different conversation, even when the sender is a member.
		target.ChatType = im.ChatTypeGroup
		target.ChatID = order.groupID
		target.ThreadID = ""
		target.Quote = nil
		target.Extra["octo_channel_type"] = "2"
		target.Extra["octo_channel_id"] = order.groupID
		target.Extra["octo_group_id"] = order.groupID
	} else if order.direct {
		uid := a.recipientUID(ctx, in, order.label)
		if uid == "" || uid == a.uid {
			return nil, im.ErrScopeDenied
		}
		target.UserID = uid
		target.ChatID = ""
		target.ChatType = im.ChatTypeDirect
		target.ThreadID = ""
		target.Quote = nil
		target.Extra["octo_channel_type"] = "1"
		target.Extra["octo_channel_id"] = uid
	} else {
		for _, key := range []string{"octo_channel_id", "octo_channel_type", "octo_group_id", "octo_subarea_id", "octo_message_id", "octo_original_payload"} {
			target.Extra[key] = in.Extra[key]
		}
		if (target.ChatType == im.ChatTypeDirect) != (target.Extra["octo_channel_type"] == "1") {
			return nil, im.ErrScopeDenied
		}
	}
	return &target, nil
}

func (a *Adapter) verifyOriginalOrder(ctx context.Context, in, target *im.IncomingMessage, text string, order originalOrder, ref types.KnowledgeOriginalRef) error {
	if ctx.Err() != nil || a.db == nil || ref.TenantID != a.tenantID || ref.PolicyRevision == "" ||
		(ref.Kind != "original" && (!types.IsIMOriginalsLiveMode(ref.PolicyRevision) || ref.Kind != "markdown_export")) {
		return im.ErrScopeDenied
	}
	hash, err := types.RecheckIMOriginal(ctx, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID)
	if err != nil || hash != ref.SourceSHA256 || hash != ref.SHA256 {
		return im.ErrScopeDenied
	}
	source, err := a.AuthorizeExecution(ctx, nil, in)
	if err != nil || source == nil || !source.AllowOriginalDelivery || source.OpenOriginals != ref.PolicyRevision || !slices.Contains(source.OriginalKnowledgeBaseIDs, ref.KnowledgeBaseID) {
		return im.ErrScopeDenied
	}
	// Establish uniqueness independently of model-selected document IDs.
	if !a.uniqueOriginal(ctx, source, text, in.ChatType == im.ChatTypeDirect, order, ref) {
		return im.ErrScopeDenied
	}
	if order.direct || order.groupID != "" {
		if order.direct && a.recipientUID(ctx, in, order.label) != target.UserID {
			return im.ErrScopeDenied
		}
		dest, err := a.AuthorizeExecution(ctx, nil, target)
		if err != nil || dest == nil || !dest.AllowOriginalDelivery || dest.OpenOriginals != ref.PolicyRevision || dest.AccountID != source.AccountID || !slices.Contains(dest.OriginalKnowledgeBaseIDs, ref.KnowledgeBaseID) {
			return im.ErrScopeDenied
		}
	}
	return nil
}

func (a *Adapter) uniqueOriginal(ctx context.Context, source *im.ExecutionScope, text string, dm bool, order originalOrder, ref types.KnowledgeOriginalRef) bool {
	if types.IsIMOriginalsLiveMode(ref.PolicyRevision) {
		return a.uniqueLiveOriginal(ctx, source.OriginalKnowledgeBaseIDs, text, dm, order, ref)
	}
	rows, err := a.db.WithContext(ctx).Table("octo_open_knowledge_files").
		Select("knowledge_base_id, knowledge_id, resource_id, revision, sha256, name").
		Where("tenant_id = ? AND policy_revision = ? AND knowledge_base_id IN ? AND resource_id <> '' AND sha256 <> ''", a.tenantID, ref.PolicyRevision, source.OriginalKnowledgeBaseIDs).Rows()
	if err != nil {
		return false
	}
	// Early returns already deny the action. Full iteration checks rows.Err below.
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var f octointegration.OpenFile
		if rows.Scan(&f.KnowledgeBaseID, &f.KnowledgeID, &f.ResourceID, &f.Revision, &f.SHA256, &f.Name) != nil {
			return false
		}
		name := f.DistributionName()
		candidate, ok := parseOriginalOrder(text, name, dm)
		if !ok {
			continue
		}
		if found || candidate != order || name != ref.Name || f.KnowledgeBaseID != ref.KnowledgeBaseID || f.KnowledgeID != ref.KnowledgeID || f.ResourceID != ref.ResourceID || f.Revision != ref.SourceRevision || f.SHA256 != ref.SourceSHA256 {
			return false
		}
		found = true
	}
	return found && rows.Err() == nil
}

// Resolve names across the entire admitted scope, not just the model's chosen KB.
// Stream candidates and only look up the exact source after closing the cursor.
func (a *Adapter) uniqueLiveOriginal(ctx context.Context, ids []string, text string, dm bool, order originalOrder, ref types.KnowledgeOriginalRef) bool {
	db := a.db.WithContext(ctx)
	libraries := db.Table("knowledge_bases").Select("id").
		Where("tenant_id = ? AND id IN ? AND type IN ? AND is_temporary = FALSE AND deleted_at IS NULL",
			a.tenantID, ids, []string{"", "document"})
	rows, err := db.Model(&types.Knowledge{}).
		Select("id,tenant_id,knowledge_base_id,title,type,channel,parse_status,enable_status,file_name,file_hash,metadata,updated_at,octo_lifecycle,octo_content_revision").
		Where("tenant_id = ? AND knowledge_base_id IN (?) AND enable_status = ? AND deleted_at IS NULL",
			a.tenantID, libraries, "enabled").Where("type IS NULL OR type <> ?", "url").Rows()
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()
	found := false
	for rows.Next() {
		var k types.Knowledge
		if db.ScanRows(rows, &k) != nil {
			return false
		}
		if !types.IsCurrentReferenceDocument(&k) {
			continue
		}
		file := octointegration.OpenFile{Name: k.FileName}
		if file.Name == "" {
			file.Name = k.Title
		}
		if k.IsManual() {
			file.Name = (octointegration.OpenFile{Name: k.Title}).DistributionName() + ".md"
		}
		name := file.DistributionName()
		candidate, ok := parseOriginalOrder(text, name, dm)
		if !ok {
			continue
		}
		if found || candidate != order || name != ref.Name || k.KnowledgeBaseID != ref.KnowledgeBaseID || k.ID != ref.KnowledgeID {
			return false
		}
		found = true
	}
	if err := rows.Close(); err != nil || !found || rows.Err() != nil {
		return false
	}
	f, err := octointegration.NewStore(a.db).LiveOriginal(ctx, a.tenantID, ref.KnowledgeBaseID, ref.KnowledgeID)
	return err == nil && f.DistributionName() == ref.Name && f.ResourceID == ref.ResourceID &&
		f.Revision == ref.SourceRevision && f.SHA256 == ref.SourceSHA256
}

// DeliverKnowledgeOriginal uses the existing native upload, delivery journal
// and receipt flow. The caller can only pass a turn-bound opaque reference.
func (a *Adapter) DeliverKnowledgeOriginal(ctx context.Context, in *im.IncomingMessage, selection string) (im.OctoSessionArtifactResult, error) {
	denied := im.OctoSessionArtifactResult{Message: "未发送。请核对唯一的文件名、版本和内部收件范围。其他群需指定已授权的内部群[群ID]，不能按群名转发。"}
	p, ok := octobusiness.PrincipalFromContext(ctx)
	if !ok || in == nil || !p.AllowOriginalDelivery || p.Console || in.Platform != Platform || p.Validate == nil || p.MessageID != in.MessageID || p.UserID != in.UserID || p.ChannelID != a.channelID || p.TenantID != a.tenantID || in.MessageType != im.MessageTypeText {
		return denied, nil
	}
	text := p.MessageText
	if q, ok := types.OctoAddressedQuestion(in.Extra); ok {
		text = q
	}
	if octobusiness.ExplicitlyProhibitsFileDelivery(text) {
		return denied, nil
	}
	if batch, ok := types.SelectedBatch(ctx, selection); ok {
		return a.deliverOriginalBatch(ctx, in, text, batch), nil
	}
	var stage originalStage
	selected, err := types.SelectedOriginal(ctx, selection)
	if err != nil || selected.Size <= 0 {
		return denied, nil
	}
	var dst io.Writer = &stage
	if selected.Size > maxGeneratedFileBytes {
		dst = io.Discard
	}
	ref, err := types.ResolveKnowledgeOriginal(ctx, selection, dst)
	if err != nil || ref != selected || (selected.Size <= maxGeneratedFileBytes && ref.Size != int64(stage.Len())) {
		return denied, nil
	}
	order, ok := parseOriginalOrder(text, ref.Name, in.ChatType == im.ChatTypeDirect)
	if !ok {
		return denied, nil
	}
	target, err := a.originalTarget(ctx, in, order)
	if err != nil {
		return denied, nil
	}
	ctx, err = octobusiness.WithKnowledgeOriginalAuthority(ctx)
	if err != nil {
		return denied, nil
	}
	frozen, _ := json.Marshal([]any{ref.PolicyRevision, ref.KnowledgeBaseID, ref.KnowledgeID, ref.ResourceID, ref.SourceRevision, ref.SourceSHA256, in.UserID})
	plan := &originalDeliveryPlan{source: in, ref: ref, attachmentOnly: order.attachmentOnly, pickup: ref.Size > maxGeneratedFileBytes}
	ctx = withOctoTurnState(ctx, func(s *octoTurnState) {
		s.frozenOriginal = string(frozen)
		s.hasFrozenOriginal = true
		s.originalDelivery = plan
	})
	err = a.sendGeneratedFile(ctx, target, ref.Name, stage.Bytes(), "", func() error { return a.verifyOriginalOrder(ctx, in, target, text, order, ref) })
	if err != nil {
		var failure *fileFailure
		if errors.As(err, &failure) && failure.DeliveryOutcome() == "unknown" {
			if plan.pickup {
				return im.OctoSessionArtifactResult{Uncertain: true, Message: "内部取件入口的投递回执未知，未自动重发。"}, nil
			}
			return im.OctoSessionArtifactResult{Uncertain: true, Message: "原件投递结果待核对，未自动重发。"}, nil
		}
		if plan.pickup {
			if plan.attachmentOnly {
				return im.OctoSessionArtifactResult{Message: "当前渠道无法按要求发送此原始附件，未发送链接。可改为申请内部取件。"}, nil
			}
			return im.OctoSessionArtifactResult{Message: "未发送附件。内部取件不可用，请核对当前会话、身份绑定、文件大小和授权。"}, nil
		}
		return denied, nil
	}
	if plan.pickup {
		return im.OctoSessionArtifactResult{Accepted: true, Message: "平台已接受内部取件入口消息，尚未确认取件。未发送原始附件。"}, nil
	}
	return im.OctoSessionArtifactResult{Accepted: true, Message: "平台已接受原件消息，尚未确认收件人下载。"}, nil
}
