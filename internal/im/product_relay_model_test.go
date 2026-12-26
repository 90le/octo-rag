package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/models/chat"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type relayEntryModels struct {
	interfaces.ModelService
	row     types.Model
	tenants []uint64
	clients []string
}

func (m *relayEntryModels) GetModelByID(ctx context.Context, _ string) (*types.Model, error) {
	tenant, _ := types.TenantIDFromContext(ctx)
	m.tenants = append(m.tenants, tenant)
	return &m.row, nil
}

type (
	relayEntryBase interface{ chat.Chat }
	relayEntryChat struct{ relayEntryBase }
)

func (m *relayEntryModels) GetChatModel(_ context.Context, id string) (chat.Chat, error) {
	m.clients = append(m.clients, id)
	return &relayEntryChat{}, nil
}

func TestOctoProductRelayEntryModel(t *testing.T) {
	for _, tc := range []string{"entry", "missing", "wrong_tenant", "wrong_type", "disabled", "revoked", "cancelled"} {
		t.Run(tc, func(t *testing.T) {
			f, adapter := relayFixture(t)
			agent := f.service.agentService.(*stubIMAgentService).agent
			agent.Config.ModelID = "entry-model"
			models := &relayEntryModels{row: types.Model{ID: "entry-model", TenantID: 7, Type: types.ModelTypeKnowledgeQA}}
			f.service.ConfigureProductRelayModels(models)
			switch tc {
			case "missing":
				agent.Config.ModelID = ""
			case "wrong_tenant":
				models.row.TenantID = 9
			case "wrong_type":
				models.row.Type = types.ModelTypeEmbedding
			}
			var resolver func(context.Context) (chat.Chat, error)
			adapter.recover = func(_ context.Context, in ProductRecoverRequest) (bool, string, error) {
				require.Empty(t, models.tenants)
				resolver = in.Model
				// A worker cannot inject its own execution tenant.
				caller, cancel := context.WithCancel(context.WithValue(t.Context(), types.TenantIDContextKey, uint64(9)))
				defer cancel()
				switch tc {
				case "disabled":
					disabled := false
					agent.Config.AllowAsEntry = &disabled
				case "revoked":
					adapter.revoked.Store(true)
				case "cancelled":
					cancel()
				}
				model, err := resolver(caller)
				if tc == "entry" {
					require.NoError(t, err)
					require.NotNil(t, model)
					require.Equal(t, []uint64{7}, models.tenants)
					require.Equal(t, []string{"entry-model"}, models.clients)
				} else {
					require.ErrorIs(t, err, ErrScopeDenied)
					require.Nil(t, model)
					require.Empty(t, models.clients)
				}
				return true, "", nil
			}
			_, handled := relayRecoverDispatch(t, f, f.input(t, "owner", "group", "产品如何配置"))
			require.True(t, handled)
			require.NotNil(t, resolver)
			_, err := resolver(t.Context())
			require.ErrorIs(t, err, ErrScopeDenied)
		})
	}
}
