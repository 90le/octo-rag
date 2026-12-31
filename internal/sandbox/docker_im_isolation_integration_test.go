//go:build docker_integration

package sandbox

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/internal/types"
)

// Exercise the provider boundary below HTTP authorization. The ordinary
// container models a legacy conflicting Web binding, not permission to open
// a terminal on an IM conversation. Both managers share the same store.
func TestDockerIMIsolationIntegration(t *testing.T) {
	isolateDockerEnabled(t)
	t.Setenv(DockerBackendEnabledEnv, "true")
	image := integrationEnv(t, IMTrustedImageEnv)
	require.Regexp(t, imImageID, image)
	for _, first := range []string{"web-first", "im-first"} {
		t.Run(first, func(t *testing.T) {
			cfg := dockerIntegrationConfig(t)
			cfg.DockerNetworkMode = "none"
			web := newDockerIntegrationManager(t, cfg)
			ctx, cancel := context.WithTimeout(types.WithSandboxTenantID(t.Context(), dockerIntegrationTenantID), 3*time.Minute)
			defer cancel()
			inspected, err := web.dockerClient.api.ImageInspect(ctx, cfg.DockerImage)
			require.NoError(t, err)
			require.Equal(t, image, inspected.InspectResponse.ID, "the IM image must be the local CI build")
			const filename = SessionOutputRoot + "/report.txt"
			sid := "isolation-" + uuid.NewString()
			otherID := "history-" + uuid.NewString()
			for _, id := range []string{sid, otherID} {
				t.Cleanup(func() {
					cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
					defer done()
					require.NoError(t, web.DestroySession(cleanup, id))
				})
			}
			seed := func(id, value string) string {
				t.Helper()
				out := runDockerScript(t, ctx, web, id, fmt.Sprintf("open(%q, 'w').write(%q)", filename, value))
				require.True(t, out.IsSuccess())
				bound, ok := web.BoundSandboxID(ctx, id)
				require.True(t, ok)
				require.NotEmpty(t, bound)
				return bound
			}
			history := seed(otherID, "other user history")
			checkWeb := func(id, bound, value string) {
				t.Helper()
				current, ok := web.BoundSandboxID(ctx, id)
				require.True(t, ok)
				require.Equal(t, bound, current)
				data, err := web.ReadSessionFileBounded(ctx, id, filename, 1024)
				require.NoError(t, err)
				require.Equal(t, sha256.Sum256([]byte(value)), sha256.Sum256(data))
			}
			checkWeb(otherID, history, "other user history")
			var webID string
			if first == "web-first" {
				webID = seed(sid, "old Web report")
			}
			const configID = "docker-conformance"
			key := SessionSandboxKey{TenantID: dockerIntegrationTenantID, SessionID: sid}
			imCtx := types.WithIMKnowledgeScope(types.WithSessionID(ctx, sid), []string{"test-kb"})
			imCtx = types.WithIMSandboxPolicy(imCtx, strings.Repeat("a", 64))
			imCtx = types.WithIMSandboxGrant(imCtx, types.IMSandboxGrant{
				TenantID: key.TenantID, SessionID: sid, ConfigID: configID, AllowShell: true, AllowSkills: true,
				Revalidate: func(context.Context) error { return nil },
			})
			resolver, err := NewTenantSandboxResolver(TenantSandboxResolverDeps{
				GlobalConfig: cfg, DefaultManager: NewDisabledManager(), Store: web.bindings, Checker: imOriginalSession{key},
				Loader: &stubTenantConfigLoader{result: ResolvedTenantSandboxConfig{Found: true, Config: &types.TenantSandboxConfig{
					SandboxType: "docker", Docker: &types.DockerSandboxConfig{Image: cfg.DockerImage, Host: cfg.DockerHost, CPULimit: 4, MemoryLimitMB: 4096, PidsLimit: 512},
				}}},
			})
			require.NoError(t, err)
			manager, err := resolver.Resolve(imCtx, key.TenantID, configID)
			require.NoError(t, err)
			im, ok := manager.(*SessionBoundManager)
			require.True(t, ok)
			prepared, err := im.PrepareIMBinding(imCtx, sid, webID != "")
			require.NoError(t, err)
			_, err = im.EnsureIMSession(prepared, sid, false)
			require.ErrorIs(t, err, ErrIMSandboxNotFound)
			imID, err := im.EnsureIMSession(prepared, sid, true)
			require.NoError(t, err)
			require.NotEmpty(t, imID)
			t.Cleanup(func() {
				cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
				defer done()
				// Only remove the exact synthetic IM object for this random key.
				obj, err := im.dockerClient.api.ContainerInspect(cleanup, imID, client.ContainerInspectOptions{})
				require.NoError(t, err)
				require.Equal(t, imID, obj.Container.ID)
				require.NotNil(t, obj.Container.Config)
				require.Equal(t, imPhysicalKey(key).SessionID, obj.Container.Config.Labels[remoteMetadataSessionID])
				require.Equal(t, types.IMSandboxPolicyFromContext(imCtx), obj.Container.Config.Labels[remoteMetadataIMPolicy])
				require.NoError(t, im.dockerClient.Delete(cleanup, imID))
			})
			live, err := im.dockerClient.api.ContainerInspect(ctx, imID, client.ContainerInspectOptions{})
			require.NoError(t, err)
			host := live.Container.HostConfig
			require.NotNil(t, host)
			require.Equal(t, "none", string(host.NetworkMode))
			require.True(t, host.ReadonlyRootfs)
			require.Empty(t, host.Binds)
			require.Equal(t, imWorkspaceTmpfs, host.Tmpfs[SessionWorkspaceRoot])
			require.Equal(t, int64(IMMaxCPU*1e9), host.NanoCPUs)
			require.Equal(t, IMMaxMemoryBytes, host.Memory)
			require.NotNil(t, host.PidsLimit)
			require.Equal(t, IMMaxPIDs, *host.PidsLimit)

			safe := WithIMExpectedSandbox(prepared, sid, imID)
			res, err := im.ExecIMShell(safe, sid, imID, "printf 'IM report' > "+filename, SessionWorkspaceRoot, 30*time.Second, nil)
			require.NoError(t, err)
			require.True(t, res.IsSuccess())
			if first == "im-first" {
				t.Run("command-lifecycle", func(t *testing.T) {
					checkIMCommandLifecycle(t, WithIMRequireRunning(safe), im, sid, imID, filename)
				})
				webID = seed(sid, "old Web report")
			}
			require.NotEqual(t, webID, imID)
			require.NotEqual(t, history, imID)
			checkDockerIMSkillReport(t, safe, im, sid, imID)
			wrong := WithIMExpectedSandbox(prepared, sid, webID)
			_, err = im.ReadSessionFileBounded(wrong, sid, filename, 1024)
			require.Error(t, err)
			require.Error(t, im.StopIMSession(wrong, sid, webID))
			_, err = im.EnsureIMSession(types.WithSandboxTenantID(safe, key.TenantID+1), sid, false)
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			checkWeb(sid, webID, "old Web report")
			// Two readers use the same logical ID and file name concurrently.
			type digestResult struct {
				sum [sha256.Size]byte
				err error
			}
			read := func(c context.Context, m *SessionBoundManager) <-chan digestResult {
				ch := make(chan digestResult, 1)
				go func() {
					data, readErr := m.ReadSessionFileBounded(c, sid, filename, 1024)
					ch <- digestResult{sha256.Sum256(data), readErr}
				}()
				return ch
			}
			a, b := read(ctx, web), read(safe, im)
			webData, imData := <-a, <-b
			require.NoError(t, webData.err)
			require.NoError(t, imData.err)
			require.Equal(t, sha256.Sum256([]byte("old Web report")), webData.sum)
			require.Equal(t, sha256.Sum256([]byte("IM report")), imData.sum)
			require.NoError(t, im.StopIMSession(safe, sid, imID))
			_, err = web.dockerClient.Connect(ctx, RemoteConnectRequest{SandboxID: imID})
			require.ErrorIs(t, err, types.ErrIMSandboxDenied)
			stopped, err := im.dockerClient.api.ContainerInspect(ctx, imID, client.ContainerInspectOptions{})
			require.NoError(t, err)
			require.NotNil(t, stopped.Container.State)
			require.False(t, stopped.Container.State.Running)
			checkWeb(sid, webID, "old Web report")
			checkWeb(otherID, history, "other user history")
		})
	}
}

