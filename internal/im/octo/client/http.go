// Package client provides the HTTP/2 Keep-Alive transport, structured REST
// request/retry/decode helpers, status errors, and generic bounded LRU TTL
// cache + singleflight primitives for the Octo Bot API.
package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im/octo/format"
	"github.com/Tencent/WeKnora/internal/im/octo/wire"
)

// DefaultBaseURL is the production Octo Bot REST API origin.
const DefaultBaseURL = "https://im.deepminer.com.cn/api"

// DefaultReadBackoffs defines the default jittered retry schedule for pure-read
// endpoints experiencing transient network or 429/502/503/504 errors.
var DefaultReadBackoffs = []time.Duration{
	80 * time.Millisecond,
	240 * time.Millisecond,
	600 * time.Millisecond,
}

// NewTransport constructs an HTTP/2 Keep-Alive transport tuned for Octo Bot API
// reuse without following redirects.
func NewTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		MaxConnsPerHost:       64,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
}

// NewHTTPClient builds an http.Client backed by NewTransport that never follows
// HTTP redirects.
func NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	return &http.Client{
		Timeout:       timeout,
		Transport:     NewTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// IsPureReadRequest reports whether the given HTTP method and Bot API path are
// strictly side-effect-free reads eligible for transient retry.
func IsPureReadRequest(method, reqPath string) bool {
	if method == http.MethodGet {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	switch reqPath {
	case "/v1/bot/messages/sync",
		"/v1/bot/messages/_search",
		"/v1/bot/messages/_search_around",
		"/v1/bot/messages/_search_files",
		"/v1/bot/messages/_search_media":
		return true
	default:
		return false
	}
}

// IsRetryableReadError reports whether err is a transient read failure eligible
// for bounded retry. HTTP 401/403 and context cancellation are never retried.
func IsRetryableReadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var status *StatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false
	}
	if errors.Is(err, ErrRelayConnection) || errors.Is(err, ErrAPIUnavailable) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// JitteredDelay applies ±25% uniform jitter around base.
func JitteredDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	spread := int64(base / 4)
	if spread <= 0 {
		return base
	}
	return base + time.Duration(rand.Int64N(2*spread)-spread)
}

// API performs authenticated REST requests against the Octo Bot API.
type API struct {
	Token                  string
	Base                   string
	HTTP                   *http.Client
	ReadBackoffs           []time.Duration
	IsTransientBodyReadErr func(method, reqPath string, err error) bool
}

// NewAPI validates botToken and returns a configured API transport client.
func NewAPI(botToken string) (*API, error) {
	if !strings.HasPrefix(botToken, "bf_") || strings.ContainsAny(botToken, " \r\n\t") || len(botToken) > 512 {
		return nil, errors.New("invalid octo bot credential")
	}
	return &API{
		Token: botToken,
		Base:  DefaultBaseURL,
		HTTP:  NewHTTPClient(20 * time.Second),
	}, nil
}

// CacheIdentity returns a non-reversible SHA-256 fingerprint of the credential
// suitable for partitioning in-memory caches without retaining raw tokens.
func (a *API) CacheIdentity() string {
	if a == nil || a.Token == "" {
		return fmt.Sprintf("anon:%p", a)
	}
	sum := sha256.Sum256([]byte(a.Token))
	return hex.EncodeToString(sum[:])
}

// ReadBackoffSchedule returns the configured retry backoff schedule.
func (a *API) ReadBackoffSchedule() []time.Duration {
	if a != nil && a.ReadBackoffs != nil {
		return a.ReadBackoffs
	}
	return DefaultReadBackoffs
}

// DoWithRetry executes an HTTP request and retries transient failures ONLY when
// pureRead is true. Writes are always executed at most once.
func (a *API) DoWithRetry(
	ctx context.Context,
	method, reqPath string,
	payload []byte,
	pureRead bool,
) ([]byte, int, http.Header, error) {
	var lastErr error
	backoffs := a.ReadBackoffSchedule()
	attempts := 1
	if pureRead {
		attempts += len(backoffs)
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delay := JitteredDelay(backoffs[attempt-1])
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, 0, nil, ctx.Err()
			case <-timer.C:
			}
		}
		raw, statusCode, headers, err := a.DoOnce(ctx, method, reqPath, payload)
		if err != nil {
			lastErr = err
			if pureRead && ctx.Err() == nil && IsRetryableReadError(err) && attempt+1 < attempts {
				continue
			}
			return nil, 0, nil, err
		}
		return raw, statusCode, headers, nil
	}
	return nil, 0, nil, lastErr
}

