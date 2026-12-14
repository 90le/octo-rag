package types

import "testing"

func TestArtifactCenterRetention(t *testing.T) {
	for val, want := range map[string]int{"": 30, "0": 30, "-1": 30, "1": 1, "3650": 3650, "3651": 30, "bad": 30} {
		t.Setenv("OCTO_RAG_ARTIFACT_RETENTION_DAYS", val)
		if got := ArtifactRetentionDays(); got != want {
			t.Fatalf("retention %q: got %d, want %d", val, got, want)
		}
	}
}
