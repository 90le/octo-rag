package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	dockerimage "github.com/moby/docker-image-spec/specs-go/v1"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/stretchr/testify/require"
)

type imTestDiskVerifier struct{}

func (imTestDiskVerifier) VerifyIMSandboxDisk(
	context.Context,
	uint64,
	string,
	string,
	container.InspectResponse,
) error {
	return nil
}

func imCommandFixture(t *testing.T) (*imBindingFixture, context.Context, string) {
	t.Helper()
	f := newIMBindingFixture(t)
	ctx, err := f.mgr.PrepareIMBinding(f.ctx, f.key.SessionID, false)
	require.NoError(t, err)
	id, err := f.mgr.EnsureIMSession(ctx, f.key.SessionID, true)
	require.NoError(t, err)
	f.engine.inspect[id].State.Running = true
	return f, WithIMRequireRunning(WithIMExpectedSandbox(ctx, f.key.SessionID, id)), id
}

func TestIMCommandWriterBoundsAndOrder(t *testing.T) {
	const limit = IMMaxOutputBytes / 2
	for _, n := range []int{0, limit - 1, limit, limit + 1, 3*limit + 173} {
		input := strings.Repeat("0123456789", n/10+1)[:n]
		for _, step := range []int{1, 8191, len(input) + 1} {
			var w imCommandWriter
			for i := 0; i < len(input); i += step {
				block := input[i:min(i+step, n)]
				got, err := io.WriteString(&w, block)
				if got != len(block) || err != nil {
					t.Fatal("short write")
				}
			}
			want := input
			if n > limit {
				want = input[:limit/2-len(imTruncationMarker)] + imTruncationMarker + input[n-limit/2:]
			}
			require.Equal(t, n > limit, w.truncated)
			require.Equal(t, want, w.String())
		}
	}
}

func TestIMTruncatedTextKeepsWholeRunes(t *testing.T) {
	var w imCommandWriter
	_, err := io.WriteString(&w, strings.Repeat("简体中文", 20000))
	require.NoError(t, err)
	require.True(t, utf8.ValidString(w.String()))
	require.True(t, strings.HasSuffix(w.String(), "简体中文"))
}

func TestIMOptionalSnapshotDeadline(t *testing.T) {
	f, ctx, id := imCommandFixture(t)
	f.engine.execStreamStalls = true
	probe, cancel := WithIMOutputSnapshotTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	items, err := f.mgr.ListIMSessionFiles(probe, f.key.SessionID, SessionOutputRoot)
	require.Error(t, err)
	require.Nil(t, items)
	require.NoError(t, ctx.Err())
	require.Empty(t, f.engine.stopped)
	f.engine.execStreamStalls = false
	again, err := f.mgr.ExecIMShell(ctx, f.key.SessionID, id, "true", SessionWorkspaceRoot, time.Second, nil)
	require.NoError(t, err)
	require.True(t, again.IsSuccess())
}

func TestIMSnapshotParentCancellationStopsContainer(t *testing.T) {
	f, ctx, id := imCommandFixture(t)
	parent, cancel := context.WithCancel(ctx)
	defer cancel()
	probe, end := WithIMOutputSnapshotTimeout(parent, 5*time.Second)
	defer end()
	f.engine.execCreateHook = func(client.ExecCreateOptions) { cancel() }
	entries, err := f.mgr.ListIMSessionFiles(probe, f.key.SessionID, SessionOutputRoot)
	require.Error(t, err)
	require.Nil(t, entries)
	require.False(t, IMOutputSnapshotExpired(probe))
	require.Contains(t, f.engine.stopped, id)
}

