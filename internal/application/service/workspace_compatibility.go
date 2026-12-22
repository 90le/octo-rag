package service

import (
	"context"
	"encoding/json"
	"maps"
	"time"

	"gorm.io/gorm"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

// WorkspaceCompatibility is an execution diagnosis, never a delivery or
// read grant. Recheck the exact revision again when editing or rebinding.
type WorkspaceCompatibility struct {
	Editable bool
	Reason   string
	// Candidate is nonempty only when the identical skill and template
	// passed the checks in a different, currently approved environment.
	Candidate string
}

// AssessRuntime checks the live actor and every immutable object via the
// same read path as staging. It never starts a container or changes a pin.
func (s *WorkspaceManifestStore) AssessRuntime(ctx context.Context, scope WorkspaceScope, revision string, skills *TenantSkillService) (WorkspaceCompatibility, error) {
	if s == nil || !s.audit {
		return WorkspaceCompatibility{}, ErrWorkspaceUnavailable
	}
	m, err := s.Read(ctx, scope, revision)
	if err != nil {
		return WorkspaceCompatibility{}, ErrWorkspaceUnavailable
	}
	result := skills.workspaceCompatibility(ctx, scope, m)
	// Archive and probe reads can take time. Never return a positive verdict
	// from a revoked source or stale principal after that work.
	decision, err := s.permit(ctx, s.db.WithContext(ctx), scope, "read", m)
	if err != nil {
		return WorkspaceCompatibility{}, ErrWorkspaceUnavailable
	}
	if !decision.CanWrite {
		return WorkspaceCompatibility{Reason: "read_only"}, nil
	}
	return result, nil
}

// GuardWorkspaceRuntime is the runtime callback for turn preparation and
// submission, outside the project lock. Call only for skill-backed edits.
// The caller still verifies isolation, source rights, quotas and the lease.
func (s *TenantSkillService) GuardWorkspaceRuntime(ctx context.Context, scope WorkspaceScope, m *WorkspaceManifest) error {
	if m == nil || ctx.Err() != nil {
		return ErrWorkspaceUnavailable
	}
	if m.Runtime == nil {
		return ErrWorkspaceUnavailable
	}
	if !s.workspaceCompatibility(ctx, scope, m).Editable {
		return ErrWorkspaceUnavailable
	}
	return nil
}

func (s *TenantSkillService) workspaceCompatibility(ctx context.Context, scope WorkspaceScope, m *WorkspaceManifest) WorkspaceCompatibility {
	blocked := WorkspaceCompatibility{Reason: "unavailable"}
	if s == nil || s.skills == nil || s.configs == nil || !scope.valid() || m == nil || ctx.Err() != nil {
		return blocked
	}
	r := m.Runtime
	if r == nil {
		return WorkspaceCompatibility{Reason: "runtime_unknown"}
	}
	db := skillCenterDB(ctx, s.skills)
	tenant, _ := types.SessionTenantIDFromContext(ctx)
	session, _ := types.SessionIDFromContext(ctx)
	if db == nil || tenant != scope.TenantID || session != scope.SessionID {
		return blocked
	}
	pin, err := NewSessionSandboxPinner(db).Read(ctx, session)
	if err != nil || pin.IsZero() {
		return blocked
	}
	provider := pin.TenantOr(tenant)
	if scope.Channel == "im" && provider != tenant {
		return blocked
	}
	// The bound backend, not the project's owning tenant, owns the archive.
	// The caller's scope has already been authorized by OpenWorkspaceProject.
	skillCtx := context.WithValue(ctx, types.TenantIDContextKey, provider)
	row, err := s.skills.GetSkill(skillCtx, provider, pin.ConfigID, r.SkillID)
	if err != nil || row == nil {
		return blocked
	}
	item := row.ServedView()
	if item == nil || !item.Enabled || item.ID != r.SkillID || item.BundleSHA256 != r.BundleSHA256 || item.CatalogID == "" {
		return blocked
	}
	var version skillVersion
	if db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", provider, item.CatalogID, r.BundleSHA256).Take(&version).Error != nil {
		return blocked
	}
	bundle, err := s.checkedSkillArchive(skillCtx, item.Name, version)
	if err != nil {
		return WorkspaceCompatibility{Reason: "archive_unavailable"}
	}
	if bundle.Runtime == nil {
		return WorkspaceCompatibility{Reason: "runtime_unknown"}
	}
	if r.TemplateSHA256 != "" {
		matched := false
		for _, hash := range bundle.Runtime.Templates {
			if hash == r.TemplateSHA256 {
				matched = true
				break
			}
		}
		if !matched {
			return WorkspaceCompatibility{Reason: "template_missing"}
		}
	} else if len(bundle.Runtime.Templates) > 0 {
		return WorkspaceCompatibility{Reason: "template_unknown"}
	}
	catalog, err := s.skills.GetCatalog(skillCtx, provider, item.CatalogID)
	if err != nil || catalog == nil {
		return blocked
	}
	targets, err := s.skillRuntimeTargets(skillCtx, provider, catalog)
	if err != nil {
		return blocked
	}
	channel := "web"
	if scope.Channel == "im" {
		channel = "octo-im"
	}
	for _, env := range targets[r.BundleSHA256] {
		if env.Channel != channel || env.ConfigID != pin.ConfigID || env.Tenant != provider {
			continue
		}
		observe := s.runtimeObservation
		if observe == nil {
			observe = s.officeObservation
		}
		platform, caps, proof := observe(skillCtx, env, r.BundleSHA256, bundle.Runtime.CheckID)
		env.Platform, env.Capabilities = platform, caps
		if proof == nil || proof.CheckedAt.IsZero() {
			return WorkspaceCompatibility{Reason: "unverified"}
		}
		age := s.clock()().Sub(proof.CheckedAt)
		if age < 0 || age >= time.Hour {
			return WorkspaceCompatibility{Reason: "stale"}
		}
		verdict, err := s.AssessInstalledSkill(skillCtx, scope.AgentID, item.Name, env, proof, skillruntime.Access{Read: true, Execute: true})
		if err != nil || !verdict.Executable {
			if err == nil && verdict.Reason != "" {
				return WorkspaceCompatibility{Reason: verdict.Reason}
			}
			return blocked
		}
		current := env.Fingerprint()
		if current == "" {
			return blocked
		}
		if current != r.EnvironmentFingerprint {
			return WorkspaceCompatibility{Reason: "replay_required", Candidate: current}
		}
		return WorkspaceCompatibility{Editable: true}
	}
	return blocked
}

