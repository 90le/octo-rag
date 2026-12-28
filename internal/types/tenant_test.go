package types

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestRetrieverEngineMappingHybridCapabilities(t *testing.T) {
	mapping := GetRetrieverEngineMapping()
	assert.Len(t, mapping, 3)
	for driver, kind := range map[string]RetrieverEngineType{
		"postgres": PostgresRetrieverEngineType, "sqlite": SQLiteRetrieverEngineType, "milvus": MilvusRetrieverEngineType,
	} {
		assert.ElementsMatch(t, []RetrieverEngineParams{
			{RetrieverType: KeywordsRetrieverType, RetrieverEngineType: kind},
			{RetrieverType: VectorRetrieverType, RetrieverEngineType: kind},
		}, mapping[driver], driver)
	}
	assert.NotContains(t, mapping, "tencent_vectordb")
}

func TestResolveMinerUParseMethod(t *testing.T) {
	trueValue := true
	falseValue := false
	tests := []struct {
		name      string
		method    string
		legacyOCR *bool
		want      string
	}{
		{name: "new default", want: MinerUParseMethodAuto},
		{name: "legacy enabled", legacyOCR: &trueValue, want: MinerUParseMethodAuto},
		{name: "legacy disabled", legacyOCR: &falseValue, want: MinerUParseMethodText},
		{name: "explicit auto overrides legacy", method: "auto", legacyOCR: &falseValue, want: MinerUParseMethodAuto},
		{name: "explicit OCR is normalized", method: " OCR ", want: MinerUParseMethodOCR},
		{name: "explicit text overrides legacy", method: "txt", legacyOCR: &trueValue, want: MinerUParseMethodText},
		{name: "invalid method falls back safely", method: "invalid", want: MinerUParseMethodAuto},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, ResolveMinerUParseMethod(tt.method, tt.legacyOCR))
		})
	}
}

func TestParserEngineConfigToOverridesMapResolvesMinerUParseMethod(t *testing.T) {
	falseValue := false
	explicit := (&ParserEngineConfig{
		MinerUParseMethod: MinerUParseMethodOCR,
		MinerUEnableOCR:   &falseValue,
	}).ToOverridesMap()
	assert.Equal(t, MinerUParseMethodOCR, explicit["mineru_parse_method"])

	legacy := (&ParserEngineConfig{MinerUEnableOCR: &falseValue}).ToOverridesMap()
	assert.Equal(t, MinerUParseMethodText, legacy["mineru_parse_method"])
}

func TestValidateRetrieveDrivers(t *testing.T) {
	for _, raw := range []string{"", "postgres", "sqlite", "milvus", " qdrant, postgres ,postgres"} {
		assert.NoError(t, ValidateRetrieveDrivers(raw))
	}
	for _, raw := range []string{"qdrant", "opensearch,doris", " , ", "unknown"} {
		err := ValidateRetrieveDrivers(raw)
		assert.ErrorContains(t, err, raw)
		assert.ErrorContains(t, err, "postgres, milvus, sqlite")
	}
}
