//go:build docker_integration

package sandbox

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"
)

type officeInputFixture struct {
	file string
}

func (f *officeInputFixture) CanShowCandidates() bool          { return false }
func (f *officeInputFixture) Revalidate(context.Context) error { return nil }
func (f *officeInputFixture) Read(ctx context.Context, k *types.Knowledge, _ int, dst io.Writer) (types.KnowledgeOriginalRef, error) {
	file, err := os.Open(f.file)
	if err != nil {
		return types.KnowledgeOriginalRef{}, err
	}
	defer file.Close()
	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(dst, h), file)
	digest := fmt.Sprintf("%x", h.Sum(nil))
	return types.KnowledgeOriginalRef{
		TenantID: k.TenantID, KnowledgeBaseID: k.KnowledgeBaseID, KnowledgeID: k.ID, ResourceID: k.ID,
		PolicyRevision: "live", SourceRevision: "v4", SourceSHA256: digest, SHA256: digest, Kind: "original", Name: path.Base(f.file), Size: size,
	}, err
}

func TestDockerIMOfficeInputIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	cfg := dockerIntegrationConfig(t)
	cfg.DockerNetworkMode = "none"
	sid := "office-" + uuid.NewString()
	key := SessionSandboxKey{TenantID: dockerIntegrationTenantID, SessionID: sid}
	ctx, cancel := context.WithTimeout(types.WithSandboxTenantID(t.Context(), key.TenantID), 4*time.Minute)
	defer cancel()
	ctx = types.WithIMKnowledgeScope(types.WithSessionID(ctx, sid), []string{"kb"})
	ctx = context.WithValue(ctx, types.TenantIDContextKey, key.TenantID)
	ctx = types.WithIMSandboxPolicy(ctx, strings.Repeat("a", 64))
	source := &officeInputFixture{}
	ctx = types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{TenantID: key.TenantID, SessionID: sid, ConfigID: "office", AllowSkills: true, Revalidate: source.Revalidate})
	ctx = types.WithKnowledgeOriginals(types.WithIMOriginals(ctx, "live"), source)
	approved := map[string]string{}
	ctx = types.WithIMOriginalCheck(ctx, func(_ context.Context, kb, doc, res string) (string, error) { return approved[doc], nil })
	resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
		GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: NewMemorySessionSandboxBindingStore(), Checker: imOriginalSession{key},
		Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: &types.TenantSandboxConfig{
			ManagedProfile: "office", SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, NetworkMode: "none"},
		}}},
	})
	require.NoError(t, err)
	manager, err := resolver.Resolve(ctx, key.TenantID, "office")
	require.NoError(t, err)
	im := manager.(*SessionBoundManager)
	prepared, err := im.PrepareIMBinding(ctx, sid, false)
	require.NoError(t, err)
	id, err := im.EnsureIMSession(prepared, sid, true)
	require.NoError(t, err)
	defer func() { require.NoError(t, im.dockerClient.Delete(context.WithoutCancel(ctx), id)) }()
	safe := WithIMExpectedSandbox(prepared, sid, id)
	inspected, err := im.dockerClient.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.Equal(t, integrationEnv(t, IMTrustedImageEnv), inspected.Container.Image)
	require.Equal(t, "none", string(inspected.Container.HostConfig.NetworkMode))
	require.Empty(t, inspected.Container.HostConfig.Binds)

	stage := func(env string) (string, types.KnowledgeOriginalRef) {
		t.Helper()
		source.file = integrationEnv(t, env)
		k := &types.Knowledge{ID: env, TenantID: key.TenantID, KnowledgeBaseID: "kb"}
		handle, ref, err := types.OriginalCatalog(safe).Select(safe, 0, func(context.Context) (*types.Knowledge, error) { return k, nil })
		require.NoError(t, err)
		approved[env] = ref.SHA256
		file, verified, done, err := types.StageKnowledgeOriginal(safe, handle, 192<<20)
		require.NoError(t, err)
		defer done()
		require.NoError(t, types.RegisterOriginalInput(safe, handle, verified))
		target, err := im.StageIMOriginalInput(safe, sid, id, file, verified)
		require.NoError(t, err)
		require.Equal(t, SessionInputRoot+"/kb/"+ref.SHA256+path.Ext(source.file), target)
		return target, verified
	}
	deck, large := stage("OCTO_TEST_PPTX_INPUT")
	require.Equal(t, int64(120<<20), large.Size)
	image, ref := stage("OCTO_TEST_IMAGE_INPUT")
	script, err := os.ReadFile(integrationEnv(t, "OCTO_TEST_SLIDE_SCRIPT"))
	require.NoError(t, err)
	dir := SessionWorkspaceRoot + "/.skills/office/" + strings.ReplaceAll(uuid.NewString(), "-", "")
	files := []SessionWorkspaceFile{{Path: dir + "/SKILL.md", Content: []byte("# Office")}, {Path: dir + "/run.py", Content: script}}
	h := sha256.New()
	for _, file := range files {
		name := path.Base(file.Path)
		_, _ = fmt.Fprintf(h, "%d:%s:%d:", len(name), name, len(file.Content))
		h.Write(file.Content)
	}
	staged := WithIMSkillStaging(safe)
	require.NoError(t, im.StageIMSkillBatch(staged, sid, id, dir, files, true))
	ok, err := im.VerifyIMSkill(staged, sid, id, dir, fmt.Sprintf("%x", h.Sum(nil)))
	require.NoError(t, err)
	require.True(t, ok)
	// Only the verified fixed script is executed. No general shell tool is exposed.
	run, err := im.execIMRequest(safe, sid, id, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", dir + "/run.py", image, ref.SHA256},
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime,
	})
	require.NoError(t, err)
	require.True(t, run.IsSuccess(), run.Stderr)
	require.Contains(t, run.Stdout, "U04=")
	check, err := im.execIMRequest(safe, sid, id, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-c", `import hashlib,os,sys
with open(sys.argv[1],"rb") as f:
    assert not os.fstat(f.fileno()).st_mode & 0o222
    assert hashlib.file_digest(f,"sha256").hexdigest() == sys.argv[2]
assert sys.argv[3] in open("/workspace/output/slide.html").read()`, deck, large.SHA256, ref.SHA256},
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime,
	})
	require.NoError(t, err)
	require.True(t, check.IsSuccess(), check.Stderr)
	delete(approved, "OCTO_TEST_IMAGE_INPUT")
	require.Error(t, types.CheckOriginalInputs(safe))
	require.NoError(t, im.StopIMSession(safe, sid, id))
	stopped, err := im.dockerClient.api.ContainerInspect(ctx, id, client.ContainerInspectOptions{})
	require.NoError(t, err)
	require.False(t, stopped.Container.State.Running)
}
