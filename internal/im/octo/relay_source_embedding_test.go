package octo

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

type sourceEmbeddingProbe struct{ calls atomic.Int32 }

func (probe *sourceEmbeddingProbe) BatchEmbed(context.Context, []string) ([][]float32, error) {
	probe.calls.Add(1)
	return nil, errors.New("unavailable")
}

func TestRelaySourceLocalEmbeddingFallback(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	var probe sourceEmbeddingProbe
	for _, sample := range []struct {
		id, q string
		calls int32
	}{
		{"41", "仅查本地 如何同步", 0},
		{"42", "不同媒体的曝光指标如何去重", 1},
	} {
		in := f.question(t, sample.id, "alice", sample.q)
		in.Embedder = &probe
		handled, err := f.run(t, in)
		require.NoError(t, err)
		require.False(t, handled)
		require.Equal(t, sample.calls, probe.calls.Load())
		require.Zero(t, f.asks.Load())
		require.Zero(t, f.creates.Load())
	}
}
