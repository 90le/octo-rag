package issues

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ManualReplyTarget executes the ManualReplyTarget operation on Service.
func (s *Service) ManualReplyTarget(
	ctx context.Context, issue *shared.Issue, target string,
) (shared.ManualReplyTarget, *shared.EvidenceMessage, error) {
	var result shared.ManualReplyTarget
	if issue.ArchiveState != "" || !shared.ValidText(issue.MessageID, 255) || (!issue.IsDirect && issue.GroupID == "") {
		return result, nil, shared.ErrReplySource
	}
	if !issue.IsDirect {
		if _, err := s.RetestAgent(ctx, issue); err != nil {
			return result, nil, shared.ErrReplySource
		}
	}
	lookup := func(id string) (shared.EvidenceInbox, error) {
		var entry shared.EvidenceInbox
		err := s.DB.WithContext(ctx).Table("octo_message_inbox").
			Where("tenant_id = ? AND channel_id = ? AND message_id = ?", issue.TenantID, issue.ChannelID, id).
			Take(&entry).Error
		return entry, err
	}
	inboxID := issue.MessageID
	row, err := lookup(inboxID)
	if err != nil {
		return result, nil, shared.ErrReplySource
	}
	msg := row.Message(issue)
	if msg == nil {
		return result, nil, shared.ErrReplySource
	}
	if target == "question" && issue.IdempotencyKey != shared.QualityIssueKey(issue) &&
		(!issue.IsDirect || msg.Quote != nil) {
		originalID, originalUser := msg.OriginalQuestionAnchor()
		if originalID == "" || originalUser == "" || msg.Quote == nil || !msg.Quote.IsBotMessage ||
			!strings.HasPrefix(inboxID, "octo:"+msg.Quote.SenderID+":") {
			return result, nil, shared.ErrReplySource
		}
		inboxID = "octo:" + msg.Quote.SenderID + ":" + originalID
		row, err = lookup(inboxID)
		if err != nil || row.State != "delivered" {
			return result, nil, shared.ErrReplySource
		}
		sourceIssue := *issue
		sourceIssue.ReporterUID = originalUser
		msg = row.Message(&sourceIssue)
		if msg == nil || msg.Extra["octo_message_id"] != originalID {
			return result, nil, shared.ErrReplySource
		}
	}
	if msg.Extra["octo_card_event_key"] != "" || shared.DecimalNativeID([]byte(msg.Extra["octo_message_id"])) == "" {
		return result, nil, shared.ErrReplySource
	}
	if issue.IsDirect && (msg.UserID != issue.ReporterUID ||
		(issue.ScopeID != "dm:"+msg.UserID && issue.ScopeID != "")) {
		return result, nil, shared.ErrReplySource
	}
	resolvedScopeID := issue.ScopeID
	if issue.IsDirect && resolvedScopeID == "" {
		resolvedScopeID = "dm:" + msg.UserID
	}
	result = shared.ManualReplyTarget{
		TenantID: issue.TenantID, ChannelID: issue.ChannelID, ScopeID: resolvedScopeID, AccountID: issue.AccountID,
		LibraryID: issue.KnowledgeBaseID, InboxID: inboxID, SourceDigest: shared.Digest(row.Input, row.Authority),
		IsDirect: issue.IsDirect,
	}
	return result, msg, nil
}

// ManualSourceDigest binds a prepared reply to the evidence loaded by Octo's adapter.
func ManualSourceDigest(input, authority string) string { return shared.Digest(input, authority) }

