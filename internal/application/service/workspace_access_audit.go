package service

import (
	"context"
	"encoding/json"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// Authority cannot disappear on a rename, an edit or a replacement of the
// logical file ID. A clean rebuild uses a separate authorized baseline.
func retainsWorkspaceOrigins(base *WorkspaceManifest, next WorkspaceCommit) bool {
	origins := map[types.KnowledgeOriginalRef]bool{}
	references := map[types.WorkspaceSourceRef]bool{}
	for _, file := range next.Files {
		for _, source := range file.Sources {
			origins[source] = true
		}
		for _, ref := range file.SourceRefs {
			references[ref] = true
		}
	}
	for _, file := range base.Files {
		for _, source := range file.Sources {
			if !origins[source] {
				return false
			}
		}
		for _, ref := range file.SourceRefs {
			if !references[ref] {
				return false
			}
		}
	}
	// A different runtime requires an explicit migration that can prove the
	// complete upstream skill lineage. A version replacement cannot drop it.
	if base.Runtime != nil && (next.Runtime == nil || *base.Runtime != *next.Runtime) {
		return false
	}
	return true
}

func workspaceAudit(tx *gorm.DB, scope WorkspaceScope, action string, outcome types.AuditOutcome) error {
	identity, _ := json.Marshal(scope)
	return tx.Create(&types.AuditLog{
		TenantID: scope.TenantID, Action: types.AuditAction("workspace." + action),
		ActorUserID: workspaceDigest([]byte(scope.Subject)), ScopeType: "workspace", ScopeID: workspaceDigest(identity),
		TargetType: scope.Channel, TargetID: workspaceDigest([]byte(scope.ProjectID)), Outcome: outcome,
		Details: types.JSON("{}"), CreatedAt: time.Now().UTC(),
	}).Error
}

// Denials are recorded outside the rolled back transaction. They never
// include user content, resource handles, storage locators or error text.
func (s *WorkspaceManifestStore) recordAccess(ctx context.Context, scope WorkspaceScope, action string, cause error) {
	if cause == nil {
		return
	}
	detached, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	_ = workspaceAudit(s.db.WithContext(detached), scope, action, types.AuditOutcomeDenied)
}
