package octointegration

import (
	"context"
	"database/sql"
	"sync"
	"sync/atomic"
	"time"

	"gorm.io/gorm"
)

const relayTargetsCacheTTL = 30 * time.Second

var relayTargetsMutationEpoch atomic.Uint64

// RelayTargetsMutationEpoch returns a monotonically increasing generation
// counter bumped whenever relay target configuration is mutated.
func RelayTargetsMutationEpoch() uint64 {
	return relayTargetsMutationEpoch.Load()
}

type relayTargetsCacheKey struct {
	sqlDB    *sql.DB
	tenantID uint64
}

type relayTargetsCacheEntry struct {
	hasEnabled bool
	expiresAt  time.Time
}

var (
	relayTargetsCacheMu sync.RWMutex
	relayTargetsCache   = make(map[relayTargetsCacheKey]relayTargetsCacheEntry)
)

// HasEnabledRelayTargets returns whether tenantID currently has at least one
// enabled row in octo_relay_targets. Results are cached briefly per (*sql.DB,
// tenantID) and explicitly invalidated on every relay target mutation so
// tenants without relay targets skip redundant DB probes on ordinary QA turns.
func HasEnabledRelayTargets(ctx context.Context, db *gorm.DB, tenantID uint64) (bool, error) {
	if db == nil || tenantID == 0 {
		return false, nil
	}
	sqlDB, sqlErr := db.DB()
	now := time.Now()
	if sqlErr == nil && sqlDB != nil {
		key := relayTargetsCacheKey{sqlDB: sqlDB, tenantID: tenantID}
		relayTargetsCacheMu.RLock()
		entry, ok := relayTargetsCache[key]
		relayTargetsCacheMu.RUnlock()
		if ok && now.Before(entry.expiresAt) {
			return entry.hasEnabled, nil
		}
	}
	var enabled int64
	if err := db.WithContext(ctx).Model(&RelayTarget{}).
		Where("tenant_id = ? AND enabled = ?", tenantID, true).
		Limit(1).
		Count(&enabled).Error; err != nil {
		return false, err
	}
	hasEnabled := enabled > 0
	if sqlErr == nil && sqlDB != nil {
		key := relayTargetsCacheKey{sqlDB: sqlDB, tenantID: tenantID}
		relayTargetsCacheMu.Lock()
		if len(relayTargetsCache) >= 1024 {
			for k, v := range relayTargetsCache {
				if !now.Before(v.expiresAt) {
					delete(relayTargetsCache, k)
				}
			}
		}
		relayTargetsCache[key] = relayTargetsCacheEntry{
			hasEnabled: hasEnabled,
			expiresAt:  now.Add(relayTargetsCacheTTL),
		}
		relayTargetsCacheMu.Unlock()
	}
	return hasEnabled, nil
}

// InvalidateEnabledRelayTargetsCache evicts the cached relay-target presence
// flag for (db, tenantID). If db is nil or its underlying *sql.DB cannot be
// resolved, every entry for tenantID is invalidated conservatively.
func InvalidateEnabledRelayTargetsCache(db *gorm.DB, tenantID uint64) {
	relayTargetsMutationEpoch.Add(1)
	if tenantID == 0 {
		return
	}
	var sqlDB *sql.DB
	if db != nil {
		sqlDB, _ = db.DB()
	}
	relayTargetsCacheMu.Lock()
	defer relayTargetsCacheMu.Unlock()
	if sqlDB != nil {
		delete(relayTargetsCache, relayTargetsCacheKey{sqlDB: sqlDB, tenantID: tenantID})
		return
	}
	for k := range relayTargetsCache {
		if k.tenantID == tenantID {
			delete(relayTargetsCache, k)
		}
	}
}