// Exercise the exact cleanup program against synthetic process state. No
// host process is inspected or signalled, including on Windows.
func TestIMCommandLifecycleReap(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		python, err = exec.LookPath("python")
	}
	if err != nil {
		t.Skip("Python is unavailable")
	}
	const fixture = `import io,os,signal,sys,time
mode=sys.argv[2]
tag=os.fsencode(sys.argv[1])
signal.SIGKILL=9
os.getpid=lambda: 2
scans=0
sent=[]
def listing(path):
 global scans
 scans+=1
 return ['self','1','2','3','4','5','6']
def open(path,mode_flag):
 pid=int(path.split('/')[2])
 if pid in (1,2): raise AssertionError('protected pid')
 if pid==3: return io.BytesIO(tag+b'-other\0')
 if pid==4: raise FileNotFoundError
 if mode=='denied': raise PermissionError
 if pid in sent and mode!='stuck': return io.BytesIO(b'')
 return io.BytesIO(b'X=1\0'+tag+b'\0')
def kill(pid,sig):
 assert pid in (5,6) and sig==9
 sent.append(pid)
 if pid==6: raise ProcessLookupError
os.listdir=listing
os.kill=kill
time.sleep=lambda delay: None
try:
 exec(sys.argv[3])
except SystemExit as result:
 print(scans,sorted(set(sent)))
 raise`
	for _, mode := range []string{"reaped", "stuck", "denied"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, python, "-I", "-B", "-c", fixture,
				"OCTO_EXEC_JOB_ID=test", mode, imCheckJob)
			output, err := cmd.CombinedOutput()
			if mode == "reaped" {
				require.NoError(t, err, string(output))
				require.Equal(t, "2 [5, 6]", strings.TrimSpace(string(output)))
				return
			}
			var failure *exec.ExitError
			require.ErrorAs(t, err, &failure)
			require.Equal(t, 1, failure.ExitCode(), string(output))
			if mode == "stuck" {
				require.Equal(t, "21 [5, 6]", strings.TrimSpace(string(output)))
			} else {
				require.Equal(t, "1 []", strings.TrimSpace(string(output)))
			}
		})
	}
}

