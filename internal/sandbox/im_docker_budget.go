package sandbox

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/moby/moby/client"
)

// IMMaxDockerOutputBytes bounds explicit Docker reads including project file verification data.
const IMMaxDockerOutputBytes = 110 << 20

// imDockerOutputMaxBytes returns the maximum allowed Docker stream read ceiling
// for ctx. Defaults to IMMaxDockerOutputBytes (110 MiB) and scales only when
// server-trusted IMProjectLimits allow larger project files.
func imDockerOutputMaxBytes(ctx context.Context) int64 {
	limit := int64(IMMaxDockerOutputBytes)
	if limits, ok := types.IMProjectLimitsFromContext(ctx); ok && limits.MaxFileBytes > 0 {
		if needed := limits.MaxFileBytes + (10 << 20); needed > limit {
			limit = min(needed, MaxIMWorkspaceTmpfsBytes)
		}
	}
	return limit
}

// WithIMDockerOutputLimit raises the IM-only raw Docker stream ceiling for an
// explicitly bounded file read. The provider must still enforce its own
// decoded output limit. Strict helpers default to IMMaxOutputBytes.
func WithIMDockerOutputLimit(ctx context.Context, limit int64) (context.Context, error) {
	if limit <= 0 || limit > imDockerOutputMaxBytes(ctx) {
		return nil, errors.New("octo sandbox: invalid Docker stream limit")
	}
	return context.WithValue(ctx, imDockerOutputLimitKey{}, limit), nil
}

type imDockerOutputLimitKey struct{}

const (
	imCommandDrainLimit = 16 << 20
	imTruncationMarker  = "\n[output truncated]\n"
)

// Keep the first half and a circular tail. Even one-byte writes after
// overflow cost constant time. Include the marker within the capture limit.
type imCommandWriter struct {
	head, tail []byte
	next       int
	truncated  bool
}

func (w *imCommandWriter) Write(data []byte) (int, error) {
	const half = IMMaxOutputBytes / 4
	n := len(data)
	if len(w.head) < half {
		take := min(half-len(w.head), len(data))
		w.head = append(w.head, data[:take]...)
		data = data[take:]
	}
	if len(w.tail) < half {
		take := min(half-len(w.tail), len(data))
		w.tail = append(w.tail, data[:take]...)
		data = data[take:]
	}
	if len(data) > 0 {
		w.truncated = true
		if len(data) >= half {
			data = data[len(data)-half:]
		}
		k := copy(w.tail[w.next:], data)
		copy(w.tail, data[k:])
		w.next = (w.next + len(data)) % half
	}
	return n, nil
}

func (w *imCommandWriter) String() string {
	if !w.truncated {
		return string(w.head) + string(w.tail)
	}
	// A partial rune at the cut would make the shell tool classify
	// the entire stream as binary. Only trim bytes adjacent to the cut.
	head := w.head[:len(w.head)-len(imTruncationMarker)]
	tail := string(w.tail[w.next:]) + string(w.tail[:w.next])
	for i := 1; i < utf8.UTFMax; i++ {
		if !utf8.FullRune(head[len(head)-i:]) {
			head = head[:len(head)-i]
			break
		}
	}
	for i := 1; i < utf8.UTFMax && !utf8.RuneStart(tail[0]); i++ {
		tail = tail[1:]
	}
	return string(head) + imTruncationMarker + tail
}

type imLimitedDockerEngine struct {
	dockerEngineAPI
	workspaceTmpfsBytes int64
}

// Applied only to a freshly resolved IM adapter. Keep the daemon's admission
// queue, but never reclaim Web containers while waiting for capacity.
func (c *DockerRemoteClient) restrictToIM() {
	c.api = &imLimitedDockerEngine{
		dockerEngineAPI:     c.api,
		workspaceTmpfsBytes: EffectiveIMWorkspaceTmpfsBytes(c.settings.WorkspaceTmpfsBytes, c.settings.MemoryBytes),
	}
	c.sweeper = nil
}

