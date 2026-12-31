package service

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Tencent/WeKnora/internal/agent/skills"
	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillarchive"
	"github.com/Tencent/WeKnora/internal/types"
)

// approvedIMSkills only returns explicitly enabled, installed versions from
// the selected sandbox config and intersects the Agent selection by name.
// Bundles need an immutable digest before they may be staged into a clean VM.
func (s *sessionService) approvedIMSkills(
	ctx context.Context,
	grant types.IMSandboxGrant,
	mode string,
	selected []string,
) ([]*types.TenantSkillEntity, error) {
	if s.sandboxConfigRepo == nil || s.tenantSkillRepo == nil {
		return nil, errors.New("octo sandbox: Skill catalog is unavailable")
	}
	cfg, err := s.sandboxConfigRepo.GetByID(ctx, grant.TenantID, grant.ConfigID)
	if err != nil || cfg == nil || cfg.Config == nil {
		return nil, errors.New("octo sandbox: selected Skill config is unavailable")
	}
	return s.approvedIMSkillsForConfig(ctx, grant, mode, selected, cfg.Config)
}

// Reuse only the configuration fetched by this exact pin check. Always
// re-read versions and grants, including during an active command.
func (s *sessionService) approvedIMSkillsForConfig(ctx context.Context, grant types.IMSandboxGrant, mode string, selected []string, cfg *types.TenantSandboxConfig) ([]*types.TenantSkillEntity, error) {
	if cfg == nil || s.tenantSkillRepo == nil {
		return nil, types.ErrIMSandboxDenied
	}
	if !sandbox.SkillImageActive(cfg) {
		return nil, nil
	}
	rows, err := s.tenantSkillRepo.ListSkillsByConfig(ctx, grant.TenantID, grant.ConfigID)
	if err != nil {
		return nil, fmt.Errorf("octo sandbox: load approved Skills: %w", err)
	}
	wanted := map[string]bool{}
	for _, name := range selected {
		wanted[name] = true
	}
	seen := map[string]bool{}
	out := make([]*types.TenantSkillEntity, 0, len(rows))
	for _, row := range rows {
		if row == nil || !row.Enabled || (mode == "selected" && !wanted[row.Name]) {
			continue
		}
		served := row.ServedView()
		if served == nil {
			continue
		}
		if served.TenantID != grant.TenantID ||
			served.SandboxConfigID != grant.ConfigID ||
			!sandbox.IsValidSkillName(served.Name) ||
			seen[served.Name] {
			return nil, errors.New("octo sandbox: ambiguous Skill identity")
		}
		if strings.TrimSpace(served.BundleSHA256) == "" {
			return nil, fmt.Errorf("octo sandbox: Skill %q has no verifiable bundle digest", served.Name)
		}
		seen[served.Name] = true
		// Inspect the declaration before redaction. A required variable
		// removes this skill both during candidate matching and every live
		// fingerprint check. No variable, optional or otherwise, enters IM.
		if grant.ManagedRequired && slices.ContainsFunc(served.Envs, func(v types.SkillEnvVar) bool { return v.Required }) {
			continue
		}
		safe := *served
		// No synthetic system user or tenant-wide credential reaches the IM run.
		safe.Envs = nil
		out = append(out, &safe)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return filterSkillGrants(ctx, s.tenantSkillRepo, grant.TenantID, grant.AgentID, out)
}

// imSkillIdentity pins the executable archive identity of one admitted IM
// Skill. Descriptive instructions text is deliberately excluded so prompt
// edits take effect on the next turn without aborting an in-flight turn.
type imSkillIdentity struct {
	ID, Name, Version, Digest, Snapshot, BundleRef, CatalogID string
}

func imSkillIdentities(rows []*types.TenantSkillEntity) ([]imSkillIdentity, error) {
	values := make([]imSkillIdentity, 0, len(rows))
	for _, row := range rows {
		if row == nil {
			return nil, fmt.Errorf("octo sandbox: invalid Skill: %w", types.ErrIMSandboxDenied)
		}
		values = append(values, imSkillIdentity{
			ID: row.ID, Name: row.Name, Version: row.Version, Digest: row.BundleSHA256,
			Snapshot: row.InstalledSnapshotID, BundleRef: row.BundleRef, CatalogID: row.CatalogID,
		})
	}
	return values, nil
}

// imSkillsMonotonicallyCover reports whether every Skill admitted at turn start
// remains enabled, granted and bound to the exact same executable archive.
// Newly installed or enabled Skills are ignored until the next turn.
func imSkillsMonotonicallyCover(admitted []imSkillIdentity, fresh []*types.TenantSkillEntity) bool {
	current, err := imSkillIdentities(fresh)
	if err != nil {
		return false
	}
	return imSkillIdentitiesMonotonicallyCover(admitted, current)
}

func imSkillIdentitiesMonotonicallyCover(admitted, current []imSkillIdentity) bool {
	if len(admitted) == 0 {
		return true
	}
	byName := make(map[string]imSkillIdentity, len(current))
	for _, item := range current {
		byName[item.Name] = item
	}
	for _, need := range admitted {
		got, ok := byName[need.Name]
		if !ok || got != need {
			return false
		}
	}
	return true
}

func imSkillFingerprint(rows []*types.TenantSkillEntity) ([32]byte, error) {
	values, err := imSkillIdentities(rows)
	if err != nil {
		return [32]byte{}, err
	}
	raw, err := json.Marshal(values)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(raw), nil
}

func (s *sessionService) withIMSkillsCheck(ctx context.Context, cfg *types.AgentConfig) (context.Context, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowSkills {
		return ctx, nil
	}
	if cfg == nil || !cfg.SkillsEnabled {
		return nil, errors.New("octo sandbox: Agent has no enabled Skills")
	}
	// This immutable selection comes from the saved Agent admitted by IM,
	// not from a request-supplied or later-mutated Agent copy.
	mode := grant.SkillsSelectionMode
	selected := append([]string(nil), grant.SelectedSkillNames...)
	if mode != "all" && (mode != "selected" || len(selected) == 0) {
		return nil, types.ErrIMSandboxDenied
	}
	rows, err := s.approvedIMSkills(ctx, grant, mode, selected)
	if err != nil {
		return nil, err
	}
	admitted, err := imSkillIdentities(rows)
	if err != nil {
		return nil, err
	}
	var fingerprint [32]byte
	if prevAdmitted, ok := imAdmittedSkillsFromContext(ctx); ok {
		if !imSkillIdentitiesMonotonicallyCover(prevAdmitted, admitted) {
			logger.Warnf(ctx, "[IMSandbox] skill admission check rejected stage=admitted_subset admitted=%d current=%d",
				len(prevAdmitted), len(admitted))
			return nil, fmt.Errorf("octo sandbox: Skill authorization changed: %w", types.ErrIMSandboxDenied)
		}
		// Narrow cfg.TenantSkills strictly to the turn's originally admitted set
		// so Skills enabled mid-turn cannot bypass compatibility or revalidation.
		byIdentity := make(map[imSkillIdentity]*types.TenantSkillEntity, len(rows))
		for i, id := range admitted {
			byIdentity[id] = rows[i]
		}
		pinnedRows := make([]*types.TenantSkillEntity, 0, len(prevAdmitted))
		for _, need := range prevAdmitted {
			row, exists := byIdentity[need]
			if !exists || row == nil {
				logger.Warnf(ctx, "[IMSandbox] skill admission check rejected stage=pin_narrow admitted=%d", len(prevAdmitted))
				return nil, fmt.Errorf("octo sandbox: Skill authorization changed: %w", types.ErrIMSandboxDenied)
			}
			pinnedRows = append(pinnedRows, row)
		}
		rows = pinnedRows
		admitted = prevAdmitted
		if previous, hasFP := imSkillFingerprintFromContext(ctx); hasFP {
			fingerprint = previous
		} else {
			fingerprint, err = imSkillFingerprint(rows)
			if err != nil {
				return nil, err
			}
		}
	} else {
		fingerprint, err = imSkillFingerprint(rows)
		if err != nil {
			return nil, err
		}
		if previous, ok := imSkillFingerprintFromContext(ctx); ok && previous != fingerprint {
			logger.Warnf(ctx, "[IMSandbox] skill admission check rejected stage=legacy_fingerprint")
			return nil, fmt.Errorf("octo sandbox: Skill authorization changed: %w", types.ErrIMSandboxDenied)
		}
	}
	if len(rows) == 0 {
		// Enabling the channel capability does not imply that an administrator
		// has installed a Skill. Keep ordinary QA and the independent shell
		// available while exposing no Skill tools for this turn.
		cfg.SkillsEnabled = false
		cfg.TenantSkills = nil
		cfg.AllowedSkills = nil
		cfg.PinnedSkillNames = nil
	} else {
		cfg.TenantSkills = rows
		allowedNames := make([]string, 0, len(rows))
		for _, row := range rows {
			allowedNames = append(allowedNames, row.Name)
		}
		cfg.PinnedSkillNames = pinPreservingRequestOrder(cfg.PinnedSkillNames, allowedNames)
		if mode == "selected" {
			cfg.AllowedSkills = allowedNames
		}
	}
	ctx = withIMSkillFingerprint(ctx, fingerprint)
	ctx = withIMAdmittedSkills(ctx, admitted)
	return withIMSkillRevalidator(ctx, func(checkCtx context.Context, pin validatedIMPin) error {
		if !pin.grant.AllowSkills || pin.grant.TenantID != grant.TenantID || pin.grant.ConfigID != grant.ConfigID ||
			pin.grant.AgentID != grant.AgentID || pin.grant.SessionID != grant.SessionID {
			return types.ErrIMSandboxDenied
		}
		fresh, err := s.approvedIMSkillsForConfig(checkCtx, grant, mode, selected, pin.config)
		if err != nil {
			return err
		}
		if !imSkillsMonotonicallyCover(admitted, fresh) {
			logger.Warnf(checkCtx, "[IMSandbox] skill revalidation rejected admitted=%d fresh=%d", len(admitted), len(fresh))
			return fmt.Errorf("octo sandbox: Skill authorization changed: %w", types.ErrIMSandboxDenied)
		}
		return nil
	}), nil
}

// imStagedSkillSource deliberately hides image paths so the existing skill
// manager stages only these approved archives into the clean session sandbox.
func (s *agentService) authorizeIMSkillSource(ctx context.Context, sessionID string) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !grant.AllowSkills {
		return types.ErrIMSandboxDenied
	}
	pin, err := validateIMSandboxPin(ctx, s.sandboxPinner, sessionID, false)
	if err != nil {
		return err
	}
	check, ok := imSkillRevalidatorFromContext(ctx)
	if !ok || check == nil {
		return fmt.Errorf("octo sandbox: Skill authorization unavailable: %w", types.ErrIMSandboxDenied)
	}
	return check(ctx, pin)
}

