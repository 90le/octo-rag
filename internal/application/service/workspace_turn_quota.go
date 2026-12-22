package service

import (
	"encoding/json"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type workspaceUsage struct {
	TenantID  uint64
	Bucket    string
	UsedBytes int64
}

func (workspaceUsage) TableName() string { return "octo_workspace_usage" }

type workspaceWrite struct {
	ScopeKey, OperationID                        string
	TenantID                                     uint64
	SessionKey, SubjectKey, LeaseID, RequestHash string
	LandedBytes                                  int64
	StoreKey                                     string
	ReservedBytes                                int64
	State, StagedJSON                            string
	ExpiresAt                                    time.Time
}

func (workspaceWrite) TableName() string { return "octo_workspace_writes" }

func workspaceBuckets(scope WorkspaceScope) [3]string {
	// IM native IDs are stable across groups. Never charge the synthetic user
	// or the tenant providing a borrowed runtime.
	return [3]string{"tenant", workspaceDigest([]byte(scope.Channel + "/user/" + scope.Subject)), workspaceDigest([]byte("session/" + scope.SessionID))}
}

// Serialize the tenant before consulting counters or holds. On upgrades rebuild
// counters from live claims once, in the same transaction as the first write.
func lockWorkspaceUsage(tx *gorm.DB, tenant uint64) error {
	insert := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&workspaceUsage{TenantID: tenant, Bucket: "tenant"})
	if insert.Error != nil {
		return insert.Error
	}
	var row workspaceUsage
	if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=? AND bucket='tenant'", tenant).Take(&row).Error; err != nil {
		return err
	}
	if insert.RowsAffected == 0 {
		return nil
	}
	versions := tx.Table("octo_workspace_claims c").Joins("JOIN octo_workspace_heads h ON h.scope_key=c.scope_key").
		Select("c.scope_key, c.file_id, c.version_id, MAX(c.byte_size) AS bytes").Where("h.tenant_id=?", tenant).Group("c.scope_key,c.file_id,c.version_id")
	var totals []struct {
		ScopeKey, IdentityJSON string
		Total                  int64
	}
	if err := tx.Table("(?) AS v", versions).Joins("JOIN octo_workspace_heads h ON h.scope_key=v.scope_key").Select("v.scope_key,h.identity_json,SUM(v.bytes) AS total").Group("v.scope_key,h.identity_json").Scan(&totals).Error; err != nil {
		return err
	}
	for _, r := range totals {
		var sc WorkspaceScope
		if json.Unmarshal([]byte(r.IdentityJSON), &sc) != nil || !sc.valid() || sc.TenantID != tenant || workspaceDigest([]byte(r.IdentityJSON)) != r.ScopeKey {
			return ErrWorkspaceUnavailable
		}
		if err := adjustWorkspaceUsage(tx, sc, r.Total); err != nil {
			return err
		}
	}
	return nil
}

func adjustWorkspaceUsage(tx *gorm.DB, scope WorkspaceScope, delta int64) error {
	if delta == 0 {
		return nil
	}
	for _, key := range workspaceBuckets(scope) {
		if delta > 0 {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&workspaceUsage{TenantID: scope.TenantID, Bucket: key}).Error; err != nil {
				return err
			}
		}
		result := tx.Model(&workspaceUsage{}).Where("tenant_id=? AND bucket=?", scope.TenantID, key).UpdateColumn("used_bytes", gorm.Expr("used_bytes + ?", delta))
		if result.Error != nil || result.RowsAffected != 1 {
			return ErrWorkspaceUnavailable
		}
	}
	return nil
}

func workspaceCapacity(tx *gorm.DB, scope WorkspaceScope, decision WorkspaceDecision, extra int64, own *workspaceWrite) error {
	keys := workspaceBuckets(scope)
	var usage []workspaceUsage
	if err := tx.Where("tenant_id=? AND bucket IN ?", scope.TenantID, keys[:]).Find(&usage).Error; err != nil {
		return err
	}
	var holds struct{ Total, Personal, Session int64 }
	q := tx.Model(&workspaceWrite{}).Where("tenant_id=? AND state='active' AND expires_at>?", scope.TenantID, time.Now().UTC())
	if own != nil {
		q = q.Where("NOT (scope_key=? AND operation_id=?)", own.ScopeKey, own.OperationID)
	}
	if err := q.Select("COALESCE(SUM(reserved_bytes),0) AS total, COALESCE(SUM(CASE WHEN subject_key=? THEN reserved_bytes ELSE 0 END),0) AS personal, COALESCE(SUM(CASE WHEN session_key=? THEN reserved_bytes ELSE 0 END),0) AS session", keys[1], keys[2]).Scan(&holds).Error; err != nil {
		return err
	}
	if own == nil && extra > 0 {
		// All local directories in this deployment conservatively share one
		// physical pool, including aliases of the same mount and borrowed machines.
		var pending int64
		if err := tx.Model(&workspaceWrite{}).Where("state='active' AND expires_at>?", time.Now().UTC()).Select("COALESCE(SUM(reserved_bytes-landed_bytes),0)").Scan(&pending).Error; err != nil {
			return err
		}
		if extra > decision.storageRemaining-pending {
			return ErrWorkspaceUnavailable
		}
	}
	if extra > decision.Remaining {
		return ErrWorkspaceUnavailable
	}
	free := map[string]int64{keys[0]: decision.Limits["tenant_bytes"] - holds.Total, keys[1]: decision.Limits["user_bytes"] - holds.Personal, keys[2]: decision.Limits["session_bytes"] - holds.Session}
	for _, u := range usage {
		free[u.Bucket] -= u.UsedBytes
	}
	for _, n := range free {
		if n < extra {
			return ErrWorkspaceUnavailable
		}
	}
	return nil
}

func releaseWorkspaceUsage(tx *gorm.DB, scope WorkspaceScope, h workspaceHead, id string) error {
	if err := lockWorkspaceUsage(tx, scope.TenantID); err != nil {
		return err
	}
	var freed int64
	if err := tx.Table("octo_workspace_claims AS c").Where("c.scope_key=? AND c.revision_id=?", h.ScopeKey, id).
		Where("NOT EXISTS (SELECT 1 FROM octo_workspace_claims v WHERE v.scope_key=c.scope_key AND v.file_id=c.file_id AND v.version_id=c.version_id AND v.revision_id<>c.revision_id)").
		Select("COALESCE(SUM(c.byte_size),0)").Scan(&freed).Error; err != nil {
		return err
	}
	return adjustWorkspaceUsage(tx, scope, -freed)
}

type workspaceLandedKey struct{}

// The reserved tenant-zero row is a transactional mutex, never a billable
// bucket. Read free disk under it before making any new physical promise.
func lockWorkspaceStorage(tx *gorm.DB) error {
	const key = "local-storage"
	if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&workspaceUsage{Bucket: key}).Error; err != nil {
		return err
	}
	var pool workspaceUsage
	return tx.Clauses(clause.Locking{Strength: "UPDATE"}).Where("tenant_id=0 AND bucket=?", key).Take(&pool).Error
}

// Direct metadata changes (including a confirmed runtime rebind) may only
// reuse exact file versions in the live-authorized base. Another scope's
// resource handle, even with the correct hash and tenant, is never proof.
func workspaceBaseObjects(base *WorkspaceManifest, next WorkspaceCommit) bool {
	if base == nil {
		return false
	}
	known := make(map[string]string, len(base.Files))
	for _, f := range base.Files {
		known[f.FileID] = f.VersionID
	}
	for _, f := range next.Files {
		if known[f.FileID] != f.VersionID {
			return false
		}
	}
	return true
}
