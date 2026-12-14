package octointegration

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type lifecycleCommand struct {
	Action          string    `json:"action"`
	Revision        int64     `json:"revision"`
	Fingerprint     string    `json:"fingerprint"`
	Product         string    `json:"product"`
	Owner           string    `json:"owner"`
	SourceRef       string    `json:"source_ref"`
	Version         string    `json:"version"`
	ValidFrom       time.Time `json:"valid_from"`
	ValidUntil      time.Time `json:"valid_until"`
	RelatedID       string    `json:"related_id"`
	RelatedRevision int64     `json:"related_revision"`
}

type lifecycleView struct {
	Fingerprint string                   `json:"fingerprint"`
	Current     bool                     `json:"current"`
	Review      types.KnowledgeLifecycle `json:"review"`
}

func lifecycleSnapshot(doc *types.Knowledge, now time.Time) (lifecycleView, error) {
	v := lifecycleView{Fingerprint: types.KnowledgeFingerprint(doc)}
	if doc.OctoLifecycle == nil {
		v.Review.State = "unmanaged"
	} else if json.Unmarshal([]byte(*doc.OctoLifecycle), &v.Review) != nil || v.Review.Revision < 1 {
		return lifecycleView{}, ErrInvalid
	}
	plain := *doc
	plain.OctoLifecycle = nil
	v.Current = types.IsCurrentReferenceDocument(&plain) && types.KnowledgeLifecycleAllows(doc, now)
	return v, nil
}

func lifecycleMember(tx *gorm.DB, tenant uint64, user string, role types.TenantRole) error {
	var m types.TenantMember
	if !validID(user) {
		return ErrInvalid
	}
	if err := tx.Where("tenant_id = ? AND user_id = ? AND status = ?", tenant, user, types.TenantMemberStatusActive).First(&m).Error; err != nil {
		return err
	}
	if !m.Role.HasPermission(role) {
		return access.ErrForbidden
	}
	return nil
}

// persistReview is called with a locked source. The previous serialized review
// is also compared on SQLite, where SELECT FOR UPDATE is not available.
func persistReview(tx *gorm.DB, caller types.Caller, doc *types.Knowledge, v types.KnowledgeLifecycle, now time.Time) error {
	v.Revision++
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	q := tx.Table("knowledges").Where("id = ? AND tenant_id = ? AND knowledge_base_id = ? AND deleted_at IS NULL AND octo_content_revision = ?", doc.ID, doc.TenantID, doc.KnowledgeBaseID, doc.OctoContentRevision)
	if doc.OctoLifecycle == nil {
		q = q.Where("octo_lifecycle IS NULL")
	} else {
		q = q.Where("octo_lifecycle = ?", *doc.OctoLifecycle)
	}
	updated := q.UpdateColumn("octo_lifecycle", string(raw))
	if updated.Error != nil {
		return updated.Error
	}
	if updated.RowsAffected != 1 {
		return errStalePreview
	}
	encoded := string(raw)
	doc.OctoLifecycle = &encoded
	return tx.Create(&types.AuditLog{
		TenantID: doc.TenantID, ActorUserID: caller.UserID, ActorRole: string(caller.Role),
		ScopeType: "knowledge", ScopeID: doc.ID, Action: "octo.knowledge." + types.AuditAction(v.State), Details: types.JSON(raw), CreatedAt: now,
	}).Error
}

