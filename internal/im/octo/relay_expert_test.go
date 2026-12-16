package octo

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/im"
	oi "github.com/Tencent/WeKnora/internal/octointegration"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func activateExpert(t *testing.T, f *relayFlow, policy string) string {
	t.Helper()
	target := f.adminRequest(t, "POST", "/targets", gin.H{"account_id": "outgoing", "group_id": testRelayGroup, "bot_uid": "expert_bot"})
	path := "/targets/" + target["id"].(string)
	rule := oi.RelayRule{Name: "Example", Aliases: []string{"同名产品"}, Responsibility: "服务范围仅内部可见", ScopeIDs: []string{"scope"}, Roles: []string{"member"}, Strategy: "product_first", BusinessContext: "企业广告监测的数据标准库", AnswerExclusions: []string{"编译器"}, ReusePolicy: policy}
	f.adminRequest(t, "PUT", path+"/rule", gin.H{"revision": 1, "rule": rule})
	check := f.adminRequest(t, "POST", path+"/preflight", gin.H{"revision": 2})
	body := gin.H{"revision": 2, "confirmation_token": check["confirmation_token"], "confirm_readonly": true, "confirm_audience": true}
	body["confirm_context"] = true
	active := f.adminRequest(t, "POST", path+"/enable", body)
	require.Equal(t, true, active["enabled"])
	return path
}

// Inspect only the simulated platform boundary. Never replace the production
// grant checks or pass a product response back into a correction prompt.
func observeExpert(t *testing.T, f *relayFlow, clarification bool) func() []string {
	t.Helper()
	platform := f.platform(t)
	var mu sync.Mutex
	var sent []string
	server := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/bot/sendMessage" {
			raw, err := io.ReadAll(r.Body)
			var req struct {
				Channel string `json:"channel_id"`
				Payload struct {
					Content string `json:"content"`
				} `json:"payload"`
			}
			if err != nil || json.Unmarshal(raw, &req) != nil {
				t.Error("invalid send")
				w.WriteHeader(400)
				return
			}
			mu.Lock()
			sent = append(sent, req.Payload.Content)
			mu.Unlock()
			r.Body = io.NopCloser(bytes.NewReader(raw))
			if clarification && req.Channel == flowOrigin {
				writeRelayFixture(t, w, "%s", `{"message_id":900}`)
				f.replies.Add(1)
				return
			}
		}
		platform(w, r)
	})
	f.a.api.base = server.api.base
	return func() []string { mu.Lock(); defer mu.Unlock(); return append([]string(nil), sent...) }
}

func TestRelayExpertCorrection(t *testing.T) {
	for _, tc := range []struct {
		name, second, suffix string
		asks                 int32
		clarify              bool
	}{
		{"corrected", "", "", 2, false},
		{"repeated", "同名编译器", "", 2, true},
		{"one only", "", "，只问一次", 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelayFlow(t)
			activateExpert(t, f, "auto")
			observe := observeExpert(t, f, tc.clarify)
			f.firstAnswer = "同名编译器"
			f.secondAnswer = tc.second
			in := f.question(t, "42", "alice", "Example 如何配置"+tc.suffix)
			handled, err := f.run(t, in)
			require.NoError(t, err)
			require.True(t, handled)
			messages := observe()
			require.Equal(t, tc.asks, f.asks.Load())
			require.Len(t, messages, int(tc.asks)+1)
			require.Equal(t, "@expert_bot 业务范围：企业广告监测的数据标准库\nExample 如何配置"+strings.ReplaceAll(tc.suffix, "，", ","), messages[0])
			for _, msg := range messages[:len(messages)-1] {
				require.Contains(t, msg, "业务范围：企业广告监测的数据标准库")
				require.Contains(t, msg, "Example 如何配置")
				require.NotContains(t, msg, "仅内部可见")
				require.NotContains(t, msg, "编译器")
			}
			if tc.asks > 1 {
				require.Contains(t, messages[1], "核对一下产品含义")
			}
			answer := messages[len(messages)-1]
			require.NotContains(t, answer, "编译器")
			require.NotContains(t, answer, "业务范围：")
			if tc.clarify {
				require.Contains(t, answer, "请补充所属业务线")
			} else {
				require.Contains(t, answer, "参考设置说明")
			}
			require.EqualValues(t, 1, f.replies.Load())
			_, _ = f.run(t, in)
			require.Equal(t, messages, observe())
		})
	}
}

