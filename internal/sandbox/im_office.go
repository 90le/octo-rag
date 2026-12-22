package sandbox

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/moby/moby/client"
	"golang.org/x/mod/semver"

	"github.com/Tencent/WeKnora/internal/types"
)

//go:embed office_runtime.py
var officeProbeScript string

// OfficeProbeResult contains only synthetic checks, never the container's
// environment, standard error, user data or command line.
type OfficeProbeResult struct {
	Platform     string            `json:"platform"`
	Capabilities map[string]string `json:"capabilities"`
	Checks       map[string]bool   `json:"checks"`
	Failure      string            `json:"failure"`
	Image        string            `json:"-"`
}

var errOfficeProbe = errors.New("office image verification failed")

func parseOfficeReport(raw string) (OfficeProbeResult, error) {
	var report OfficeProbeResult
	if len(raw) > 16<<10 || json.Unmarshal([]byte(raw), &report) != nil || len(report.Checks) != 3 {
		return OfficeProbeResult{}, errOfficeProbe
	}
	switch report.Platform {
	case "linux-amd64", "linux-arm64":
	default:
		return OfficeProbeResult{}, errOfficeProbe
	}
	switch report.Failure {
	case "", "workspace_unavailable", "missing_node", "missing_module", "spreadsheet_failed", "office_failed", "missing_font", "render_failed", "cleanup_failed",
		"page_count", "font_check", "chart_check":
	default:
		return OfficeProbeResult{}, errOfficeProbe
	}
	for _, key := range []string{"spreadsheet-v1", "office-v1", "render-v1"} {
		if ok, exists := report.Checks[key]; !exists || (!ok && report.Failure == "") {
			return OfficeProbeResult{}, errOfficeProbe
		}
	}
	for key, version := range report.Capabilities {
		switch key {
		case "font/noto-cjk":
			if version != "" {
				return OfficeProbeResult{}, errOfficeProbe
			}
		case "command/python3", "command/node", "library/python-pptx", "library/openpyxl", "library/python-docx", "library/pillow", "library/pymupdf", "renderer/weasyprint":
			if !semver.IsValid(version) || semver.Canonical(version) != version || semver.Prerelease(version) != "" {
				return OfficeProbeResult{}, errOfficeProbe
			}
		default:
			return OfficeProbeResult{}, errOfficeProbe
		}
	}
	if report.Failure == "" && len(report.Capabilities) != 9 {
		return OfficeProbeResult{}, errOfficeProbe
	}
	return report, nil
}

// officeProbeSession is a private one-operation binding, with no possibility of
// adopting an ordinary tenant session or running a user-provided script.
type officeProbeSession struct{ key SessionSandboxKey }

func (p officeProbeSession) SessionExists(_ context.Context, key SessionSandboxKey) (bool, error) {
	return p.key == key, nil
}

// ProbeIMOffice always uses the audited IM base, never the Web skill snapshot.
// Only the administrative service admits this diagnostic. No interface for
// dispatching tools or supplying a user-selected session is exposed.
func (r *tenantSandboxResolver) ProbeIMOffice(ctx context.Context, tenant uint64, configID string, revalidate func(context.Context) error) (report OfficeProbeResult, err error) {
	if types.IsIMSandboxTurn(ctx) {
		return report, types.ErrIMSandboxDenied
	}
	return r.runOffice(ctx, tenant, configID, revalidate, nil)
}

