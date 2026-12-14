package octointegration

import (
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"
)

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