func TestRelayExpertMetricComparison(t *testing.T) {
	f := newRelayFlow(t)
	activateExpert(t, f, "auto")
	f.activate(t, "Sample", "second_bot")
	observe := observeExpert(t, f, false)
	in := f.question(t, "42", "alice", "Example 和 Sample 的曝光量为什么不一致？")
	handled, err := f.run(t, in)
	require.NoError(t, err)
	require.True(t, handled)
	messages := observe()
	require.Len(t, messages, 3)
	for _, msg := range messages[:2] {
		require.Contains(t, msg, "曝光量")
		require.NotEqual(t, strings.Contains(msg, "Example"), strings.Contains(msg, "Sample"))
		require.Equal(t, strings.Contains(msg, "Example"), strings.Contains(msg, "企业广告监测"))
	}
	require.Contains(t, messages[2], "第二份资料")
	require.Contains(t, messages[2], "本地参考")
	require.EqualValues(t, 1, f.replies.Load())
}

func TestRelayExpertPausedPeerStaysLocal(t *testing.T) {
	f := newRelayFlow(t)
	path := activateExpert(t, f, "auto")
	f.activate(t, "Sample", "second_bot")
	f.adminRequest(t, "POST", path+"/pause", gin.H{"revision": 3})
	for id, q := range map[string]string{"42": "Example 和 Sample 哪个更好", "43": "Sample 和同名产品有何差异"} {
		handled, err := f.run(t, f.question(t, id, "alice", q))
		require.NoError(t, err)
		require.False(t, handled)
	}
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
}

func TestRelayExpertMissingPeerStaysLocal(t *testing.T) {
	f := newRelayFlow(t)
	activateExpert(t, f, "auto")
	_, _ = f.run(t, f.question(t, "42", "alice", "Example 和 Sample 的曝光量为什么不一致？"))
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
}

func TestRelayExpertScopeIntersection(t *testing.T) {
	for _, tc := range []struct {
		name, strategy, question string
		send                     bool
	}{
		{"inherited", "inherit", "Example 如何配置", true},
		{"explicit required", "explicit", "Example 如何配置", false},
		{"explicit request", "explicit", "请咨询 Example 如何配置", true},
		{"local hit", "local_first", "Example 如何配置", false},
		{"local rule error", "inherit", "Example 如何配置", false},
		{"local rule miss", "inherit", "Example 如何配置", true},
		{"local miss", "local_first", "Example 如何配置", true},
		{"local denied", "local_first", "Example 如何配置", false},
		{"local unavailable", "local_first", "Example 如何配置", false},
		{"local incomplete", "local_first", "Example 如何配置", false},
		{"disabled", "local_only", "Example 如何配置", false},
		{"mixed restricted peer", "auto", "Example 和 Sample 哪个更好", false},
		{"restricted peer", "auto", "Sample 如何配置", false},
		{"joint", "joint", "Example 如何配置", true},
		{"revoked after plan", "inherit", "Example 如何配置", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newRelayFlow(t)
			strategy := "auto"
			if strings.HasPrefix(tc.name, "local rule ") {
				strategy = "local_first"
			}
			first := strings.TrimPrefix(f.activateStrategy(t, "Example", "expert_bot", strategy), "/targets/")
			second := strings.TrimPrefix(f.activate(t, "Sample", "second_bot"), "/targets/")
			set := func(kind, strategy string, targets ...string) {
				ids, err := json.Marshal(targets)
				require.NoError(t, err)
				require.NoError(t, f.a.db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,?,?,'selected',?,?,1)", kind, kind, string(ids), strategy).Error)
			}
			set("agent", tc.strategy, first, second)
			set("scope", "inherit", first)
			in := f.question(t, "42", "alice", tc.question)
			var checked atomic.Bool
			switch tc.name {
			case "local miss", "local rule miss":
				in.Local = func(ctx context.Context) (string, error) {
					checked.Store(types.RequiresCompleteRetrieval(ctx))
					return "", nil
				}
			case "local denied", "local unavailable", "local incomplete", "local rule error":
				in.Local = func(ctx context.Context) (string, error) {
					checked.Store(types.RequiresCompleteRetrieval(ctx))
					switch tc.name {
					case "local denied":
						return "", im.ErrScopeDenied
					case "local incomplete":
						return "partial", context.Canceled
					default:
						return "", context.DeadlineExceeded
					}
				}
			}
			if tc.name == "revoked after plan" {
				in.Progress = func() {
					require.NoError(t, f.a.db.Exec("UPDATE octo_expert_policies SET mode='disabled', target_ids='[]',revision=2 WHERE kind='scope'").Error)
				}
			}
			handled, err := f.run(t, in)
			if strings.HasPrefix(tc.name, "local ") && tc.name != "local hit" {
				require.True(t, checked.Load())
				if !tc.send {
					require.NoError(t, err)
					require.False(t, handled)
					require.Zero(t, f.replies.Load())
				}
			}
			if tc.send {
				require.NoError(t, err)
				require.True(t, handled)
				require.EqualValues(t, 1, f.asks.Load())
				require.EqualValues(t, 1, f.replies.Load())
			} else {
				require.Zero(t, f.creates.Load())
				require.Zero(t, f.asks.Load())
				if tc.name == "revoked after plan" {
					require.True(t, handled)
					require.Error(t, err)
				}
			}
		})
	}
}