func (s *Store) lifecycle(ctx context.Context, tenant uint64, kb, id string, cmd *lifecycleCommand) (lifecycleView, error) {
	caller := types.CallerFromContext(ctx)
	_, key := types.TenantAPIKeyScopeFromContext(ctx)
	if tenant == 0 || caller.TenantID != tenant || key || !caller.Role.HasPermission(types.TenantRoleAdmin) || !validID(caller.UserID) {
		return lifecycleView{}, access.ErrForbidden
	}
	if !validID(kb) || !validID(id) {
		return lifecycleView{}, ErrInvalid
	}
	ids := []string{id}
	if cmd != nil {
		paired := cmd.Action == "replace" || cmd.Action == "conflict"
		if paired {
			if !validID(cmd.RelatedID) || cmd.RelatedID == id {
				return lifecycleView{}, ErrInvalid
			}
			ids = append(ids, cmd.RelatedID)
		} else if cmd.RelatedID != "" || cmd.RelatedRevision != 0 {
			return lifecycleView{}, ErrInvalid
		}
	}
	var result lifecycleView
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := lifecycleMember(tx, tenant, caller.UserID, types.TenantRoleAdmin); err != nil {
			return err
		}
		var docs []*types.Knowledge
		q := tx.Where("tenant_id = ? AND knowledge_base_id = ? AND id IN ?", tenant, kb, ids).Order("id")
		if cmd != nil {
			q = q.Clauses(clause.Locking{Strength: "UPDATE"})
		}
		if err := q.Find(&docs).Error; err != nil {
			return err
		}
		if len(docs) != len(ids) {
			return gorm.ErrRecordNotFound
		}
		if docs[0].ID != id {
			docs[0], docs[1] = docs[1], docs[0]
		}
		doc := docs[0]
		now := time.Now().UTC()
		view, err := lifecycleSnapshot(doc, now)
		if err != nil {
			return err
		}
		if cmd == nil {
			result = view
			return nil
		}
		if cmd.Revision != view.Review.Revision || cmd.Fingerprint != view.Fingerprint {
			return errStalePreview
		}
		if view.Review.State == "replaced" {
			return ErrInvalid
		}
		next := view.Review
		switch cmd.Action {
		case "submit":
			if !validID(cmd.Product) || !validID(cmd.Version) || !validID(cmd.SourceRef) || cmd.ValidFrom.IsZero() || !cmd.ValidUntil.After(cmd.ValidFrom) || !cmd.ValidUntil.After(now) {
				return ErrInvalid
			}
			if err := lifecycleMember(tx, tenant, cmd.Owner, types.TenantRoleContributor); err != nil {
				return err
			}
			next = types.KnowledgeLifecycle{
				Revision: cmd.Revision, State: "pending", Owner: cmd.Owner, Product: cmd.Product, SourceRef: cmd.SourceRef, Version: cmd.Version,
				ValidFrom: cmd.ValidFrom.UTC(), ValidUntil: cmd.ValidUntil.UTC(), Fingerprint: view.Fingerprint, SubmittedBy: caller.UserID,
			}
		case "approve":
			if next.State != "pending" || next.SubmittedBy == caller.UserID || next.Fingerprint != view.Fingerprint || !next.ValidUntil.After(now) {
				return ErrInvalid
			}
			if err := lifecycleMember(tx, tenant, next.Owner, types.TenantRoleContributor); err != nil {
				return err
			}
			plain := *doc
			plain.OctoLifecycle = nil
			if plain.ParseStatus != types.ParseStatusCompleted || !types.IsCurrentReferenceDocument(&plain) {
				return ErrInvalid
			}
			next.State, next.ReviewedBy, next.ReviewedAt = "approved", caller.UserID, now
		case "withdraw":
			if next.Revision == 0 {
				return ErrInvalid
			}
			next.State = "withdrawn"
		case "replace", "conflict":
			peer := docs[1]
			other, err := lifecycleSnapshot(peer, now)
			if err != nil {
				return err
			}
			if other.Review.Revision != cmd.RelatedRevision {
				return errStalePreview
			}
			if next.Revision == 0 || other.Review.Revision == 0 || other.Review.State == "replaced" || next.Product != other.Review.Product {
				return ErrInvalid
			}
			next.RelatedID = peer.ID
			if cmd.Action == "replace" {
				if !other.Current || other.Review.State != "approved" {
					return ErrInvalid
				}
				next.State = "replaced"
			} else {
				next.State = "conflict"
				other.Review.State, other.Review.RelatedID = "conflict", doc.ID
				if err := persistReview(tx, caller, peer, other.Review, now); err != nil {
					return err
				}
			}
		default:
			return ErrInvalid
		}
		if err := persistReview(tx, caller, doc, next, now); err != nil {
			return err
		}
		result, err = lifecycleSnapshot(doc, now)
		return err
	})
	if err != nil {
		return lifecycleView{}, err
	}
	return result, nil
}

// KnowledgeLifecycle handles authenticated administrative reviews only.
func (h *Handler) KnowledgeLifecycle(c *gin.Context) {
	var cmd *lifecycleCommand
	if c.Request.Method == http.MethodPut {
		cmd = &lifecycleCommand{}
		if !relayBody(c, cmd) {
			return
		}
	}
	data, err := h.store.lifecycle(c.Request.Context(), tenant(c), c.Param("id"), c.Param("knowledge_id"), cmd)
	respond(c, http.StatusOK, data, err)
}