func TestIMCommandLifecycle(t *testing.T) {
	for _, scenario := range []string{"timeout", "noisy", "survivor", "running", "overflow", "strict", "stalled", "bad_workdir"} {
		t.Run(scenario, func(t *testing.T) {
			f, ctx, id := imCommandFixture(t)
			e := f.engine
			f.mgr.config.DefaultTimeout = 300 * time.Second
			const command = "run job"
			e.execCreateHook = func(opt client.ExecCreateOptions) {
				e.execStdout, e.execStderr, e.execExit = "", "", 0
				switch {
				case opt.Cmd[len(opt.Cmd)-1] == command:
					require.Contains(t, opt.Cmd[2], "/usr/bin/timeout -s KILL 300 ")
					require.Contains(t, strings.Join(opt.Env, " "), "OCTO_EXEC_JOB_ID=")
					switch scenario {
					case "timeout", "survivor":
						e.execStdout, e.execStderr, e.execExit = "partial", "diagnostic", 124
					case "running":
						e.execInspectRunning.Store(10000)
					case "noisy":
						e.execStdout = "head" + strings.Repeat("a", 200<<10) + "tail"
						e.execStderr = "head" + strings.Repeat("b", 200<<10) + "tail"
					case "overflow":
						e.execStdout = strings.Repeat("x", 17<<20)
					case "stalled":
						e.execStreamStalls = true
					}
				case strings.Contains(strings.Join(opt.Cmd, " "), "/proc/") && scenario == "survivor":
					e.execExit = 1
				case scenario == "strict" && strings.Contains(strings.Join(opt.Cmd, " "), "scandir"):
					e.execStdout = strings.Repeat("x", 200<<10)
				}
			}
			if scenario == "strict" {
				items, err := f.mgr.ListIMSessionFiles(ctx, f.key.SessionID, SessionOutputRoot)
				require.Error(t, err)
				require.Nil(t, items)
				require.Contains(t, e.stopped, id)
				return
			}
			if scenario == "stalled" {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			run := func(cmd string, d time.Duration) (*ExecuteResult, error) {
				return f.mgr.ExecIMShell(ctx, f.key.SessionID, id, cmd, SessionWorkspaceRoot, d, nil)
			}
			ctx, status := WithIMCommandStatus(ctx)
			if scenario == "bad_workdir" {
				result, err := f.mgr.ExecIMShell(ctx, f.key.SessionID, id, command, "relative", 0, nil)
				require.ErrorContains(t, err, "must be absolute")
				require.NotErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				require.Nil(t, result)
				require.Empty(t, e.stopped)
				again, err := run("true", time.Second)
				require.NoError(t, err)
				require.True(t, again.IsSuccess())
				require.True(t, status.WorkspaceIntact)
				require.Empty(t, e.stopped)
				require.Len(t, e.started, 1)
				return
			}
			result, err := run(command, 0)
			if scenario != "timeout" && scenario != "noisy" {
				require.Error(t, err)
				if scenario == "stalled" {
					require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
					require.NotErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				} else {
					require.ErrorIs(t, err, types.ErrIMWorkspaceContainerLost)
				}
				require.Nil(t, result)
				require.Contains(t, e.stopped, id)
				return
			}
			require.NoError(t, err)
			require.Empty(t, e.stopped)
			require.Equal(t, scenario == "noisy", status.Truncated)
			require.True(t, status.WorkspaceIntact)
			require.Equal(t, 300*time.Second, status.EffectiveTimeout)
			if scenario == "timeout" {
				require.True(t, result.Killed)
				require.Equal(t, 124, result.ExitCode)
				require.Equal(t, "partial", result.Stdout)
				require.Equal(t, "diagnostic", result.Stderr)
				require.Contains(t, result.Error, "/workspace")
			} else {
				require.True(t, result.IsSuccess())
				for _, s := range []string{result.Stdout, result.Stderr} {
					require.LessOrEqual(t, len(s), 128<<10)
					require.True(t, strings.HasPrefix(s, "head") && strings.HasSuffix(s, "tail"))
					require.Contains(t, s, "truncated")
				}
			}
			again, err := run("true", time.Hour)
			require.NoError(t, err)
			require.True(t, again.IsSuccess())
			require.Contains(t, e.execOptions[len(e.execOptions)-1].Cmd[2], "600")
			require.Empty(t, e.stopped)
			require.Len(t, e.created, 1)
			require.Len(t, e.started, 1)
		})
	}
}

func TestIMPolicyLimitsAndIsolation(t *testing.T) {
	imageID := "sha256:" + strings.Repeat("a", 64)
	t.Setenv(IMTrustedImageEnv, imageID)
	grant := types.IMSandboxGrant{
		SessionID:  "session",
		TenantID:   7,
		ConfigID:   "cfg",
		AllowShell: true,
		Revalidate: func(context.Context) error { return nil },
	}
	ctx := types.WithIMSandboxGrant(types.WithIMKnowledgeScope(context.Background(), nil), grant)
	tenant := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "shared"}}
	cfg := &Config{
		Type:                 SandboxTypeDocker,
		DockerImage:          "shared",
		TemplateFromSnapshot: true,
		DockerNetworkMode:    "bridge",
		EnvVars:              map[string]string{"SECRET": "bad"},
		DockerCPULimit:       5,
		DockerMemoryBytes:    4 << 30,
		DockerPidsLimit:      999,
		DefaultTimeout:       time.Hour,
	}
	require.NoError(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
	require.Equal(t, imageID, cfg.DockerImage)
	require.Empty(t, cfg.EnvVars)
	require.False(t, cfg.TemplateFromSnapshot)
	require.Equal(t, "none", cfg.DockerNetworkMode)
	require.False(t, *cfg.Network.AllowInternetAccess)
	require.False(t, *cfg.Network.AllowPublicTraffic)
	require.Equal(t, IMMaxCPU, cfg.DockerCPULimit)
	require.Equal(t, IMMaxMemoryBytes, cfg.DockerMemoryBytes)
	require.Equal(t, IMMaxPIDs, cfg.DockerPidsLimit)
	require.Equal(t, 600*time.Second, cfg.DefaultTimeout)
	for seconds, want := range map[int]int{-1: 120, 0: 120, 45: 45, 300: 300, 600: 600, 601: 600} {
		cfg.DefaultTimeout = time.Duration(seconds) * time.Second
		require.NoError(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
		require.Equal(t, time.Duration(want)*time.Second, cfg.DefaultTimeout)
	}
	for seconds, want := range map[int]int{0: 120, 60: 60, 300: 300, 601: 600} {
		tenant.DefaultTimeoutSec = seconds
		resolved, err := ResolveEffectiveConfig(tenant, &Config{DefaultTimeout: DefaultTimeout})
		require.NoError(t, err)
		require.NoError(t, restrictIMSandboxConfig(ctx, "cfg", tenant, resolved))
		require.Equal(t, time.Duration(want)*time.Second, resolved.DefaultTimeout)
	}
	tenant.VolumeMount = &types.VolumeMountConfig{}
	require.Error(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
	tenant.VolumeMount = nil
	tenant.SandboxType = "e2b"
	require.Error(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
	tenant.SandboxType = "docker"
	require.Error(t, restrictIMSandboxConfig(ctx, "other", tenant, cfg))
	t.Setenv(IMTrustedImageEnv, "latest")
	require.Error(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
	untouched := &Config{Type: SandboxTypeDocker, DockerImage: "web", EnvVars: map[string]string{"S": "v"}}
	require.NoError(t, restrictIMSandboxConfig(context.Background(), "cfg", tenant, untouched))
	require.Equal(t, "web", untouched.DockerImage)
	require.Equal(t, "v", untouched.EnvVars["S"])
}

func TestIMPolicyAdmitsProjectOnlyGrant(t *testing.T) {
	t.Setenv(IMTrustedImageEnv, "sha256:"+strings.Repeat("a", 64))
	ctx := types.WithIMSandboxGrant(types.WithIMKnowledgeScope(context.Background(), nil), types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg", AllowProject: true,
		Revalidate: func(context.Context) error { return nil },
	})
	tenant := &types.TenantSandboxConfig{SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: "shared"}}
	cfg := &Config{Type: SandboxTypeDocker, DockerImage: "shared", DockerNetworkMode: "bridge"}
	require.NoError(t, restrictIMSandboxConfig(ctx, "cfg", tenant, cfg))
	require.Equal(t, "none", cfg.DockerNetworkMode)
	projectless := types.WithIMSandboxGrant(ctx, types.IMSandboxGrant{
		SessionID: "session", TenantID: 7, ConfigID: "cfg",
		Revalidate: func(context.Context) error { return nil },
	})
	require.Error(t, restrictIMSandboxConfig(projectless, "cfg", tenant, cfg))
}

func TestIMRequireRunningConnectDoesNotResumeStoppedContainer(t *testing.T) {
	for name, state := range map[string]container.State{
		"exited":  {Status: "exited"},
		"created": {Status: "created"},
		"paused":  {Status: "paused", Running: true, Paused: true},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeDockerEngine()
			state := state
			fake.inspect["c"] = container.InspectResponse{
				ID: "c", State: &state,
			}
			client := newTestDockerClient(t, fake)
			_, err := client.Connect(WithIMRequireRunning(context.Background()), RemoteConnectRequest{SandboxID: "c"})
			require.Error(t, err)
			require.Empty(t, fake.started)
			require.Empty(t, fake.unpaused)
		})
	}
}