func TestRelayExpertFreshAndBudget(t *testing.T) {
	f := newRelayFlow(t)
	activateExpert(t, f, "fresh")
	observeExpert(t, f, true)
	for _, id := range []string{"42", "44"} {
		handled, err := f.run(t, f.question(t, id, "alice", "Example 如何配置"))
		require.NoError(t, err)
		require.True(t, handled)
	}
	require.EqualValues(t, 2, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
	_, _ = f.run(t, f.question(t, "46", "alice", "Example "+strings.Repeat("甲", 1960)))
	require.EqualValues(t, 2, f.creates.Load())
	require.EqualValues(t, 2, f.asks.Load())
}

func TestRelayExpertSplitPunctuation(t *testing.T) {
	for _, q := range []string{"Example 如何配置？；Sample 如何使用？", "Example 如何配置？\nSample 如何使用？"} {
		f := newRelayFlow(t)
		f.activate(t, "Example", "expert_bot")
		f.activate(t, "Sample", "second_bot")
		handled, err := f.run(t, f.question(t, "42", "alice", q))
		require.NoError(t, err)
		require.True(t, handled)
		require.EqualValues(t, 2, f.asks.Load())
		require.EqualValues(t, 1, f.replies.Load())
	}
}

func TestRelayExpertRevokeDuringPreflight(t *testing.T) {
	f := newRelayFlow(t)
	f.activate(t, "Example", "expert_bot")
	platform := f.platform(t)
	var revoked atomic.Bool
	server := newRelayTransportTest(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/bot/groups/"+testRelayGroup+"/members" && !revoked.Load() {
			var claims int64
			if err := f.a.db.Model(&relayClaim{}).Where("kind='thread'").Count(&claims).Error; err != nil {
				t.Error(err)
			}
			if claims > 0 && revoked.CompareAndSwap(false, true) {
				if err := f.a.db.Exec("INSERT INTO octo_expert_policies(tenant_id,kind,owner_id,mode,target_ids,strategy,revision) VALUES (1,'scope','scope','disabled','[]','inherit',1)").Error; err != nil {
					t.Error(err)
				}
			}
		}
		platform(w, r)
	})
	f.a.api.base = server.api.base
	_, _ = f.run(t, f.question(t, "42", "alice", "Example 如何配置"))
	require.True(t, revoked.Load())
	require.Zero(t, f.creates.Load())
	require.Zero(t, f.asks.Load())
	require.Zero(t, f.replies.Load())
}
