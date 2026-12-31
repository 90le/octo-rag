package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/logger"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/google/uuid"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/image"
	"github.com/moby/moby/client"
)

const remoteMetadataIMPolicy = "weknora_im_policy"

// ErrIMSandboxNotFound means the binding was read successfully and is absent.
// No transport or database error is ever converted into this sentinel.
var ErrIMSandboxNotFound = errors.New("octo sandbox: no live session sandbox")

// ErrIMStopUnconfirmed is never evidence of process termination.
var ErrIMStopUnconfirmed = errors.New("octo sandbox: container stop could not be confirmed")

// ErrIMOutputLimitUnavailable means the backend cannot bound Docker output.
var ErrIMOutputLimitUnavailable = errors.New("octo sandbox: bounded Docker output is unavailable")

type (
	imExpectedBinding    struct{ session, sandbox string }
	imExpectedBindingKey struct{}
	imRequireRunningKey  struct{}
)

// WithIMExpectedSandbox binds a guarded operation to the inspected container.
func WithIMExpectedSandbox(ctx context.Context, sessionID, sandboxID string) context.Context {
	return context.WithValue(ctx, imExpectedBindingKey{}, imExpectedBinding{sessionID, sandboxID})
}

// WithIMRequireRunning forbids create, start and resume for the operation.
// Final project reads use it to connect only the already-frozen running
// container captured before quiescence.
func WithIMRequireRunning(ctx context.Context) context.Context {
	return context.WithValue(ctx, imRequireRunningKey{}, true)
}

func requiresIMRunning(ctx context.Context) bool {
	required, _ := ctx.Value(imRequireRunningKey{}).(bool)
	return required
}

// IMRequireRunning reports whether this operation forbids creating, starting
// or resuming a sandbox container. Final reads and bound project operations
// must pass the check to the provider.
func IMRequireRunning(ctx context.Context) bool { return requiresIMRunning(ctx) }

func imContainerRunning(state *container.State) bool {
	return state != nil && state.Running && !state.Paused && !state.Restarting &&
		strings.EqualFold(string(state.Status), "running")
}

func expectedIMSandbox(ctx context.Context, sessionID string) (string, error) {
	value, ok := ctx.Value(imExpectedBindingKey{}).(imExpectedBinding)
	if !ok || value.session != sessionID || value.sandbox == "" {
		return "", errors.New("octo sandbox: inspected session binding required")
	}
	return value.sandbox, nil
}

// setIMOutputLimit bridges the bounded remote-exec capability supplied by the
// artifact integration branch. A build without that capability fails closed.
// Reflection avoids changing the shared provider transport in this branch.
func setIMOutputLimit(request any, limit int64) error {
	value := reflect.ValueOf(request)
	if value.Kind() != reflect.Pointer || value.IsNil() || value.Elem().Kind() != reflect.Struct {
		return ErrIMOutputLimitUnavailable
	}
	field := value.Elem().FieldByName("MaxOutputBytes")
	if !field.IsValid() || !field.CanSet() || field.Kind() != reflect.Int64 || limit <= 0 {
		return ErrIMOutputLimitUnavailable
	}
	field.SetInt(limit)
	return nil
}

// RequireIMBoundedOutput makes missing transport support a visible error.
func RequireIMBoundedOutput() error {
	return setIMOutputLimit(&RemoteExecRequest{}, IMMaxOutputBytes/2)
}

// RequireIMDiskIsolation is checked before pinning or provisioning.
func (m *SessionBoundManager) RequireIMDiskIsolation() error {
	if m == nil || m.dockerClient == nil {
		return ErrIMDiskLimitUnavailable
	}
	if _, ok := m.dockerClient.api.(*imLimitedDockerEngine); !ok {
		return ErrIMDiskLimitUnavailable
	}
	return nil
}

// EnsureIMSession creates only an absent binding, or validates an existing
// one without replacing/recovering it. It inspects the actual Docker object
// before returning the exact sandbox ID to be used for this operation.
func (m *SessionBoundManager) EnsureIMSession(ctx context.Context, sessionID string, create bool) (string, error) {
	id, _, err := m.checkedIMSession(ctx, sessionID, create, "")
	return id, err
}