func TestIMInspectRejectsUnsafeContainerAndRevokedPolicy(t *testing.T) {
	id := "sha256:" + strings.Repeat("a", 64)
	policy := strings.Repeat("b", 64)
	pids := int64(128)
	key := SessionSandboxKey{TenantID: 7, SessionID: "session"}
	binding := SessionSandboxBinding{SandboxID: "container", ConfigID: "cfg"}
	img := image.InspectResponse{
		ID:     id,
		Config: &dockerimage.DockerOCIImageConfig{ImageConfig: ocispec.ImageConfig{Env: []string{"PATH=/bin"}}},
	}
	labels := map[string]string{
		dockerManagedLabel:           "true",
		remoteMetadataTenantID:       "7",
		remoteMetadataSessionID:      "session",
		remoteMetadataConfigID:       "cfg",
		remoteMetadataProvider:       string(SandboxTypeDocker),
		remoteMetadataBindingVersion: "1",
		remoteMetadataIMPolicy:       policy,
	}
	c := container.InspectResponse{
		ID:    "container",
		Image: id,
		Config: &container.Config{
			Labels: labels,
			Env: []string{
				"PATH=/bin",
				skillOutputEnvVar + "=" + SessionOutputRoot,
				sessionInputEnvVar + "=" + SessionInputRoot,
			},
		},
		HostConfig: &container.HostConfig{
			NetworkMode: "none",
			CapDrop:     []string{"ALL"},
			SecurityOpt: []string{"no-new-privileges"},
		},
	}
	c.HostConfig.Memory = IMMaxMemoryBytes
	c.HostConfig.MemorySwap = IMMaxMemoryBytes
	c.HostConfig.NanoCPUs = int64(IMMaxCPU * 1e9)
	c.HostConfig.PidsLimit = &pids
	c.HostConfig.ReadonlyRootfs = true
	c.HostConfig.Tmpfs = map[string]string{SessionWorkspaceRoot: imWorkspaceTmpfs, "/tmp": imTmpTmpfs}
	c.HostConfig.ShmSize = 64 << 20
	require.NoError(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.ReadonlyRootfs = false
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.ReadonlyRootfs = true
	c.HostConfig.Tmpfs[SessionWorkspaceRoot] = "rw,size=999999999"
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.Tmpfs[SessionWorkspaceRoot] = imWorkspaceTmpfs
	c.HostConfig.CapAdd = []string{"CAP_CHOWN"}
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.CapAdd = nil
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, strings.Repeat("c", 64)))
	c.HostConfig.NetworkMode = "bridge"
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.NetworkMode = "none"
	c.HostConfig.Binds = []string{"/var/run/docker.sock:/var/run/docker.sock"}
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.Binds = nil
	c.Config.Env = append(c.Config.Env, "TOKEN=secret")
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.Config.Env = c.Config.Env[:3]
	c.HostConfig.PidsLimit = nil
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
	c.HostConfig.PidsLimit = &pids
	img.Config.Volumes = map[string]struct{}{"/secret": {}}
	require.Error(t, verifyIMDockerContainer(c, img, binding, key, id, policy))
}