// WorkspaceRuntimeReplay runs a trusted, isolated format-specific check.
// Return the decoded file digests only after validating every unaffected page,
// formula and dependency. Nothing here can grant a recipient access.
type WorkspaceRuntimeReplay func(context.Context, WorkspaceScope, string, string) (map[string]string, error)

// RebindRuntime is only for an explicitly confirmed, environment-only
// migration. A skill, template or source replacement is never implicit.
func (s *WorkspaceManifestStore) RebindRuntime(ctx context.Context, scope WorkspaceScope, skills *TenantSkillService,
	revision, candidate, operation, turn string, confirmed bool, replay WorkspaceRuntimeReplay,
) (*WorkspaceManifest, error) {
	if s == nil || !s.audit || !confirmed || replay == nil || !workspaceID(revision) || !workspaceHash.MatchString(candidate) || !workspaceID(operation) || !workspaceID(turn) {
		return nil, ErrWorkspaceUnavailable
	}
	m, err := s.Read(ctx, scope, revision)
	if err != nil || m == nil || m.Runtime == nil {
		return nil, ErrWorkspaceUnavailable
	}
	runtime := *m.Runtime
	runtime.EnvironmentFingerprint = candidate
	c := WorkspaceCommit{OperationID: operation, TurnID: turn, Creator: scope.Subject, ExpectedRevision: revision, BaseRevision: revision, Runtime: &runtime, Files: m.Files}
	// Reconcile before a potentially expensive format replay. Bind the full
	// candidate, baseline, turn and file set to the original idempotency key.
	payload, err := json.Marshal(c)
	if err != nil {
		return nil, ErrWorkspaceManifest
	}
	var previous *WorkspaceManifest
	err = s.within(ctx, scope, "read", func(tx *gorm.DB, h workspaceHead) error {
		var lookupErr error
		previous, lookupErr = s.prior(ctx, tx, scope, h, operation, workspaceDigest(payload))
		if lookupErr == nil && previous == nil && h.CurrentID != revision {
			return ErrWorkspaceConflict
		}
		return lookupErr
	})
	if err != nil {
		return nil, err
	}
	if previous != nil {
		return s.Read(ctx, scope, previous.RevisionID)
	}
	check := func() bool { return skills.workspaceCompatibility(ctx, scope, m).Candidate == candidate }
	if !check() {
		return nil, ErrWorkspaceUnavailable
	}
	if _, err = s.permit(ctx, s.db.WithContext(ctx), scope, "commit", m); err != nil {
		return nil, ErrWorkspaceUnavailable
	}
	expected := make(map[string]string, len(m.Files))
	for _, f := range m.Files {
		expected[f.FileID] = f.SHA256
	}
	actual, err := replay(ctx, scope, revision, candidate)
	if err != nil || !maps.Equal(expected, actual) || !check() {
		return nil, ErrWorkspaceUnavailable
	}
	return s.commit(ctx, scope, c, m.Runtime)
}

// Only RebindRuntime may pass an approved prior identity. All regular
// commits must keep the full runtime and all source constraints unchanged.
func retainsRuntimeOrigins(base *WorkspaceManifest, next WorkspaceCommit, prior *WorkspaceRuntime) bool {
	if prior == nil {
		return retainsWorkspaceOrigins(base, next)
	}
	if base.Runtime == nil || *base.Runtime != *prior || next.Runtime == nil {
		return false
	}
	same := *next.Runtime
	same.EnvironmentFingerprint = prior.EnvironmentFingerprint
	next.Runtime = &same
	return retainsWorkspaceOrigins(base, next)
}
