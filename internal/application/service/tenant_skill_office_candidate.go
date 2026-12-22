package service

import (
	"context"
	"errors"
	"fmt"
	"maps"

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
func (s *TenantSkillService) verifyOfficePeers(ctx context.Context, cfg *types.TenantSandboxConfigEntity, mgr sandbox.Manager, session, installID string) (func() error, error) {
	if cfg.Config == nil || cfg.Config.ManagedProfile != "office" || cfg.Config.SandboxType != "docker" {
		return func() error { return nil }, nil
	}
	versions, peers, err := s.officePeers(ctx, cfg, installID)
	if err != nil {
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
	}
	return func() error {
		current, err := s.officeConfiguration(ctx, cfg.TenantID, cfg.ID)
		if err != nil || !current.UpdatedAt.Equal(cfg.UpdatedAt) || currentSnapshotID(current) != currentSnapshotID(cfg) {
			return errors.New("office configuration changed during verification")
		}
		live, _, err := s.officePeers(ctx, cfg, installID)
		if err != nil || !maps.Equal(live, versions) {
			return errors.New("office skill selection changed during verification")
		}
		return nil
	}, nil
}
