package octointegration

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const relayQuestionLimit int64 = 5

// ErrRelayCapacity leaves a registered turn pending. It is not a failed
// delivery or authorization to create another question or child.
var ErrRelayCapacity = errors.New("product relay is at capacity")

// Only stable target IDs, state changes and versions go to the audit log.
// Do not log transport errors, contacts, native IDs, prompts or answers.
func relayEvent(ctx context.Context, tx *gorm.DB, tenant uint64, target string, revision int64, event string) error {
	actor, _ := types.UserIDFromContext(ctx)
	details, err := json.Marshal(map[string]int64{"revision": revision})
	if err != nil {
		return err
	}
	return tx.Create(&types.AuditLog{
		TenantID: tenant, ScopeType: "octo_relay", ScopeID: target, Action: types.AuditAction("octo.relay." + event),
		ActorUserID: actor, ActorRole: string(types.CallerFromContext(ctx).Role),
		Details: types.JSON(details), CreatedAt: time.Now(),
	}).Error
}

func targetTurns(db *gorm.DB, tenant uint64, target string) *gorm.DB {
	return db.Table("octo_relay_turns AS r").
		Joins("JOIN octo_relay_threads AS t ON r.tenant_id=t.tenant_id AND r.thread_id=t.id").
		Where("t.tenant_id = ? AND t.target_id = ?", tenant, target)
}

// In-flight or ambiguous sends occupy a slot until the existing deadline.
// Uncertain turns without a hard deadline expire after max(WaitSeconds, 600s)
// so they cannot permanently exhaust a target's capacity.
// A verified answer awaiting delivery does not occupy the product's reader.
func activeRelayTurns(db *gorm.DB, tenant uint64, target string, revision, now int64) (int64, error) {
	var rows []struct {
		RelayTurn
		ThreadGeneration int64
	}
	err := targetTurns(db, tenant, target).
		Select("r.tenant_id, r.id, r.thread_id, r.request_key, r.original_id, r.deadline, r.wait_seconds, r.confirmed_at, r.cursor_seq, r.state, r.question_id, r.answer_ref, r.receipt_id, t.generation AS thread_generation").
		Where("t.target_revision = ?", revision).
		Where("r.state IN ('asking','waiting') OR (r.state = 'unknown' AND r.question_id = '')").
		Find(&rows).Error
	if err != nil {
		return 0, err
	}
	at := time.Unix(now, 0)
	var n int64
	for _, row := range rows {
		deadline := row.uncertainExpiry(row.ThreadGeneration)
		if deadline.IsZero() || at.Before(deadline) {
			n++
		}
	}
	return n, nil
}

type relayOperations struct {
	Revision       int64      `json:"revision"`
	Enabled        bool       `json:"enabled"`
	Access         string     `json:"access"`
	Membership     string     `json:"membership"`
	Limit          int64      `json:"limit"`
	Active         int64      `json:"active"`
	Pending        int64      `json:"pending"`
	Limited        bool       `json:"limited"`
	Unknown        int64      `json:"unknown"`
	Cancelled      int64      `json:"cancelled"`
	Expired        int64      `json:"expired"`
	Submitted      int64      `json:"submitted"`
	Responses      int64      `json:"responses"`
	Answers        int64      `json:"answers"`
	Clarifications int64      `json:"clarifications"`
	Supplemented   int64      `json:"supplemented"`
	Insufficient   int64      `json:"insufficient"`
	AnswerRate     *float64   `json:"answer_rate"`
	Delivered      int64      `json:"delivered"`
	LastDelivered  *time.Time `json:"last_delivered_at"`
}

