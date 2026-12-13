package docparser

import (
	"errors"
	"strings"
	"testing"
)

// The same bytes are converted on each iteration. Fixture construction and
// external I/O do not contribute to the allocation or timing totals.
func BenchmarkCSVToMarkdownRagged(b *testing.B) {
	benchmarkCSVMarkdown(b, strings.Repeat("x\n", 1000)+strings.Repeat(",", 999)+"x\n", false)
}

func BenchmarkCSVToMarkdownRectangular(b *testing.B) {
	benchmarkCSVMarkdown(b, strings.Repeat("alpha,beta,中文,12345\n", 10000), false)
}

func BenchmarkCSVToMarkdownRejectWideHeader(b *testing.B) {
	benchmarkCSVMarkdown(b, strings.Repeat(",", 9999)+"x\n"+strings.Repeat("x\n", 100000), true)
}

func benchmarkCSVMarkdown(b *testing.B, text string, rejected bool) {
	data := []byte(text)
	b.ReportAllocs()
	b.SetBytes(int64(len(data)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		result, err := csvToMarkdown(data)
		if rejected {
			if !errors.Is(err, ErrCSVMarkdownTooLarge) || result != "" {
				b.Fatalf("expected a size rejection, got %d bytes and %v", len(result), err)
			}
		} else if err != nil || result == "" {
			b.Fatalf("expected a table, got %d bytes and %v", len(result), err)
		}
	}
}