// StartIMSession starts or resumes the exact inspected container for the
// unique first project operation of a prepared turn, then verifies it is
// running. It never creates or replaces a binding.
func (m *SessionBoundManager) StartIMSession(ctx context.Context, sessionID, sandboxID string) error {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	expected, err := expectedIMSandbox(ctx, sessionID)
	if !ok || !grant.AllowProject || err != nil || expected != sandboxID || m == nil {
		return types.ErrIMSandboxDenied
	}
	if _, _, err = m.checkedIMSession(ctx, sessionID, false, sandboxID); err != nil {
		return err
	}
	strict := WithIMRequireRunning(WithIMExpectedSandbox(ctx, sessionID, sandboxID))
	id, err := m.EnsureIMSession(strict, sessionID, false)
	if err != nil {
		return err
	}
	if id != sandboxID {
		return ErrBoundSandboxChanged
	}
	m.dockerClient.recordActivity(sandboxID, time.Now().UTC())
	return nil
}

// checkedIMSession connects only an already inspected and still expected
// container. IM never enters ordinary metadata adoption, replacement or resume.
func (m *SessionBoundManager) checkedIMSession(
	ctx context.Context, sessionID string, create bool, expectedID string,
) (string, RemoteSandboxHandle, error) {
	session, err := m.imSessionKey(ctx, sessionID)
	if err != nil {
		return "", nil, err
	}
	if err = RequireIMBoundedOutput(); err != nil {
		return "", nil, err
	}
	connect := expectedID != ""
	if _, hasExpected := ctx.Value(imExpectedBindingKey{}).(imExpectedBinding); hasExpected {
		inspected, err := expectedIMSandbox(ctx, sessionID)
		if err != nil || (connect && inspected != expectedID) {
			return "", nil, types.ErrIMSandboxDenied
		}
		expectedID = inspected
	}
	if address, ok := ctx.Value(imAddressKey{}).(*imAddress); ok && address.orphan && (create || expectedID != "") {
		return "", nil, types.ErrIMSandboxDenied
	}
	strictRunning := requiresIMRunning(ctx)
	policy := types.IMSandboxPolicyFromContext(ctx)
	var sandboxID string
	var handle RemoteSandboxHandle
	err = m.bindings.WithLifecycleLock(ctx, session, func(locked context.Context) error {
		exists, err := m.checker.SessionExists(locked, session)
		if err != nil {
			return err
		}
		if !exists {
			return ErrSandboxSessionDeleted
		}
		key, current, err := m.imBindingLocked(locked, session)
		if err != nil {
			return err
		}
		if current == nil {
			if !create || expectedID != "" {
				return ErrIMSandboxNotFound
			}
			// Keep the shared admission queue and create-if-absent semantics.
			// Prove the new object's identity before any cleanup decision.
			_, err = m.lifecycle.createAt(locked, key, session, func(ctx context.Context, binding SessionSandboxBinding) error {
				item, err := m.inspectIMContainer(ctx, key, binding)
				if err != nil {
					return err
				}
				return m.verifyIMContainer(ctx, session, key, item, policy)
			})
			if err != nil && !errors.Is(err, errInspectBindingWinner) {
				return err
			}
			current, err = m.readIMContainer(locked, key)
			if err != nil {
				return err
			}
			if current == nil {
				return errors.New("octo sandbox: created binding not found")
			}
			if address, ok := locked.Value(imAddressKey{}).(*imAddress); ok {
				if err := address.observe(current); err != nil {
					return err
				}
			}
		}
		if expectedID != "" && current.binding.SandboxID != expectedID {
			return ErrBoundSandboxChanged
		}
		if err := m.verifyIMContainer(locked, session, key, current, policy); err != nil {
			return err
		}
		if strictRunning && !imContainerRunning(current.actual.State) {
			return ErrBoundSandboxChanged
		}
		sandboxID = current.binding.SandboxID
		if !connect {
			return nil
		}
		connectBase := locked
		if strictRunning {
			connectBase = WithIMRequireRunning(locked)
		}
		connectCtx := context.WithValue(connectBase, imConnectLabelsKey{}, cloneMetadata(current.actual.Config.Labels))
		handle, err = m.client.Connect(connectCtx, RemoteConnectRequest{SandboxID: sandboxID})
		if err != nil {
			return err
		}
		return m.lifecycle.validateHandle(handle, sandboxID)
	})
	if err != nil {
		return "", nil, err
	}
	if connect {
		m.dockerClient.recordActivity(sandboxID, time.Now().UTC())
	}
	return sandboxID, handle, nil
}

func getIMTrustedImage() string { return strings.TrimSpace(getenvIMImage()) }