// runOffice always allocates a private short-lived binding. Neither the
// command nor the ephemeral sandbox grant escapes into the agent's context.
func (r *tenantSandboxResolver) runOffice(ctx context.Context, tenant uint64, configID string, revalidate func(context.Context) error, pdf *officePDFJob) (report OfficeProbeResult, err error) {
	imageID := getIMTrustedImage()
	if tenant == 0 || configID == "" || !imImageID.MatchString(imageID) || revalidate == nil || revalidate(ctx) != nil {
		return report, types.ErrIMSandboxDenied
	}
	sid := "office-check-" + uuid.NewString()
	key := SessionSandboxKey{TenantID: tenant, SessionID: sid}
	deps := r.deps
	deps.Store = NewMemorySessionSandboxBindingStore()
	deps.Checker = officeProbeSession{key}
	deps.Allocations = nil
	deps.Bootstrapper = nil
	isolated, err := NewTenantSandboxResolver(deps)
	if err != nil {
		return report, err
	}
	ctx = types.WithIMKnowledgeScope(types.WithSessionID(types.WithSandboxTenantID(ctx, tenant), sid), nil)
	ctx = types.WithIMSandboxPolicy(ctx, fmt.Sprintf("%x", sha256.Sum256([]byte(sid))))
	grant := types.IMSandboxGrant{SessionID: sid, TenantID: tenant, ConfigID: configID, AllowSkills: true, Revalidate: revalidate, TurnBarrier: types.NewIMSandboxTurnBarrier()}
	ctx = types.WithIMSandboxGrant(ctx, grant)
	backend, err := isolated.Resolve(ctx, tenant, configID)
	if err != nil {
		return report, err
	}
	m, ok := backend.(*SessionBoundManager)
	if !ok || m.GetType() != SandboxTypeDocker || m.dockerClient == nil || m.config.DockerImage != imageID {
		return report, types.ErrIMSandboxDenied
	}
	// A diagnostic must never sweep another sandbox, or pull an unverified image.
	m.dockerClient.sweeper = nil
	inspected, err := m.dockerClient.api.ImageInspect(ctx, imageID)
	if err != nil || inspected.ID != imageID {
		return report, errOfficeProbe
	}
	prepared, err := m.PrepareIMBinding(ctx, sid, false)
	if err != nil {
		return report, err
	}
	track, done, err := grant.TurnBarrier.Begin()
	if err != nil {
		return report, err
	}
	// Register the owner before create. Provider creation can succeed while
	// the subsequent inspection, binding or cancellation returns an empty ID.
	labels := m.lifecycle.metadata(imPhysicalKey(key))
	labels[remoteMetadataIMPolicy] = types.IMSandboxPolicyFromContext(prepared)
	labels[dockerManagedLabel] = "true"
	safe := prepared
	defer func() {
		done()
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(safe), 30*time.Second)
		defer cancel()
		stopErr := types.SealIMSandboxTurn(cleanup)
		err = errors.Join(err, stopErr, m.dockerClient.removeOfficeProbe(cleanup, labels, imageID))
	}()
	id, err := m.EnsureIMSession(prepared, sid, true)
	if err != nil {
		return report, err
	}
	safe = WithIMExpectedSandbox(prepared, sid, id)
	track(id, func(stop context.Context) error { return m.StopIMSession(stop, sid, id) })
	if pdf != nil {
		return report, pdf.run(safe, m, sid, id, imageID)
	}
	out, err := m.execIMRequest(safe, sid, id, RemoteExecRequest{Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-c", officeProbeScript}, WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime})
	if err != nil {
		return report, err
	}
	if out == nil || !out.IsSuccess() || revalidate(safe) != nil || getIMTrustedImage() != imageID {
		return report, errOfficeProbe
	}
	clean, err := m.execIMRequest(safe, sid, id, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-c", `import os; assert not (set(os.listdir('/workspace')) - {'input', 'output'}); assert all(not os.listdir('/workspace/'+d) for d in ('input','output') if os.path.exists('/workspace/'+d))`}, WorkDir: SessionWorkspaceRoot, Timeout: IMMaxListingTime,
	})
	if err != nil || clean == nil || !clean.IsSuccess() {
		return report, errOfficeProbe
	}
	report, err = parseOfficeReport(out.Stdout)
	report.Image = imageID
	return report, err
}

// removeOfficeProbe is confined to one random physical address and policy.
// Docker filtering is only a lookup aid. Inspect the owner and exact image
// independently before deleting, including after an unconfirmed stop.
func (c *DockerRemoteClient) removeOfficeProbe(ctx context.Context, labels map[string]string, image string) error {
	if labels[dockerManagedLabel] != "true" || labels[remoteMetadataTenantID] == "" ||
		labels[remoteMetadataConfigID] == "" || labels[remoteMetadataSessionID] == "" ||
		!imPolicyID.MatchString(labels[remoteMetadataIMPolicy]) ||
		labels[remoteMetadataProvider] != string(SandboxTypeDocker) ||
		labels[remoteMetadataBindingVersion] == "" || !imImageID.MatchString(image) {
		return ErrIMStopUnconfirmed
	}
	filters := client.Filters{}
	for k, v := range labels {
		filters = filters.Add("label", k+"="+v)
	}
	opts := client.ContainerListOptions{All: true, Filters: filters}
	matches, err := c.api.ContainerList(ctx, opts)
	if err != nil || len(matches.Items) > 1 {
		return ErrIMStopUnconfirmed
	}
	for _, item := range matches.Items {
		inspected, err := c.api.ContainerInspect(ctx, item.ID, client.ContainerInspectOptions{})
		if err != nil || inspected.Container.ID != item.ID || inspected.Container.Image != image || inspected.Container.Config == nil {
			return ErrIMStopUnconfirmed
		}
		actual := inspected.Container.Config.Labels
		for k, v := range labels {
			if actual[k] != v {
				return ErrIMStopUnconfirmed
			}
		}
		if err := c.Delete(ctx, item.ID); err != nil {
			return errors.Join(ErrIMStopUnconfirmed, err)
		}
		remaining, err := c.api.ContainerList(ctx, opts)
		if err != nil || len(remaining.Items) != 0 {
			return ErrIMStopUnconfirmed
		}
	}
	return nil
}

// OfficeCandidateProbeCommand uses only server-owned code and an empty
// process environment. Never reuse its result as an IM image receipt.
func OfficeCandidateProbeCommand() string {
	return "/usr/bin/env -i PATH=/usr/local/bin:/usr/bin:/bin /usr/local/bin/python3 -I -B -c " + ShellQuote(officeProbeScript)
}

// ProbeOfficeCandidate tests the install workspace before snapshotting. The
// result is used once for this candidate, never for another channel or user.
func ProbeOfficeCandidate(ctx context.Context, executor SessionInstallShellExecutor, session string) (OfficeProbeResult, error) {
	out, err := executor.ExecShellCommandWithOptions(ctx, session, OfficeCandidateProbeCommand(), ShellExecOptions{
		WorkDir: SessionWorkspaceRoot, Timeout: IMMaxCommandTime,
	})
	if err != nil || out == nil || !out.IsSuccess() {
		return OfficeProbeResult{}, errOfficeProbe
	}
	return parseOfficeReport(out.Stdout)
}