func (s *RelayStore) operations(ctx context.Context, tenant uint64, id string) (relayOperations, error) {
	var out relayOperations
	if tenant == 0 || !validID(id) {
		return out, ErrInvalid
	}
	t, err := s.Target(ctx, tenant, id)
	if err != nil {
		return out, err
	}
	db := s.db.WithContext(ctx)
	now := time.Now().Unix()
	err = targetTurns(db, tenant, id).Select(`
 COUNT(CASE WHEN r.question_id <> '' THEN 1 END) AS submitted,
 COUNT(CASE WHEN r.answer_ref <> '' THEN 1 END) AS responses,
 COUNT(CASE WHEN r.state = 'delivered' THEN 1 END) AS delivered,
 COUNT(CASE WHEN r.state = 'unknown' THEN 1 END) AS unknown,
 COUNT(CASE WHEN r.state = 'cancelled' THEN 1 END) AS cancelled`).Scan(&out).Error
	if err != nil {
		return out, err
	}
	var activeRows []RelayTurn
	if err = targetTurns(db, tenant, id).
		Select("r.tenant_id, r.id, r.thread_id, r.request_key, r.original_id, r.deadline, r.wait_seconds, r.confirmed_at, r.cursor_seq, r.state, r.question_id, r.answer_ref, r.receipt_id").
		Where("r.state IN ('pending','asking','waiting','ready','delivering')").Find(&activeRows).Error; err != nil {
		return out, err
	}
	at := time.Unix(now, 0)
	for _, row := range activeRows {
		deadline := row.DeadlineTime()
		if !deadline.IsZero() && !at.Before(deadline) {
			out.Expired++
		}
	}
	var pendingRows []RelayTurn
	if err = targetTurns(db, tenant, id).
		Select("r.tenant_id, r.id, r.thread_id, r.request_key, r.original_id, r.deadline, r.wait_seconds, r.confirmed_at, r.cursor_seq, r.state, r.question_id, r.answer_ref, r.receipt_id").
		Where("t.target_revision = ? AND r.state = 'pending'", t.Revision).Find(&pendingRows).Error; err != nil {
		return out, err
	}
	for _, row := range pendingRows {
		deadline := row.DeadlineTime()
		if deadline.IsZero() || at.Before(deadline) {
			out.Pending++
		}
	}
	out.Revision = t.Revision
	out.Enabled = t.Enabled
	out.Limit = relayQuestionLimit
	out.Membership = "not_checked"
	out.Active, err = activeRelayTurns(db, tenant, id, t.Revision, now)
	if err != nil {
		return out, err
	}
	out.Limited = out.Active >= out.Limit

	events := func() *gorm.DB {
		return db.Model(&types.AuditLog{}).Where("tenant_id = ? AND scope_type = ? AND scope_id = ?", tenant, "octo_relay", id)
	}
	var counters struct{ Classified, Answers, Clarifications, Supplemented, Insufficient int64 }
	err = events().Select(`COUNT(*) AS classified,
		COUNT(CASE WHEN action IN ('octo.relay.answered','octo.relay.supplemented') THEN 1 END) AS answers,
		COUNT(CASE WHEN action = 'octo.relay.clarification' THEN 1 END) AS clarifications,
		COUNT(CASE WHEN action = 'octo.relay.supplemented' THEN 1 END) AS supplemented,
		COUNT(CASE WHEN action = 'octo.relay.insufficient' THEN 1 END) AS insufficient`).
		Where("action IN ('octo.relay.answered','octo.relay.clarification','octo.relay.file_only','octo.relay.supplemented','octo.relay.insufficient')").Scan(&counters).Error
	if err != nil {
		return out, err
	}
	out.Answers = counters.Answers
	out.Clarifications, out.Supplemented, out.Insufficient = counters.Clarifications, counters.Supplemented, counters.Insufficient
	// Historical rows, audit retention or a concurrent transition can leave
	// incomplete evidence. Never turn an unclassified response into a success.
	if out.Submitted > 0 && out.Responses == counters.Classified && out.Responses <= out.Submitted {
		rate := float64(out.Answers) / float64(out.Submitted)
		out.AnswerRate = &rate
	}
	var last types.AuditLog
	if err = events().Select("created_at").Where("action = ?", "octo.relay.delivered").Order("id DESC").Limit(1).Find(&last).Error; err != nil {
		return out, err
	}
	if !last.CreatedAt.IsZero() {
		out.LastDelivered = &last.CreatedAt
	}
	out.Access = "not_checked"
	if !t.Enabled {
		out.Access = "paused"
		var event types.AuditLog
		err = events().Select("action").Where("action IN ('octo.relay.enabled','octo.relay.paused','octo.relay.revoked')").Order("id DESC").Limit(1).Find(&event).Error
		if err != nil {
			return out, err
		}
		if event.Action == "octo.relay.revoked" {
			out.Access = "revoked"
		}
	}
	rev, err := connectionRevision(db, t)
	if errors.Is(err, ErrRelayRevoked) || errors.Is(err, gorm.ErrRecordNotFound) || (err == nil && rev != t.ConnectionRevision) {
		out.Access = "connection_changed"
		return out, nil
	}
	return out, err
}

// RelayOperations reports local evidence only. Opening this page cannot
// contact the platform, enable a destination or retry a pending delivery.
func (h *Handler) RelayOperations(c *gin.Context) {
	data, err := h.store.Relay(nil).operations(c.Request.Context(), tenant(c), c.Param("target_id"))
	respond(c, http.StatusOK, data, err)
}

// PauseRelayTarget fences old claims. There is deliberately no HTTP resume:
// only a trusted adapter can re-check the original delegation and issue it.
func (h *Handler) PauseRelayTarget(c *gin.Context) {
	var req struct {
		Revision int64 `json:"revision"`
	}
	if !relayBody(c, &req) {
		return
	}
	if req.Revision < 1 {
		respond(c, 0, nil, ErrInvalid)
		return
	}
	revision, err := h.store.Relay(nil).pauseRelay(c.Request.Context(), tenant(c), c.Param("target_id"), req.Revision, false)
	if errors.Is(err, ErrRelayDenied) {
		err = errStalePreview
	}
	respond(c, http.StatusOK, gin.H{"enabled": false, "revision": revision}, err)
}