// getenvIMImage is a function so image-policy tests do not touch Docker.
func getenvIMImage() string { return strings.TrimSpace(os.Getenv(IMTrustedImageEnv)) }

func verifyIMDockerContainer(
	c container.InspectResponse,
	img image.InspectResponse,
	binding SessionSandboxBinding,
	key SessionSandboxKey,
	imageID, policy string,
) error {
	return verifyIMDockerContainerWithLegacyTmpfs(c, img, binding, key, imageID, policy, false)
}

func verifyIMDockerContainerWithLegacyTmpfs(
	c container.InspectResponse,
	img image.InspectResponse,
	binding SessionSandboxBinding,
	key SessionSandboxKey,
	imageID, policy string,
	allowLegacyTmpfs bool,
) error {
	return verifyIMDockerContainerForTmpfs(c, img, binding, key, imageID, policy, DefaultIMWorkspaceTmpfsBytes, allowLegacyTmpfs)
}

func verifyIMDockerContainerForTmpfs(
	c container.InspectResponse,
	img image.InspectResponse,
	binding SessionSandboxBinding,
	key SessionSandboxKey,
	imageID, policy string,
	expectedTmpfsBytes int64,
	allowLegacyTmpfs bool,
) error {
	deny := func(reason string) error { return fmt.Errorf("octo sandbox: unsafe container: %s", reason) }
	if !imImageID.MatchString(imageID) || img.ID != imageID || img.Config == nil || len(img.Config.Volumes) != 0 ||
		c.ID != binding.SandboxID || c.Image != imageID || c.Config == nil || c.HostConfig == nil {
		return deny("image or identity mismatch")
	}
	labels := c.Config.Labels
	if labels[dockerManagedLabel] != "true" || labels[remoteMetadataTenantID] != strconv.FormatUint(key.TenantID, 10) ||
		labels[remoteMetadataSessionID] != key.SessionID || labels[remoteMetadataConfigID] != binding.ConfigID ||
		labels[remoteMetadataProvider] != string(
			SandboxTypeDocker,
		) || labels[remoteMetadataBindingVersion] != strconv.Itoa(SessionSandboxBindingVersion) ||
		labels[remoteMetadataIMPolicy] != policy {
		return deny("ownership labels")
	}
	h := c.HostConfig
	if string(h.NetworkMode) != "none" || h.Privileged || string(h.PidMode) == "host" ||
		string(h.IpcMode) == "host" || string(h.UTSMode) == "host" ||
		len(h.Binds) != 0 ||
		len(h.Mounts) != 0 ||
		len(h.VolumesFrom) != 0 ||
		len(h.Devices) != 0 ||
		len(h.DeviceRequests) != 0 ||
		h.PublishAllPorts ||
		len(h.PortBindings) != 0 {
		return deny("network, host namespace, devices or mounts")
	}
	expectedTmpfs := formatIMWorkspaceTmpfs(expectedTmpfsBytes)
	workspaceTmpfs := h.Tmpfs[SessionWorkspaceRoot]
	tmpfsAllowed := workspaceTmpfs == expectedTmpfs
	if !tmpfsAllowed && allowLegacyTmpfs {
		if workspaceTmpfs == imLegacyWorkspaceTmpfs {
			tmpfsAllowed = true
		} else if size, ok := parseIMWorkspaceTmpfsSize(workspaceTmpfs); ok {
			maxAllowed := min(MaxIMWorkspaceTmpfsBytes, h.Memory/2)
			tmpfsAllowed = size >= MinIMWorkspaceTmpfsBytes && size <= maxAllowed
		}
	}
	if !h.ReadonlyRootfs || len(h.Tmpfs) != 2 || !tmpfsAllowed ||
		h.Tmpfs["/tmp"] != imTmpTmpfs ||
		h.ShmSize != 64<<20 {
		return deny("read-only root or bounded temporary filesystems")
	}
	for _, m := range c.Mounts {
		if string(m.Type) != "tmpfs" || m.Source != "" ||
			(m.Destination != SessionWorkspaceRoot && m.Destination != "/tmp") {
			return deny("unexpected actual mount")
		}
	}
	if c.NetworkSettings != nil {
		for name := range c.NetworkSettings.Networks {
			if name != "none" {
				return deny("additional network")
			}
		}
	}
	if h.Memory <= 0 || h.Memory > IMMaxMemoryBytes || h.MemorySwap != h.Memory || h.NanoCPUs <= 0 ||
		h.NanoCPUs > int64(IMMaxCPU*1e9) ||
		h.PidsLimit == nil ||
		*h.PidsLimit <= 0 ||
		*h.PidsLimit > IMMaxPIDs {
		return deny("resource limits")
	}
	contains := func(items []string, value string) bool {
		for _, item := range items {
			if strings.EqualFold(item, value) {
				return true
			}
		}
		return false
	}
	if !contains(h.CapDrop, "ALL") || !contains(h.SecurityOpt, "no-new-privileges") {
		return deny("capabilities or security options")
	}
	if len(h.CapAdd) != 0 {
		return deny("added capabilities")
	}
	// Only the audited image environment and the two non-secret workspace
	// defaults may be present. Tenant or system-user env must not enter here.
	expected := map[string]string{}
	for _, entry := range img.Config.Env {
		k, v, found := strings.Cut(entry, "=")
		if !found || k == "" {
			return deny("invalid image environment")
		}
		expected[k] = v
	}
	expected[skillOutputEnvVar] = SessionOutputRoot
	expected[sessionInputEnvVar] = SessionInputRoot
	seen := map[string]bool{}
	for _, entry := range c.Config.Env {
		k, v, found := strings.Cut(entry, "=")
		if !found || seen[k] || expected[k] != v {
			return deny("unexpected environment")
		}
		if _, ok := expected[k]; !ok {
			return deny("unexpected environment")
		}
		seen[k] = true
	}
	for k := range expected {
		if !seen[k] {
			return deny("missing image environment")
		}
	}
	return nil
}

