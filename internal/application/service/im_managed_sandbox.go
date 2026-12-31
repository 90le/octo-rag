package service

import (
	"context"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

type imConfigReader func(context.Context, uint64, string) (*types.TenantSandboxConfigEntity, error)

func imOfficeConfig(ctx context.Context, tenant uint64, id string, get imConfigReader) (*types.TenantSandboxConfigEntity, error) {
	if tenant == 0 || get == nil || !hasNamedSandboxConfig(id) || sandbox.IsHostSkillTarget(id) || ctx.Err() != nil {
		return nil, types.ErrIMSandboxDenied
	}
	row, err := get(ctx, tenant, id)
	if err != nil || row == nil || row.ID != id || row.TenantID != tenant || row.DeletedAt.Valid || types.IsSandboxWorkspacePolicyRow(row) ||
		row.SandboxType != "docker" || row.Config == nil || row.Config.SandboxType != "docker" || row.Config.Docker == nil ||
		row.Config.ManagedProfile != "office" || row.Config.DesktopEnabled || row.Config.VolumeMount != nil || len(row.Config.EnvVars) != 0 ||
		row.Config.AllocationMode != "" && row.Config.AllocationMode != "session" || row.Config.Docker.NetworkMode != "none" {
		return nil, types.ErrIMSandboxDenied
	}
	return row, nil
}

// IM always boots the trusted offline image. A skill snapshot is only an
// installation record here. Other settings including the daemon must agree.
func equivalentIMOffice(a, b *types.TenantSandboxConfig) bool {
	left, right := *a, *b
	left.SkillImage, right.SkillImage = nil, nil
	left.AllocationMode, right.AllocationMode = "", ""
	left.UserSandboxEmptyRetentionDays, right.UserSandboxEmptyRetentionDays = nil, nil
	return reflect.DeepEqual(left, right)
}

// ValidateIMManagedConfigs rejects unauthorized backends without probing or
// revealing candidate details. A saved list does not authorize any channel.
func ValidateIMManagedConfigs(ctx context.Context, tenant uint64, cfg types.CustomAgentConfig, get imConfigReader) error {
	selection := cfg.IMManagedSandbox
	if !selection.Valid() || selection.Profile != "office" {
		return types.ErrIMSandboxDenied
	}
	base, err := imOfficeConfig(ctx, tenant, cfg.SandboxConfigID, get)
	if err != nil {
		return err
	}
	for _, id := range selection.CandidateIDs {
		row, err := imOfficeConfig(ctx, tenant, id, get)
		if err != nil || !equivalentIMOffice(base.Config, row.Config) {
			return types.ErrIMSandboxDenied
		}
	}
	return nil
}

// officeMatches uses only the process-local receipt from the fixed offline
// administrator probe. A missing, failed, or expired observation is not usable.
func (s *TenantSkillService) officeMatches(ctx context.Context, row *types.TenantSandboxConfigEntity) (officeReceipt, bool) {
	rev, err := officeRevisionOf(row)
	if err != nil {
		return officeReceipt{}, false
	}
	cache := &s.officeChecks
	cache.mu.Lock()
	receipt, ok := cache.receipts[officeScope{row.TenantID, row.ID}]
	cache.mu.Unlock()
	age := s.clock()().Sub(receipt.checkedAt)
	return receipt, ok && ctx.Err() == nil && receipt.revision == rev && receipt.Failure == "" &&
		receipt.Platform != "" && receipt.Checks["office-v1"] && receipt.Image != "" && receipt.Image == strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv)) &&
		age >= 0 && age < time.Hour
}

