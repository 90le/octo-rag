package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"unicode/utf16"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
)

type originalStage struct {
	bytes.Buffer
	limit int64
}

func (s *originalStage) Write(data []byte) (int, error) {
	limit := s.limit
	if limit <= 0 {
		limit = maxGeneratedFileBytes
	}
	if int64(len(data)) > limit-int64(s.Len()) {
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
	attachmentOnly bool
}

func hasOrderMarker(text string, markers ...string) bool {
	for _, marker := range markers {
		if strings.Contains(text, marker) {
			return true
		}
	}
	return false
}

func peerSendPrefix(text string) bool {
	text = strings.TrimSpace(text)
	return strings.HasSuffix(text, "发给") || strings.HasSuffix(text, "发送给") || strings.HasSuffix(text, "發給")
}

// resolveOriginalOrder only narrows routing after the model selects a server-issued
// handle. A peer label is provisional until originalTarget verifies the native span.
func resolveOriginalOrder(raw string, dm bool) (originalOrder, bool) {
	text := strings.TrimSpace(raw)
	if text == "" || octobusiness.ExplicitlyProhibitsFileDelivery(text) || octobusiness.WantsFileSaveOnly(text) {
		return originalOrder{}, false
	}
	order := originalOrder{attachmentOnly: hasOrderMarker(text, "必须以附件", "只用附件", "仅以附件", "不要发链接", "不要取件链接")}
	if _, tail, found := strings.Cut(text, "内部群["); found {
		id, rest, closed := strings.Cut(tail, "]")
		if _, err := wire.ParseScope(id, 2); err != nil || !closed || id == "." || id == ".." ||
			strings.ContainsAny(id, "[]@") || strings.ContainsAny(rest, "[]") {
			return originalOrder{}, false
		}
		order.groupID = id
	} else if strings.Contains(text, "内部群") {
		return originalOrder{}, false
	}
	group := hasOrderMarker(text, "发到本群", "发送到本群", "发到群里", "發到本群")
	subarea := hasOrderMarker(text, "发到本子区", "发送到本子区")
	if group || subarea {
		if dm || group && subarea || order.groupID != "" {
			return originalOrder{}, false
		}
		order.channelKind = "2"
		if subarea {
			order.channelKind = "5"
		}
	} else if order.groupID == "" {
		// Never substitute the current chat for a group identified only by name.
		for _, verb := range []string{"发到", "发送到", "發到"} {
			if _, destination, found := strings.Cut(text, verb); found && strings.Contains(destination, "群") {
				return originalOrder{}, false
			}
		}
	}
	order.direct = hasOrderMarker(strings.ToLower(text), "私发给我", "私信给我", "只发给我", "只发我",
		"单独发给我", "只私發給我", "to me privately")
	if before, after, found := strings.Cut(text, "@"); found && peerSendPrefix(before) {
		if order.direct || strings.Contains(after, "@") {
			return originalOrder{}, false
		}
		if i := strings.IndexAny(after, "，。！？,!?；;\r\n"); i >= 0 {
			after = after[:i]
		}
		if strings.TrimSpace(after) == "" {
			return originalOrder{}, false
		}
		order.direct, order.label = true, "@"+strings.TrimSpace(after)
	} else if found && hasOrderMarker(strings.Join(strings.Fields(text), ""), "发给@", "发送给@", "發給@") {
		return originalOrder{}, false
	}
	if order.direct && (order.groupID != "" || order.channelKind != "") {
		return originalOrder{}, false
	}
	return order, true
}

// recipientUID refuses plain names and UID-shaped strings. The platform must
// supply one exact mention span, confirmed against the current profile.
func (a *Adapter) recipientUID(ctx context.Context, in *im.IncomingMessage, label string) string {
	if label == "" {
		return in.UserID
	}
	var p wire.Payload
	if json.Unmarshal([]byte(in.Extra["octo_original_payload"]), &p) != nil {
		return ""
	}
	switch p.Type {
	case 1:
	case 14:
		// For rich-text messages, UTF-16 entity offsets match server-provided
		// plain text, or text-only blocks without synthetic "[图片]" insertions.
		if strings.TrimSpace(p.Plain) == "" {
			images, err := parseRichTextImages(p)
			if err != nil || len(images) > 0 {
				return ""
			}
		}
	default:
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
		if !peerSendPrefix(string(utf16.Decode(units[:e.Offset]))) || string(utf16.Decode(units[e.Offset:e.Offset+e.Length])) != label {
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
	if (in.PrivateOriginalReply() && !order.direct) || (order.channelKind != "" && order.channelKind != in.Extra["octo_channel_type"]) {
		return nil, im.ErrScopeDenied
	}
	target := *in
	target.Extra = map[string]string{}
	if order.groupID != "" {
		// The native group ID is taken only from the user's explicit group marker.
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

func (a *Adapter) verifyOriginalOrder(ctx context.Context, in, target *im.IncomingMessage, order originalOrder, ref types.KnowledgeOriginalRef) error {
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

// DeliverKnowledgeOriginal uses the existing native upload, delivery journal
// and receipt flow. The caller can only pass a turn-bound opaque reference.
func (a *Adapter) DeliverKnowledgeOriginal(ctx context.Context, in *im.IncomingMessage, selection string) (im.OctoSessionArtifactResult, error) {
	denied := im.OctoSessionArtifactResult{Message: "未发送。请核对原件版本和内部收件范围。其他群需指定已授权的内部群[群ID]，不能按群名转发。"}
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
	if batch, ok := types.OriginalBatchForDelivery(ctx, selection); ok {
		return a.deliverOriginalBatch(ctx, in, text, batch), nil
	}
	maxBytes := effectiveMaxGeneratedFileBytes(ctx)
	stage := originalStage{limit: maxBytes}
	selected, err := types.SelectedOriginal(ctx, selection)
	if err != nil || selected.Size <= 0 {
		return denied, nil
	}
	var dst io.Writer = &stage
	if selected.Size > maxBytes {
		dst = io.Discard
	}
	ref, err := types.ResolveKnowledgeOriginal(ctx, selection, dst)
	if errors.Is(err, types.ErrOriginalVersionChanged) {
		return im.OctoSessionArtifactResult{Message: "原件版本刚刚发生了更新，请重新获取后再发送。"}, nil
	}
	if err != nil || ref != selected || (selected.Size <= maxBytes && ref.Size != int64(stage.Len())) {
		return denied, nil
	}
	order, ok := resolveOriginalOrder(text, in.ChatType == im.ChatTypeDirect)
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
	plan := &originalDeliveryPlan{source: in, ref: ref, attachmentOnly: order.attachmentOnly, pickup: ref.Size > maxBytes}
	ctx = withOctoTurnState(ctx, func(s *octoTurnState) {
		s.frozenOriginal = string(frozen)
		s.hasFrozenOriginal = true
		s.originalDelivery = plan
	})
	err = a.sendGeneratedFileCtx(ctx, target, ref.Name, stage.Bytes(), "", func(checkCtx context.Context) error { return a.verifyOriginalOrder(checkCtx, in, target, order, ref) })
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