const imExecClientGrace = dockerExecGrace + 10*time.Second

// IMCommandStatus carries IM-only execution metadata alongside ExecuteResult.
// Use a fresh status for each synchronous call and discard it on any error.
type IMCommandStatus struct {
	EffectiveTimeout time.Duration
	Truncated        bool
	WorkspaceIntact  bool
}

type imCommandStatusKey struct{}

// WithIMCommandStatus attaches a per-call IMCommandStatus carrier to ctx for
// synchronous IM shell or approved-skill executions.
func WithIMCommandStatus(ctx context.Context) (context.Context, *IMCommandStatus) {
	status := &IMCommandStatus{}
	return context.WithValue(ctx, imCommandStatusKey{}, status), status
}

type imSnapshotParentKey struct{}

var errIMSnapshotDeadline = errors.New("optional output snapshot expired")

// WithIMOutputSnapshotTimeout identifies only the tool's optional output probe.
// Parent cancellation and ordinary listing deadlines retain strict semantics.
func WithIMOutputSnapshotTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(context.WithValue(parent, imSnapshotParentKey{}, parent), timeout, errIMSnapshotDeadline)
}

// IsIMOutputSnapshot reports whether ctx was created for an optional IM output
// directory snapshot probe.
func IsIMOutputSnapshot(ctx context.Context) bool {
	return ctx.Value(imSnapshotParentKey{}) != nil
}

// IMOutputSnapshotExpired reports whether an optional IM output snapshot probe
// hit its own deadline while its parent context is still active.
func IMOutputSnapshotExpired(ctx context.Context) bool {
	parent, ok := ctx.Value(imSnapshotParentKey{}).(context.Context)
	return ok && parent.Err() == nil && context.Cause(ctx) == errIMSnapshotDeadline
}

// A detached helper can outlive timeout's process group. Kill only processes
// carrying this job's exact marker, then require a clean scan. The marker is
// passed as argv and is never an authorization token.
const imCheckJob = `import os,signal,sys,time
marker=os.fsencode(sys.argv[1])
protected={1,os.getpid()}
try:
 for attempt in range(21):
  found=False
  for name in os.listdir('/proc'):
   if not name.isdecimal(): continue
   pid=int(name)
   if pid in protected: continue
   try:
    with open('/proc/'+name+'/environ','rb') as f:
     if marker not in f.read().split(b'\0'): continue
    found=True
    if attempt<20: os.kill(pid,signal.SIGKILL)
   except (FileNotFoundError,ProcessLookupError):
    continue
  if not found: sys.exit(0)
  if attempt<20: time.sleep(0.05)
except Exception:
 sys.exit(1)
sys.exit(1)`

// ExecIMShell runs only on the already-inspected container.
func (m *SessionBoundManager) ExecIMShell(
	ctx context.Context,
	sessionID, sandboxID, command, workDir string,
	timeout time.Duration,
	env map[string]string,
) (*ExecuteResult, error) {
	return m.execIMRequest(ctx, sessionID, sandboxID, RemoteExecRequest{
		Command: command, Shell: true, WorkDir: workDir, Timeout: timeout, Env: env,
		SoftTimeout: true, TruncateOutput: true,
	})
}

