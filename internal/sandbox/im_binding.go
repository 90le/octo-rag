package sandbox

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync/atomic"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"

	"github.com/Tencent/WeKnora/internal/types"
)

// Only the binding store and Docker metadata use this address. Session locks,
// authorization, SQL existence checks and artifact ownership use the real ID.
const imBindingPrefix = "octo-im-v1-"

var errInspectBindingWinner = errors.New("sandbox binding winner requires inspection")

func imPhysicalKey(session SessionSandboxKey) SessionSandboxKey {
	sum := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s", session.TenantID, session.SessionID)))
	return SessionSandboxKey{TenantID: session.TenantID, SessionID: fmt.Sprintf("%s%x", imBindingPrefix, sum)}
}

type imAddressKey struct{}

// CarryIMBindingContext shares the original container observation fence,
// never the request, credentials or the capability that authorizes its use.
func CarryIMBindingContext(dst, src context.Context) context.Context {
	if address, ok := src.Value(imAddressKey{}).(*imAddress); ok && address != nil {
		dst = context.WithValue(dst, imAddressKey{}, address)
	}
	if policy := types.IMSandboxPolicyFromContext(src); policy != "" {
		dst = types.WithIMSandboxPolicy(dst, policy)
	}
	return dst
}

// IsIMSandboxMetadata identifies reserved IM addresses or labels for
// inventory and isolation only. Even a damaged marker is protected. It never
// establishes ownership or authorizes access to a container.
func IsIMSandboxMetadata(labels map[string]string) bool {
	_, marked := labels[remoteMetadataIMPolicy]
	return marked || strings.HasPrefix(labels[remoteMetadataSessionID], imBindingPrefix)
}

func (l *remoteSessionLifecycle) protectedIMMetadata(labels map[string]string) bool {
	return l.client.Provider() == SandboxTypeDocker && IsIMSandboxMetadata(labels)
}

// Legacy IM sessions can occupy an ordinary binding key. Web rebuilds, owner
// deletion and provider changes must not discard it without first proving it
// belongs to ordinary Docker. Get inspects only and never resumes a sandbox.
func (l *remoteSessionLifecycle) checkWebBindingChange(
	ctx context.Context, key SessionSandboxKey, binding SessionSandboxBinding,
) error {
	if binding.Provider != SandboxTypeDocker {
		return nil
	}
	if l.client.Provider() != SandboxTypeDocker || strings.HasPrefix(key.SessionID, imBindingPrefix) ||
		(binding.ConfigID != "" && binding.ConfigID != l.sandboxConfigID) {
		return types.ErrIMSandboxDenied
	}
	summary, err := l.client.Get(ctx, binding.SandboxID)
	if remoteKind(err) == RemoteErrorKindNotFound {
		// An authoritative absence still allows ordinary Docker recovery.
		return nil
	}
	if err != nil {
		return fmt.Errorf("sandbox: inspect Docker binding before replacement: %w", err)
	}
	if summary == nil || summary.ID != binding.SandboxID || IsIMSandboxMetadata(summary.Metadata) {
		return types.ErrIMSandboxDenied
	}
	expected := l.metadata(key)
	if binding.ConfigID == "" && summary.Metadata[remoteMetadataConfigID] == "" {
		// Ordinary Docker predates config IDs. This compatibility exception
		// is deliberately absent from IM selection and execution.
		delete(expected, remoteMetadataConfigID)
	}
	if !metadataMatches(summary.Metadata, expected) {
		return types.ErrIMSandboxDenied
	}
	return nil
}

type imConnectLabelsKey struct{}

// Docker Connect inspects once more immediately before a possible resume.
// Require the exact same labels as the inspected IM object. Conversely a Web
// client cannot resume an IM object, including a legacy one on the old key.
func (c *DockerRemoteClient) checkIMConnect(ctx context.Context, id string, actual container.InspectResponse) error {
	var labels map[string]string
	if actual.Config != nil {
		labels = actual.Config.Labels
	}
	if _, restricted := c.api.(*imLimitedDockerEngine); restricted {
		expected, ok := ctx.Value(imConnectLabelsKey{}).(map[string]string)
		if !ok || actual.ID != id || !maps.Equal(expected, labels) {
			return types.ErrIMSandboxDenied
		}
	} else if IsIMSandboxMetadata(labels) {
		return types.ErrIMSandboxDenied
	}
	return nil
}

type imAddress struct {
	session, physical SessionSandboxKey
	config, policy    string
	orphan            bool
	id                atomic.Pointer[string]
}

