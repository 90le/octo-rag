package skills

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/skills/skillarchive"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// Mirror the production source's hidden image path.
type stagedArchive struct{ SkillSource }

func (s stagedArchive) StagingIndex(name string) (*skillarchive.Index, error) {
	return s.SkillSource.(*TenantSkillSource).StagingIndex(name)
}

type verifiedStore struct {
	*stagingStore
	checks, bytes    int
	denied, corrupt  bool
	revokeAfterFirst bool
}

type verifiedManager struct {
	*stagingManager
	verified *verifiedStore
}

func (m *verifiedManager) SessionFileStore() sandbox.SessionFileStore { return m.verified }

func (v *verifiedStore) StageIMSkillBatch(ctx context.Context, sid, dir string, files []sandbox.SessionWorkspaceFile, first bool) error {
	if !sandbox.IsIMSkillStaging(ctx) || v.denied {
		return types.ErrIMSandboxDenied
	}
	size := 0
	for _, file := range files {
		size += len(file.Content)
		if !strings.HasPrefix(file.Path, dir+"/") || size > sandbox.IMMaxSkillFileBytes {
			return errors.New("invalid batch")
		}
	}
	_, exists := v.files[sid+":"+dir+"/SKILL.md"]
	if first == exists {
		return errors.New("unexpected batch sequence")
	}
	v.bytes += size
	if first && v.revokeAfterFirst {
		v.denied = true
	}
	return v.WriteSessionWorkspaceFiles(ctx, sid, files)
}

func (v *verifiedStore) VerifyIMSkill(ctx context.Context, sid, dir, expected string) (bool, error) {
	v.checks++
	if !sandbox.IsIMSkillStaging(ctx) || v.denied {
		return false, types.ErrIMSandboxDenied
	}
	prefix := sid + ":" + dir + "/"
	var paths []string
	for key := range v.files {
		if rel, ok := strings.CutPrefix(key, prefix); ok {
			paths = append(paths, rel)
		}
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, rel := range paths {
		data := v.files[prefix+rel]
		_, _ = fmt.Fprintf(h, "%d:%s:%d:", len(rel), rel, len(data))
		h.Write(data)
	}
	return !v.corrupt && fmt.Sprintf("%x", h.Sum(nil)) == expected, nil
}

func newVerifiedStage(t *testing.T, raw []byte) (*Manager, *verifiedStore) {
	t.Helper()
	src := NewTenantSkillSource([]*types.TenantSkillEntity{{Name: "demo", ID: "sample", Enabled: true, Status: types.SkillStatusReady}}, func(*types.TenantSkillEntity) ([]byte, error) { return raw, nil })
	v := &verifiedStore{stagingStore: &stagingStore{files: map[string][]byte{}}}
	m := NewManager(&ManagerConfig{Enabled: true, StrictStagedIntegrity: true}, &verifiedManager{&stagingManager{}, v}).WithTenantSource(stagedArchive{src})
	require.NoError(t, m.Initialize(t.Context()))
	return m, v
}

func TestIMStageRoundTripAndRepair(t *testing.T) {
	data := strings.Repeat("\x00\xff", 3<<20)
	files := map[string]string{"SKILL.md": "guide", "run.py": "original", ".venv/ignored": "ignored"}
	for i := range 6 {
		files[fmt.Sprintf("assets/%d", i)] = data
	}
	m, v := newVerifiedStage(t, zipArchive(t, files))
	prepare := func() (string, error) {
		_, env, err := m.PrepareShellEnvironment(t.Context(), "s", "demo", "true", map[string]string{
			nodePathEnvVar: "/untrusted",
		})
		if err == nil {
			require.NotContains(t, env, nodePathEnvVar)
			require.Equal(t, "1", env["PYTHONDONTWRITEBYTECODE"])
		}
		return env[sandbox.SkillDirEnv], err
	}
	dir, err := prepare()
	require.NoError(t, err)
	require.Len(t, v.files, 8)
	require.Equal(t, 3, v.batches)
	require.Equal(t, 6*len(data)+13, v.bytes)
	require.Equal(t, 1, v.checks)
	again, err := prepare()
	require.NoError(t, err)
	require.Equal(t, dir, again)
	require.Equal(t, 3, v.batches)
	require.Equal(t, 2, v.checks)
	v.denied = true
	_, err = prepare()
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	v.denied = false
	v.files["s:"+dir+"/run.py"] = []byte("tampered")
	repaired, err := prepare()
	require.NoError(t, err)
	require.NotEqual(t, dir, repaired)
	require.Equal(t, "original", string(v.files["s:"+repaired+"/run.py"]))
}

func TestIMStageGrantRevokedBetweenBatches(t *testing.T) {
	m, v := newVerifiedStage(t, zipArchive(t, map[string]string{
		"SKILL.md": "guide", "assets/first": strings.Repeat("x", 9<<20), "assets/second": strings.Repeat("y", 9<<20),
	}))
	v.revokeAfterFirst = true
	_, env, err := m.PrepareShellEnvironment(t.Context(), "s", "demo", "true", nil)
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	require.Nil(t, env)
	require.Equal(t, 1, v.batches)
	require.Zero(t, v.checks)
	require.Empty(t, m.imStages)
}

func TestIMStageRejectsUnverifiedAndOversizedPackages(t *testing.T) {
	m, v := newVerifiedStage(t, zipArchive(t, map[string]string{"SKILL.md": "body"}))
	v.corrupt = true
	_, env, err := m.PrepareShellEnvironment(t.Context(), "s", "demo", "true", nil)
	require.ErrorContains(t, err, "integrity")
	require.Nil(t, env)
	require.Empty(t, m.imStages)
	v.corrupt = false
	_, _, err = m.PrepareShellEnvironment(t.Context(), "s", "demo", "true", nil)
	require.NoError(t, err)
	require.Equal(t, 2, v.batches)

	large := strings.Repeat("x", sandbox.IMMaxSkillFileBytes)
	files := map[string]string{"SKILL.md": "x"}
	for i := range 8 {
		files[fmt.Sprintf("asset%d", i)] = large
	}
	for _, test := range []struct {
		files map[string]string
		want  string
	}{
		{files, "134217728"},
		{map[string]string{"SKILL.md": "x", strings.Repeat("界", 86) + "/demo": "bad"}, "invalid IM Skill resource path"},
		{map[string]string{"SKILL.md": "x", "a": "first", "a-1": "other", "a/b": "bad"}, "invalid IM Skill resource path"},
		{map[string]string{"SKILL.md": "x", "asset": large + "x"}, "16777216"},
	} {
		m, v = newVerifiedStage(t, zipArchive(t, test.files))
		_, _, err = m.PrepareShellEnvironment(t.Context(), "s", "demo", "true", nil)
		require.ErrorContains(t, err, test.want)
		require.Zero(t, v.batches)
	}
}
