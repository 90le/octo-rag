package im

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSummarizeIMChannel_OmitsCredentials(t *testing.T) {
	ch := IMChannel{
		ID:          "ch-1",
		TenantID:    1,
		AgentID:     "agent-1",
		Platform:    "feishu",
		Name:        "support",
		Locale:      "zh-TW",
		Credentials: Credentials(`{"app_secret":"top-secret"}`),
	}

	summary := SummarizeIMChannel(ch)
	body, err := json.Marshal(summary)
	require.NoError(t, err)

	assert.True(t, summary.CredentialsConfigured)
	assert.Equal(t, "zh-TW", summary.Locale)
	assert.NotContains(t, string(body), "top-secret")
	assert.NotContains(t, string(body), `"credentials":`)
}

func TestSummarizeIMChannel_EmptyCredentialsNotConfigured(t *testing.T) {
	summary := SummarizeIMChannel(IMChannel{Credentials: Credentials("{}")})
	assert.False(t, summary.CredentialsConfigured)
}

func TestSummarizeIMChannel_NormalizesRemovedLocales(t *testing.T) {
	for _, legacy := range []string{"ja-JP", "ko-KR", "ru-RU"} {
		summary := SummarizeIMChannel(IMChannel{Locale: legacy})
		assert.Equal(t, "", summary.Locale, "removed locale %q should normalize to empty", legacy)
	}
	for _, supported := range []string{"zh-CN", "zh-TW", "en-US"} {
		summary := SummarizeIMChannel(IMChannel{Locale: supported})
		assert.Equal(t, supported, summary.Locale)
	}
}
