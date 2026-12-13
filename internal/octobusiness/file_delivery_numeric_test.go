package octobusiness

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasNamedArtifactNumericContext(t *testing.T) {
	for _, tc := range []struct {
		text  string
		named bool
	}{
		{"根据版本 v1.0.2 生成 PDF 报告并发送", false},
		{"根据增长率 12.5% 生成 PDF 报告并发送", false},
		{"根据版本 v1.0.2 和增长率 12.5% 发送报告文件", false},
		{"发送 archive.001", true},
		{"只发送根据版本v1.0.2", true},
		{"根据版本 2.1 和增长率 5.5% 只发送 a.zip", true},
		{"发送 123.001", true},
		{"只发送 v1.0.2", true},
		{"只发送版本 v1.0.2", true},
		{"根据版本 v1.0.2 只发送 v1.0.2", true},
		{"根据产品版本 v1.0.2.pdf 生成报告文件", true},
		{"根据版本 v1.0.2/notes.001 生成报告文件", true},
		{"发送 v1.0.2.pdf", true},
		{"发送 ./12.5", true},
		{"根据版本 v1.0.2 只发送 report.pdf", true},
		{"根据版本 v1.0.2 只发送 archive.001", true},
		{"根据增长率 12.5% 只发送 data.csv", true},
	} {
		t.Run(tc.text, func(t *testing.T) {
			require.Equal(t, tc.named, HasNamedArtifact(tc.text))
		})
	}
}