// Shell commands and fixed Skill/project file helpers require the same
// inspected binding, bounded output, timeout and exact-container stop.
func (m *SessionBoundManager) execIMRequest(
	ctx context.Context, sessionID, sandboxID string, request RemoteExecRequest,
) (*ExecuteResult, error) {
	expected, err := expectedIMSandbox(ctx, sessionID)
	if err != nil || expected != sandboxID {
		return nil, errors.New("octo sandbox: binding changed")
	}
	_, handle, err := m.checkedIMSession(ctx, sessionID, false, expected)
	if err != nil {
		// Preserve definitive binding loss between admission and dispatch
		// without exposing transport or inspection details.
		if errors.Is(err, ErrIMSandboxNotFound) {
			return nil, ErrIMSandboxNotFound
		}
		if errors.Is(err, ErrBoundSandboxChanged) {
			return nil, ErrBoundSandboxChanged
		}
		return nil, errors.New("octo sandbox: inspected binding unavailable")
	}
	request.WorkDir, err = cleanSessionWorkDir(request.WorkDir, false)
	if err != nil {
		return nil, err
	}
	requested := request.Timeout
	if request.Timeout <= 0 {
		request.Timeout = m.config.DefaultTimeout
		if request.Timeout <= 0 {
			request.Timeout = IMDefaultCommandTime
		}
	}
	if request.Timeout > IMMaxCommandTime {
		logger.Infof(ctx, "[IMSandbox] requested timeout=%s effective timeout=%s", request.Timeout, IMMaxCommandTime)
		request.Timeout = IMMaxCommandTime
	}
	request.User = DefaultSandboxExecUser
	outputLimit := int64(IMMaxOutputBytes / 2)
	if request.MaxOutputBytes > 0 {
		if request.MaxOutputBytes > imDockerOutputMaxBytes(ctx) {
			return nil, errors.New("octo sandbox: requested output limit is too large")
		}
		outputLimit = request.MaxOutputBytes
	}
	if err = setIMOutputLimit(&request, outputLimit); err != nil {
		return nil, err
	}
	// Docker exec cannot be killed via its API. Bound the complete operation
	// from outside the container and stop this exact container on abnormal
	// completion, including a modified in-container timeout binary or stream
	// overflow. Retain the pin and report any failed stop explicitly.
	runCtx, cancel := context.WithTimeout(ctx, request.Timeout+imExecClientGrace)
	defer cancel()
	fail := func(cause error) (*ExecuteResult, error) {
		// Only this fixed, read-only listing can outlive the optional
		// probe. Its own in-container timeout still bounds the process.
		if request.outputSnapshot && IMOutputSnapshotExpired(ctx) {
			return nil, cause
		}
		if stopErr := m.StopIMSession(ctx, sessionID, sandboxID); stopErr != nil {
			cause = errors.Join(cause, fmt.Errorf("%w: %v", ErrIMStopUnconfirmed, stopErr))
		}
		if ctx.Err() == nil {
			cause = errors.Join(cause, types.ErrIMWorkspaceContainerLost)
		}
		return nil, cause
	}
	// No live output may escape while a grant can be revoked mid-command.
	// The guarded caller revalidates again before returning captured output.
	request.OnOutput = nil
	// The fixed file helper operates directly on the inspected tmpfs root
	// and opens every directory itself. Only shell commands need bootstrap.
	if request.Shell {
		if err = m.prepareSessionDirs(
			runCtx, handle, request.User, SessionInputRoot, SessionOutputRoot, request.WorkDir,
		); err != nil {
			return fail(err)
		}
	}
	// Inspection may block. A cancelled member must not start another
	// helper, and must not run the teardown path for an unstarted operation.
	if err := types.CheckSharedSandboxCaller(runCtx); err != nil {
		return nil, err
	}
	var job string
	if request.SoftTimeout {
		job = uuid.NewString()
		env := map[string]string{}
		maps.Copy(env, request.Env)
		env["OCTO_EXEC_JOB_ID"] = job
		request.Env = env
	}
	started := time.Now()
	result, err := m.client.Exec(runCtx, handle, request)
	if err != nil {
		return fail(err)
	}
	if err := runCtx.Err(); err != nil {
		return fail(err)
	}
	if result != nil && result.Killed && !request.SoftTimeout {
		return fail(errors.New("octo sandbox: command timed out or was killed"))
	}
	maxTotal := int64(IMMaxOutputBytes)
	if outputLimit > maxTotal {
		maxTotal = outputLimit
	}
	if result == nil || (result.Truncated && !request.TruncateOutput) || int64(len(result.Stdout))+int64(len(result.Stderr)) > maxTotal {
		return fail(errors.New("octo sandbox: output exceeded limit or missing result"))
	}
	// Keep the container alive for later commands and artifact collection.
	// The turn barrier stops it before the session lock is released.
	out := remoteExecuteResult(result, nil, time.Since(started))
	if !request.SoftTimeout {
		return out, nil
	}
	if result.Killed || result.Truncated {
		strict := WithIMRequireRunning(runCtx)
		if result.Killed {
			check, checkErr := m.client.Exec(strict, handle, RemoteExecRequest{
				Command: "/usr/local/bin/python3", Args: []string{"-I", "-B", "-c", imCheckJob, "OCTO_EXEC_JOB_ID=" + job},
				User: request.User, WorkDir: SessionWorkspaceRoot, Timeout: 3 * time.Second, MaxOutputBytes: 1024,
			})
			if checkErr != nil || check == nil || check.ExitCode != 0 || check.Killed || check.Truncated {
				return fail(errors.Join(errors.New("octo sandbox: command termination unconfirmed"), checkErr))
			}
			out.ExitCode = result.ExitCode
			logger.Infof(ctx, "[IMSandbox] command terminated requested=%s effective=%s exit=%d", requested, request.Timeout, result.ExitCode)
			out.Error = fmt.Sprintf("Command timed out or was terminated (limit %s). "+
				"Container and /workspace remain intact. Check existing outputs before retrying.", request.Timeout)
		}
		if _, err := m.EnsureIMSession(strict, sessionID, false); err != nil {
			return fail(err)
		}
	}
	if err := runCtx.Err(); err != nil {
		return fail(err)
	}
	if status, ok := ctx.Value(imCommandStatusKey{}).(*IMCommandStatus); ok {
		*status = IMCommandStatus{EffectiveTimeout: request.Timeout, Truncated: result.Truncated, WorkspaceIntact: true}
	}
	return out, nil
}