const (
	imWorkspaceTmpfsPrefix = "rw,nosuid,nodev,size="
	imWorkspaceTmpfsSuffix = ",mode=1777"
	imWorkspaceTmpfs       = "rw,nosuid,nodev,size=536870912,mode=1777"
	imLegacyWorkspaceTmpfs = "rw,nosuid,nodev,size=268435456,mode=1777"
	imTmpTmpfs             = "rw,nosuid,nodev,size=268435456,mode=1777"
)

func formatIMWorkspaceTmpfs(sizeBytes int64) string {
	if sizeBytes <= 0 {
		sizeBytes = DefaultIMWorkspaceTmpfsBytes
	}
	return fmt.Sprintf("%s%d%s", imWorkspaceTmpfsPrefix, sizeBytes, imWorkspaceTmpfsSuffix)
}

func parseIMWorkspaceTmpfsSize(opt string) (int64, bool) {
	if !strings.HasPrefix(opt, imWorkspaceTmpfsPrefix) || !strings.HasSuffix(opt, imWorkspaceTmpfsSuffix) {
		return 0, false
	}
	raw := opt[len(imWorkspaceTmpfsPrefix) : len(opt)-len(imWorkspaceTmpfsSuffix)]
	if raw == "" || raw[0] < '1' || raw[0] > '9' {
		return 0, false
	}
	size, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || size <= 0 || strconv.FormatInt(size, 10) != raw {
		return 0, false
	}
	return size, true
}

// IM commands do not need the generic installer capabilities. Never grant
// them back after CapDrop=ALL, even when the selected Docker config would.
func (e *imLimitedDockerEngine) ContainerCreate(
	ctx context.Context,
	options client.ContainerCreateOptions,
) (client.ContainerCreateResult, error) {
	if options.HostConfig == nil {
		return client.ContainerCreateResult{}, errors.New("octo sandbox: Docker host config unavailable")
	}
	host := *options.HostConfig
	host.CapAdd = nil
	// Do not change the host configuration shared with non-IM sessions.
	// All writable workspace data is ephemeral and subject to memory limits.
	host.ReadonlyRootfs = true
	host.Tmpfs = map[string]string{
		SessionWorkspaceRoot: formatIMWorkspaceTmpfs(e.workspaceTmpfsBytes),
		"/tmp":               imTmpTmpfs,
	}
	host.ShmSize = 64 << 20
	options.HostConfig = &host
	return e.dockerEngineAPI.ContainerCreate(ctx, options)
}

// An audited image ID must already be present on the selected daemon; IM
// never pulls a substitute image from a registry.
func (e *imLimitedDockerEngine) ImagePull(
	context.Context,
	string,
	client.ImagePullOptions,
) (client.ImagePullResponse, error) {
	return nil, errors.New("octo sandbox: audited image is absent on the selected Docker daemon")
}

func (e *imLimitedDockerEngine) ExecAttach(
	ctx context.Context,
	id string,
	options client.ExecAttachOptions,
) (client.ExecAttachResult, error) {
	result, err := e.dockerEngineAPI.ExecAttach(ctx, id, options)
	if err != nil {
		return result, err
	}
	limit := int64(IMMaxOutputBytes)
	if explicit, ok := ctx.Value(imDockerOutputLimitKey{}).(int64); ok && explicit > 0 && explicit <= imDockerOutputMaxBytes(ctx) {
		limit = explicit
	}
	// Account for Docker's 8-byte multiplex frame headers across small pipe
	// reads (e.g. 4 KiB chunks at 100 MiB = ~200 KiB); exhausting this limit
	// is an error, never a successful truncated result.
	framingSlack := max(int64(64*1024), limit/512)
	result.Reader = bufio.NewReader(&imBudgetReader{inner: result.Reader, remaining: limit + framingSlack})
	return result, nil
}

type imBudgetReader struct {
	inner     io.Reader
	remaining int64
}

func (r *imBudgetReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining <= 0 {
		var probe [1]byte
		n, err := r.inner.Read(probe[:])
		if n > 0 {
			return 0, errors.New("octo sandbox: Docker stream exceeded limit")
		}
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		p = p[:int(r.remaining)]
	}
	n, err := r.inner.Read(p)
	r.remaining -= int64(n)
	return n, err
}