// Managers are resolved per operation. Once a turn has seen an IM container,
// a disappeared or substituted binding must not become an empty baseline.
// Only successful, explicitly authorized policy rotation resets this fence.
func (a *imAddress) observe(item *imContainer) error {
	if item == nil {
		if a.id.Load() != nil {
			return ErrBoundSandboxChanged
		}
		return nil
	}
	if item.policy == "" {
		return types.ErrIMSandboxDenied
	}
	id := item.binding.SandboxID
	for {
		if current := a.id.Load(); current != nil {
			if *current != id {
				return ErrBoundSandboxChanged
			}
			return nil
		}
		if a.id.CompareAndSwap(nil, &id) {
			return nil
		}
	}
}

type imContainer struct {
	binding SessionSandboxBinding
	actual  container.InspectResponse
	policy  string
}

func (m *SessionBoundManager) imSessionKey(ctx context.Context, sessionID string) (SessionSandboxKey, error) {
	grant, ok := types.IMSandboxGrantFromContext(ctx)
	if !ok || !types.HasIMKnowledgeScope(ctx) || (!grant.AllowShell && !grant.AllowSkills && !grant.AllowProject) ||
		grant.SessionID != sessionID || m == nil || m.remoteDisabled() || m.dockerClient == nil ||
		m.GetType() != SandboxTypeDocker || m.config == nil || m.lifecycle == nil ||
		m.lifecycle.sandboxConfigID != grant.ConfigID || m.lifecycle.bootstrapper != nil ||
		(m.lifecycle.configTenantID != 0 && m.lifecycle.configTenantID != grant.TenantID) ||
		m.config.DockerImage != getIMTrustedImage() || m.config.DockerNetworkMode != "none" || len(m.config.EnvVars) != 0 {
		return SessionSandboxKey{}, types.ErrIMSandboxDenied
	}
	if err := m.RequireIMDiskIsolation(); err != nil {
		return SessionSandboxKey{}, err
	}
	policy := types.IMSandboxPolicyFromContext(ctx)
	if !imPolicyID.MatchString(policy) || m.lifecycle.createRequest.Metadata[remoteMetadataIMPolicy] != policy {
		return SessionSandboxKey{}, errors.New("octo sandbox: turn policy is unavailable or changed")
	}
	if err := grant.Revalidate(ctx); err != nil {
		return SessionSandboxKey{}, types.ErrIMSandboxDenied
	}
	key, err := m.sessionKey(ctx, sessionID)
	if err != nil || key.TenantID != grant.TenantID || key.SessionID != sessionID {
		return SessionSandboxKey{}, types.ErrIMSandboxDenied
	}
	return key, nil
}

