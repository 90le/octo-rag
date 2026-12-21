package profilecmd

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/config"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
	"github.com/Tencent/WeKnora/cli/internal/secrets"
	"github.com/Tencent/WeKnora/cli/internal/testutil"
	"github.com/stretchr/testify/require"
)

// seedStore returns a MemStore pre-loaded with sentinel values for every
// secret slot a profile might reference. Tests assert deletion by checking
// `secrets.ErrNotFound` post-runRemove.
func seedStore(t *testing.T, name string, slots ...string) *secrets.MemStore {
	t.Helper()
	s := secrets.NewMemStore()
	for _, slot := range slots {
		if err := s.Set(name, slot, "sentinel-"+name+"-"+slot); err != nil {
			t.Fatalf("seed %s/%s: %v", name, slot, err)
		}
	}
	return s
}

func assertDeleted(t *testing.T, s *secrets.MemStore, name, slot string) {
	t.Helper()
	if _, err := s.Get(name, slot); !errors.Is(err, secrets.ErrNotFound) {
		t.Errorf("expected %s/%s removed, got err=%v", name, slot, err)
	}
}

func TestRemove_NonCurrent_NoPromptNeeded(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, _ := iostreams.SetForTest(t)

	cfg := &config.Config{
		CurrentProfile: "production",
		Profiles: map[string]config.Profile{
			"production": {Host: "https://prod.example.com", TokenRef: "mem://production/access"},
			"staging":    {Host: "https://staging.example.com", APIKeyRef: "mem://staging/api_key"},
		},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	store := seedStore(t, "staging", "api_key")
	p := &testutil.ConfirmPrompter{}
	if err := runRemove(&RemoveOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, "staging", store, p); err != nil {
		t.Fatalf("runRemove: %v", err)
	}
	if p.Asked {
		t.Errorf("non-current remove must not prompt")
	}

	got, _ := config.Load()
	if _, exists := got.Profiles["staging"]; exists {
		t.Errorf("staging should have been removed; Profiles=%v", got.Profiles)
	}
	if got.CurrentProfile != "production" {
		t.Errorf("CurrentProfile must be unchanged, got %q", got.CurrentProfile)
	}
	assertDeleted(t, store, "staging", "api_key")
	if !strings.Contains(out.String(), "staging") {
		t.Errorf("output should mention removed profile, got %q", out.String())
	}
}

func TestRemove_NotFound_WithDidYouMean(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, _ = iostreams.SetForTest(t)

	cfg := &config.Config{Profiles: map[string]config.Profile{
		"production": {Host: "https://prod"},
		"staging":    {Host: "https://staging"},
	}}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	err := runRemove(&RemoveOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, "prodution", secrets.NewMemStore(), &testutil.ConfirmPrompter{})
	if err == nil {
		t.Fatal("expected not-found error")
	}
	cm, ok := err.(*cmdutil.Error)
	if !ok {
		t.Fatalf("expected *cmdutil.Error, got %T", err)
	}
	if cm.Code != cmdutil.CodeLocalProfileNotFound {
		t.Errorf("code=%q, want %q", cm.Code, cmdutil.CodeLocalProfileNotFound)
	}
	if !strings.Contains(cm.Hint, "production") {
		t.Errorf("hint should suggest 'production', got %q", cm.Hint)
	}
}

func TestRemove_Current_NonTTY_NoYes_RequiresConfirmation(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, _ = iostreams.SetForTest(t)

	cfg := &config.Config{
		CurrentProfile: "production",
		Profiles: map[string]config.Profile{
			"production": {Host: "https://prod", TokenRef: "mem://production/access"},
			"staging":    {Host: "https://staging"},
		},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	store := seedStore(t, "production", "access")
	err := runRemove(&RemoveOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, "production", store, &testutil.ConfirmPrompter{})
	if err == nil {
		t.Fatal("expected confirmation-required error")
	}
	cm, ok := err.(*cmdutil.Error)
	if !ok {
		t.Fatalf("expected *cmdutil.Error, got %T", err)
	}
	if cm.Code != cmdutil.CodeInputConfirmationRequired {
		t.Errorf("code=%q, want %q", cm.Code, cmdutil.CodeInputConfirmationRequired)
	}
	if cmdutil.ExitCode(err) != 10 {
		t.Errorf("expected exit-10, got %d", cmdutil.ExitCode(err))
	}
	// Must not have mutated config or keyring.
	if got, _ := config.Load(); got.CurrentProfile != "production" {
		t.Errorf("config mutated despite confirmation gate: CurrentProfile=%q", got.CurrentProfile)
	}
	if v, err := store.Get("production", "access"); err != nil || v == "" {
		t.Errorf("keyring touched before confirmation, get=%q err=%v", v, err)
	}
}

func TestRemove_Current_WithYes_ClearsCurrent(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	out, _ := iostreams.SetForTest(t)

	cfg := &config.Config{
		CurrentProfile: "production",
		Profiles: map[string]config.Profile{
			"production": {Host: "https://prod", TokenRef: "mem://production/access"},
			"staging":    {Host: "https://staging"},
		},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	store := seedStore(t, "production", "access")
	if err := runRemove(&RemoveOptions{Yes: true}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, "production", store, &testutil.ConfirmPrompter{}); err != nil {
		t.Fatalf("runRemove: %v", err)
	}
	got, _ := config.Load()
	if _, exists := got.Profiles["production"]; exists {
		t.Errorf("production should be removed")
	}
	if got.CurrentProfile != "" {
		t.Errorf("removing current must clear CurrentProfile, got %q", got.CurrentProfile)
	}
	assertDeleted(t, store, "production", "access")
	if !strings.Contains(out.String(), "current profile cleared") {
		t.Errorf("output should warn about cleared current, got %q", out.String())
	}
}

func TestRemove_Current_TTY_PromptNo(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, errBuf := iostreams.SetForTestWithTTY(t)

	cfg := &config.Config{
		CurrentProfile: "production",
		Profiles:       map[string]config.Profile{"production": {Host: "https://prod"}},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	p := &testutil.ConfirmPrompter{Answer: false}
	err := runRemove(&RemoveOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, "production", secrets.NewMemStore(), p)
	if err == nil {
		t.Fatal("expected user-aborted error")
	}
	cm, ok := err.(*cmdutil.Error)
	if !ok {
		t.Fatalf("expected *cmdutil.Error, got %T", err)
	}
	if cm.Code != cmdutil.CodeUserAborted {
		t.Errorf("code=%q, want %q", cm.Code, cmdutil.CodeUserAborted)
	}
	if !p.Asked {
		t.Errorf("prompt should have been asked on TTY")
	}
	if !strings.Contains(errBuf.String(), "Aborted") {
		t.Errorf("stderr should contain Aborted, got %q", errBuf.String())
	}
	if got, _ := config.Load(); got.CurrentProfile != "production" {
		t.Errorf("aborted remove must not mutate config")
	}
}

func TestRemoveDeleteFailureKeepsCurrentProfileForRetry(t *testing.T) {
	for _, key := range []string{"tokens.json", "api_key"} {
		t.Run(key, func(t *testing.T) {
			root := testutil.XDGTempDir(t)
			out, _ := iostreams.SetForTest(t)
			store, err := secrets.NewFileStore()
			require.NoError(t, err)
			p := config.Profile{Host: "https://example.test"}
			if key == "api_key" {
				p.APIKeyRef = store.Ref("demo", key)
			} else {
				p.TokenRef, p.RefreshRef = store.Ref("demo", "access"), store.Ref("demo", "refresh")
			}
			require.NoError(t, config.Save(&config.Config{CurrentProfile: "demo", Profiles: map[string]config.Profile{"demo": p}}))
			path := filepath.Join(root, "weknora", "secrets", "demo", key)
			require.NoError(t, os.MkdirAll(path, 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(path, "block"), nil, 0o600))
			remove := func() error {
				return runRemove(&RemoveOptions{Yes: true}, &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}, "demo", store, &testutil.ConfirmPrompter{})
			}
			err = remove()
			require.Error(t, err)
			require.Equal(t, cmdutil.CodeLocalKeychainDenied, cmdutil.AsError(err).Code)
			require.Empty(t, out.String())
			saved, err := config.Load()
			require.NoError(t, err)
			require.Equal(t, "demo", saved.CurrentProfile)
			require.Equal(t, p, saved.Profiles["demo"])
			require.NoError(t, os.Remove(filepath.Join(path, "block")))
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.WriteFile(path, []byte("corrupt"), 0o600))
			require.NoError(t, remove())
			require.NoFileExists(t, path)
			saved, err = config.Load()
			require.NoError(t, err)
			require.Empty(t, saved.CurrentProfile)
			require.NotContains(t, saved.Profiles, "demo")
		})
	}
}