// DoOnce executes a single bounded authenticated HTTP request and classifies
// non-2xx statuses into StatusError without leaking raw response bodies.
func (a *API) DoOnce(
	ctx context.Context,
	method, reqPath string,
	payload []byte,
) ([]byte, int, http.Header, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, a.Base+reqPath, reader)
	if err != nil {
		return nil, 0, nil, errors.New("invalid octo API request")
	}
	req.Header.Set("Authorization", "Bearer "+a.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.HTTP.Do(req)
	if err != nil {
		var op *net.OpError
		if ctx.Err() == nil && errors.As(err, &op) && !op.Timeout() &&
			!errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return nil, 0, nil, errors.Join(ErrAPIUnavailable, ErrRelayConnection)
		}
		return nil, 0, nil, ErrAPIUnavailable
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		statusErr := &StatusError{
			Status:      resp.StatusCode,
			ContentType: strings.TrimSpace(resp.Header.Get("Content-Type")),
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
			if readErr == nil && len(body) > 0 {
				statusErr.BodyIsHTML = format.LooksLikeHTML(body)
			}
			if readErr == nil && len(body) <= wire.MaxPacket {
				code, innerStatus := format.ExtractOfficialErrorCode(body)
				statusErr.OfficialCode = code
				if resp.StatusCode == http.StatusBadRequest {
					switch code {
					case "err.server.bot_api.file_type_unsupported":
						return nil, resp.StatusCode, resp.Header, errors.Join(statusErr, ErrUnsupportedFileType)
					case "err.server.bot_api.query_failed":
						if method == http.MethodGet && innerStatus == http.StatusInternalServerError {
							return nil, resp.StatusCode, resp.Header, errors.Join(statusErr, ErrRelayQueryFailed)
						}
					}
				}
			}
		}
		return nil, resp.StatusCode, resp.Header, statusErr
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
	if len(raw) <= wire.MaxPacket && a.IsTransientBodyReadErr != nil && a.IsTransientBodyReadErr(method, reqPath, err) {
		return nil, resp.StatusCode, resp.Header, ErrAPIUnavailable
	}
	if err != nil || len(raw) > wire.MaxPacket {
		return nil, resp.StatusCode, resp.Header, errors.New("invalid octo API response")
	}
	return raw, resp.StatusCode, resp.Header.Clone(), nil
}

// DecodeEnvelope decodes a standard Octo JSON response (raw value or
// {"success":true,"data":...} envelope) into out.
func DecodeEnvelope(raw []byte, out any) error {
	if len(raw) == 0 {
		if out == nil {
			return nil
		}
		return errors.New("empty octo API response")
	}
	var envelope map[string]json.RawMessage
	if !json.Valid(raw) {
		return errors.New("invalid octo API JSON")
	}
	_ = json.Unmarshal(raw, &envelope)
	if success, ok := envelope["success"]; ok && string(success) != "true" {
		return errors.New("octo API rejected request")
	}
	if data, ok := envelope["data"]; ok {
		raw = data
	}
	if out != nil {
		if string(raw) == "null" || json.Unmarshal(raw, out) != nil {
			return errors.New("invalid octo API result")
		}
	}
	return nil
}

// ValidateStrictArrayHeaders enforces completeness invariants for raw array
// endpoints (e.g. group/thread member rosters) before unmarshaling.
func ValidateStrictArrayHeaders(statusCode int, headers http.Header, raw []byte) error {
	if statusCode != http.StatusOK || headers.Get("Link") != "" ||
		headers.Get("Content-Range") != "" || headers.Get("X-Next-Page") != "" ||
		!bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return errors.New("incomplete member response")
	}
	return nil
}

// ValidateStrictArrayCount checks the optional X-Total-Count header against the
// decoded slice length.
func ValidateStrictArrayCount(headers http.Header, count int) error {
	if total := headers.Get("X-Total-Count"); total != "" && total != strconv.Itoa(count) {
		return errors.New("incomplete member count")
	}
	return nil
}
