// Package sandbox: provider-neutral remote sandbox contract.
//
// The interface is deliberately minimal: it covers only the operations
// SessionBoundManager and RemoteSandbox use in production today. Optional
// provider capabilities (pause/resume, timeout refresh, metadata recovery,
// etc.) are exposed as RemoteSandboxCapabilities so higher layers can degrade
// gracefully instead of relying on backend-specific type assertions.
package sandbox

import (
	"context"
	"io"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// RemoteProvider identifies a remote sandbox backend. Values match the
// stored SandboxType strings so wiring/logging stays uniform.
type RemoteProvider = SandboxType

// RemoteSandboxHandle is an opaque, provider-issued reference to a live
// sandbox. The manager only reads the stable identifiers exposed here.
type RemoteSandboxHandle interface {
	// ID returns the provider-scoped sandbox identifier.
	ID() string

	// Provider returns the backend that issued this handle.
	Provider() RemoteProvider

	// Metadata returns the metadata originally recorded with the sandbox on
	// creation, when the provider preserves it. Returns nil when the provider
	// does not support metadata recovery.
	Metadata() map[string]string
}

// RemoteConnectRequest re-attaches to an existing sandbox. TrafficAccessToken
// is the inbound credential recovered from the session binding; adapters apply
// it when the provider's connect response omits it, which is the normal case
// because the token is only ever issued at create time.
type RemoteConnectRequest struct {
	SandboxID          string
	TrafficAccessToken string
}

// RemoteSessionConnector connects and checks lifecycle state using the same
// provider handle. It avoids Get followed
// by another Connect. Terminal/missing sandboxes must return classified errors;
// transient failures must never authorize replacement of a session's sandbox.
type RemoteSessionConnector interface {
	ConnectSession(context.Context, RemoteConnectRequest) (RemoteSandboxHandle, error)
}

// RemoteTimeoutMode describes how the remote provider should treat the
// requested idle timeout.
type RemoteTimeoutMode string

const (
	// RemoteTimeoutServerDefault leaves the timeout unspecified so the
	// provider applies its configured default.
	RemoteTimeoutServerDefault RemoteTimeoutMode = "server"

	// RemoteTimeoutExplicit uses RemoteTimeoutPolicy.Value verbatim. A zero
	// value asks for immediate on-timeout action; a negative value asks for
	// "never" when the provider supports it (adapters return
	// RemoteErrorKindUnsupported otherwise).
	RemoteTimeoutExplicit RemoteTimeoutMode = "explicit"
)

// RemoteTimeoutAction is the provider-side action taken when idle timeout
// elapses.
type RemoteTimeoutAction string

const (
	// RemoteOnTimeoutPause pauses the sandbox and preserves its filesystem
	// state so it can be resumed later.
	RemoteOnTimeoutPause RemoteTimeoutAction = "pause"

	// RemoteOnTimeoutKill destroys the sandbox and releases all resources.
	RemoteOnTimeoutKill RemoteTimeoutAction = "kill"
)

// RemoteTimeoutPolicy is the provider-neutral timeout configuration.
type RemoteTimeoutPolicy struct {
	Mode   RemoteTimeoutMode
	Value  time.Duration
	Action RemoteTimeoutAction
	// AutoResume asks the provider to resume a paused sandbox on the next
	// Connect. Adapters that cannot honour this must return
	// RemoteErrorKindUnsupported at Create time.
	AutoResume bool
}

// RemoteVolumeMount describes a volume to mount into the sandbox at creation
// time. Each entry references a pre-created volume by
// Name and the sandbox-internal Path at which it should appear.
type RemoteVolumeMount struct {
	// Name identifies the volume. Required.
	Name string

	// Path is the mount point inside the sandbox. Required.
	Path string
}

// RemoteCreateRequest holds the neutral parameters for spawning a new sandbox.
type RemoteCreateRequest struct {
	// TemplateID references the pre-baked sandbox template. Required.
	TemplateID string

	// FromSnapshot is set when TemplateID is a skill or fork snapshot rather
	// than a base template. Aliyun Agent Sandbox rejects create-from-snapshot
	// requests that resend env vars or function-config overrides.
	FromSnapshot bool

	// Timeout controls the idle-timeout policy.
	Timeout RemoteTimeoutPolicy

	// Metadata is a small key/value bag the provider stores alongside the
	// sandbox. WeKnora uses this to recover ownership of stray sandboxes
	// after a restart. Adapters that cannot persist metadata return
	// RemoteErrorKindUnsupported when non-empty metadata is supplied.
	Metadata map[string]string

	// EnvVars is baked into the sandbox at creation time. Optional.
	EnvVars map[string]string

	// Network is the neutral outbound-network policy for the new sandbox.
	// A zero-value policy asks the adapter to apply the provider's default
	// behaviour (see RemoteNetworkPolicy for the exact semantics).
	Network RemoteNetworkPolicy

	// VolumeMounts specifies volumes to mount into the sandbox at creation
	// time. Optional. When non-empty, the adapter maps each entry to the
	// provider-native volume mount API.
	VolumeMounts []RemoteVolumeMount
}

// RemoteNetworkPolicy carries the Docker egress switch and legacy binding metadata.
// Public inbound access is always disabled. Docker rejects per-target rules.
type RemoteNetworkPolicy struct {
	AllowInternetAccess *bool
	AllowPublicTraffic  *bool
	AllowOut            []string
	DenyOut             []string
}

// DeniesEgressByDefault reports whether outbound traffic falls back to deny,
// leaving only AllowOut (and L7 rule targets) reachable.
//
// It accepts both spellings the drawer and the validator accept: the top-level
// switch turned off, or a deny-all entry in DenyOut. A caller that checks only
// AllowInternetAccess misreads a strict-but-valid config as an open one, which
// is how the deep connectivity check came to report a correct deny-all policy
// as a hard egress failure.
func (p RemoteNetworkPolicy) DeniesEgressByDefault() bool {
	if p.AllowInternetAccess != nil && !*p.AllowInternetAccess {
		return true
	}
	return types.DenyOutCoversAllIPv4(p.DenyOut)
}

// RemoteInboundTokenCarrier is implemented by handles whose provider issues
// a per-sandbox inbound traffic token. Docker does not. It is an optional capability in the same spirit as RemoteSnapshotManager.
type RemoteInboundTokenCarrier interface {
	TrafficAccessToken() string
}

// InboundTokenOf returns the inbound credential a handle carries, or "" when
// the provider has none. Callers persist it so a later reconnect can restore
// it.
func InboundTokenOf(handle RemoteSandboxHandle) string {
	carrier, ok := handle.(RemoteInboundTokenCarrier)
	if !ok {
		return ""
	}
	return carrier.TrafficAccessToken()
}

// RemoteSandboxSummary is the neutral view of a sandbox listing / probe.
type RemoteSandboxSummary struct {
	// ID is the provider-scoped sandbox identifier.
	ID string

	// TemplateID is the template the sandbox was created from.
	TemplateID string

	// State is the normalized lifecycle state. See RemoteSandboxState.
	State RemoteSandboxState

	// RawState is the provider-native state string, retained for diagnostics
	// only. SessionBoundManager must not branch on RawState.
	RawState string

	// Metadata is the sandbox metadata bag. May be nil when the provider does
	// not support metadata.
	Metadata map[string]string

	// StartedAt records when the sandbox was created; zero value when the
	// provider does not report it.
	StartedAt time.Time

	// EndAt records when the sandbox was terminated; zero when unknown or
	// still running.
	EndAt time.Time
}

// RemoteSandboxState is the coordinator-facing lifecycle state.
type RemoteSandboxState string

const (
	// RemoteStateRunning: sandbox is up and reachable.
	RemoteStateRunning RemoteSandboxState = "running"

	// RemoteStatePaused: sandbox is paused; resumable.
	RemoteStatePaused RemoteSandboxState = "paused"

	// RemoteStateTransitioning: sandbox is in a transient lifecycle state
	// (pausing, resuming, provisioning, ...). Treated as "still owned" by
	// SessionBoundManager but not immediately usable.
	RemoteStateTransitioning RemoteSandboxState = "transitioning"

	// RemoteStateTerminal: sandbox is gone. Bindings referencing this state
	// can be replaced.
	RemoteStateTerminal RemoteSandboxState = "terminal"

	// RemoteStateUnknown: adapter could not classify the raw state. Treated
	// as transient (do not replace the binding).
	RemoteStateUnknown RemoteSandboxState = "unknown"
)

// RemoteListFilter narrows a List call. Empty fields mean "no filter".
type RemoteListFilter struct {
	// Metadata: only return sandboxes whose metadata contains all these
	// key/value pairs. Adapters that cannot filter server-side may filter
	// client-side and MUST return the same set.
	Metadata map[string]string

	// States restricts the response to the given normalized states. Empty
	// means "any state".
	States []RemoteSandboxState
}

// RemoteExecRequest describes a single command invocation. See the
// RemoteSandboxClient.Exec contract for how Shell interacts with Args.
type RemoteExecRequest struct {
	// Only fixed offline PDF and controlled project helpers may supply a
	// bounded stream.
	officeInput io.Reader
	// OnOutput receives stdout/stderr chunks while the command runs. It is an
	// observation hook only; callers must not retain the supplied bytes.
	OnOutput func(stream string, chunk []byte) `json:"-"`

	// MaxOutputBytes is an optional hard cap on captured stdout and stderr.
	// Zero preserves the backend's existing behavior.
	MaxOutputBytes int64 `json:"-"`

	// Command is the executable name (Shell=false) or the shell expression
	// (Shell=true).
	Command string

	// Args are argv[1:] when Shell=false; must be empty when Shell=true.
	Args []string

	// Shell selects between direct exec (false) and shell interpretation
	// (true). RemoteSandboxClient implementations must reject requests that
	// combine Shell=true with a non-empty Args.
	Shell bool

	// Only ordinary IM commands may retain a workspace after a confirmed
	// timeout and drain verbose output. Fixed helpers require complete bytes.
	SoftTimeout    bool `json:"-"`
	TruncateOutput bool `json:"-"`
	outputSnapshot bool

	// Stdin is written to the process before it starts reading.
	Stdin string

	// Env is merged into the process environment.
	Env map[string]string

	// WorkDir is the process working directory. Empty means "provider
	// default".
	WorkDir string

	// User is the OS user the process runs as. Empty means "provider
	// default".
	//
	// The default is root: each chat session owns its own sandbox
	// (one-session-one-sandbox, single tenant), so there is no shared-volume
	// tenant boundary inside a sandbox for file-mode isolation to defend.
	// Cross-tenant and host isolation live at the container boundary, not in
	// the exec account. Callers that still rely on in-container filesystem
	// permissions should not treat mode bits as a root isolation boundary.
	// Enforce read-only access at the mount level instead.
	User string

	// Timeout bounds a single exec call. Zero means "use provider default".
	Timeout time.Duration
}

// DefaultSandboxExecUser is the account WeKnora runs sandboxed scripts as.
// It is root: every chat session gets its own sandbox, so the in-container
// account is not a tenant boundary and root is the least surprising default
// for an agent that installs packages and writes wherever it needs. The
// adapters resolve an empty request user to this constant, independent of
// the image USER. The image retains a "user" compatibility account for
// tooling that explicitly selects it.
const DefaultSandboxExecUser = "root"

// RemoteExecResult is the neutral shape returned by Exec.
type RemoteExecResult struct {
	Stdout    string
	Stderr    string
	ExitCode  int
	Duration  time.Duration
	Killed    bool
	Truncated bool
}

// RemoteDirEntry describes one entry inside a directory listing.
type RemoteDirEntry struct {
	Name    string
	Path    string
	Type    RemoteDirEntryType
	Size    int64
	ModTime time.Time
}

// RemoteDirEntryType is the coordinator-facing entry kind.
type RemoteDirEntryType string

const (
	RemoteEntryFile RemoteDirEntryType = "file"
	RemoteEntryDir  RemoteDirEntryType = "dir"
	// RemoteEntryOther covers symlinks, sockets, devices, etc. WeKnora
	// artifact code treats these as opaque and skips them.
	RemoteEntryOther RemoteDirEntryType = "other"
)

// RemoteStatEntry is the neutral shape returned by Stat.
type RemoteStatEntry struct {
	Path    string
	Type    RemoteDirEntryType
	Size    int64
	ModTime time.Time
}

// RemoteSandboxCapabilities advertises which optional operations a client
// supports natively. SessionBoundManager reads this to skip provider-specific
// paths (e.g. metadata-based recovery) on backends that do not support them.
//
// Missing metadata/list capabilities use less-optimal but correct behaviour
// (rely on the binding store instead of scanning provider metadata).
// SupportsReconnect is required for persistent session lifecycle management.
type RemoteSandboxCapabilities struct {
	// SupportsReconnect is true when Connect can recover an operable handle
	// from a provider-scoped sandbox ID after a WeKnora process restart.
	SupportsReconnect bool

	// SupportsMetadata is true when Create+List preserve the Metadata bag,
	// enabling orphan-sandbox recovery after a WeKnora restart.
	SupportsMetadata bool

	// SupportsListSandboxes is true when List enumerates existing sandboxes
	// (independent of metadata support).
	SupportsListSandboxes bool

	// SupportsPauseResume signals that idle sandboxes can be paused and
	// resumed instead of destroyed. Purely informational for now; the
	// current SessionBoundManager does not itself pause/resume.
	SupportsPauseResume bool

	// SupportsTimeoutRefresh indicates the provider can extend a sandbox's
	// idle timeout after creation. Informational.
	SupportsTimeoutRefresh bool

	// SupportsFilesystemEnumeration is true when the provider implements
	// ListDir, MakeDir, Stat, and Remove. SessionBoundManager only
	// advertises the SessionFileStore capability when this is true — the
	// application layer then knows to deregister list/read/attachment
	// staging tools that would otherwise fail at request time.
	SupportsFilesystemEnumeration bool

	// SupportsSnapshots reports whether the provider can snapshot a running
	// sandbox into a reusable image. Snapshot IDs double as template IDs on
	// Docker, which is what makes skill images work.
	SupportsSnapshots bool

	// SupportsVolumes is true when the provider can mount a named volume into
	// a sandbox at creation time (RemoteCreateRequest.VolumeMounts). Callers
	// use this to tell an operator up front that a backend cannot serve
	// volume-based features, instead of failing later at first use.
	SupportsVolumes bool

	// SupportsTerminals is true when the provider can open interactive PTYs
	// inside a running sandbox (RemoteTerminalManager). Callers use this to
	// reject terminal features with an unsupported-backend error instead of
	// failing after the WebSocket is upgraded.
	SupportsTerminals bool

	// Reserved for the session manager. Docker never advertises it.
	SupportsDesktop bool
}

// RemoteSandboxClient is the contract SessionBoundManager talks to. All
// backends must satisfy this interface via a thin adapter.
//
// Concurrency: implementations MUST be safe for concurrent use.
//
// Cancellation: every method must honour ctx.Done. Cancellation returns a
// RemoteError whose Kind is RemoteErrorKindTimeout when the deadline elapsed
// server-side, or the wrapped ctx.Err() otherwise.
type RemoteSandboxClient interface {
	// Provider identifies the backend. Used by the binding schema to detect
	// provider mismatches after a mode switch.
	Provider() RemoteProvider

	// Capabilities returns the static capability set of this client. It is
	// safe to call before Health succeeds.
	Capabilities() RemoteSandboxCapabilities

	// Health probes the provider's control plane. Returns nil when reachable.
	Health(ctx context.Context) error

	// --- lifecycle ---

	// Create spawns a new sandbox and returns an opaque handle. The handle
	// is owned by the caller; Delete must eventually be called.
	Create(ctx context.Context, req RemoteCreateRequest) (RemoteSandboxHandle, error)

	// Connect re-attaches to an already-running sandbox. Adapters that
	// cannot support reconnect must return RemoteErrorKindUnsupported here
	// and set SupportsReconnect=false.
	Connect(ctx context.Context, req RemoteConnectRequest) (RemoteSandboxHandle, error)

	// Get fetches a single sandbox summary by ID. Returns nil summary and
	// RemoteErrorKindNotFound when the sandbox is gone.
	Get(ctx context.Context, sandboxID string) (*RemoteSandboxSummary, error)

	// List enumerates sandboxes visible to this client, optionally filtered.
	List(ctx context.Context, filter RemoteListFilter) ([]RemoteSandboxSummary, error)

	// Delete destroys a sandbox. Deleting a non-existent sandbox returns
	// RemoteErrorKindNotFound; callers typically treat that as success.
	Delete(ctx context.Context, sandboxID string) error

	// --- execution ---

	// Exec runs one command inside the sandbox. See RemoteExecRequest for
	// the Shell/Args contract.
	Exec(ctx context.Context, handle RemoteSandboxHandle, req RemoteExecRequest) (*RemoteExecResult, error)

	// --- filesystem ---

	WriteFile(ctx context.Context, handle RemoteSandboxHandle, path string, content []byte) error
	ReadFile(ctx context.Context, handle RemoteSandboxHandle, path string) ([]byte, error)
	ListDir(ctx context.Context, handle RemoteSandboxHandle, path string) ([]RemoteDirEntry, error)
	// MakeDir creates path, including parents. A directory that already
	// exists is success: envd's MakeDir is not mkdir -p, and adapters must
	// hide that so writing a second file into the same folder (or seeding
	// SKILL.md after resetSkillDir) does not fail.
	MakeDir(ctx context.Context, handle RemoteSandboxHandle, path string) error
	Remove(ctx context.Context, handle RemoteSandboxHandle, path string) error
	Stat(ctx context.Context, handle RemoteSandboxHandle, path string) (*RemoteStatEntry, error)
}

// cloneMetadata returns a shallow copy of source. Nil input returns nil so
// callers can distinguish "explicitly empty" from "not set".
func cloneMetadata(source map[string]string) map[string]string {
	if source == nil {
		return nil
	}
	result := make(map[string]string, len(source))
	for key, value := range source {
		result[key] = value
	}
	return result
}

// RemoteSnapshotRef identifies one provider-side snapshot. ID can be passed
// straight back as RemoteCreateRequest.TemplateID for a local Docker image.
type RemoteSnapshotRef struct {
	ID    string
	Names []string
}

// RemoteSnapshotManager is an optional capability used only by the skill
// install/remove paths. Session execution never touches it.
type RemoteSnapshotManager interface {
	// CreateSnapshot snapshots a running sandbox. An empty name lets the
	// provider generate one. The provider pauses the sandbox while the
	// snapshot is taken.
	CreateSnapshot(ctx context.Context, sandboxID string, name string) (RemoteSnapshotRef, error)

	// DeleteSnapshot removes a snapshot. A missing snapshot is NOT an error:
	// both SDKs treat delete as idempotent and so must every adapter.
	DeleteSnapshot(ctx context.Context, snapshotID string) error

	// ListSnapshots lists snapshots. An empty sandboxID lists all of them.
	ListSnapshots(ctx context.Context, sandboxID string) ([]RemoteSnapshotRef, error)
}

// SnapshotManagerFrom narrows a client to its snapshot capability. It returns
// false for providers that cannot snapshot, so callers can fall back to the
// base template instead of failing.
//
// Both signals must agree: the type assertion finds the methods, and
// SupportsSnapshots is the advertised capability. A wrapper that happens to
// embed snapshot methods must not be treated as snapshot-capable when the
// flag is off.
func SnapshotManagerFrom(client RemoteSandboxClient) (RemoteSnapshotManager, bool) {
	if client == nil {
		return nil, false
	}
	mgr, ok := client.(RemoteSnapshotManager)
	if !ok {
		return nil, false
	}
	if !client.Capabilities().SupportsSnapshots {
		return nil, false
	}
	return mgr, true
}