func (s *agentService) authorizeIMSkill(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
	name string,
) error {
	if err := s.authorizeIMSkillSource(ctx, sessionID); err != nil {
		return err
	}
	if config != nil {
		for _, row := range config.TenantSkills {
			if row != nil && row.Name == name {
				return nil
			}
		}
	}
	return fmt.Errorf("octo sandbox: Skill %q is not approved for this Agent", name)
}

func (s *agentService) authorizeIMSkillResource(
	ctx context.Context,
	sessionID string,
	config *types.AgentConfig,
	name string,
) error {
	if config != nil {
		for _, row := range config.TenantSkills {
			if row != nil && row.Name == name {
				return s.authorizeIMSkill(ctx, sessionID, config, name)
			}
		}
	}
	// Native channel instruction resources are authorized by their own source
	// and do not become executable sandbox Skills.
	if source := skills.InstructionSourceFromContext(ctx); source != nil {
		rows, err := source.DiscoverSkills()
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row != nil && row.Name == name {
				return nil
			}
		}
	}
	return fmt.Errorf("octo sandbox: Skill %q is not authorized", name)
}

type imStagedSkillSource struct {
	skills.SkillSource
	authorize func() error
}

func (s imStagedSkillSource) check() error {
	if s.authorize == nil {
		return types.ErrIMSandboxDenied
	}
	return s.authorize()
}