func TestIMProjectListingExcludesScratch(t *testing.T) {
	require.Contains(t, imListingExclusions(SessionWorkspaceRoot, true, false), "tmp")
	require.NotContains(t, imListingExclusions(SessionWorkspaceRoot, false, false), "tmp")
	require.NotContains(t, imListingExclusions(SessionWorkspaceRoot, true, true), "tmp")
	require.Empty(t, imListingExclusions(SessionWorkspaceRoot+"/docs", true, false))
}

func TestIMQuiesceRotatesLegacyTmpfsContainer(t *testing.T) {
	f, ctx, id := imCommandFixture(t)
	// Simulate a pre-upgrade container bound with the legacy 256 MiB /workspace tmpfs.
	f.engine.inspect[id].HostConfig.Tmpfs[SessionWorkspaceRoot] = imLegacyWorkspaceTmpfs
	// Direct execution or same-policy quiesce must still reject the legacy tmpfs.
	_, err := f.mgr.EnsureIMSession(ctx, f.key.SessionID, false)
	require.ErrorContains(t, err, "bounded temporary filesystems")
	_, err = f.mgr.QuiesceIMSession(f.ctx, f.key.SessionID, func(context.Context) error { return nil })
	require.ErrorContains(t, err, "bounded temporary filesystems")
	// Advancing the turn policy allows QuiesceIMSession to verify, stop, and rotate it.
	nextPolicy := strings.Repeat("c", 64)
	f.mgr.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] = nextPolicy
	nextPolicyCtx := types.WithIMSandboxPolicy(f.ctx, nextPolicy)
	prepared, err := f.mgr.PrepareIMBinding(nextPolicyCtx, f.key.SessionID, true)
	require.NoError(t, err)
	rotatedID, err := f.mgr.QuiesceIMSession(prepared, f.key.SessionID, func(context.Context) error { return nil })
	require.NoError(t, err)
	require.Empty(t, rotatedID)
	require.Contains(t, f.engine.stopped, id)
	require.Contains(t, f.engine.removed, id)
	// Next work lazily creates a fresh container with the 512 MiB /workspace tmpfs.
	f.engine.createdID = "container-2"
	freshID, err := f.mgr.EnsureIMSession(prepared, f.key.SessionID, true)
	require.NoError(t, err)
	require.NotEqual(t, id, freshID)
	require.Equal(t, imWorkspaceTmpfs, f.engine.inspect[freshID].HostConfig.Tmpfs[SessionWorkspaceRoot])
}

