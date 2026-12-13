package mcp

import (
	"encoding/json"
	"testing"
)

func TestEqualJSONDocuments(t *testing.T) {
	for _, tc := range []struct {
		name string
		a, b string
		want bool
	}{
		{
			"nested", `{"targets":[{"id":9007199254740993,"cost":-0.0012300},null]}`,
			` {"targets":[{"cost":-123e-5,"id":90071992547409930e-1},null]} `, true,
		},
		{"adjacent IDs", `[9007199254740992]`, `[9007199254740993]`, false},
		{"exact decimals", `0.12345678901234567890`, `0.12345678901234567891`, false},
		{"large exponent", `1e9999999999999999999999`, `10E+9999999999999999999998`, true},
		{"small exponent", `10e-9999999999999999999999`, `1e-9999999999999999999998`, true},
		{"signed zero", `-0.00e-42`, `0`, true},
		{"array order", `[null,1]`, `[1,null]`, false},
		{"missing null", `{"a":null}`, `{}`, false},
		{"different keys", `{"a":null}`, `{"b":null}`, false},
		{"string ID", `"1"`, `1`, false},
		{"boolean", `false`, `0`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := EqualJSONDocuments([]byte(tc.a), []byte(tc.b))
			if err != nil || got != tc.want {
				t.Fatalf("got equal=%v, err=%v, want equal=%v", got, err, tc.want)
			}
		})
	}
}

func TestEqualJSONDocumentsRequiresOneCompleteValue(t *testing.T) {
	for _, raw := range []string{``, ` `, `{"a":`, `{}{}`, `{} null`, `{} trailing`, `{} [`, `01`} {
		for _, pair := range [][2]string{{raw, `{}`}, {`{}`, raw}, {raw, raw}} {
			equal, err := EqualJSONDocuments([]byte(pair[0]), []byte(pair[1]))
			if equal || err == nil {
				t.Fatalf("invalid input %q: got equal=%v, err=%v", raw, equal, err)
			}
		}
	}
}

func TestEqualJSONValuesDoesNotCoerceNumberTypes(t *testing.T) {
	if EqualJSONValues(json.Number("1"), float64(1)) || EqualJSONValues("1", json.Number("1")) {
		t.Fatal("mixed numeric representations must not compare equal")
	}
}
