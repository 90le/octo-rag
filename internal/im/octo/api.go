package octo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/im/octo/client"
	"github.com/Tencent/WeKnora/internal/octointegration"
)

var errRelayConnection = client.ErrRelayConnection

const apiBase = client.DefaultBaseURL

type apiClient struct {
	token        string
	base         string
	http         *http.Client
	readBackoffs []time.Duration
}

func newAPITransport() *http.Transport {
	return client.NewTransport()
}

func newAPI(token string) (*apiClient, error) {
	inner, err := client.NewAPI(token)
	if err != nil {
		return nil, err
	}
	return &apiClient{
		token: inner.Token,
		base:  inner.Base,
		http:  inner.HTTP,
	}, nil
}

func (c *apiClient) asClientAPI() *client.API {
	return &client.API{
		Token:        c.token,
		Base:         c.base,
		HTTP:         c.http,
		ReadBackoffs: c.readBackoffs,
		IsTransientBodyReadErr: func(method, reqPath string, err error) bool {
			return method == http.MethodGet &&
				strings.HasSuffix(reqPath, "/members") &&
				octointegration.IsTransientMembershipRead(err)
		},
	}
}

func (c *apiClient) post(ctx context.Context, path string, body any, out any) error {
	return c.request(ctx, http.MethodPost, path, body, out)
}

func isPureReadRequest(method, path string) bool {
	return client.IsPureReadRequest(method, path)
}

func (c *apiClient) cacheIdentity() string {
	if c == nil || c.token == "" {
		return fmt.Sprintf("anon:%p", c)
	}
	return c.asClientAPI().CacheIdentity()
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
	return c.asClientAPI().ReadBackoffSchedule()
}

func (c *apiClient) requestWithRetry(
	ctx context.Context,
	method, path string,
	payload []byte,
	pureRead bool,
) ([]byte, int, http.Header, error) {
	return c.asClientAPI().DoWithRetry(ctx, method, path, payload, pureRead)
}

func decodeAPIResponse(statusCode int, headers http.Header, raw []byte, out any) error {
	if len(raw) == 0 {
		if out == nil {
			return nil
		}
		return errors.New("empty octo API response")
	}
	if roster, strict := out.(*completeMembers); strict {
		if err := client.ValidateStrictArrayHeaders(statusCode, headers, raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("invalid member list")
		}
		return client.ValidateStrictArrayCount(headers, len(*roster))
	}
	return client.DecodeEnvelope(raw, out)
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
		err = errors.New("incomplete octo registration")
	}
	return result, err
}
