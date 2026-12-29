package types

import "testing"

func TestNormalizeSupportedLocale(t *testing.T) {
	for _, locale := range []string{"zh-CN", "zh-TW", "en-US"} {
		if got := NormalizeSupportedLocale(locale); got != locale {
			t.Errorf("NormalizeSupportedLocale(%q) = %q", locale, got)
		}
	}
	for _, locale := range []string{"ja-JP", "ko-KR", "ru-RU", "fr-FR"} {
		if got := NormalizeSupportedLocale(locale); got != "" {
			t.Errorf("NormalizeSupportedLocale(%q) = %q, want empty", locale, got)
		}
	}
}
