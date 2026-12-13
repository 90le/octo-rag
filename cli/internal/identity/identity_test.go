package identity

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

func executable(t *testing.T, name string) {
	t.Helper()
	prev := os.Args[0]
	t.Cleanup(func() { os.Args[0] = prev })
	os.Args[0] = filepath.Join("bin", name)
}

func TestCommandUsesOnlyKnownNames(t *testing.T) {
	for _, tc := range []struct{ file, want string }{
		{"octo", Primary},
		{"octo-rag", Alternate},
		{"OCTO-RAG.EXE", Alternate},
		{"weknora.exe", Legacy},
		{"unsafe --args", Primary},
		{"weknora-wrapper", Primary},
	} {
		t.Run(tc.file, func(t *testing.T) {
			executable(t, tc.file)
			assert.Equal(t, tc.want, Command())
		})
	}
}

func TestConnectionStaysInOneNamespace(t *testing.T) {
	for _, name := range []string{Primary, Alternate, Legacy} {
		t.Run(name, func(t *testing.T) {
			executable(t, name)
			preferred, fallback := "OCTO_RAG_", "WEKNORA_"
			if name == Legacy {
				preferred, fallback = fallback, preferred
			}
			for _, key := range connectionKeys {
				t.Setenv(preferred+key, "")
				t.Setenv(fallback+key, "")
			}
			t.Setenv("OCTO_TOKEN", "unrelated")
			t.Setenv("OCTO_HOST", "https://messaging.example")
			assert.Empty(t, Env("TOKEN"))
			assert.Empty(t, Env("HOST"))

			t.Setenv(fallback+"HOST", "https://existing.example")
			t.Setenv(fallback+"TOKEN", "fallback")
			t.Setenv(fallback+"KB_ID", "other-kb")
			t.Setenv(fallback+"BASE_URL", "https://other.example")
			assert.False(t, MixedConnection())
			assert.Equal(t, fallback+"TOKEN", Key("TOKEN"))
			assert.Equal(t, "fallback", Env("TOKEN"))

			t.Setenv(preferred+"FORMAT", "json")
			t.Setenv(fallback+"FORMAT", "text")
			assert.Equal(t, "json", Env("FORMAT"))
			assert.Equal(t, "fallback", Env("TOKEN"), "rendering settings cannot switch connections")

			t.Setenv(preferred+"API_KEY", "preferred")
			assert.True(t, MixedConnection())
			assert.Empty(t, Env("HOST"), "never pair with the other host")
			t.Setenv(preferred+"HOST", "https://preferred.example")
			assert.False(t, MixedConnection())
			assert.Equal(t, "preferred", Env("API_KEY"))
			assert.Equal(t, "https://preferred.example", Env("HOST"))
			for _, key := range []string{"TOKEN", "KB_ID", "BASE_URL"} {
				assert.Empty(t, Env(key), "unexpected fallback for %s", key)
			}
		})
	}
}