func (s *TenantSkillService) compatibleIMSkills(ctx context.Context, a *types.CustomAgent, cfg *types.TenantSandboxConfigEntity, receipt officeReceipt, permissions []skillGrant, fingerprint *[32]byte, admitted *[]imSkillIdentity) (bool, error) {
	// Use exactly the same approved snapshot projection as the execution layer.
	session := sessionService{tenantSkillRepo: s.skills}
	rows, err := session.approvedIMSkillsForConfig(ctx, types.IMSandboxGrant{TenantID: a.TenantID, ConfigID: cfg.ID, AgentID: a.ID, ManagedRequired: true}, a.Config.SkillsSelectionMode, a.Config.SelectedSkills, cfg.Config)
	if err != nil {
		return false, err
	}
	if len(rows) == 0 || len(rows) != len(permissions) {
		return false, nil
	}
	for _, item := range rows {
		if !slices.ContainsFunc(permissions, func(g skillGrant) bool {
			return g.CatalogID == item.CatalogID && g.Name == item.Name && g.BundleSHA256 == item.BundleSHA256
		}) || !receipt.installed[item.BundleSHA256] {
			return false, nil
		}
		var v skillVersion
		q := skillCenterDB(ctx, s.skills).Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", a.TenantID, item.CatalogID, item.BundleSHA256).Find(&v)
		if q.Error != nil {
			return false, q.Error
		}
		if q.RowsAffected != 1 {
			return false, nil
		}
		b, err := s.checkedSkillArchive(ctx, item.Name, v)
		if err != nil || b.Runtime == nil {
			return false, nil
		}
		env := skillruntime.Environment{Tenant: a.TenantID, ConfigID: cfg.ID, Channel: "octo-im", Image: receipt.Image, Offline: true, NetworkFingerprint: "im-none", StagingPolicy: "im-staging-v1", Verifier: "runtime-v1"}
		platform, caps, proof := s.officeObservation(ctx, env, b.SHA256, b.Runtime.CheckID)
		env.Platform, env.Capabilities = platform, caps
		if !skillruntime.Evaluate(b.Runtime, b.SHA256, env, proof, skillruntime.Access{Read: true, Execute: true}).Executable {
			return false, nil
		}
	}
	if admitted != nil {
		ids, idErr := imSkillIdentities(rows)
		if idErr != nil {
			return false, idErr
		}
		*admitted = ids
	}
	*fingerprint, err = imSkillFingerprint(rows)
	return err == nil, err
}

func (s *TenantSkillService) matchIMOffice(ctx context.Context, a *types.CustomAgent, allowed []string, pinned string, skills bool, fingerprint *[32]byte, admitted *[]imSkillIdentity) (string, officeReceipt, error) {
	var zero officeReceipt
	tenant, _ := types.TenantIDFromContext(ctx)
	if s == nil || s.configs == nil || s.sandboxPolicy == nil || tenant == 0 || a == nil || a.TenantID != tenant || a.IsBuiltin || types.IsBuiltinAgentID(a.ID) || a.ID == "" || !a.IsAgentMode() || !a.Config.EntryEnabled() ||
		!a.Config.IMManagedSandbox.Valid() || a.Config.IMManagedSandbox.Profile != "office" || len(allowed) == 0 || sandbox.EnsureDockerBackendAllowed(sandbox.SandboxTypeDocker) != nil {
		return "", zero, types.ErrIMSandboxDenied
	}
	disabled, err := s.sandboxPolicy.WorkspaceScriptsDisabled(ctx, tenant)
	if err != nil || disabled {
		return "", zero, types.ErrIMSandboxDenied
	}
	base, err := imOfficeConfig(ctx, tenant, a.Config.SandboxConfigID, s.configs.GetByID)
	if err != nil {
		return "", zero, err
	}
	var permissions []skillGrant
	if skills {
		db := skillCenterDB(ctx, s.skills)
		if db == nil {
			return "", zero, types.ErrIMSandboxDenied
		}
		if err := db.Where("tenant_id = ? AND agent_id = ? AND execution = ?", tenant, a.ID, "sandbox").Find(&permissions).Error; err != nil {
			return "", zero, types.ErrIMSandboxDenied
		}
		permissions = slices.DeleteFunc(permissions, func(g skillGrant) bool { return !selectedSkill(a.Config, g.Name) })
		if len(permissions) == 0 {
			return "", zero, types.ErrIMSandboxDenied
		}
	}
	for _, id := range a.Config.IMManagedSandbox.CandidateIDs {
		if !slices.Contains(allowed, id) || pinned != "" && pinned != id {
			continue
		}
		row, err := imOfficeConfig(ctx, tenant, id, s.configs.GetByID)
		if err != nil || !equivalentIMOffice(base.Config, row.Config) {
			return "", zero, types.ErrIMSandboxDenied
		}
		if row.IsCordoned(time.Now(), types.SandboxCordonLease) {
			continue
		}
		receipt, ok := s.officeMatches(ctx, row)
		if !ok {
			continue
		}
		if skills {
			ok, err = s.compatibleIMSkills(ctx, a, row, receipt, permissions, fingerprint, admitted)
			if err != nil {
				return "", zero, types.ErrIMSandboxDenied
			}
			if !ok {
				continue
			}
		}
		return id, receipt, nil
	}
	return "", zero, types.ErrIMSandboxDenied
}