func TestIMOutputBudgetRejectsExcess(t *testing.T) {
	data := bytes.Repeat([]byte("x"), 101)
	r := &imBudgetReader{inner: bytes.NewReader(data), remaining: 100}
	got, err := io.ReadAll(r)
	require.Equal(t, 100, len(got))
	require.ErrorContains(t, err, "octo sandbox: Docker stream exceeded limit")
	got, err = io.ReadAll(&imBudgetReader{inner: bytes.NewReader(data[:100]), remaining: 100})
	require.NoError(t, err)
	require.Len(t, got, 100)
	_, err = WithIMDockerOutputLimit(context.Background(), 0)
	require.Error(t, err)
	require.Equal(t, 100<<20, IMMaxProjectFileBytes)
	require.Equal(t, 384<<20, IMMaxProjectBytes)
	require.Equal(t, 20<<20, IMMaxAttachmentBytes)
	require.Contains(t, imWorkspaceTmpfs, "size=536870912,")
	require.Contains(t, imTmpTmpfs, "size=268435456,")
	_, err = WithIMDockerOutputLimit(context.Background(), (110<<20)+1)
	require.Error(t, err)
	_, err = WithIMDockerOutputLimit(context.Background(), 110<<20)
	require.NoError(t, err)
	fake := newFakeDockerEngine()
	_, err = (&imLimitedDockerEngine{dockerEngineAPI: fake}).ImagePull(
		context.Background(),
		"missing",
		client.ImagePullOptions{},
	)
	require.Error(t, err)
	require.Empty(t, fake.pulled)
	type absent struct{}
	require.ErrorIs(t, setIMOutputLimit(&absent{}, 4), ErrIMOutputLimitUnavailable)
	type present struct{ MaxOutputBytes int64 }
	p := present{}
	require.NoError(t, setIMOutputLimit(&p, 123))
	require.Equal(t, int64(123), p.MaxOutputBytes)
}

