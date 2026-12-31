package service

import (
	"context"
	"os"
	"slices"
	"strings"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
)

// AssessInstalledSkill is a read-only diagnostic over a server-side observation.
// The caller must supply current channel and delivery permissions, never values
// from a skill archive or client. Execution still requires normal turn guards.
func (s *TenantSkillService) AssessInstalledSkill(
	ctx context.Context, agentID, name string, env skillruntime.Environment,
	proof *skillruntime.Evidence, access skillruntime.Access,
) (skillruntime.Decision, error) {
	denied := skillruntime.Decision{Status: "untested", Reason: "unavailable"}
	tenant, _ := types.TenantIDFromContext(ctx)
	db := skillCenterDB(ctx, s.skills)
	if tenant == 0 || tenant != env.Tenant || !access.Read || agentID == "" || env.ConfigID == "" ||
		db == nil || s.configs == nil || !sandbox.IsValidSkillName(name) {
		return denied, nil
	}
	var a types.CustomAgent
	res := db.Where("tenant_id = ? AND id = ?", tenant, agentID).Find(&a)
	if res.Error != nil {
		return denied, res.Error
	}
	if res.RowsAffected != 1 || a.Config.AgentMode != "smart-reasoning" || !selectedSkill(a.Config, name) {
		return denied, nil
	}
	if env.Channel == "octo-im" && a.Config.IMManagedSandbox != nil {
		if !s.liveManagedRuntime(ctx, &a, env, name) {
			return denied, nil
		}
	} else if a.Config.SandboxConfigID != env.ConfigID {
		return denied, nil
	}
	row, err := s.skills.GetSkillByName(ctx, tenant, env.ConfigID, name)
	if err != nil {
		return denied, err
	}
	served := row.ServedView()
	if served == nil || !served.Enabled || served.CatalogID == "" || served.TenantID != tenant ||
		served.SandboxConfigID != env.ConfigID {
		return denied, nil
	}
	allowed, err := filterSkillGrants(ctx, s.skills, tenant, agentID, []*types.TenantSkillEntity{served})
	if err != nil || len(allowed) != 1 {
		return denied, err
	}
	catalog, err := s.skills.GetCatalog(ctx, tenant, served.CatalogID)
	if err != nil || catalog == nil || catalog.Name != name {
		return denied, err
	}
	v := skillSnapshot(catalog)
	if v.BundleSHA256 != served.BundleSHA256 {
		err = db.Where("tenant_id = ? AND catalog_id = ? AND bundle_sha256 = ?", tenant, catalog.ID, served.BundleSHA256).Take(&v).Error
		if err != nil {
			return denied, err
		}
	}
	b, err := s.checkedSkillArchive(ctx, name, v)
	if err != nil {
		return denied, err
	}
	cfg, err := s.configs.GetByID(ctx, tenant, env.ConfigID)
	if err != nil || cfg == nil || cfg.TenantID != tenant || cfg.ID != env.ConfigID || !sandbox.SkillImageActive(cfg.Config) || cfg.Config.SkillImage == nil {
		return denied, err
	}
	switch env.Channel {
	case "web":
		access.Execute = access.Execute && skillEnvironmentReady(served)
		if types.HasIMKnowledgeScope(ctx) {
			return denied, nil
		}
		offline, network := sandbox.SkillWebNetwork(cfg.Config)
		if network == "" || env.Offline != offline || env.NetworkFingerprint != network {
			return skillruntime.Decision{Readable: true, Status: "stale", Reason: "network_changed"}, nil
		}
		if env.Image != cfg.Config.SkillImage.SnapshotID {
			return skillruntime.Decision{Readable: true, Status: "stale", Reason: "image_changed"}, nil
		}
	case "octo-im":
		grant, ok := types.IMSandboxGrantFromContext(ctx)
		if !types.HasIMKnowledgeScope(ctx) || !ok || grant.TenantID != tenant || grant.AgentID != agentID ||
			!grant.AllowSkills || grant.ConfigID != env.ConfigID || grant.Revalidate == nil || grant.Revalidate(ctx) != nil ||
			cfg.Config.SandboxType != string(sandbox.SandboxTypeDocker) || cfg.Config.VolumeMount != nil {
			return denied, nil
		}
		if grant.SkillsSelectionMode != "all" && (grant.SkillsSelectionMode != "selected" || !slices.Contains(grant.SelectedSkillNames, name)) {
			return denied, nil
		}
		if slices.ContainsFunc(served.Envs, func(e types.SkillEnvVar) bool { return e.Required }) {
			access.Execute = false
		}
		if !env.Offline || env.NetworkFingerprint != "im-none" {
			return skillruntime.Decision{Readable: true, Status: "stale", Reason: "network_changed"}, nil
		}
		if env.Image != strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv)) {
			return skillruntime.Decision{Readable: true, Status: "stale", Reason: "image_changed"}, nil
		}
	default:
		return denied, nil
	}
	access.Execute = access.Execute && !workspaceScriptsDisabled(ctx, s.sandboxPolicy, tenant)
	return skillruntime.Evaluate(b.Runtime, b.SHA256, env, proof, access), nil
}

