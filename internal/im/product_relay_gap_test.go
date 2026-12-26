package im

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestOctoProductRelayLocalGapUsesCurrentPublication(t *testing.T) {
	for _, tc := range []struct {
		name, metadata string
		gap            bool
	}{
		{"unknown", "", false},
		{"invalid_date", `{"expires_at":"maybe"}`, false},
		{"expired", `{"expires_at":"2001-01-01"}`, true},
		{"superseded", `{"superseded_by":"next"}`, true},
		{"current", `{"effective_status":"active"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, adapter := relayFixture(t)
			msg := f.input(t, "owner", "group", "Example")
			ref := &types.SearchResult{
				ID: "part", KnowledgeID: "used", KnowledgeBaseID: "kb", Content: "authorized",
				Metadata: map[string]string{"effective_status": "expired"},
			}
			f.service.sessionService = &readOnlyRelaySearch{f.sessions, ref}
			document := f.service.knowledgeService.(*octoCitationKnowledge).rows["used"]
			document.Metadata = types.JSON(tc.metadata)
			document.CustomMetadata = types.JSON(`{"effective_status":"expired"}`)
			db := f.service.db
			require.NoError(t, db.Exec("CREATE TABLE chunks (id TEXT PRIMARY KEY, tenant_id INTEGER, knowledge_base_id TEXT, knowledge_id TEXT, content TEXT, is_enabled BOOLEAN, deleted_at DATETIME)").Error)
			require.NoError(t, db.Exec("INSERT INTO chunks VALUES ('part',7,'kb','used','authorized',true,null)").Error)
			adapter.recover = func(ctx context.Context, in ProductRecoverRequest) (bool, string, error) {
				require.False(t, in.LocalGap(ctx))
				found, err := in.Local(types.WithRequireCompleteRetrieval(ctx))
				require.NoError(t, err)
				require.NotEmpty(t, found)
				require.Equal(t, tc.gap, in.LocalGap(ctx))
				if tc.gap {
					document.Metadata = types.JSON(`{"effective_status":"active"}`)
					require.ErrorIs(t, in.Recheck(ctx), ErrScopeDenied)
				}
				return true, "", nil
			}
			_, handled := relayRecoverDispatch(t, f, msg)
			require.True(t, handled)
			require.Empty(t, adapter.replies)
		})
	}
}