// The parent integration supplies MaxOutputBytes; the independent baseline
// deliberately skips this exercised path until that transport is present.
func TestIMDockerManagerExecutesOnlyInspectedSession(t *testing.T) {
	if err := RequireIMBoundedOutput(); err != nil {
		t.Skip("bounded transport is supplied by the artifact integration")
	}
	imageID := "sha256:" + strings.Repeat("a", 64)
	policy := strings.Repeat("b", 64)
	t.Setenv(IMTrustedImageEnv, imageID)
	fake := newFakeDockerEngine()
	engine := &imFixtureEngine{fakeDockerEngine: fake, imageID: imageID}
	settings, err := dockerSettingsFromConfig(
		&Config{
			Type:              SandboxTypeDocker,
			DockerImage:       imageID,
			DockerNetworkMode: "none",
			DockerCPULimit:    IMMaxCPU,
			DockerMemoryBytes: IMMaxMemoryBytes,
			DockerPidsLimit:   IMMaxPIDs,
		},
	)
	require.NoError(t, err)
	settings.IdleTTL = 0
	docker := newDockerRemoteClientWithAPI(&imLimitedDockerEngine{dockerEngineAPI: engine}, settings)
	cfg := &Config{
		Type:              SandboxTypeDocker,
		DockerImage:       imageID,
		DockerNetworkMode: "none",
		DockerCPULimit:    IMMaxCPU,
		DockerMemoryBytes: IMMaxMemoryBytes,
		DockerPidsLimit:   IMMaxPIDs,
		DefaultTimeout:    IMMaxCommandTime,
	}
	mgr, err := NewSessionBoundManager(
		SessionBoundManagerConfig{
			Config:          cfg,
			Client:          docker,
			Store:           NewMemorySessionSandboxBindingStore(),
			Checker:         &fakeSessionExistenceChecker{exists: true},
			ConfigID:        "cfg",
			SkipHealthProbe: true,
			IMDiskVerifier:  imTestDiskVerifier{},
		},
	)
	require.NoError(t, err)
	mgr.lifecycle.createRequest.Metadata = map[string]string{remoteMetadataIMPolicy: policy}
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, uint64(7))
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ctx = types.WithSessionID(ctx, "session")
	ctx = types.WithIMSandboxPolicy(ctx, policy)
	allowed := true
	ctx = types.WithIMSandboxGrant(
		ctx,
		types.IMSandboxGrant{
			SessionID:  "session",
			TenantID:   7,
			ConfigID:   "cfg",
			AllowShell: true,
			Revalidate: func(context.Context) error {
				if !allowed {
					return types.ErrIMSandboxDenied
				}
				return nil
			},
		},
	)
	// Only the IM Docker wrapper may create a container for this path.
	unrestricted := newDockerRemoteClientWithAPI(engine, settings)
	denied, err := NewSessionBoundManager(
		SessionBoundManagerConfig{
			Config:          cfg,
			Client:          unrestricted,
			Store:           NewMemorySessionSandboxBindingStore(),
			Checker:         &fakeSessionExistenceChecker{exists: true},
			ConfigID:        "cfg",
			SkipHealthProbe: true,
		},
	)
	require.NoError(t, err)
	_, err = denied.EnsureIMSession(ctx, "session", true)
	require.ErrorIs(t, err, ErrIMDiskLimitUnavailable)
	require.Empty(t, fake.created)
	id, err := mgr.EnsureIMSession(ctx, "session", true)
	require.NoError(t, err)
	require.Equal(t, "container-1", id)
	fake.execStdout = "ok"
	safe := WithIMExpectedSandbox(ctx, "session", id)
	streamed := 0
	safe = WithCommandOutput(safe, func(_ string, data []byte) { streamed += len(data) })
	result, err := mgr.ExecIMShell(safe, "session", id, "printf hello", SessionWorkspaceRoot, time.Minute, nil)
	require.NoError(t, err)
	require.Equal(t, "ok", result.Stdout)
	require.Zero(t, streamed, "IM must not stream before final revalidation")
	require.NotContains(t, fake.stopped, id, "successful commands retain the workspace for the turn")
	_, err = mgr.ExecIMShell(safe, "session", id, "printf again", SessionWorkspaceRoot, time.Minute, nil)
	require.NoError(t, err)
	require.NotContains(t, fake.stopped, id)
	require.NoError(t, mgr.StopIMSession(safe, "session", id))
	require.Contains(t, fake.stopped, id, "turn cleanup must stop the container")
	require.Len(t, fake.created, 1)
	require.Equal(t, "none", string(fake.created[0].HostConfig.NetworkMode))
	require.Empty(t, fake.created[0].HostConfig.Binds)
	require.Empty(t, fake.created[0].HostConfig.CapAdd)
	require.True(t, fake.created[0].HostConfig.ReadonlyRootfs)
	require.Equal(t, imWorkspaceTmpfs, fake.created[0].HostConfig.Tmpfs[SessionWorkspaceRoot])
	require.Equal(t, imTmpTmpfs, fake.created[0].HostConfig.Tmpfs["/tmp"])
	_, err = mgr.EnsureIMSession(ctx, "other", true)
	require.Error(t, err)
	allowed = false
	_, err = mgr.EnsureIMSession(ctx, "session", true)
	require.Error(t, err)
	allowed = true
	// Reauthorization under exactly the same policy preserves the existing
	// container and files, even if the ordinary lifecycle marked it stale.
	_, err = mgr.EnsureIMSession(ctx, "session", false)
	require.NoError(t, err)
	_, err = mgr.bindings.InvalidateByConfig(ctx, 7, "cfg")
	require.NoError(t, err)
	resumed, err := mgr.EnsureIMSession(ctx, "session", false)
	require.NoError(t, err)
	require.Equal(t, id, resumed)
	require.Len(t, fake.created, 1)
	require.Empty(t, fake.removed)
	changedPolicy := strings.Repeat("c", 64)
	changed := types.WithIMSandboxPolicy(ctx, changedPolicy)
	// A new resolver carries the new policy while the old container still
	// has the previous immutable label.
	mgr.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] = changedPolicy
	_, err = mgr.EnsureIMSession(changed, "session", true)
	require.Error(t, err)
	require.Len(t, fake.created, 1)
	require.Empty(t, fake.removed, "changed policy must preserve the old container")
	mgr.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] = policy
	resumed, err = mgr.EnsureIMSession(ctx, "session", false)
	require.NoError(t, err)
	require.Equal(t, id, resumed)
	// A wedged Docker stream is stopped from outside the container, even if
	// an attacker changed the in-container timeout executable.
	priorStops := len(fake.stopped)
	stalled, cancel := context.WithTimeout(safe, 100*time.Millisecond)
	defer cancel()
	fake.execStreamStalls = true
	_, err = mgr.ExecIMShell(stalled, "session", id, "sleep 100", SessionWorkspaceRoot, 20*time.Millisecond, nil)
	require.Error(t, err)
	require.Greater(t, len(fake.stopped), priorStops, "timeout must request another stop")
	require.Contains(t, fake.stopped, id)
	fake.execStreamStalls = false
	fake.inspect[id] = func() container.InspectResponse {
		v := fake.inspect[id]
		v.HostConfig.NetworkMode = "bridge"
		return v
	}()
	_, err = mgr.EnsureIMSession(ctx, "session", true)
	require.Error(t, err)
	// A new turn can retire an old workspace only with a sound security
	// envelope and a still-valid pin. A changed policy alone is not enough.
	mgr.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] = changedPolicy
	assertPin := func(context.Context) error { return nil }
	_, err = mgr.QuiesceIMSession(changed, "session", assertPin)
	require.Error(t, err, "never remove a container with an unsafe network")
	require.Empty(t, fake.removed)
	fake.inspect[id].HostConfig.NetworkMode = "none"
	_, err = mgr.QuiesceIMSession(changed, "session", func(context.Context) error { return types.ErrIMSandboxDenied })
	require.ErrorIs(t, err, types.ErrIMSandboxDenied)
	_, err = mgr.QuiesceIMSession(changed, "session", nil)
	require.NoError(t, err)
	require.Empty(t, fake.removed, "missing SQL pin cannot authorize removal")
	_, err = mgr.QuiesceIMSession(changed, "session", assertPin)
	require.NoError(t, err)
	require.Equal(t, []string{id}, fake.removed)
	_, err = mgr.EnsureIMSession(changed, "session", false)
	require.ErrorIs(t, err, ErrIMSandboxNotFound)
	fake.createdID = "container-2"
	newID, err := mgr.EnsureIMSession(changed, "session", true)
	require.NoError(t, err)
	require.NotEqual(t, id, newID)
}

