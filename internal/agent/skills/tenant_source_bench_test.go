package skills

import (
	"archive/zip"
	"bytes"
	"fmt"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
)

// BenchmarkTenantSkillResources exercises the archive work done when staging one
// skill: create a run-scoped source, list its files, then read every resource.
// Storage, authorization and sandbox writes are deliberately outside the timer.
func BenchmarkTenantSkillResources(b *testing.B) {
	for _, count := range []int{1, 100, 1000} {
		b.Run(fmt.Sprintf("files=%d", count), func(b *testing.B) {
			var buf bytes.Buffer
			writer := zip.NewWriter(&buf)
			for i := 0; i < count; i++ {
				name := fmt.Sprintf("references/item-%04d.txt", i)
				if i == 0 {
					name = SkillFileName
				}
				item, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
				if err != nil {
					b.Fatal(err)
				}
				if _, err := item.Write([]byte("synthetic resource\n")); err != nil {
					b.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				b.Fatal(err)
			}
			rows := []*types.TenantSkillEntity{{
				ID: "sk-1", TenantID: 7, Name: "demo", Status: types.SkillStatusReady, Enabled: true,
				BundleRef: "local://demo.zip",
			}}
			load := func(*types.TenantSkillEntity) ([]byte, error) { return buf.Bytes(), nil }
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				source := NewTenantSkillSource(rows, load)
				files, err := source.ListSkillFiles("demo")
				if err != nil || len(files) != count {
					b.Fatalf("listed %d of %d files: %v", len(files), count, err)
				}
				for _, name := range files {
					if _, err := source.LoadSkillFile("demo", name); err != nil {
						b.Fatal(err)
					}
				}
			}
		})
	}
}
