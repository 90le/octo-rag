package octointegration

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// A complete IM answer may include more than one expert and local evidence.
// An operator flag on that answer cannot be attributed to either expert.
func TestRelayDiscoveryQualityNoProxyVotes(t *testing.T) {
	ctx := t.Context()
	s, g, first, in := routeFixture(t, "auto")
	second, err := s.RegisterTarget(ctx, 1, "relay", "other-dedicated", "expert")
	require.NoError(t, err)
	rule := sampleRelayRule(in.Origin.ScopeID)
	rule.Name = "other"
	v, err := s.saveRule(ctx, 1, second.ID, second.Revision, rule)
	require.NoError(t, err)
	require.NoError(t, s.SetEnabled(ctx, 1, second.ID, v.Revision, true))
	g.ids = append(g.ids, second.ID)
	current, err := s.Target(ctx, 1, second.ID)
	require.NoError(t, err)
	in.Question = "媒体的投放指标如何计算"
	in.Embedder = routeEmbeddings(func([]string) ([][]float32, error) {
		return [][]float32{{1, 0}, {1, 0}, {0, 1}, {0, 1}, {0, 1}}, nil
	})
	require.NoError(t, s.db.Exec(`CREATE TABLE IF NOT EXISTS octo_quality_reviews (
 tenant_id BIGINT,channel_id TEXT,scope_id TEXT,message_id TEXT,disposition TEXT,
 finding TEXT,topic TEXT,updated_at TIMESTAMP)`).Error)
	q := RelayQualityWindow{Category: "sample"}
	yes, no := true, false
	for i := range 10 {
		for _, c := range []RelayTarget{first, current} {
			id := strconv.Itoa(i)
			sample := RelayQualitySample{TenantID: 1, ScopeID: in.Origin.ScopeID, Category: q.Category, TargetID: c.ID, Revision: c.Revision, SubquestionID: id, Real: true, Observed: time.Now(), Useful: &yes, OffTopic: &no}
			if c.ID == current.ID {
				sample.Useful = &no
			}
			q.Samples = append(q.Samples, sample)
			raw, err := json.Marshal(sample)
			require.NoError(t, err)
			require.NoError(t, s.db.Exec(`INSERT INTO octo_quality_reviews
 (tenant_id,channel_id,scope_id,message_id,disposition,finding,topic,updated_at)
 VALUES (?,?,?,?,?,?,?,?)`, 1, in.Origin.ChannelID, in.Origin.ScopeID, c.ID+id, "dismiss", string(raw), q.Category, time.Now()).Error)
		}
	}
	raw, err := json.Marshal(map[string]any{"Quality": q})
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &in))
	require.Nil(t, in.Quality)
	d, err := s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "clarify", Reason: "ambiguous"}, d)
	// Only a trusted, in-process window may change the tie. A subsequent
	// cancellation invalidates the subquestion, including its earlier vote.
	in.Quality = &q
	d, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, first.ID, d.TargetID)
	withdrawn := q.Samples[0]
	withdrawn.Cancelled = true
	q.Samples = append(q.Samples, withdrawn)
	d, err = s.Route(ctx, 1, in)
	require.NoError(t, err)
	require.Equal(t, RelayDecision{Action: "clarify", Reason: "ambiguous"}, d)
}