// SkillRuntimeObservation reads an inventory and an optional admin probe
// receipt. Versions is read-only: no probe may be run from a catalog request.
type SkillRuntimeObservation func(
	ctx context.Context, env skillruntime.Environment, bundle, checkID string,
) (platform string, capabilities map[string]string, evidence *skillruntime.Evidence)

// WithSkillRuntimeObservation attaches a trusted inventory during construction.
// Without one we can identify the image but cannot assert compatibility.
func (s *TenantSkillService) WithSkillRuntimeObservation(source SkillRuntimeObservation) *TenantSkillService {
	s.runtimeObservation = source
	return s
}

// SkillRuntimeTarget pairs a channel and installed environment with their assessment.
type SkillRuntimeTarget struct {
	ConfigID      string                `json:"sandbox_config_id"`
	Channel       string                `json:"channel"`
	Compatibility skillruntime.Decision `json:"compatibility"`
}

// Resolve each served (not merely attempted) package against the actual
// channel image. A Web snapshot must never stand in for the IM base image.
func (s *TenantSkillService) skillRuntimeTargets(ctx context.Context, tenant uint64, c *types.TenantSkillCatalogEntity) (map[string][]skillruntime.Environment, error) {
	if s.configs == nil || c.TenantID != tenant {
		return nil, nil
	}
	rows, err := s.skills.ListSkillsByCatalog(ctx, tenant, c.ID)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	configs, err := s.configs.ListByTenant(ctx, tenant)
	if err != nil {
		return nil, err
	}
	active := make(map[string]*types.TenantSandboxConfig)
	for _, cfg := range configs {
		if cfg != nil && cfg.TenantID == tenant && sandbox.SkillImageActive(cfg.Config) {
			active[cfg.ID] = cfg.Config
		}
	}
	targets := make(map[string][]skillruntime.Environment)
	for _, row := range rows {
		served := row.ServedView()
		if served == nil || !served.Enabled || served.TenantID != tenant || served.Name != c.Name ||
			served.CatalogID != c.ID || served.BundleSHA256 == "" {
			continue
		}
		cfg := active[served.SandboxConfigID]
		if cfg == nil || cfg.SkillImage == nil {
			continue
		}
		env := skillruntime.Environment{
			Tenant: tenant, ConfigID: served.SandboxConfigID, Channel: "web", Image: cfg.SkillImage.SnapshotID,
			StagingPolicy: "web-snapshot-v1", Verifier: "runtime-v1",
		}
		env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(cfg)
		key := served.BundleSHA256
		targets[key] = append(targets[key], env)
		if cfg.SandboxType == string(sandbox.SandboxTypeDocker) && cfg.Docker != nil && cfg.VolumeMount == nil {
			env.Channel, env.Offline, env.StagingPolicy = "octo-im", true, "im-staging-v1"
			env.NetworkFingerprint = "im-none"
			env.Image = strings.TrimSpace(os.Getenv(sandbox.IMTrustedImageEnv))
			targets[key] = append(targets[key], env)
		}
	}
	return targets, nil
}

// liveManagedRuntime honors an already selected IM candidate, never a
// proposed fallback. Both the native grant and the bound session must still
// approve exactly this installation, its agent, channel and probe receipt.
func (s *TenantSkillService) liveManagedRuntime(ctx context.Context, a *types.CustomAgent, env skillruntime.Environment, skillName string) bool {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	fingerprint, verified := imSkillFingerprintFromContext(ctx)
	if !ok || !verified || !grant.ManagedRequired || !grant.ManagedSelected || !grant.AllowSkills || grant.Revalidate == nil ||
		grant.ConfigID != env.ConfigID || grant.TenantID != env.Tenant || grant.AgentID != a.ID {
		return false
	}
	a.EnsureDefaults()
	digest, err := types.IMSandboxAgentDigest(a.Config)
	if err != nil || digest != grant.AgentSandboxDigest {
		return false
	}
	if _, err = ValidateIMSandboxPin(ctx, NewSessionSandboxPinner(skillCenterDB(ctx, s.skills)), grant.SessionID, false); err != nil {
		return false
	}
	var current [32]byte
	var currentSkills []imSkillIdentity
	chosen, _, err := s.matchIMOffice(ctx, a, []string{env.ConfigID}, env.ConfigID, true, &current, &currentSkills)
	if err != nil || chosen != env.ConfigID || grant.Revalidate(ctx) != nil {
		return false
	}
	if admitted, hasAdmitted := imAdmittedSkillsFromContext(ctx); hasAdmitted {
		return imSkillIdentitiesMonotonicallyCover(admitted, currentSkills) &&
			slices.ContainsFunc(admitted, func(id imSkillIdentity) bool { return id.Name == skillName })
	}
	return current == fingerprint
}