// QuiesceIMSession stops a previously bound Octo container before a new turn.
// A non-nil checkReplacement allows removal of a verified, stopped sandbox
// whose old policy differs. Caller must hold the fenced session turn lock.
func (m *SessionBoundManager) QuiesceIMSession(
	ctx context.Context, sessionID string, checkReplacement func(context.Context) error,
) (string, error) {
	session, err := m.imSessionKey(ctx, sessionID)
	if err != nil {
		return "", err
	}
	var id string
	err = m.bindings.WithLifecycleLock(ctx, session, func(locked context.Context) error {
		key, current, err := m.imBindingLocked(locked, session)
		if err != nil {
			return err
		}
		if current == nil {
			return ErrIMSandboxNotFound
		}
		// Prove ownership and the complete IM envelope BEFORE stopping. A
		// matching ordinary Docker session is not authority to touch it.
		// Allow stopping and rotating a pre-upgrade 256 MiB workspace tmpfs
		// container only when its policy differs from the active turn policy.
		allowLegacyTmpfs := current.policy != types.IMSandboxPolicyFromContext(locked)
		if err = m.verifyIMContainerWithLegacyTmpfs(locked, session, key, current, current.policy, allowLegacyTmpfs); err != nil {
			return err
		}
		if err = m.stopIMContainer(locked, current.actual); err != nil {
			return fmt.Errorf("%w: %v", ErrIMStopUnconfirmed, err)
		}
		if checkReplacement != nil && current.policy != types.IMSandboxPolicyFromContext(locked) {
			address, _ := locked.Value(imAddressKey{}).(*imAddress)
			if address != nil && address.orphan {
				return types.ErrIMSandboxDenied
			}
			if err = checkReplacement(locked); err != nil {
				return err
			}
			if err = locked.Err(); err != nil {
				return err
			}
			// Only a verified old IM workspace with a rechecked pin may
			// rotate. New work remains lazy and uses the same chosen address.
			if err := m.lifecycle.destroyVerifiedBindingLocked(locked, key, current.binding); err != nil {
				return err
			}
			if address != nil {
				address.id.Store(nil)
			}
			return nil
		}
		id = current.binding.SandboxID
		return nil
	})
	return id, err
}

