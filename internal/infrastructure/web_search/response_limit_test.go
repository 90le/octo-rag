package web_search

import (
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReadCapped(t *testing.T) {
	cases := []struct {
		name    string
		size    int
		limit   int64
		wantErr bool
		wantLen int
	}{
		{"under limit", 100, 1024, false, 100},
		{"exactly at limit", 1024, 1024, false, 1024},
		{"one over limit", 1025, 1024, true, 0},
		{"way over limit", 100000, 1024, true, 0},
		{"zero limit falls back to 16 MiB", 100, 0, false, 100},
		{"negative limit falls back", 100, -5, false, 100},
		{"default cap rejects 17 MiB", 17 << 20, 0, true, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := io.NopCloser(strings.NewReader(strings.Repeat("x", tc.size)))
			got, err := readCapped(body, tc.limit)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected an error for an oversized body")
				}
				if !errors.Is(err, errResponseTooLarge) {
					t.Fatalf("error %v does not wrap errResponseTooLarge", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != tc.wantLen {
				t.Fatalf("read %d bytes, want %d", len(got), tc.wantLen)
			}
		})
	}
}

func TestReadErrorPreviewBounds(t *testing.T) {
	huge := io.NopCloser(strings.NewReader(strings.Repeat("y", 1<<20)))
	got := readErrorPreview(huge)
	if len(got) != maxErrorPreviewBytes {
		t.Fatalf("preview is %d bytes, want %d", len(got), maxErrorPreviewBytes)
	}

	small := io.NopCloser(strings.NewReader("short failure"))
	if got := readErrorPreview(small); string(got) != "short failure" {
		t.Fatalf("preview = %q, want the whole short body", got)
	}
}

func TestReadErrorPreviewPreservesWholeUTF8(t *testing.T) {
	prefix := strings.Repeat("a", maxErrorPreviewBytes-2)
	for _, tc := range []struct{ name, input, want string }{
		{"complete", "请求失败", "请求失败"},
		{"split", prefix + "错", prefix},
		{"invalid", "错误\xff信息", "错误信息"},
		{"spaces", "  原文  ", "  原文  "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := strings.NewReader(tc.input)
			if got := string(readErrorPreview(r)); got != tc.want {
				t.Fatalf("unexpected error body, length %d, want %d", len(got), len(tc.want))
			}
			if read := len(tc.input) - r.Len(); read > maxErrorPreviewBytes {
				t.Fatalf("read past preview budget: %d", read)
			}
			if got := errorPreviewString([]byte(tc.input)); got != strings.TrimSpace(tc.want) {
				t.Fatalf("unexpected text preview of length %d", len(got))
			}
		})
	}
}

func TestReadCappedRejectsRatherThanTruncating(t *testing.T) {
	// A truncated body must not be handed back as if it were complete: the
	// caller would parse it and silently accept a partial result set.
	body := io.NopCloser(strings.NewReader(strings.Repeat("z", 4096)))
	got, err := readCapped(body, 100)
	if err == nil {
		t.Fatal("expected an error, got a truncated body")
	}
	if got != nil {
		t.Fatalf("returned %d bytes alongside the error", len(got))
	}
}
