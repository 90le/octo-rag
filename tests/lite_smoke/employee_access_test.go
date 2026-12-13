package lite_smoke_test

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"testing"

	_ "github.com/mattn/go-sqlite3"
	"github.com/stretchr/testify/require"
)

// Reuse the isolated Lite process and a real indexed Markdown file. Only the
// test-owned SQLite directory is changed; no external directory is involved.
func exerciseEmployeeRetrieval(t *testing.T, client *http.Client, baseURL, owner string,
	tenant uint64, userID, kbID, knowledgeID, sessionID, workDir string,
) {
	t.Helper()
	require.NotEmpty(t, userID)
	api := baseURL + "/api/v1"
	workspace := fmt.Sprintf("%s/tenants/%d", api, tenant)
	var key struct {
		Data struct {
			ID    uint64 `json:"id"`
			Token string `json:"token"`
		} `json:"data"`
	}
	doJSON(t, client, http.MethodPost, workspace+"/api-keys", owner, map[string]any{
		"name": "employee-smoke", "capabilities": []string{"retrieve"}, "knowledge_base_ids": []string{kbID},
	}, http.StatusCreated, &key)
	require.NotZero(t, key.Data.ID)
	require.NotEmpty(t, key.Data.Token)
	appID := strconv.FormatUint(key.Data.ID, 10)
	bind := func(bindings []map[string]any) {
		t.Helper()
		doJSON(t, client, http.MethodPut, workspace+"/api-principal-config", owner, map[string]any{
			"mode": "signed_token", "hmac_secret": "test-only-lite-local-employee-signature",
			"employee_access": map[string]any{appID: bindings},
		}, http.StatusOK, nil)
	}
	bind([]map[string]any{{"subject": "test-employee", "user_id": userID, "knowledge_base_ids": []string{kbID}}})
	var signed struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	doJSON(t, client, http.MethodPost, workspace+"/api-principal-test-token", owner, map[string]any{
		"external_user_id": "test-employee",
	}, http.StatusOK, &signed)
	require.NotEmpty(t, signed.Data.Token)
	call := func(method, path string, body any, status int) []byte {
		t.Helper()
		var data io.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			require.NoError(t, err)
			data = bytes.NewReader(raw)
		}
		req, err := http.NewRequestWithContext(t.Context(), method, api+path, data)
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", key.Data.Token)
		req.Header.Set("X-External-User-Token", signed.Data.Token)
		response, err := client.Do(req)
		require.NoError(t, err)
		defer func() { _ = response.Body.Close() }()
		raw, err := io.ReadAll(response.Body)
		require.NoError(t, err)
		require.Equalf(t, status, response.StatusCode, "%s %s", method, path)
		if status != http.StatusOK {
			require.NotContains(t, string(raw), "Helios-7492")
		}
		return raw
	}
	payload := map[string]any{"query": "Helios-7492", "knowledge_base_ids": []string{kbID}, "rerank": map[string]bool{"enabled": false}}
	search := func(status int) string {
		t.Helper()
		return string(call(http.MethodPost, "/knowledge-search", payload, status))
	}
	require.Contains(t, string(call(http.MethodGet, "/knowledge-bases", nil, http.StatusOK)), kbID)
	require.Contains(t, search(http.StatusOK), "Helios-7492")
	call(http.MethodGet, "/messages/"+sessionID+"/load", nil, http.StatusForbidden)
	call(http.MethodGet, "/knowledge/"+knowledgeID+"/download", nil, http.StatusForbidden)
	call(http.MethodPost, "/knowledge-search", map[string]any{"query": "query", "knowledge_ids": []string{knowledgeID}}, http.StatusForbidden)
	call(http.MethodPost, "/knowledge-search", map[string]any{"query": "query", "knowledge_base_ids": []string{"unbound"}}, http.StatusForbidden)

	// Change only the source of truth to exercise stale index and repeated-query
	// behavior without depending on background deletion jobs.
	db, err := sql.Open("sqlite3", filepath.Join(workDir, "data", "weknora.db")+"?mode=rw&_busy_timeout=5000")
	require.NoError(t, err)
	defer func() { _ = db.Close() }()
	update := func(statement string, args ...any) {
		t.Helper()
		result, err := db.ExecContext(t.Context(), statement, args...)
		require.NoError(t, err)
		rows, err := result.RowsAffected()
		require.NoError(t, err)
		require.EqualValues(t, 1, rows)
	}
	const docState = "UPDATE knowledges SET enable_status = ? WHERE id = ? AND tenant_id = ?"
	update(docState, "disabled", knowledgeID, tenant)
	require.NotContains(t, search(http.StatusOK), "Helios-7492")
	update(docState, "enabled", knowledgeID, tenant)
	require.Contains(t, search(http.StatusOK), "Helios-7492")
	const membership = "UPDATE tenant_members SET status = ? WHERE tenant_id = ? AND user_id = ?"
	update(membership, "suspended", tenant, userID)
	search(http.StatusForbidden)
	update(membership, "active", tenant, userID)
	require.Contains(t, search(http.StatusOK), "Helios-7492")
	bind([]map[string]any{})
	search(http.StatusForbidden)
	doJSON(t, client, http.MethodDelete, workspace+"/api-keys/"+appID, owner, nil, http.StatusOK, nil)
	search(http.StatusUnauthorized)
}
