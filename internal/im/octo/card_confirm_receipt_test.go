package octo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/Tencent/WeKnora/internal/octobusiness"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func receiptAction(p octobusiness.Proposal, id uint64, action string) cardAction {
	return cardAction{
		EventID: id, MessageID: "987654", ChannelID: "group", ChannelType: 2, OperatorUID: p.UserID, ActionID: action,
	}
}

func receiptRoute(t *testing.T, a *Adapter) func(context.Context, *im.IncomingMessage) error {
	t.Helper()
	return a.confirmationHandler(func(context.Context, *im.IncomingMessage) error {
		t.Error("approval went to normal dispatch")
		return nil
	})
}

func TestCardConfirmationReceiptAcrossPollsAndDeliveryRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		action, opposite, status string
		mutations                int32
	}{
		{"knowledge_confirm", "knowledge_cancel", "completed", 1},
		{"knowledge_cancel", "knowledge_confirm", "cancelled", 0},
	} {
		t.Run(tc.action, func(t *testing.T) {
			ctx := context.Background()
			a, p, calls := confirmationFixture(t)
			route := receiptRoute(t, a)
			var source im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, p.SourceMessageID).Input), &source))
			// A completed team may own file, card and quality metadata. None
			// belongs to a new approval input.
			source.Extra[teamClaimKey] = "012345abcdef"
			source.Extra[teamProgressKey] = "old-card"
			source.Extra["octo_progress_control"] = "true"
			source.Extra[fileDeliveryGuardKey] = "previous"
			source.Extra[octobusiness.QualityTurnKey] = "old-evidence"
			source.FileKey, source.FileName, source.FileSize = "old-file", "old-name", 123
			source.Quote = &im.QuotedMessage{IsBotMessage: true}
			data, err := json.Marshal(source)
			require.NoError(t, err)
			require.NoError(t, a.inboxQuery(ctx, p.SourceMessageID).Update("input", string(data)).Error)

			var sends atomic.Int32
			var clientID atomic.Value
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					ID string `json:"client_msg_no"`
				}
				if r.URL.Path != "/v1/bot/sendMessage" || json.NewDecoder(r.Body).Decode(&body) != nil || body.ID == "" {
					t.Error("invalid receipt request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if sends.Add(1) == 1 {
					clientID.Store(body.ID)
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if body.ID != clientID.Load() {
					t.Error("delivery retry changed idempotency key")
				}
				_, _ = w.Write([]byte(`{"message_id":"987655"}`))
			}))
			t.Cleanup(server.Close)
			a.api.base = server.URL

			initial := receiptAction(p, 5, tc.action)
			for _, action := range []cardAction{initial, initial, receiptAction(p, 6, tc.action), receiptAction(p, 4, tc.opposite)} {
				require.NoError(t, a.recordCardEvent(ctx, action))
				a.processWaitingCardEvents(ctx, route)
			}
			require.Equal(t, int32(1), sends.Load(), "a late click sent a second receipt")
			var rows []Inbox
			require.NoError(t, a.db.Where("message_id LIKE ?", "octo:bot:card:%").Find(&rows).Error)
			require.Len(t, rows, 1)
			require.Equal(t, "reply_pending", rows[0].State)
			var admitted im.IncomingMessage
			require.NoError(t, json.Unmarshal([]byte(rows[0].Input), &admitted))
			require.Equal(t, cardEventKey(initial), admitted.Extra[confirmationOriginKey])
			require.Equal(t, "1", admitted.Extra[fileDeliveryGuardKey])
			for _, key := range []string{teamClaimKey, teamProgressKey, "octo_progress_control", octobusiness.QualityTurnKey} {
				require.NotContains(t, admitted.Extra, key)
			}
			require.Empty(t, admitted.FileKey)
			require.Empty(t, admitted.FileName)
			require.Zero(t, admitted.FileSize)
			require.Nil(t, admitted.Quote)

			a.recoverInbox(ctx, route)
			a.recoverInbox(ctx, route)
			require.Equal(t, int32(2), sends.Load())
			require.Equal(t, "delivered", inboxRow(t, a, rows[0].MessageID).State)
			require.NoError(t, a.db.Model(&confirmationCard{}).Where("proposal_id = ?", p.ID).Update("state", "closed").Error)
			require.NoError(t, a.recordCardEvent(ctx, receiptAction(p, 7, tc.action)))
			a.processWaitingCardEvents(ctx, route)
			require.Equal(t, int32(2), sends.Load())
			require.Equal(t, tc.mutations, calls.Load())
			var saved octobusiness.Proposal
			require.NoError(t, a.db.First(&saved, "id = ?", p.ID).Error)
			require.Equal(t, tc.status, saved.Status)
			var count int64
			require.NoError(t, a.db.Model(&storedCardEvent{}).Where("state = ?", "processed").Count(&count).Error)
			require.Equal(t, int64(4), count)
			require.NoError(t, a.db.Model(&types.AuditLog{}).Where("scope_id = ?", p.ID).Count(&count).Error)
			require.Equal(t, int64(tc.mutations), count)
		})
	}
}