// PreviewIssueReply executes the PreviewIssueReply operation on Service.
func (s *Service) PreviewIssueReply(ctx context.Context, issueID, targetKind, body string) (*shared.ManualReply, error) {
	if !shared.Contains([]string{"question", "feedback"}, targetKind) || !shared.ValidText(body, 2500) {
		return nil, shared.ErrInvalid
	}
	p, _ := shared.CurrentPrincipal(ctx)
	issue, _, err := s.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	target, msg, err := s.ManualReplyTarget(ctx, issue, targetKind)
	if err != nil {
		return nil, err
	}
	cb := s.Callbacks()
	if cb.ManualReplyRecipientName != nil {
		msg.UserName, err = cb.ManualReplyRecipientName(ctx, target)
		if err != nil {
			return nil, shared.ErrReplySource
		}
	}
	reply := shared.ManualReply{
		ID: uuid.NewString(), TenantID: p.TenantID, IssueID: issue.ID, ActorUID: p.UserID,
		ChannelID: issue.ChannelID, ScopeName: issue.ScopeName, Target: targetKind,
		UserName: msg.UserName, UserUID: msg.UserID, MessageID: msg.Extra["octo_message_id"],
		Body: "【人工回复】\n" + strings.TrimSpace(body), Signature: target.SourceDigest, Status: "preview",
	}
	err = s.DB.WithContext(ctx).Create(&reply).Error
	return &reply, err
}

// SendIssueReply executes the SendIssueReply operation on Service.
func (s *Service) SendIssueReply(ctx context.Context, issueID, id string) (*shared.ManualReply, error) {
	p, err := shared.CurrentPrincipal(ctx)
	if err != nil || !p.Console {
		return nil, shared.ErrDenied
	}
	issue, _, err := s.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	query := func(call context.Context) *gorm.DB {
		return s.DB.WithContext(call).Model(&shared.ManualReply{}).
			Where("tenant_id = ? AND issue_id = ? AND id = ?", p.TenantID, issue.ID, id)
	}
	var reply shared.ManualReply
	if err = query(ctx).Where("actor_uid = ?", p.UserID).Take(&reply).Error; err != nil {
		return nil, err
	}
	if reply.Status != "preview" {
		return &reply, nil
	}
	cb := s.Callbacks()
	if time.Since(reply.CreatedAt) > 15*time.Minute || cb.ManualReplyDelivery == nil {
		return nil, shared.ErrConflict
	}
	target, source, err := s.ManualReplyTarget(ctx, issue, reply.Target)
	if err != nil || target.SourceDigest != reply.Signature ||
		source.UserID != reply.UserUID || source.Extra["octo_message_id"] != reply.MessageID {
		return nil, shared.ErrReplySource
	}
	err = s.DB.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		claim := tx.Model(&shared.ManualReply{}).
			Where("id = ? AND tenant_id = ? AND status = ?", reply.ID, p.TenantID, "preview").
			Update("status", "sending")
		if claim.Error != nil {
			return claim.Error
		}
		if claim.RowsAffected != 1 {
			return shared.ErrConflict
		}
		return shared.Audit(tx, p, "octo.issue.reply_claimed", issue.ID, map[string]string{"reply_id": reply.ID})
	})
	if err != nil {
		return nil, err
	}
	receipt, sendErr := cb.ManualReplyDelivery(ctx, target, reply.ID, reply.Body)
	reply.Status, reply.Receipt = "sent", receipt
	if sendErr != nil || receipt == "" {
		reply.Status = "uncertain"
		if errors.Is(sendErr, shared.ErrDenied) {
			reply.Status = "blocked"
		}
	}
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	err = query(write).Updates(map[string]any{"status": reply.Status, "receipt": reply.Receipt}).Error
	return &reply, err
}

// IssueReplies executes the IssueReplies operation on Service.
func (s *Service) IssueReplies(ctx context.Context, issueID string) ([]shared.ManualReply, error) {
	issue, _, err := s.GetIssue(ctx, issueID)
	if err != nil {
		return nil, err
	}
	rows := []shared.ManualReply{}
	err = s.DB.WithContext(ctx).
		Where("tenant_id = ? AND issue_id = ? AND status <> 'preview'", issue.TenantID, issue.ID).
		Order("created_at DESC, id").Limit(50).Find(&rows).Error
	for i := range rows {
		if rows[i].Status == "sending" && time.Since(rows[i].UpdatedAt) > 2*time.Minute {
			rows[i].Status = "uncertain"
		}
	}
	return rows, err
}
