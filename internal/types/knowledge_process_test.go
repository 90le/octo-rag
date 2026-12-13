package types

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func boolPtr(v bool) *bool {
	return &v
}

func TestKnowledgeProcessOverridesRoundtrip(t *testing.T) {
	k := &Knowledge{}
	overrides := &KnowledgeProcessOverrides{
		EnableMultimodel:      boolPtr(true),
		ChunkingConfig:        &ChunkingConfigOverride{ChunkingConfig: ChunkingConfig{ChunkSize: 1024}},
		ParserEngineOverrides: map[string]string{"pdf_force_scanned": "true"},
	}
	require.NoError(t, k.SetProcessOverrides(overrides))
	got, err := k.ProcessOverrides()
	require.NoError(t, err)
	require.NotNil(t, got)
	require.True(t, *got.EnableMultimodel)
	require.Equal(t, 1024, got.ChunkingConfig.ChunkSize)
	require.Equal(t, "true", got.ParserEngineOverrides["pdf_force_scanned"])
}

func TestSetProcessOverridesPreservesOtherMetadata(t *testing.T) {
	k := &Knowledge{}
	manualMeta := NewManualKnowledgeMetadata("# hello", ManualKnowledgeStatusDraft, 1)
	require.NoError(t, k.SetManualMetadata(manualMeta))

	overrides := &KnowledgeProcessOverrides{
		EnableMultimodel: boolPtr(false),
	}
	require.NoError(t, k.SetProcessOverrides(overrides))

	gotManual, err := k.ManualMetadata()
	require.NoError(t, err)
	require.NotNil(t, gotManual)
	require.Equal(t, "# hello", gotManual.Content)
	require.Equal(t, ManualKnowledgeFormatMarkdown, gotManual.Format)
	require.Equal(t, ManualKnowledgeStatusDraft, gotManual.Status)

	gotOverrides, err := k.ProcessOverrides()
	require.NoError(t, err)
	require.NotNil(t, gotOverrides)
	require.False(t, *gotOverrides.EnableMultimodel)
}

func TestDocumentTokenBudgetMetadata(t *testing.T) {
	for _, tc := range []struct {
		name, field string
		present     bool
		want        int
	}{
		{"omitted", "", false, 0},
		{"null", `,"token_limit":null`, false, 0},
		{"disabled", `,"token_limit":0`, true, 0},
		{"positive", `,"token_limit":64`, true, 64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var request KnowledgeProcessOverrides
			body := `{"preprocess_mode":"auto","parser_engine_rules":[],"chunking_config":{"chunk_size":640` + tc.field + `}}`
			require.NoError(t, json.Unmarshal([]byte(body), &request))
			k := &Knowledge{}
			require.NoError(t, k.SetProcessOverrides(&request))
			stored, err := k.ProcessOverrides()
			require.NoError(t, err)
			require.NotNil(t, stored)
			require.NotNil(t, stored.ChunkingConfig)
			require.Equal(t, 640, stored.ChunkingConfig.ChunkSize)
			require.Equal(t, []ParserEngineRule{}, stored.ParserEngineRules)
			require.NotNil(t, stored.PreprocessMode)
			require.Equal(t, PreprocessAuto, *stored.PreprocessMode)
			if tc.present {
				require.NotNil(t, stored.ChunkingConfig.TokenLimit)
				require.Equal(t, tc.want, *stored.ChunkingConfig.TokenLimit)
			} else {
				require.Nil(t, stored.ChunkingConfig.TokenLimit)
				require.NotContains(t, string(k.Metadata), `"token_limit"`)
			}
		})
	}
}
