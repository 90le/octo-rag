package agent

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/agent/compaction"
	"github.com/Tencent/WeKnora/internal/models/api"
	"github.com/Tencent/WeKnora/internal/types"
)

// This clock belongs to one startup/stream, not the group deadline. The
// provider request has already settled during a team retry delay, so the
// watchdog must neither report a stall nor give the next request less time.
type providerIdleClockKey struct{}

// Tool argument updates are cumulative. Repeated metadata, empty tool
// notifications, source annotations and usage counters do not extend a lease.
type providerStreamProgress struct {
	argumentBytes int
	fileBytes     int64
}

func (p *providerStreamProgress) observe(chunk types.StreamResponse) bool {
	if chunk.Content != "" && (chunk.ResponseType == types.ResponseTypeAnswer || chunk.ResponseType == types.ResponseTypeThinking) {
		if src := chunk.Data["source"]; src == nil || src == "thinking_tool" {
			return true
		}
	}
	size := 0
	for _, call := range chunk.ToolCalls {
		size += len(call.Function.Arguments)
	}
	if size > p.argumentBytes {
		p.argumentBytes = size
		return true
	}
	if chunk.ResponseType != types.ResponseTypeToolCall {
		return false
	}
	args, _ := chunk.Data["arguments"].(map[string]any)
	var n int64
	switch v := args["bytes"].(type) {
	case int:
		n = int64(v)
	case int64:
		n = v
	}
	if n <= p.fileBytes {
		return false
	}
	p.fileBytes = n
	return true
}

// An error message is not proof that the model rejected the context.
// Only request-shape statuses can justify the one-shot compaction retry.
func providerOverflow(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var response *api.HTTPError
	if errors.As(err, &response) {
		switch response.StatusCode {
		case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
			if response.RetryAfter() > 0 {
				return false
			}
		default:
			return false
		}
	} else if permanentProviderFailure(err) {
		return false
	}
	return compaction.IsOverflowError(err)
}

// HTTP status wins over incidental numbers in the diagnostic. Some gateways
// use HTTP 429 for exhausted billing quotas that cannot recover by waiting.
func permanentProviderFailure(err error) bool {
	if err == nil {
		return false
	}
	var rejected *api.RejectedError
	if errors.As(err, &rejected) || errors.Is(err, context.Canceled) {
		return true
	}
	var response *api.HTTPError
	if errors.As(err, &response) {
		switch response.StatusCode {
		case http.StatusTooManyRequests:
			var body struct{ Error struct{ Code, Type string } }
			if json.Unmarshal([]byte(response.Body), &body) == nil {
				for _, v := range []string{body.Error.Code, body.Error.Type} {
					switch v {
					case "insufficient_quota", "billing_hard_limit_reached", "invalid_api_key":
						return true
					}
				}
			}
			return false
		case http.StatusRequestTimeout, http.StatusInternalServerError, http.StatusBadGateway,
			http.StatusServiceUnavailable, http.StatusGatewayTimeout, 529:
			return false
		default:
			return true
		}
	}
	// A stream error chunk has no status/header fields. Reject known
	// permanent causes before the legacy transient substring classifier.
	message := strings.ToLower(err.Error())
	for _, marker := range []string{"insufficient_quota", "invalid api key", "invalid_api_key", "permission denied", "unauthorized", "forbidden"} {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

func retryProvider(err error) bool {
	return isTransientError(err) && !permanentProviderFailure(err)
}

// providerRetryDelay leaves the caller's existing retry count intact. A
// provider's longer cooldown must not be shortened to the silent-wait cap.
func providerRetryDelay(err error, attempt int) (time.Duration, bool) {
	if attempt < 1 || attempt > 3 || !retryProvider(err) {
		return 0, false
	}
	var response *api.HTTPError
	if errors.As(err, &response) && response.RetryAfter() > maxLLMRetryAfter {
		return 0, false
	}
	base := time.Second << (attempt - 1)
	floor := max(base, llmRetryDelay(err, attempt))
	// Positive-only jitter avoids synchronizing workers at a shared reset.
	return min(maxLLMRetryAfter, floor+rand.N(base/4)), true
}

// waitProviderRetry is only called by the two existing, mutually exclusive
// retry loops. It never opens another stream or reserves a model attempt.
func (e *AgentEngine) waitProviderRetry(ctx context.Context, delay time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	clock, _ := ctx.Value(providerIdleClockKey{}).(*atomic.Int64)
	if clock != nil {
		clock.Store(0)
		defer func() { clock.Store(time.Now().UnixNano()) }()
	}
	if err := collaboration.WaitProviderRetry(ctx, delay); err != nil {
		return err
	}
	return e.recheckContext(ctx)
}