func (s imStagedSkillSource) ListSkillFiles(name string) ([]string, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	return s.SkillSource.ListSkillFiles(name)
}

// Every batch crossing the sandbox boundary and every integrity check is
// independently revalidated against this immutable package's authorization.
func (s imStagedSkillSource) StagingIndex(name string) (*skillarchive.Index, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	installed, ok := s.SkillSource.(*skills.TenantSkillSource)
	if !ok {
		return nil, types.ErrIMSandboxDenied
	}
	return installed.StagingIndex(name)
}

func (s imStagedSkillSource) GetSkillBasePath(string) (string, error) {
	return "", errors.New("octo Skill is staged per session")
}

func (s imStagedSkillSource) DiscoverSkills() ([]*skills.SkillMetadata, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	rows, err := s.SkillSource.DiscoverSkills()
	if err != nil {
		return nil, err
	}
	out := make([]*skills.SkillMetadata, 0, len(rows))
	for _, row := range rows {
		if row != nil {
			cp := *row
			cp.BasePath = ""
			out = append(out, &cp)
		}
	}
	return out, nil
}

func (s imStagedSkillSource) LoadSkillInstructions(name string) (*skills.Skill, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	row, err := s.SkillSource.LoadSkillInstructions(name)
	if err != nil {
		return nil, err
	}
	cp := *row
	cp.BasePath = ""
	cp.FilePath = ""
	return &cp, nil
}

func (s imStagedSkillSource) LoadSkillFile(name, rel string) (*skills.SkillFile, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	file, err := s.SkillSource.LoadSkillFile(name, rel)
	if err != nil {
		return nil, err
	}
	cp := *file
	cp.Path = ""
	return &cp, nil
}
