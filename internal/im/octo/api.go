package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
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
	token string
	base  string
	http  *http.Client
}

func newAPI(token string) (*apiClient, error) {
	if !strings.HasPrefix(token, "bf_") || strings.ContainsAny(token, " \r\n\t") || len(token) > 512 {
		return nil, errors.New("invalid Octo Bot credential")
	}
	return &apiClient{token: token, base: apiBase, http: &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}, nil
}

func (c *apiClient) post(ctx context.Context, path string, body any, out any) error {
	return c.request(ctx, http.MethodPost, path, body, out)
}

func (c *apiClient) request(ctx context.Context, method, path string, body any, out any) error {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, reader)
	if err != nil {
		return errors.New("invalid Octo API request")
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		var op *net.OpError
		if ctx.Err() == nil && errors.As(err, &op) && !op.Timeout() && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			return errors.Join(errAPIUnavailable, errRelayConnection)
		}
		return errAPIUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		// Retain only specific, non-sensitive protocol codes. Never expose the
		// response body, which can contain server or request details.
		if resp.StatusCode == http.StatusBadRequest {
			var envelope struct {
				Error struct {
					Code   string `json:"code"`
					Status int    `json:"http_status"`
				} `json:"error"`
			}
			body, readErr := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
			if readErr == nil && len(body) <= wire.MaxPacket && json.Unmarshal(body, &envelope) == nil {
				switch envelope.Error.Code {
				case "err.server.bot_api.file_type_unsupported":
					return errors.Join(&apiStatusError{Status: resp.StatusCode}, errUnsupportedFileType)
				case "err.server.bot_api.query_failed":
					if method == http.MethodGet && envelope.Error.Status == http.StatusInternalServerError {
						return errors.Join(&apiStatusError{Status: resp.StatusCode}, errRelayQueryFailed)
					}
				}
			}
		}
		return &apiStatusError{Status: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, wire.MaxPacket+1))
	// Only member-list probes may retry an interrupted response. Never
	// turn an uncertain write or an oversized response into a retry.
	if len(raw) <= wire.MaxPacket && method == http.MethodGet && strings.HasSuffix(path, "/members") && octointegration.IsTransientMembershipRead(err) {
		return errAPIUnavailable
	}
	if err != nil || len(raw) > wire.MaxPacket {
		return errors.New("invalid Octo API response")
	}
	if len(raw) == 0 {
		if out == nil {
			return nil
		}
		return errors.New("empty Octo API response")
	}
	if roster, strict := out.(*completeMembers); strict {
		// The native members endpoint returns one complete raw array. An
		// envelope or partial response requires a separate completeness proof.
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Link") != "" || resp.Header.Get("Content-Range") != "" || resp.Header.Get("X-Next-Page") != "" || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
			return errors.New("incomplete member response")
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return errors.New("invalid member list")
		}
		if total := resp.Header.Get("X-Total-Count"); total != "" && total != strconv.Itoa(len(*roster)) {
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
