package wikibudget

import "testing"

func TestSplit(t *testing.T) {
	for _, tc := range []struct {
		window, provider, limit, input, output int
		fallback                               bool
	}{
		{0, 0, 32768, 21300, 8192, true},
		{-1, 100, 500, 29392, 100, true},
		{1000, 0, 500, 650, 250, false},
		{1000, 80, 500, 820, 80, false},
		{1000, 200, 100, 800, 100, false},
		{1, 0, 500, 0, 1, false},
	} {
		in, out, fallback := Split(tc.window, tc.provider, tc.limit)
		if in != tc.input || out != tc.output || fallback != tc.fallback {
			t.Errorf("Split(%d,%d,%d) = %d,%d,%t; want %d,%d,%t", tc.window, tc.provider, tc.limit, in, out, fallback, tc.input, tc.output, tc.fallback)
		}
	}
}
