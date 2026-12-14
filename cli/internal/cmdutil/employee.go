package cmdutil

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/cli/internal/identity"
	sdk "github.com/Tencent/WeKnora/client"
)

// EmployeeMode uses a short-lived signed subject issued by the configured
// workspace. No credentials are stored in a profile or passed as arguments.
func EmployeeMode() bool { return identity.Env("EXTERNAL_USER_TOKEN") != "" }

func employeeClient() (*sdk.Client, error) {
	host := strings.TrimSpace(identity.Env("HOST"))
	key := strings.TrimSpace(identity.Env("API_KEY"))
	token := strings.TrimSpace(identity.Env("EXTERNAL_USER_TOKEN"))
	u, err := url.Parse(host)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || (u.Path != "" && u.Path != "/") || u.RawPath != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, NewError(CodeInputInvalidArgument, "employee retrieval requires an explicit HTTPS server origin")
	}
	if key == "" || token == "" || strings.ContainsAny(key+token, "\r\n") || identity.Env("TOKEN") != "" || identity.Env("PROFILE") != "" {
		return nil, NewError(CodeInputInvalidArgument, "employee retrieval requires one API key and one signed identity without a profile or bearer token")
	}
	rt := employeeTransport{scheme: u.Scheme, host: u.Host, key: key, token: token, tools: employeeTools()}
	opts := []sdk.ClientOption{sdk.WithTransport(rt)}
	if rt.tools["expert_ask"] || rt.tools["team_delegate"] {
		// The server allows 90 seconds for a synchronous submission.
		opts = append(opts, sdk.WithTimeout(100*time.Second))
	}
	return sdk.NewClient(u.Scheme+"://"+u.Host, opts...), nil
}

type employeeTransport struct {
	scheme, host, key, token string
	tools                    map[string]bool
}

func (rt employeeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	discover := req.Method == http.MethodGet && req.URL.Path == "/api/v1/knowledge-bases"
	search := req.Method == http.MethodPost && req.URL.Path == "/api/v1/knowledge-search"
	if (!discover && !search && !rt.tools[employeeOperation(req.Method, req.URL.Path)]) || req.Response != nil || req.URL.Scheme != rt.scheme || req.URL.Host != rt.host || req.Host != rt.host ||
		req.URL.User != nil || req.URL.RawPath != "" || req.URL.RawQuery != "" || req.URL.ForceQuery || req.URL.Fragment != "" || req.Header.Get("Authorization") != "" || req.Header.Get("X-Tenant-ID") != "" {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, errors.New("employee retrieval refused an unapproved destination or operation")
	}
	// Attach credentials only to this validated request. Never copy them
	// onto the SDK request, redirect targets, or caller-visible errors.
	signed := req.Clone(req.Context())
	signed.Header.Set("X-API-Key", rt.key)
	signed.Header.Set("X-External-User-Token", rt.token)
	resp, err := http.DefaultTransport.RoundTrip(signed)
	if err != nil {
		return nil, errors.New("employee retrieval request failed")
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_ = resp.Body.Close()
		resp.Body = io.NopCloser(strings.NewReader("{}"))
		resp.ContentLength = 2
		resp.Header.Del("Location")
	}
	resp.Request = req
	return resp, nil
}

type hybridReader interface {
	HybridSearch(context.Context, string, *sdk.SearchParams, ...sdk.ResourceURLOptions) ([]*sdk.SearchResult, error)
}

// SearchChunks preserves the existing hybrid-search contract for profiles.
// The employee path uses the server's narrower search-only endpoint.
func SearchChunks(ctx context.Context, svc hybridReader, kbID string, p *sdk.SearchParams) ([]*sdk.SearchResult, error) {
	if !EmployeeMode() {
		return svc.HybridSearch(ctx, kbID, p)
	}
	if p == nil || p.MatchCount < 1 || p.MatchCount > 200 {
		return nil, NewError(CodeInputInvalidArgument, "employee retrieval requires a limit in 1..200")
	}
	c, ok := svc.(*sdk.Client)
	if !ok || strings.TrimSpace(kbID) == "" || len(p.KnowledgeIDs) != 0 || len(p.KnowledgeBaseIDs) != 0 || len(p.TagIDs) != 0 {
		return nil, NewError(CodeAuthForbidden, "employee retrieval requires one knowledge base and no document or tag filters")
	}
	rerank := false
	return c.SearchKnowledge(ctx, &sdk.SearchKnowledgeRequest{
		Query: p.QueryText, KnowledgeBaseIDs: []string{kbID}, MatchCount: p.MatchCount,
		VectorThreshold: &p.VectorThreshold, KeywordThreshold: &p.KeywordThreshold,
		DisableKeywordsMatch: p.DisableKeywordsMatch, DisableVectorMatch: p.DisableVectorMatch,
		Rerank: &sdk.RerankOptions{Enabled: &rerank},
	})
}