// Three uncompressed palette images exceed the old 32 MiB staging ceiling.
// The synthetic package reads its own assets, computes a report from CSV and
// edits only the saved title. No user package or external service is involved.
func checkDockerIMSkillReport(t *testing.T, ctx context.Context, im *SessionBoundManager, sid, id string) {
	t.Helper()
	const script = `import csv, sys
from pathlib import Path
root = Path(__file__).parent
report = Path("output/sales.html")
if sys.argv[1] == "edit":
    report.with_name("revision.html").write_text(report.read_text().replace("Sales", "Net sales", 1))
else:
    rows = []
    total = 0
    for name, units, price in csv.reader((root / "data.csv").read_text().splitlines()):
        with (root / "assets" / (name + ".ppm")).open("rb") as image:
            for _ in range(3):
                image.readline()
            color = image.read(3).hex()
        amount = int(units) * int(price)
        total += amount
        rows.append(f'<tr><th style="color:#{color}">{name}</th><td>{amount}</td></tr>')
    report.write_text("<table><caption>Sales</caption>" + "".join(rows) +
                      f"<tr><th>Total</th><td>{total}</td></tr></table>")
`
	dir := SessionWorkspaceRoot + "/.skills/sales/" + strings.ReplaceAll(uuid.NewString(), "-", "")
	files := []SessionWorkspaceFile{{Path: dir + "/SKILL.md", Content: []byte("# Sales")}}
	for i, name := range []string{"A", "B", "C"} {
		pixels := bytes.Repeat([]byte{0, 64, byte(128 + i)}, 2048*2048)
		files = append(files, SessionWorkspaceFile{
			Path:    dir + "/assets/" + name + ".ppm",
			Content: append([]byte("P6\n2048 2048\n255\n"), pixels...),
		})
	}
	files = append(files,
		SessionWorkspaceFile{Path: dir + "/data.csv", Content: []byte("A,2,5\nB,3,4\nC,4,7\n")},
		SessionWorkspaceFile{Path: dir + "/report.py", Content: []byte(script)},
	)
	h := sha256.New()
	for _, file := range files {
		rel := strings.TrimPrefix(file.Path, dir+"/")
		_, _ = fmt.Fprintf(h, "%d:%s:%d:", len(rel), rel, len(file.Content))
		h.Write(file.Content)
	}
	staging := WithIMSkillStaging(ctx)
	for i, batch := range [][]SessionWorkspaceFile{files[:2], files[2:3], files[3:]} {
		require.NoError(t, im.StageIMSkillBatch(staging, sid, id, dir, batch, i == 0))
	}
	check := func(expected bool) {
		t.Helper()
		intact, err := im.VerifyIMSkill(staging, sid, id, dir, fmt.Sprintf("%x", h.Sum(nil)))
		require.NoError(t, err)
		require.Equal(t, expected, intact)
	}
	run := func(command string) {
		t.Helper()
		result, err := im.ExecIMShell(ctx, sid, id, command, SessionWorkspaceRoot, time.Minute, map[string]string{SkillDirEnv: dir})
		require.NoError(t, err)
		require.True(t, result.IsSuccess(), result.Stderr)
	}
	read := func(name string) string {
		t.Helper()
		data, err := im.ReadSessionFileBounded(ctx, sid, SessionOutputRoot+"/"+name, 4096)
		require.NoError(t, err)
		return string(data)
	}
	const expected = `<table><caption>Sales</caption><tr><th style="color:#004080">A</th><td>10</td></tr>` +
		`<tr><th style="color:#004081">B</th><td>12</td></tr><tr><th style="color:#004082">C</th><td>28</td></tr>` +
		`<tr><th>Total</th><td>50</td></tr></table>`
	check(true)
	run(`python3 -I -S "$OCTO_SKILL_DIR/report.py" create`)
	require.Equal(t, expected, read("sales.html"))
	check(true)
	run(`python3 -I -S "$OCTO_SKILL_DIR/report.py" edit`)
	require.Equal(t, strings.Replace(expected, "Sales", "Net sales", 1), read("revision.html"))
	require.Equal(t, expected, read("sales.html"))
	check(true)
	run(`printf 'A,2,6\nB,3,4\nC,4,7\n' > "$OCTO_SKILL_DIR/data.csv"`)
	check(false)
}