// StopIMSession stops only the already-inspected, still-matching binding.
// This cleanup is permitted after authorization has been revoked; it never
// creates, substitutes or deletes a sandbox.
func (m *SessionBoundManager) StopIMSession(ctx context.Context, sessionID, sandboxID string) error {
	expected, err := expectedIMSandbox(ctx, sessionID)
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if err != nil || expected != sandboxID || m == nil || m.lifecycle == nil || m.dockerClient == nil ||
		!types.HasIMKnowledgeScope(ctx) || m.config == nil || !ok || grant.SessionID != sessionID ||
		grant.ConfigID != m.lifecycle.sandboxConfigID || m.RequireIMDiskIsolation() != nil ||
		m.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] != types.IMSandboxPolicyFromContext(ctx) {
		return errors.New("octo sandbox: stop binding mismatch")
	}
	session, err := m.sessionKey(ctx, sessionID)
	if err != nil {
		return err
	}
	if session.TenantID != grant.TenantID || (m.lifecycle.configTenantID != 0 && m.lifecycle.configTenantID != grant.TenantID) {
		return types.ErrIMSandboxDenied
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return m.bindings.WithLifecycleLock(cleanup, session, func(locked context.Context) error {
		_, current, err := m.imBindingLocked(locked, session)
		if err != nil {
			return err
		}
		if current == nil || current.binding.SandboxID != sandboxID || current.policy == "" ||
			current.policy != types.IMSandboxPolicyFromContext(locked) {
			return errors.New("octo sandbox: stop binding changed")
		}
		return m.stopIMContainer(locked, current.actual)
	})
}

