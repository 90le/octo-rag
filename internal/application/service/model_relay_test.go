package service

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/utils/ollama"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type relayKBRepo struct {
	interfaces.KnowledgeBaseRepository
	kb types.KnowledgeBase
}

func (r *relayKBRepo) GetKnowledgeBaseByIDAndTenant(context.Context, string, uint64) (*types.KnowledgeBase, error) {
	return &r.kb, nil
}

func TestLocalRelayEmbedder(t *testing.T) {
	var embeds, shows, other atomic.Int32
	var mode atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/show":
			shows.Add(1)
			switch mode.Load() {
			case 1:
				http.NotFound(w, r)
			case 2:
				_, _ = io.WriteString(w, `{"details":{"format":"gguf"},"remote_host":"cloud"}`)
			case 3:
				http.Redirect(w, r, "/target", http.StatusTemporaryRedirect)
			default:
				_, _ = io.WriteString(w, `{"details":{"format":"gguf"}}`)
			}
		case "/api/embed":
			embeds.Add(1)
			_, _ = io.WriteString(w, `{"embeddings":[[1,0],[0,1]]}`)
		default:
			other.Add(1)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	t.Setenv("OLLAMA_BASE_URL", server.URL)
	local, err := ollama.GetOllamaService()
	require.NoError(t, err)
	repo := &stubModelRepoForDelete{model: &types.Model{ID: "model", Name: "example", TenantID: 1, Source: types.ModelSourceLocal, Status: types.ModelStatusActive, Type: types.ModelTypeEmbedding}}
	kbs := &relayKBRepo{kb: types.KnowledgeBase{ID: "kb", TenantID: 1, EmbeddingModelID: "model"}}
	service := modelService{kbRepo: kbs, repo: repo, ollamaService: local}
	ctx := context.WithValue(t.Context(), types.TenantIDContextKey, uint64(1))
	ctx = types.WithPrincipalAuthSource(ctx, types.AuthSourceIM)
	ctx = types.WithIMKnowledgeScope(ctx, []string{"kb"})
	ids := []string{"kb"}
	_, err = service.LocalRelayEmbedder(ctx, ids)
	require.Error(t, err)
	var denied bool
	ctx = types.WithChannelCollaboration(ctx, &types.ChannelCollaboration{TenantID: 1, Platform: "octo", Reauthorize: func(context.Context) error {
		if denied {
			return ErrModelNotFound
		}
		return nil
	}})
	_, err = service.LocalRelayEmbedder(ctx, []string{"other"})
	require.Error(t, err)
	embed, err := service.LocalRelayEmbedder(ctx, ids)
	require.NoError(t, err)
	input := []string{"test", "example"}
	got, err := embed(ctx, input)
	require.NoError(t, err)
	require.Len(t, got, 2)
	for i := int32(1); i <= 3; i++ {
		mode.Store(i)
		_, err = embed(ctx, input)
		require.Error(t, err)
	}
	require.EqualValues(t, 4, shows.Load())
	mode.Store(0)
	denied = true
	_, err = embed(ctx, input)
	require.Error(t, err)
	denied = false
	repo.model.Source = types.ModelSourceRemote
	_, err = embed(ctx, input)
	require.Error(t, err)
	repo.model.Source = types.ModelSourceLocal
	repo.model.Name = "replacement"
	_, err = embed(ctx, input)
	require.Error(t, err)
	repo.model.TenantID = 2
	_, err = service.LocalRelayEmbedder(ctx, ids)
	require.Error(t, err)
	require.EqualValues(t, 4, shows.Load())
	require.EqualValues(t, 1, embeds.Load())
	require.Zero(t, other.Load())
}
