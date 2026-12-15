package octointegration

import (
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayPreviewStaticPolicyComparison(t *testing.T) {
	t.Setenv("SYSTEM_AES_KEY", "01234567890123456789012345678901")
	s, checker, target, scope, r := relayAdminSetup(t)
	ctx := t.Context()
	db := s.db
	store := NewStore(db)
	relaySourceFixture(t, store, scope)
	sql, err := os.ReadFile("../../migrations/sqlite/000088_octo_expert_policies.up.sql")
	require.NoError(t, err)
	require.NoError(t, db.Exec(string(sql)).Error)
	configure := func(tgt RelayTarget, name string) {
		rule := sampleRelayRule(scope.ID)
		rule.Name = name
		rule.Responsibility = "数据查询（XDV）"
		view, e := s.saveRule(ctx, 1, tgt.ID, tgt.Revision, rule)
		require.NoError(t, e)
		require.NoError(t, s.SetEnabled(ctx, 1, tgt.ID, view.Revision, true))
	}
	configure(target, "first")
	peer, err := s.RegisterTarget(ctx, 1, target.AccountID, "second-group", "expert")
	require.NoError(t, err)
	configure(peer, "other")
	before := checker.checked
	preview := func() relayPreviewComparison {
		raw := relayRequest(t, r, http.MethodPost, "/targets/"+target.ID+"/preview", gin.H{"scope_id": scope.ID, "role": "member", "question": "XDV 是什么"}, false, 200)
		for _, protected := range []string{target.ID, peer.ID, "XDV", "second-bot", "second-group", "bf_source", "src_bot", "encrypted"} {
			require.NotContains(t, raw, protected)
		}
		var out struct {
			Data struct {
				Candidate  bool                   `json:"candidate"`
				Comparison relayPreviewComparison `json:"comparison"`
			} `json:"data"`
		}
		require.NoError(t, json.Unmarshal([]byte(raw), &out))
		require.True(t, out.Data.Candidate)
		require.Equal(t, "unknown", out.Data.Comparison.Authorization)
		require.Equal(t, "unknown", out.Data.Comparison.Health)
		require.NotNil(t, out.Data.Comparison.Candidates)
		return out.Data.Comparison
	}
	got := preview()
	require.Equal(t, "clarify", got.Action)
	require.Equal(t, "ambiguous", got.Reason)
	require.Len(t, got.Candidates, 2)
	for _, c := range got.Candidates {
		require.False(t, c.Selected)
	}
	ids, err := json.Marshal([]string{target.ID})
	require.NoError(t, err)
	require.NoError(t, db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'agent','agent','selected',?,'auto',1)", string(ids)).Error)
	got = preview()
	require.Equal(t, "local_first", got.Action)
	require.Len(t, got.Candidates, 1)
	require.Equal(t, "first", got.Candidates[0].Name)
	require.False(t, got.Candidates[0].Selected)
	require.NoError(t, db.Exec("UPDATE octo_expert_policies SET strategy='inherit' WHERE tenant_id=1").Error)
	got = preview()
	require.Equal(t, "product", got.Action)
	require.Len(t, got.Candidates, 1)
	require.True(t, got.Candidates[0].Selected)
	require.EqualValues(t, 3, got.Candidates[0].Revision)
	require.NoError(t, db.Exec("UPDATE octo_expert_policies SET strategy='explicit' WHERE tenant_id=1").Error)
	got = preview()
	require.Equal(t, "local", got.Action)
	require.Empty(t, got.Candidates)
	require.NoError(t, db.Exec("UPDATE octo_expert_policies SET strategy='inherit' WHERE tenant_id=1").Error)
	require.NoError(t, db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'scope',?,'selected',?,'inherit',1)", scope.ID, `["absent"]`).Error)
	got = preview()
	require.Empty(t, got.Candidates)
	require.Equal(t, "unavailable", got.Reason)
	require.NoError(t, db.Exec("UPDATE octo_expert_policies SET mode='disabled',target_ids='[]' WHERE tenant_id=1").Error)
	got = preview()
	require.Equal(t, "local_only", got.Reason)
	require.Empty(t, got.Candidates)
	require.NoError(t, db.Exec("UPDATE im_channels SET enabled=false").Error)
	got = preview()
	require.Equal(t, "unknown", got.Action)
	require.Empty(t, got.Candidates)
	require.Equal(t, before, checker.checked)
	var n int64
	require.NoError(t, db.Model(&RelayTurn{}).Count(&n).Error)
	require.Zero(t, n)
}
