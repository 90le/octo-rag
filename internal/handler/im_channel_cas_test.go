package handler

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/im"
	"github.com/stretchr/testify/require"
)

func TestNonOctoIMChannelUpdateUsesRevisionCAS(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", testHandlerAESKey)
	const (
		tenant  = uint64(42)
		agentID = "agent-im-cas"
		channel = "cas-channel"
	)
	router, imSvc, db := setupIMHandlerTestEnv(t, tenant, agentID)
	updated := time.Date(2026, 12, 24, 12, 0, 0, 123456000, time.UTC)
	require.NoError(t, db.Exec(`INSERT INTO im_channels (
		id, tenant_id, agent_id, platform, name, enabled, mode, output_mode, locale,
		knowledge_base_id, bot_identity, session_mode, credentials, created_at, updated_at)
		VALUES (?, ?, ?, 'feishu', 'initial', 0, 'webhook', 'full', '', '', '', 'user', ?, ?, ?)`,
		channel, tenant, agentID, `{"app_id":"cli_cas","app_secret":"secret"}`, updated, updated).Error)
	revision := updated.UTC().Format(time.RFC3339Nano)

	stale := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"name":"stale","expected_revision":"stale"}`, tenant)
	require.Equal(t, http.StatusConflict, stale.Code)
	unchanged, err := imSvc.GetChannelByIDAndTenant(channel, tenant)
	require.NoError(t, err)
	require.Equal(t, "initial", unchanged.Name)

	first := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"name":"first writer","expected_revision":"`+revision+`"}`, tenant)
	require.Equal(t, http.StatusOK, first.Code, first.Body.String())
	var summary struct {
		Data im.IMChannelSummary `json:"data"`
	}
	require.NoError(t, json.Unmarshal(first.Body.Bytes(), &summary))
	require.Equal(t, "first writer", summary.Data.Name)
	require.True(t, summary.Data.UpdatedAt.After(updated))
	require.Equal(t, 0, summary.Data.UpdatedAt.Nanosecond()%1000, "returned revision uses DB precision")
	newRevision := summary.Data.UpdatedAt.UTC().Format(time.RFC3339Nano)

	again := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"name":"stale overwrite","expected_revision":"`+revision+`"}`, tenant)
	require.Equal(t, http.StatusConflict, again.Code)
	stored, err := imSvc.GetChannelByIDAndTenant(channel, tenant)
	require.NoError(t, err)
	require.Equal(t, "first writer", stored.Name, "stale request must not overwrite newer value")

	// Credential-replacing writes take UpdateChannelIfUnchanged, not only the
	// metadata path, and still honor the same revision token.
	credentials := doIMJSONRequest(t, router, http.MethodPut, "/im-channels/"+channel,
		`{"name":"credential writer","credentials":{"app_id":"cli_new","app_secret":"new-secret"},`+
			`"expected_revision":"`+newRevision+`"}`, tenant)
	require.Equal(t, http.StatusOK, credentials.Code, credentials.Body.String())
	stored, err = imSvc.GetChannelByIDAndTenant(channel, tenant)
	require.NoError(t, err)
	require.Equal(t, "credential writer", stored.Name)
	require.NotEqual(t, updated.Format(time.RFC3339Nano), stored.UpdatedAt.UTC().Format(time.RFC3339Nano))
}