// PreviewIMEnvironment reports prerequisite readiness only. No pin or session
// is created and a preview is never accepted as execution authorization.
func (s *TenantSkillService) PreviewIMEnvironment(ctx context.Context, a *types.CustomAgent, allowed []string, skills bool) bool {
	_, _, err := s.matchIMOffice(ctx, a, allowed, "", skills, new([32]byte), nil)
	return err == nil
}

// officeReceiptMonotonicallyCovers verifies that a live office probe receipt
// still covers every check, capability and admitted Skill archive verified when
// the turn began, while allowing fresher healthy probe timestamps.
func officeReceiptMonotonicallyCovers(receipt, live officeReceipt, admitted []imSkillIdentity, allowSkills bool) bool {
	if live.revision != receipt.revision || live.checkedAt.Before(receipt.checkedAt) ||
		live.Image != receipt.Image || live.Platform != receipt.Platform {
		return false
	}
	for k, passed := range receipt.Checks {
		if passed && !live.Checks[k] {
			return false
		}
	}
	for k, want := range receipt.Capabilities {
		got, exists := live.Capabilities[k]
		if !exists || got != want {
			return false
		}
	}
	if allowSkills {
		for _, id := range admitted {
			if id.Digest == "" || !live.installed[id.Digest] {
				return false
			}
		}
	}
	return true
}

// SelectIMEnvironment narrows a live grant. The existing fenced session
// preparation and first-use CAS remain responsible for the actual binding.
func (s *TenantSkillService) SelectIMEnvironment(ctx context.Context, pinner *SessionSandboxPinner, allowed []string) (context.Context, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	tenant, _ := types.TenantIDFromContext(ctx)
	session, _ := types.SessionIDFromContext(ctx)
	if !ok || !grant.ManagedRequired || grant.ManagedSelected || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) || tenant != grant.TenantID || session != grant.SessionID ||
		!types.HasIMKnowledgeScope(ctx) || pinner == nil || pinner.db == nil || grant.Revalidate(ctx) != nil {
		return nil, types.ErrIMSandboxDenied
	}
	var agent types.CustomAgent
	if err := pinner.db.WithContext(ctx).Where("tenant_id = ? AND id = ?", tenant, grant.AgentID).Take(&agent).Error; err != nil {
		return nil, types.ErrIMSandboxDenied
	}
	agent.EnsureDefaults()
	digest, err := types.IMSandboxAgentDigest(agent.Config)
	if err != nil || digest != grant.AgentSandboxDigest || agent.Config.SandboxConfigID != grant.ConfigID {
		return nil, types.ErrIMSandboxDenied
	}
	pin, err := pinner.Read(ctx, session)
	if err != nil || pin.TenantOr(tenant) != tenant {
		return nil, types.ErrIMSandboxDenied
	}
	var fingerprint [32]byte
	var admitted []imSkillIdentity
	id, receipt, err := s.matchIMOffice(ctx, &agent, allowed, pin.ConfigID, grant.AllowSkills, &fingerprint, &admitted)
	if err != nil {
		return nil, types.ErrIMSandboxDenied
	}
	original := grant.Revalidate
	grant.ConfigID, grant.ManagedSelected = id, true
	grant.Revalidate = func(call context.Context) error {
		current, present := types.IMSandboxGrantFromContext(call)
		if !present || current.ConfigID != id || current.SessionID != session || !current.ManagedSelected || original(call) != nil {
			return types.ErrIMSandboxDenied
		}
		row, err := s.officeConfiguration(call, tenant, id)
		if err != nil {
			return types.ErrIMSandboxDenied
		}
		live, ok := s.officeMatches(call, row)
		// Allow a newer healthy probe receipt for the same revision/image/platform
		// only if it monotonically preserves every check, capability and admitted
		// Skill archive verified at turn start.
		if !ok || !officeReceiptMonotonicallyCovers(receipt, live, admitted, grant.AllowSkills) ||
			sandbox.EnsureDockerBackendAllowed(sandbox.SandboxTypeDocker) != nil {
			return types.ErrIMSandboxDenied
		}
		return nil
	}
	bound := types.WithIMSandboxGrant(ctx, grant)
	if grant.AllowSkills {
		bound = withIMSkillFingerprint(bound, fingerprint)
		bound = withIMAdmittedSkills(bound, admitted)
	}
	if _, err := ValidateIMSandboxPin(bound, pinner, session, true); err != nil {
		return nil, types.ErrIMSandboxDenied
	}
	return bound, nil
}
