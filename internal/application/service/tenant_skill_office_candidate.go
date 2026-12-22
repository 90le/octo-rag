package service

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"

	"github.com/Tencent/WeKnora/internal/skills/skillruntime"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
)

// officePeers records the exact serving versions a shared image upgrade must
// preserve. An in-flight or failed install may still serve an older version.
func (s *TenantSkillService) officePeers(ctx context.Context, cfg *types.TenantSandboxConfigEntity, installID string) (map[string]string, []*types.TenantSkillEntity, error) {
	rows, err := s.skills.ListSkillsByConfig(ctx, cfg.TenantID, cfg.ID)
	if err != nil {
		return nil, nil, err
	}
	versions := make(map[string]string)
	var peers []*types.TenantSkillEntity
	for _, row := range rows {
		serving := row.ServedView()
		if serving == nil || !serving.Enabled || serving.ID == installID {
			continue
		}
		if serving.TenantID != cfg.TenantID || serving.SandboxConfigID != cfg.ID || serving.BundleSHA256 == "" {
			return nil, nil, errors.New("office skill has no verifiable identity")
		}
		versions[serving.ID] = serving.BundleSHA256
		peers = append(peers, serving)
	}
	return versions, peers, nil
}

// Called under the installer's config lock. Use only the existing fixed
// verification suite; never execute arbitrary tests from an installed package.
func (s *TenantSkillService) verifyOfficePeers(ctx context.Context, cfg *types.TenantSandboxConfigEntity, mgr sandbox.Manager, session, installID string, candidate *SkillBundle) (func() error, error) {
	if cfg.Config == nil || cfg.Config.ManagedProfile != "office" || cfg.Config.SandboxType != "docker" {
		return func() error { return nil }, nil
	}
	versions, peers, err := s.officePeers(ctx, cfg, installID)
	if err != nil {
		return nil, err
	}
	revision, err := officeRevisionOf(cfg)
	if err != nil {
		return nil, err
	}
	executor, err := installExecutor(mgr)
	if err != nil {
		return nil, err
	}
	observed, err := sandbox.ProbeOfficeCandidate(ctx, executor, session)
	if err != nil || observed.Failure != "" {
		return nil, errors.New("office candidate probe failed")
	}
	env := skillruntime.Environment{
		Tenant: cfg.TenantID, ConfigID: cfg.ID, Channel: "web", Platform: observed.Platform,
		Image: session, StagingPolicy: "office-candidate-v1", Verifier: "runtime-v1", Capabilities: observed.Capabilities,
	}
	env.Offline, env.NetworkFingerprint = sandbox.SkillWebNetwork(cfg.Config)
	if env.Fingerprint() == "" {
		return nil, errors.New("office candidate environment unavailable")
	}
	check := func(b *SkillBundle) error {
		if b.Runtime == nil {
			return nil
		} // Legacy packages retain their existing verification path.
		checkID := b.Runtime.CheckID
		proof := skillruntime.Evidence{
			Fingerprint: env.Fingerprint(), BundleSHA256: b.SHA256, CheckID: checkID,
			CheckedAt: s.clock()(), Passed: observed.Checks[checkID],
		}
		result := skillruntime.Evaluate(b.Runtime, b.SHA256, env, &proof, skillruntime.Access{Read: true, Execute: true})
		if !result.Executable {
			return fmt.Errorf("office runtime incompatible: %s (%s)", b.Name, result.Reason)
		}
		if len(b.Runtime.Templates) > 0 {
			reader, ok := mgr.(sandbox.SessionFileReader)
			if !ok {
				return errors.New("office template verifier unavailable")
			}
			root, err := sandbox.SkillDirFor(b.Name)
			if err != nil {
				return err
			}
			for name, want := range b.Runtime.Templates {
				content, err := reader.ReadSessionFile(ctx, session, path.Join(root, name))
				if err != nil || skillArchiveSHA256(content) != want {
					return errors.New("office template changed")
				}
			}
		}
		return nil
	}
	if err := check(candidate); err != nil {
		return nil, err
	}
	for _, serving := range peers {
		archive, ok := s.trySkillBundle(ctx, cfg.TenantID, serving)
		if !ok || !archive.MatchesSHA(serving.BundleSHA256) {
			archive, err = s.sameDigestCatalogArchive(ctx, cfg.TenantID, serving)
			if err != nil || archive == nil || !archive.MatchesSHA(serving.BundleSHA256) {
				return nil, errors.New("office peer skill archive unavailable")
			}
		}
		bundle, err := ParseSkillBundle(archive.Bytes())
		if err != nil || bundle.Name != serving.Name {
			return nil, errors.New("office peer skill identity changed")
		}
		dir, err := sandbox.SkillDirFor(serving.Name)
		if err != nil {
			return nil, err
		}
		if _, err = s.verifySkill(ctx, mgr, session, dir, bundle); err != nil {
			return nil, fmt.Errorf("office peer verification failed: %s", serving.Name)
		}
		if err := check(bundle); err != nil {
			return nil, err
		}
	}
	return func() error {
		current, err := s.officeConfiguration(ctx, cfg.TenantID, cfg.ID)
		if err != nil {
			return err
		}
		latest, err := officeRevisionOf(current)
		if err != nil || revision != latest {
			return errors.New("office configuration changed during verification")
		}
		live, _, err := s.officePeers(ctx, cfg, installID)
		if err != nil || !maps.Equal(live, versions) {
			return errors.New("office skill selection changed during verification")
		}
		return nil
	}, nil
}
