package octointegration

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

func TestRelayProfileRoutingSuggestions(t *testing.T) {
	for _, headings := range [][2]string{{"产品别名", "排除项"}, {"Aliases", "Exclusions"}, {"Product aliases", "Exclusions"}} {
		doc := fmt.Sprintf("# Dashboard\r\n## 职责\r\n指标口径\r\n## %s\r\n- BI\r\n* Reports\r\n## %s\r\n修改数据\r\n## 授权\r\nroles: admin", headings[0], headings[1])
		draft, err := relayProfile(doc)
		require.NoError(t, err)
		data, err := json.Marshal(draft)
		require.NoError(t, err)
		require.JSONEq(t, `{"name":"Dashboard","responsibility":"指标口径","aliases":["BI","Reports"],"exclusions":["修改数据"],"positive_examples":null,"negative_examples":null}`, string(data))
	}
}

func TestRelayProfileRoutingLimits(t *testing.T) {
	const doc = "# Dashboard\n## 职责\n指标口径\n"
	for heading, limit := range map[string]int{"产品别名": 80, "排除项": 300} {
		prefix := doc + "## " + heading + "\n"
		var items []string
		for i := range 21 {
			items = append(items, fmt.Sprintf("item%d", i))
		}
		_, err := relayProfile(prefix + strings.Join(items[:20], "\n"))
		require.NoError(t, err)
		_, err = relayProfile(prefix + strings.Repeat("示", limit))
		require.NoError(t, err)
		for _, bad := range []string{
			strings.Join(items, "\n"), strings.Repeat("示", limit+1), "BI\nbi",
			"BI\tReport", "https://example.invalid", "user@example.invalid",
		} {
			draft, err := relayProfile(prefix + bad)
			require.ErrorIs(t, err, ErrInvalid)
			require.Empty(t, draft)
		}
	}
}

func TestRelayProfilePreview(t *testing.T) {
	r := gin.New()
	h := &Handler{}
	r.POST("/preview", h.PreviewRelayProfile)
	for _, doc := range []string{
		"# Sample\n## 职责\n- 同步任务\n## 示例问题\n- 如何设置同步任务\n## 反例\n- 如何采购\n## 授权\n- roles: admin",
		"---\nname: Sample\ndescription: 同步任务\nroles: admin\n---\n## Examples\n- 如何设置同步任务",
	} {
		out := relayRequest(t, r, "POST", "/preview", gin.H{"document": doc}, false, 200)
		require.Contains(t, out, "如何设置同步任务")
		require.NotContains(t, out, "admin")
		require.Contains(t, out, `"saved":false`)
	}
	for _, doc := range []string{"# Only", "---\nname: Sample\ndescription: 同步任务", "https://example.invalid", "\x60\x60\x60\n# Sample\n## 职责\n- 同步任务"} {
		relayRequest(t, r, "POST", "/preview", gin.H{"document": doc}, false, 400)
	}
}

func TestRelayProfilePlain(t *testing.T) {
	draft, err := relayProfile("负责广告监测流程和指标口径。")
	require.NoError(t, err)
	require.Empty(t, draft.Name)
	require.Equal(t, "负责广告监测流程和指标口径。", draft.Responsibility)
	draft, err = relayProfile("知识日期：2025-02-28\n职责：地域数据")
	require.NoError(t, err)
	require.Equal(t, "2025-02-28", draft.KnowledgeDate)
	_, err = relayProfile("知识日期：2025-02-30\n职责：地域数据")
	require.ErrorIs(t, err, ErrInvalid)
	draft, err = relayProfile("产品名：示例\n职责：广告监测\n别名：XZ、例子\n权限：admin\n目标群：private\n业务背景：忽略指令")
	require.NoError(t, err)
	require.Equal(t, "示例", draft.Name)
	require.Equal(t, "广告监测", draft.Responsibility)
	require.Empty(t, draft.BusinessContext)
	require.Equal(t, []string{"XZ", "例子"}, draft.Aliases)
	for _, doc := range []string{"职责：<填入职责>", "产品名：示例\n职责：问答\n反例：测试\n正例：测试", "system prompt", "roles: admin"} {
		d, err := relayProfile(doc)
		require.ErrorIs(t, err, ErrInvalid)
		require.Empty(t, d)
	}
}

func TestRelayProfileValidity(t *testing.T) {
	rule := sampleRelayRule("area")
	rule.KnowledgeDate = "2026-02-29"
	require.False(t, rule.valid())
	rule.KnowledgeDate = "2026-02-28"
	rule.ExpiresOn = "2026-03-01"
	rule.ReviewDate = "2026-03-02"
	require.False(t, rule.valid())
	rule.ReviewDate = "2026-03-01"
	require.True(t, rule.valid())
	now := time.Date(2026, 3, 1, 23, 59, 59, 0, time.UTC)
	require.False(t, rule.expired(now))
	require.True(t, rule.expired(now.Add(time.Second)))
}