func (m *SessionBoundManager) stopIMContainer(ctx context.Context, inspected container.InspectResponse) error {
	sandboxID := inspected.ID
	if m == nil || m.dockerClient == nil || sandboxID == "" {
		return errors.New("container identity unavailable")
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	stopped := func(state *container.State) bool {
		if state == nil || state.Running || state.Paused || state.Restarting {
			return false
		}
		return state.Status == "exited" || state.Status == "dead" || state.Status == "created"
	}
	if stopped(inspected.State) {
		return nil
	}
	zero := 0
	_, stopErr := m.dockerClient.api.ContainerStop(cleanup, sandboxID, client.ContainerStopOptions{Timeout: &zero})
	after, inspectErr := m.dockerClient.api.ContainerInspect(cleanup, sandboxID, client.ContainerInspectOptions{})
	if inspectErr != nil {
		return errors.Join(stopErr, inspectErr)
	}
	if after.Container.ID != sandboxID || !stopped(after.Container.State) {
		return errors.Join(stopErr, errors.New("container stop was not confirmed"))
	}
	return nil
}

// imBoundedListProgram enumerates incrementally through directory FDs. It
// never follows symlinks, and bounds every entry (including directories), depth,
// encoded output and path length before allocating the next result.
const imBoundedListProgram = `import json,os,stat,sys
root=sys.argv[1]
directory=sys.argv[2]
skip=set(sys.argv[3:])
if not os.path.isabs(root) or (directory!=root and not directory.startswith(root+'/')):
 raise ValueError('outside workspace')
flags=os.O_RDONLY|os.O_DIRECTORY|os.O_NOFOLLOW
fd=os.open('/',flags)
try:
 for component in directory.split('/'):
  if not component: continue
  newfd=os.open(component,flags,dir_fd=fd)
  os.close(fd); fd=newfd
except FileNotFoundError:
 os.close(fd); print('[]'); sys.exit(0)
except:
 os.close(fd); raise
count=0
used=2
items=[]
def walk(parent,base,depth):
 global count,used
 with os.scandir(parent) as entries:
  for entry in entries:
   if depth == 0 and base == root and entry.name in skip: continue
   count+=1
   if count>1000: raise ValueError('entry limit')
   p=base+'/'+entry.name
   if len(p.encode('utf-8','strict'))>4096: raise ValueError('path limit')
   st=entry.stat(follow_symlinks=False)
   if stat.S_ISDIR(st.st_mode):
    if depth>=16: raise ValueError('depth limit')
    child=os.open(entry.name,flags,dir_fd=parent)
    try: walk(child,p,depth+1)
    finally: os.close(child)
   elif stat.S_ISREG(st.st_mode):
    item=json.dumps({'name':entry.name,'path':p,'size':st.st_size,'mtime':st.st_mtime},
                    ensure_ascii=True,separators=(',',':'))
    size=len(item.encode('ascii'))+(1 if items else 0)
    if used+size>120*1024: raise ValueError('output limit')
    used+=size;items.append(item)
try:
 walk(fd,directory,0)
finally:
 os.close(fd)
print('['+','.join(items)+']')`

// ListIMSessionFiles performs bounded recursive discovery inside /workspace.
// Symlinks are never followed, including intermediate components.
func (m *SessionBoundManager) ListIMSessionFiles(ctx context.Context, sessionID, dir string) ([]RemoteDirEntry, error) {
	return m.listIMSessionFiles(ctx, sessionID, dir, false)
}

// ListIMProjectFiles lists the unified project view without walking
// transient input, output and scratch trees. Legacy projects use their own root.
func (m *SessionBoundManager) ListIMProjectFiles(ctx context.Context, sessionID string) ([]RemoteDirEntry, error) {
	return m.listIMSessionFiles(ctx, sessionID, SessionWorkspaceRoot, true)
}

// IMWorkspaceSourcePath keeps persistent legacy files distinct from temporary outputs.
func IMWorkspaceSourcePath(rel string, legacy bool) string {
	if legacy {
		return SessionProjectRoot + "/" + rel
	}
	return SessionWorkspaceRoot + "/" + rel
}

func imListingExclusions(clean string, projectOnly, legacy bool) []string {
	if clean != SessionWorkspaceRoot {
		return nil
	}
	if legacy {
		return []string{".skills", ".git"}
	}
	if projectOnly {
		return []string{".skills", ".git", "input", "output", "project", "tmp"}
	}
	return []string{".skills", ".git", "project"}
}

func (m *SessionBoundManager) listIMSessionFiles(ctx context.Context, sessionID, dir string, projectOnly bool) ([]RemoteDirEntry, error) {
	expected, err := expectedIMSandbox(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	clean := path.Clean(strings.TrimSpace(dir))
	if len(clean) > 4096 || (clean != SessionWorkspaceRoot && !strings.HasPrefix(clean, SessionWorkspaceRoot+"/")) {
		return nil, errors.New("octo sandbox: directory outside workspace")
	}

	args := []string{"-I", "-B", "-c", imBoundedListProgram, SessionWorkspaceRoot, clean}
	args = append(args, imListingExclusions(clean, projectOnly, LegacyIMProject(ctx))...)
	result, err := m.execIMRequest(ctx, sessionID, expected, RemoteExecRequest{
		Command: "/usr/local/bin/python3", Args: args, WorkDir: SessionWorkspaceRoot, Timeout: IMMaxListingTime,
		outputSnapshot: !projectOnly && clean == SessionOutputRoot && IsIMOutputSnapshot(ctx),
	})
	if err != nil {
		return nil, err
	}
	if result == nil || result.ExitCode != 0 || result.Killed {
		return nil, errors.New("octo sandbox: bounded file listing failed")
	}
	var items []struct {
		Name    string  `json:"name"`
		Path    string  `json:"path"`
		Size    int64   `json:"size"`
		ModTime float64 `json:"mtime"`
	}
	if err := json.Unmarshal([]byte(result.Stdout), &items); err != nil {
		return nil, errors.New("octo sandbox: invalid file listing")
	}
	out := make([]RemoteDirEntry, 0, len(items))
	for _, item := range items {
		if item.Path == "" || item.Name == "" || item.Size < 0 {
			return nil, errors.New("octo sandbox: invalid file entry")
		}
		out = append(
			out,
			RemoteDirEntry{
				Name:    item.Name,
				Path:    item.Path,
				Type:    RemoteEntryFile,
				Size:    item.Size,
				ModTime: time.Unix(0, int64(item.ModTime*1e9)),
			},
		)
	}
	return out, nil
}

// resolveInspectedIMScope never creates or resumes an unverified machine.
// All IM file and command paths must use the binding inspected for this turn.
func (m *SessionBoundManager) resolveInspectedIMScope(
	ctx context.Context, sc sessionScope,
) (RemoteSandboxHandle, error) {
	expected, err := expectedIMSandbox(ctx, sc.key.SessionID)
	if err != nil {
		return nil, err
	}
	handle, found, err := m.lookupSessionHandleForKey(ctx, sc.key, expected)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("octo sandbox: inspected binding unavailable")
	}
	return handle, nil
}