// This subtest is selected by the isolation job's existing top-level filter.
func checkIMCommandLifecycle(t *testing.T, ctx context.Context, im *SessionBoundManager, sid, id, file string) {
	t.Helper()
	want := sha256.Sum256([]byte("IM report"))
	check := func() {
		t.Helper()
		live, err := im.EnsureIMSession(ctx, sid, false)
		require.NoError(t, err)
		require.Equal(t, id, live)
		data, err := im.ReadSessionFileBounded(ctx, sid, file, 1024)
		require.NoError(t, err)
		require.Equal(t, want, sha256.Sum256(data))
	}
	run := func(cmd string, timeout time.Duration) *ExecuteResult {
		t.Helper()
		out, err := im.ExecIMShell(ctx, sid, id, cmd, SessionWorkspaceRoot, timeout, nil)
		require.NoError(t, err)
		return out
	}
	check()
	// Model a detached browser helper. It must not hold Docker's output
	// pipes open, and must be in a different session before the timeout.
	out := run(`python3 -I -B -c '
import os,subprocess
null=subprocess.DEVNULL
child=subprocess.Popen(["sleep","118"],start_new_session=True,stdin=null,stdout=null,stderr=null)
assert os.getsid(child.pid)==child.pid and os.getsid(0)!=child.pid
print("detached",flush=True)
' || exit 1
printf diagnostic >&2
(trap '' TERM; exec sleep 119) & wait`, 2*time.Second)
	require.True(t, out.Killed)
	require.Equal(t, "detached\n", out.Stdout)
	require.Equal(t, "diagnostic", out.Stderr)
	check()
	probe := run(`n=0; for p in /proc/[0-9]*; do
		cmd=$(tr '\0' ' ' < "$p/cmdline" 2>/dev/null)
		case "$cmd" in "sleep 119 "|"sleep 118 ") n=$((n+1));; esac
	done; echo "$n"`, 15*time.Second)
	require.True(t, probe.IsSuccess())
	require.Equal(t, "0", strings.TrimSpace(probe.Stdout))
	ctx, status := WithIMCommandStatus(ctx)
	logs := run("python3 -c 'print(\"x\" * 220000); print(42)'", 15*time.Second)
	require.True(t, logs.IsSuccess())
	require.True(t, status.Truncated)
	require.Contains(t, logs.Stdout, imTruncationMarker)
	require.LessOrEqual(t, len(logs.Stdout), IMMaxOutputBytes/2)
	require.True(t, strings.HasSuffix(logs.Stdout, "42\n"))
	check()
	read := run("cat "+ShellQuote(file), 15*time.Second)
	require.True(t, read.IsSuccess())
	require.Equal(t, want, sha256.Sum256([]byte(read.Stdout)))
}
