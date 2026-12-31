package octo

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

	"github.com/Tencent/WeKnora/internal/im/octo/wire"
	"github.com/Tencent/WeKnora/internal/octointegration"
)

var errRelayConnection = errors.New("octo connection failed")

const apiBase = "https://im.deepminer.com.cn/api"

type apiClient struct {
	token        string
	base         string
	http         *http.Client
	readBackoffs []time.Duration
}

func newAPITransport() *http.Transport {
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

func newAPI(token string) (*apiClient, error) {
	if !strings.HasPrefix(token, "bf_") || strings.ContainsAny(token, " \r\n\t") || len(token) > 512 {
		return nil, errors.New("invalid Octo Bot credential")
	}
	return &apiClient{
		token: token,
		base:  apiBase,
		http: &http.Client{
			Timeout:       20 * time.Second,
			Transport:     newAPITransport(),
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}, nil
}

func (c *apiClient) post(ctx context.Context, path string, body any, out any) error {
	return c.request(ctx, http.MethodPost, path, body, out)
}

var pureReadBackoffs = []time.Duration{80 * time.Millisecond, 240 * time.Millisecond, 600 * time.Millisecond}

func isPureReadRequest(method, path string) bool {
	if method == http.MethodGet {
		return true
	}
	if method != http.MethodPost {
		return false
	}
	switch path {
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

func isRetryableReadError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	var status *apiStatusError
	if errors.As(err, &status) {
		switch status.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			return true
		}
		return false // Zero retry on 401/403 or other non-transient statuses.
	}
	if errors.Is(err, errRelayConnection) || errors.Is(err, errAPIUnavailable) ||
		errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func jitteredDelay(base time.Duration) time.Duration {
	if base <= 0 {
		return 0
	}
	spread := int64(base / 4)
	if spread <= 0 {
		return base
	}
	return base + time.Duration(rand.Int64N(2*spread)-spread)
}

func (c *apiClient) cacheIdentity() string {
	if c == nil || c.token == "" {
		return fmt.Sprintf("anon:%p", c)
	}
	sum := sha256.Sum256([]byte(c.token))
	return hex.EncodeToString(sum[:])
}

func cacheableRelayGETGroup(method, path string) (groupID string, ok bool) {
	if method != http.MethodGet || strings.Contains(path, "?") {
		return "", false
	}
	rest, hasPrefix := strings.CutPrefix(path, "/v1/bot/groups/")
	if !hasPrefix || rest == "" {
		return "", false
	}
	parts := strings.Split(rest, "/")
	if parts[0] == "" {
		return "", false
	}
	switch len(parts) {
	case 1:
		return parts[0], true
	case 2:
		if parts[1] == "members" {
			return parts[0], true
		}
	case 3:
		if parts[1] == "threads" && relayChild(parts[2]) {
			return parts[0], true
		}
	case 4:
		if parts[1] == "threads" && parts[3] == "members" {
			return parts[0], true
		}
	}
	return "", false
}

func (c *apiClient) request(ctx context.Context, method, path string, body any, out any) error {
	var payload []byte
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		payload = b
	}
	groupID, cacheable := cacheableRelayGETGroup(method, path)
	if cacheable {
		if cache, fresh, boundaryID := turnAuthCacheFromContextWithBoundary(ctx); cache != nil {
			botKey := c.cacheIdentity()
			if !fresh && boundaryID == 0 {
				if cached, ok := cache.getHTTPResponse(botKey, method, path); ok {
					return decodeAPIResponse(cached.status, cached.headers, cached.body, out)
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				res, err, _ := cache.sf.Do("http:"+httpCacheKey(botKey, method, path), func() (any, error) {
					if cached, ok := cache.getHTTPResponse(botKey, method, path); ok {
						return cached, nil
					}
					raw, statusCode, headers, reqErr := c.requestWithRetry(ctx, method, path, payload, true)
					if reqErr != nil {
						cache.evictHTTPResponse(botKey, method, path)
						return cachedHTTPResponse{}, reqErr
					}
					cache.setHTTPResponse(botKey, method, path, statusCode, headers, raw, 0)
					return cachedHTTPResponse{
						status:  statusCode,
						headers: headers.Clone(),
						body:    raw,
					}, nil
				})
				if err != nil {
					return err
				}
				cached := res.(cachedHTTPResponse)
				return decodeAPIResponse(cached.status, cached.headers.Clone(), cached.body, out)
			}
			if !fresh && boundaryID != 0 {
				if cached, ok := cache.getHTTPResponseForBoundary(botKey, method, path, boundaryID); ok {
					return decodeAPIResponse(cached.status, cached.headers, cached.body, out)
				}
				if ctx.Err() != nil {
					return ctx.Err()
				}
				sfKey := "http-b:" + strconv.FormatUint(boundaryID, 10) + ":" + httpCacheKey(botKey, method, path)
				res, err, _ := cache.sf.Do(sfKey, func() (any, error) {
					if cached, ok := cache.getHTTPResponseForBoundary(botKey, method, path, boundaryID); ok {
						return cached, nil
					}
					raw, statusCode, headers, reqErr := c.requestWithRetry(ctx, method, path, payload, true)
					if reqErr != nil {
						cache.evictHTTPResponse(botKey, method, path)
						cache.evictGroup(botKey, groupID)
						return cachedHTTPResponse{}, reqErr
					}
					cache.setHTTPResponse(botKey, method, path, statusCode, headers, raw, boundaryID)
					return cachedHTTPResponse{
						status:  statusCode,
						headers: headers.Clone(),
						body:    raw,
					}, nil
				})
				if err != nil {
					return err
				}
				cached := res.(cachedHTTPResponse)
				return decodeAPIResponse(cached.status, cached.headers.Clone(), cached.body, out)
			}
			raw, statusCode, headers, err := c.requestWithRetry(ctx, method, path, payload, true)
			if err != nil {
				cache.evictHTTPResponse(botKey, method, path)
				cache.evictGroup(botKey, groupID)
				return err
			}
			cache.setHTTPResponse(botKey, method, path, statusCode, headers, raw, boundaryID)
			return decodeAPIResponse(statusCode, headers, raw, out)
		}
	}
	raw, statusCode, headers, err := c.requestWithRetry(ctx, method, path, payload, isPureReadRequest(method, path))
	if err != nil {
		return err
	}
	return decodeAPIResponse(statusCode, headers, raw, out)
}

func (c *apiClient) readBackoffSchedule() []time.Duration {
	if c != nil && c.readBackoffs != nil {
		return c.readBackoffs
	}
	return pureReadBackoffs
}

func (c *apiClient) requestWithRetry(ctx context.Context, method, path string, payload []byte, pureRead bool) ([]byte, int, http.Header, error) {
	var lastErr error
	backoffs := c.readBackoffSchedule()
	attempts := 1
	if pureRead {
		attempts += len(backoffs)
	}
	for attempt := 0; attempt < attempts; attempt++ {
		if attempt > 0 {
			delay := jitteredDelay(backoffs[attempt-1])
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, 0, nil, ctx.Err()
			case <-timer.C:
			}
		}
		raw, statusCode, headers, err := c.doRequestOnce(ctx, method, path, payload)
		if err != nil {
			lastErr = err
			if pureRead && ctx.Err() == nil && isRetryableReadError(err) && attempt+1 < attempts {
				continue
			}
			return nil, 0, nil, err
		}
		return raw, statusCode, headers, nil
	}
	return nil, 0, nil, lastErr
}

func (c *apiClient) doRequestOnce(ctx context.Context, method, path string, payload []byte) ([]byte, int, http.Header, error) {
	var reader io.Reader
	if payload != nil {
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return nil, 0, nil, errors.New("invalid Octo API request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var op *net.OpError
		if ctx.Err() == nil && errors.As(err, &op) && !op.Timeout() && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return nil, 0, nil, errors.Join(errAPIUnavailable, errRelayConnection)
		}
		return nil, 0, nil, errAPIUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Retain only specific, non-sensitive protocol codes and content-type
		// metadata. Never expose or log the raw response body.
		statusErr := &apiStatusError{
			Status:      resp.StatusCode,
			ContentType: strings.TrimSpace(resp.Header.Get("Content-Type")),
		}
		if resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusForbidden {
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
			if readErr == nil && len(body) > 0 {
				statusErr.BodyIsHTML = looksLikeHTML(body)
			}
			if readErr == nil && len(body) <= wire.MaxPacket {
				code, innerStatus := extractOfficialErrorCode(body)
				statusErr.OfficialCode = code
				if resp.StatusCode == http.StatusBadRequest {
					switch code {
					case "err.server.bot_api.file_type_unsupported":
						return nil, resp.StatusCode, resp.Header, errors.Join(statusErr, errUnsupportedFileType)
					case "err.server.bot_api.query_failed":
						if method == http.MethodGet && innerStatus == http.StatusInternalServerError {
							return nil, resp.StatusCode, resp.Header, errors.Join(statusErr, errRelayQueryFailed)
						}
					}
				}
			}
		}
		return nil, resp.StatusCode, resp.Header, statusErr
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
	// Only member-list probes may retry an interrupted response. Never
	// turn an uncertain write or an oversized response into a retry.
	if len(raw) <= wire.MaxPacket && method == http.MethodGet && strings.HasSuffix(path, "/members") && octointegration.IsTransientMembershipRead(err) {
		return nil, resp.StatusCode, resp.Header, errAPIUnavailable
	}
	if err != nil || len(raw) > wire.MaxPacket {
		return nil, resp.StatusCode, resp.Header, errors.New("invalid Octo API response")
	}
	return raw, resp.StatusCode, resp.Header.Clone(), nil
}

func decodeAPIResponse(statusCode int, headers http.Header, raw []byte, out any) error {
	if len(raw) == 0 {
		if out == nil {
			return nil
		}
		return errors.New("empty Octo API response")
	}
	if roster, strict := out.(*completeMembers); strict {
		// The native members endpoint returns one complete raw array. An
		// envelope or partial response requires a separate completeness proof.
		if statusCode != http.StatusOK || headers.Get("Link") != "" || headers.Get("Content-Range") != "" || headers.Get("X-Next-Page") != "" || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
			return errors.New("incomplete member response")
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("invalid member list")
		}
		if total := headers.Get("X-Total-Count"); total != "" && total != strconv.Itoa(len(*roster)) {
			return errors.New("incomplete member count")
		}
		return nil
	}
	var envelope map[string]json.RawMessage
	if !json.Valid(raw) {
		return errors.New("invalid Octo API JSON")
	}
	_ = json.Unmarshal(raw, &envelope) // Native member lists are raw arrays.
	if success, ok := envelope["success"]; ok && string(success) != "true" {
		return errors.New("Octo API rejected request")
	}
	if data, ok := envelope["data"]; ok {
		raw = data
	}
	if out != nil {
		if string(raw) == "null" || json.Unmarshal(raw, out) != nil {
			return errors.New("invalid Octo API result")
		}
	}
	return nil
}

type registration struct {
	Name     string `json:"name"`
	OwnerUID string `json:"owner_uid"`
	UID      string `json:"robot_id"`
	Token    string `json:"im_token"`
	WS       string `json:"ws_url"`
}

func (c *apiClient) register(ctx context.Context) (registration, error) {
	var result registration
	err := c.post(ctx, "/v1/bot/register", map[string]string{"agent_platform": "octo-rag", "plugin_version": "0.1.0"}, &result)
	if err == nil && (result.UID == "" || result.Token == "" || result.WS == "") {
		err = errors.New("incomplete Octo registration")
	}
	return result, err
}
