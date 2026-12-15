package ollama

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/ollama/ollama/api"
)

var errRelayModel = errors.New("local relay model unavailable")

// EmbedInstalledLocal uses the configured service address without DNS,
// proxies, redirects, model downloads or cloud fallback. A relay can only
// submit data to an installed, local model after the final grant check.
func (s *OllamaService) EmbedInstalledLocal(ctx context.Context, model string, input []string, check func() error) ([][]float32, error) {
	if s == nil || check == nil || model == "" || len(input) == 0 || strings.Contains(strings.ToLower(model), "cloud") {
		return nil, errRelayModel
	}
	u, err := url.Parse(s.baseURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errRelayModel
	}
	host := u.Hostname()
	if host == "localhost" {
		host = "127.0.0.1"
	}
	if !net.ParseIP(host).IsLoopback() {
		return nil, errRelayModel
	}
	port := u.Port()
	if port == "" {
		return nil, errRelayModel
	}
	u.Host = net.JoinHostPort(host, port)
	transport := &http.Transport{DisableKeepAlives: true}
	client := api.NewClient(u, &http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error { return errRelayModel }})
	info, err := client.Show(ctx, &api.ShowRequest{Model: model})
	if err != nil || info == nil || info.RemoteHost != "" || info.RemoteModel != "" || info.Details.Format == "" || check() != nil {
		return nil, errRelayModel
	}
	truncate := false
	response, err := client.Embed(ctx, &api.EmbedRequest{Model: model, Input: input, Truncate: &truncate})
	if err != nil || response == nil || len(response.Embeddings) != len(input) {
		return nil, errRelayModel
	}
	return response.Embeddings, nil
}