func TestCardConfirmationFirstAdmissionOwnsPendingDecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, p, calls := confirmationFixture(t)
	route := receiptRoute(t, a)
	first := receiptAction(p, 1, "knowledge_confirm")
	require.NoError(t, a.recordCardEvent(ctx, first))
	a.processWaitingCardEvents(ctx, func(context.Context, *im.IncomingMessage) error {
		return context.DeadlineExceeded // the call failed before Confirm
	})
	require.Zero(t, calls.Load())
	// Only the original event may use the queued retry.
	next := receiptAction(p, 2, "knowledge_cancel")
	require.NoError(t, a.recordCardEvent(ctx, next))
	var late storedCardEvent
	require.NoError(t, a.db.First(&late, "event_key = ?", cardEventKey(next)).Error)
	handled, err := a.acceptConfirmationEvent(ctx, late, route)
	require.NoError(t, err)
	require.True(t, handled)
	var queued Inbox
	require.NoError(t, a.db.First(&queued, "state = ?", "queued").Error)
	var msg im.IncomingMessage
	require.NoError(t, json.Unmarshal([]byte(queued.Input), &msg))
	require.Equal(t, cardEventKey(first), msg.Extra[confirmationOriginKey])
	msg.Extra[confirmationOriginKey] = cardEventKey(next)
	require.ErrorIs(t, route(ctx, &msg), im.ErrScopeDenied)
	a.processWaitingCardEvents(ctx, route)
	require.Equal(t, int32(1), calls.Load())
	require.Equal(t, "delivered", inboxRow(t, a, queued.MessageID).State)
}

func TestCardConfirmationLegacyQueueHasOneReceipt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	a, p, calls := confirmationFixture(t)
	route := receiptRoute(t, a)
	for _, id := range []uint64{1, 2} {
		action := receiptAction(p, id, "knowledge_confirm")
		require.NoError(t, a.recordCardEvent(ctx, action))
		key := cardEventKey(action)
		require.NoError(t, a.setCardEventState(ctx, key, "processed"))
		var legacy im.IncomingMessage
		require.NoError(t, json.Unmarshal([]byte(inboxRow(t, a, p.SourceMessageID).Input), &legacy))
		legacy.MessageID = "octo:" + a.uid + ":card:" + key
		legacy.MessageType = im.MessageTypeText
		legacy.Content = "确认 " + p.ID
		legacy.Extra["octo_message_id"] = action.MessageID
		legacy.Extra["octo_card_event_key"] = key
		legacy.Extra["octo_command_text"] = legacy.Content
		require.NoError(t, a.accept(ctx, &legacy, func(context.Context, *im.IncomingMessage) error { return nil }))
	}
	a.recoverInbox(ctx, route)
	a.recoverInbox(ctx, route)
	require.Equal(t, int32(1), calls.Load())
	for _, state := range []string{"delivered", "finished"} {
		var n int64
		require.NoError(t, a.db.Model(&Inbox{}).Where("message_id LIKE ? AND state = ?", "octo:bot:card:%", state).Count(&n).Error)
		require.Equal(t, int64(1), n, state)
	}
}

func TestCardConfirmationRejectedPreviewOffersTextCancellation(t *testing.T) {
	t.Parallel()
	a, p, _ := confirmationFixture(t)
	ctx := context.Background()
	var previews atomic.Int32
	a.business.Management = func(_ context.Context, _ octobusiness.Principal, _ octobusiness.ManagementInput, preview bool) (map[string]any, error) {
		require.True(t, preview)
		previews.Add(1)
		return nil, octobusiness.ErrConflict
	}
	for _, id := range []uint64{2, 3} {
		require.NoError(t, a.recordCardEvent(ctx, receiptAction(p, id, "knowledge_confirm")))
		a.processWaitingCardEvents(ctx, receiptRoute(t, a))
	}
	require.Equal(t, int32(1), previews.Load())
	var receipt Inbox
	require.NoError(t, a.db.First(&receipt, "message_id LIKE ?", "octo:bot:card:%").Error)
	require.Equal(t, "delivered", receipt.State)
	require.Contains(t, receipt.Reply, "取消 "+p.ID)
}