type imFixtureEngine struct {
	*fakeDockerEngine
	imageID string
}

func (f *imFixtureEngine) ImageInspect(
	_ context.Context,
	id string,
	_ ...client.ImageInspectOption,
) (client.ImageInspectResult, error) {
	if id != f.imageID {
		return client.ImageInspectResult{}, errors.New("unknown image")
	}
	return client.ImageInspectResult{
		InspectResponse: image.InspectResponse{ID: id, Config: &dockerimage.DockerOCIImageConfig{}},
	}, nil
}

func (f *imFixtureEngine) ContainerStop(
	ctx context.Context,
	id string,
	options client.ContainerStopOptions,
) (client.ContainerStopResult, error) {
	result, err := f.fakeDockerEngine.ContainerStop(ctx, id, options)
	if err == nil {
		v := f.inspect[id]
		v.State.Status = "exited"
		v.State.Running = false
		f.inspect[id] = v
	}
	return result, err
}

func (f *imFixtureEngine) ContainerCreate(
	ctx context.Context,
	options client.ContainerCreateOptions,
) (client.ContainerCreateResult, error) {
	result, err := f.fakeDockerEngine.ContainerCreate(ctx, options)
	if err != nil {
		return result, err
	}
	f.inspect[result.ID] = container.InspectResponse{
		ID:         result.ID,
		Image:      f.imageID,
		Config:     options.Config,
		HostConfig: options.HostConfig,
		State:      &container.State{Status: "created"},
	}
	return result, nil
}

func TestIMDockerOutputLimitBeforeLiveCallback(t *testing.T) {
	if err := RequireIMBoundedOutput(); err != nil {
		t.Skip("bounded transport is supplied by the artifact integration")
	}
	fake := newFakeDockerEngine()
	fake.inspect["c"] = container.InspectResponse{ID: "c", State: &container.State{Status: "running"}}
	docker := newTestDockerClient(t, fake)
	fake.execStdout = strings.Repeat("x", 512)
	var delivered int
	req := RemoteExecRequest{
		Command:  "printf",
		Timeout:  time.Second,
		OnOutput: func(_ string, b []byte) { delivered += len(b) },
	}
	require.NoError(t, setIMOutputLimit(&req, 128))
	_, err := docker.Exec(context.Background(), testHandle("c"), req)
	require.Error(t, err)
	require.LessOrEqual(t, delivered, 128)
	// The existing Web/WeCom request has no limit and retains its behavior.
	req = RemoteExecRequest{Command: "printf", Timeout: time.Second}
	result, err := docker.Exec(context.Background(), testHandle("c"), req)
	require.NoError(t, err)
	require.Len(t, result.Stdout, 512)
}

func TestIMRequiresInspectedSessionBinding(t *testing.T) {
	mgr, _ := newSessionManagerExecTestHarness(t)
	ctx := types.WithIMKnowledgeScope(terminalTestContext(), nil)
	sc, err := mgr.scope(ctx, "s-a")
	require.NoError(t, err)
	_, err = mgr.resolveScope(ctx, sc)
	require.ErrorContains(t, err, "inspected session binding required")
	_, err = mgr.resolveScope(WithIMExpectedSandbox(ctx, "s-b", "sandbox-1"), sc)
	require.ErrorContains(t, err, "inspected session binding required")
}