// PrepareIMBinding selects an immutable address for one fenced IM turn. It
// neither starts nor stops a container, nor creates or rewrites any binding.
// A verified old IM workspace without a SQL pin may only be quiesced.
func (m *SessionBoundManager) PrepareIMBinding(ctx context.Context, sessionID string, pinned bool) (context.Context, error) {
	session, err := m.imSessionKey(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	address, _ := ctx.Value(imAddressKey{}).(*imAddress)
	err = m.bindings.WithLifecycleLock(ctx, session, func(locked context.Context) error {
		key, current, err := m.selectIMBindingLocked(locked, session)
		if err != nil {
			return err
		}
		policy := types.IMSandboxPolicyFromContext(ctx)
		orphan := !pinned && current != nil
		if address == nil {
			address = &imAddress{
				session: session, physical: key, config: m.lifecycle.sandboxConfigID,
				policy: policy, orphan: orphan,
			}
		} else if address.session != session || address.physical != key || address.config != m.lifecycle.sandboxConfigID ||
			address.policy != policy || address.orphan != orphan {
			return types.ErrIMSandboxDenied
		}
		return address.observe(current)
	})
	if err != nil {
		return nil, err
	}
	return context.WithValue(ctx, imAddressKey{}, address), nil
}

// imBindingLocked reads both slots only during initial selection. Subsequent
// operations, including those using a freshly resolved manager, must never
// switch slots when a binding disappears or becomes invalid.
func (m *SessionBoundManager) imBindingLocked(ctx context.Context, session SessionSandboxKey) (SessionSandboxKey, *imContainer, error) {
	if address, ok := ctx.Value(imAddressKey{}).(*imAddress); ok {
		if address.session != session || address.config != m.lifecycle.sandboxConfigID ||
			address.policy != types.IMSandboxPolicyFromContext(ctx) {
			return SessionSandboxKey{}, nil, types.ErrIMSandboxDenied
		}
		current, err := m.readIMContainer(ctx, address.physical)
		if err != nil {
			return SessionSandboxKey{}, nil, err
		}
		return address.physical, current, address.observe(current)
	}
	return m.selectIMBindingLocked(ctx, session)
}

func (m *SessionBoundManager) selectIMBindingLocked(ctx context.Context, session SessionSandboxKey) (SessionSandboxKey, *imContainer, error) {
	legacy, err := m.readIMContainer(ctx, session)
	if err != nil {
		return SessionSandboxKey{}, nil, err
	}
	isolated := imPhysicalKey(session)
	current, err := m.readIMContainer(ctx, isolated)
	if err != nil {
		return SessionSandboxKey{}, nil, err
	}
	if legacy != nil && legacy.policy != "" {
		if current != nil {
			return SessionSandboxKey{}, nil, types.ErrIMSandboxDenied
		}
		return session, legacy, nil
	}
	if current != nil && current.policy == "" {
		return SessionSandboxKey{}, nil, types.ErrIMSandboxDenied
	}
	return isolated, current, nil
}

func (m *SessionBoundManager) readIMContainer(ctx context.Context, key SessionSandboxKey) (*imContainer, error) {
	binding, err := m.lifecycle.readBinding(ctx, key)
	if err != nil || binding == nil {
		return nil, err
	}
	return m.inspectIMContainer(ctx, key, *binding)
}

// A missing policy label means ordinary Docker only when all other ownership
// labels agree. A present but malformed label is never a migration signal.
func (m *SessionBoundManager) inspectIMContainer(ctx context.Context, key SessionSandboxKey, binding SessionSandboxBinding) (*imContainer, error) {
	if binding.Provider != SandboxTypeDocker || binding.ConfigID != m.lifecycle.sandboxConfigID ||
		binding.TrafficAccessToken != "" {
		return nil, types.ErrIMSandboxDenied
	}
	inspected, err := m.dockerClient.api.ContainerInspect(ctx, binding.SandboxID, client.ContainerInspectOptions{})
	if err != nil {
		return nil, fmt.Errorf("octo sandbox: inspect session container: %w", err)
	}
	c := inspected.Container
	if c.ID != binding.SandboxID || c.Config == nil {
		return nil, types.ErrIMSandboxDenied
	}
	labels := c.Config.Labels
	if labels[dockerManagedLabel] != "true" || !metadataMatches(labels, m.lifecycle.metadata(key)) {
		return nil, types.ErrIMSandboxDenied
	}
	for _, userLabel := range []string{remoteMetadataAllocation, remoteMetadataMachineDigest, remoteMetadataOwnerTenantID} {
		if _, found := labels[userLabel]; found {
			return nil, types.ErrIMSandboxDenied
		}
	}
	policy, declared := labels[remoteMetadataIMPolicy]
	if declared && (!imPolicyID.MatchString(policy) || binding.TemplateID != m.config.DockerImage || c.Image != m.config.DockerImage) {
		return nil, types.ErrIMSandboxDenied
	}
	return &imContainer{binding: binding, actual: c, policy: policy}, nil
}

func (m *SessionBoundManager) verifyIMContainer(ctx context.Context, session, key SessionSandboxKey, item *imContainer, policy string) error {
	return m.verifyIMContainerWithLegacyTmpfs(ctx, session, key, item, policy, false)
}

// EffectiveIMWorkspaceTmpfsBytes returns the bounded /workspace tmpfs size
// configured on this manager for IM containers.
func (m *SessionBoundManager) EffectiveIMWorkspaceTmpfsBytes() int64 {
	if m == nil || m.config == nil {
		return DefaultIMWorkspaceTmpfsBytes
	}
	return EffectiveIMWorkspaceTmpfsBytes(m.config.DockerWorkspaceTmpfsBytes, m.config.DockerMemoryBytes)
}

func (m *SessionBoundManager) verifyIMContainerWithLegacyTmpfs(
	ctx context.Context, session, key SessionSandboxKey, item *imContainer, policy string, allowLegacyTmpfs bool,
) error {
	if item.policy == "" || item.policy != policy || item.binding.TemplateID != m.config.DockerImage {
		return types.ErrIMSandboxDenied
	}
	img, err := m.dockerClient.api.ImageInspect(ctx, m.config.DockerImage)
	if err != nil {
		return fmt.Errorf("octo sandbox: inspect clean image: %w", err)
	}
	if err = verifyIMDockerContainerForTmpfs(
		item.actual, img.InspectResponse, item.binding, key, m.config.DockerImage, policy,
		m.EffectiveIMWorkspaceTmpfsBytes(), allowLegacyTmpfs,
	); err != nil {
		return err
	}
	if m.imDiskVerifier != nil {
		err = m.imDiskVerifier.VerifyIMSandboxDisk(ctx, session.TenantID, session.SessionID, item.binding.ConfigID, item.actual)
		if err != nil {
			return fmt.Errorf("%w: %v", ErrIMDiskLimitUnavailable, err)
		}
	}
	return nil
}
