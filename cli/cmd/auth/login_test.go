package auth

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/Tencent/WeKnora/cli/internal/cmdutil"
	"github.com/Tencent/WeKnora/cli/internal/config"
	"github.com/Tencent/WeKnora/cli/internal/iostreams"
	"github.com/Tencent/WeKnora/cli/internal/prompt"
	"github.com/Tencent/WeKnora/cli/internal/secrets"
	"github.com/Tencent/WeKnora/cli/internal/testutil"
	sdk "github.com/Tencent/WeKnora/client"
)

// fakeLoginService captures the email/password it received.
type fakeLoginService struct {
	resp *sdk.LoginResponse
	err  error
	got  struct{ email, password string }
}

func (f *fakeLoginService) Login(_ context.Context, req sdk.LoginRequest) (*sdk.LoginResponse, error) {
	f.got.email = req.Email
	f.got.password = req.Password
	return f.resp, f.err
}

// scriptedPrompter satisfies prompt.Prompter with predetermined values.
type scriptedPrompter struct{ email, password string }

func (s scriptedPrompter) Input(string, string) (string, error) { return s.email, nil }
func (s scriptedPrompter) Password(string) (string, error)      { return s.password, nil }
func (s scriptedPrompter) Confirm(string, bool) (bool, error)   { return true, nil }

func newTestFactoryWithConfig(t *testing.T, p prompt.Prompter) (*cmdutil.Factory, *secrets.MemStore) {
	t.Helper()
	testutil.XDGTempDir(t)
	store := secrets.NewMemStore()
	return &cmdutil.Factory{
		Config:   func() (*config.Config, error) { return config.Load() },
		Client:   func() (*sdk.Client, error) { panic("client") },
		Prompter: func() prompt.Prompter { return p },
		Secrets:  func() (secrets.Store, error) { return store, nil },
	}, store
}

// seedActiveProfile writes an active profile to the (XDG-isolated) config so
// runLogin can resolve host/name from it - `auth login` authenticates the
// already-existing active profile rather than creating one. Returns nothing;
// callers read back via f.Config() to assert merge behavior.
func seedActiveProfile(t *testing.T, name string, prof config.Profile) {
	t.Helper()
	cfg := &config.Config{
		CurrentProfile: name,
		Profiles:       map[string]config.Profile{name: prof},
	}
	require.NoError(t, config.Save(cfg))
}

func TestRunLogin_PasswordMode(t *testing.T) {
	iostreams.SetForTest(t)
	f, store := newTestFactoryWithConfig(t, scriptedPrompter{email: "a@b.c", password: "secret"})
	seedActiveProfile(t, "prod", config.Profile{Host: "https://kb.example.com"})
	svc := &fakeLoginService{resp: &sdk.LoginResponse{
		Success: true,
		Token:   "jwt-access",
		User:    &sdk.AuthUser{ID: "u1", Email: "a@b.c", TenantID: 7},
	}}
	require.NoError(t, runLogin(context.Background(), &LoginOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, svc))

	assert.Equal(t, "a@b.c", svc.got.email)
	assert.Equal(t, "secret", svc.got.password)

	got, _ := store.Get("prod", "access")
	assert.Equal(t, "jwt-access", got)

	cfg, _ := f.Config()
	assert.Equal(t, "https://kb.example.com", cfg.Profiles["prod"].Host, "host must be preserved from the seeded profile")
}

func TestRunLogin_WithToken(t *testing.T) {
	iostreams.SetForTest(t)
	f, store := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	seedActiveProfile(t, "ci", config.Profile{Host: "https://kb.example.com"})
	restore := stubAPIKeyValidator(func(_ context.Context, _, _ string) (*sdk.AuthUser, error) {
		return &sdk.AuthUser{ID: "u1", Email: "ci@example.com", TenantID: 7}, nil
	})
	defer restore()
	opts := &LoginOptions{
		WithToken:   true,
		StdinReader: strings.NewReader("  sk-1234  \n"),
	}
	require.NoError(t, runLogin(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil))
	got, _ := store.Get("ci", "api_key")
	assert.Equal(t, "sk-1234", got)
	cfg, _ := f.Config()
	assert.Equal(t, "ci@example.com", cfg.Profiles["ci"].User, "validator-returned user should be persisted")
	assert.Equal(t, uint64(7), cfg.Profiles["ci"].TenantID)
	assert.Equal(t, "https://kb.example.com", cfg.Profiles["ci"].Host, "host preserved from seeded profile")
}

func TestRunLogin_WithToken_JSONReportsAPIKeyMode(t *testing.T) {
	out, _ := iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	seedActiveProfile(t, "ci", config.Profile{Host: "https://kb.example.com"})
	restore := stubAPIKeyValidator(func(_ context.Context, _, _ string) (*sdk.AuthUser, error) {
		// API-key validation hits /auth/me, which DOES return a user. mode
		// must still be reported as api-key (derived from credential type,
		// not from "did the server return a user").
		return &sdk.AuthUser{ID: "u1", Email: "ci@example.com", TenantID: 7}, nil
	})
	defer restore()
	opts := &LoginOptions{WithToken: true, StdinReader: strings.NewReader("sk-1234")}
	require.NoError(t, runLogin(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}, f, nil))

	var env struct {
		Data struct {
			Mode string `json:"mode"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(out.Bytes(), &env))
	assert.Equal(t, "api-key", env.Data.Mode, "api-key login must report mode=api-key, not bearer")
}

func TestRunLogin_WithToken_ServerRejects(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	seedActiveProfile(t, "ci", config.Profile{Host: "https://kb.example.com"})
	restore := stubAPIKeyValidator(func(_ context.Context, _, _ string) (*sdk.AuthUser, error) {
		// Use the SDK-format HTTP error message so ClassifyHTTPError detects
		// this as an HTTP 401, not a transport/network failure.
		return nil, errors.New("HTTP error 401: invalid api key")
	})
	defer restore()
	opts := &LoginOptions{
		WithToken:   true,
		StdinReader: strings.NewReader("sk-bad"),
	}
	err := runLogin(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil)
	require.Error(t, err)
	var typed *cmdutil.Error
	require.ErrorAs(t, err, &typed)
	assert.Equal(t, cmdutil.CodeAuthBadCredential, typed.Code,
		"server-side rejection must surface as auth.bad_credential, not persist the key")
}

// stubAPIKeyValidator swaps defaultAPIKeyValidator for the test and returns
// a restore func to defer.
func stubAPIKeyValidator(fn apiKeyValidator) func() {
	saved := defaultAPIKeyValidator
	defaultAPIKeyValidator = fn
	return func() { defaultAPIKeyValidator = saved }
}

func TestRunLogin_WithToken_Empty(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	seedActiveProfile(t, "ci", config.Profile{Host: "https://kb.example.com"})
	// Validator must NOT be called when stdin is empty - verify by setting
	// a panic-on-call sentinel.
	restore := stubAPIKeyValidator(func(_ context.Context, _, _ string) (*sdk.AuthUser, error) {
		t.Fatal("validator should not be called on empty stdin")
		return nil, nil
	})
	defer restore()
	opts := &LoginOptions{
		WithToken:   true,
		StdinReader: strings.NewReader(""),
	}
	err := runLogin(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input.missing_flag")
}

func TestRunLogin_BadHost(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	// A non-http host stored on the active profile must be rejected by the
	// post-resolution validateHost check (config corruption guard).
	seedActiveProfile(t, "bad", config.Profile{Host: "ftp://nope"})
	err := runLogin(context.Background(), &LoginOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "input.invalid_argument")
}

func TestRunLogin_LoginRefused(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, scriptedPrompter{email: "a@b.c", password: "x"})
	seedActiveProfile(t, "p", config.Profile{Host: "https://x"})
	svc := &fakeLoginService{resp: &sdk.LoginResponse{Success: false, Message: "bad password"}}
	err := runLogin(context.Background(), &LoginOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, svc)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth.bad_credential")
}

func TestValidateHost(t *testing.T) {
	require.NoError(t, validateHost("https://kb.example.com"))
	require.NoError(t, validateHost("http://localhost:8080"))
	require.Error(t, validateHost(""))
	require.Error(t, validateHost("ftp://x"))
	require.Error(t, validateHost("not a url"))
}

// TestLogin_NoHostNoName asserts the --host / --name flags are gone: `auth
// login` now authenticates the active profile (create it via `profile add`).
func TestLogin_NoHostNoName(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	cmd := NewCmdLogin(f, nil)
	assert.Nil(t, cmd.Flags().Lookup("host"), "--host flag must be removed")
	assert.Nil(t, cmd.Flags().Lookup("name"), "--name flag must be removed")
	assert.NotNil(t, cmd.Flags().Lookup("with-token"), "--with-token must remain")
}

// TestLogin_NoActiveProfile_Errors asserts that with no active profile
// configured, login returns a clear auth.unauthenticated error pointing the
// user at `profile add`.
func TestLogin_NoActiveProfile_Errors(t *testing.T) {
	iostreams.SetForTest(t)
	f, _ := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	// No seedActiveProfile: empty config.
	err := runLogin(context.Background(), &LoginOptions{}, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil)
	require.Error(t, err)
	var typed *cmdutil.Error
	require.ErrorAs(t, err, &typed)
	assert.Equal(t, cmdutil.CodeAuthUnauthenticated, typed.Code)
	assert.Contains(t, err.Error(), "profile add")
}

// TestLogin_UsesActiveProfileHost asserts login persists credentials under the
// active profile using that profile's stored host, and that an existing User
// is NOT clobbered when the server (API-key validator) returns it unchanged.
func TestLogin_UsesActiveProfileHost(t *testing.T) {
	iostreams.SetForTest(t)
	f, store := newTestFactoryWithConfig(t, prompt.AgentPrompter{})
	// Pre-seed "prod" with a host AND a user that must survive re-login.
	seedActiveProfile(t, "prod", config.Profile{Host: "https://prod.example.com", User: "existing@owner.com"})
	restore := stubAPIKeyValidator(func(_ context.Context, host, _ string) (*sdk.AuthUser, error) {
		assert.Equal(t, "https://prod.example.com", host, "validator must be called with the active profile's host")
		// Server returns nil user (e.g. /auth/me gave no email) - must NOT
		// wipe the existing User.
		return &sdk.AuthUser{}, nil
	})
	defer restore()
	opts := &LoginOptions{WithToken: true, StdinReader: strings.NewReader("sk-prod")}
	require.NoError(t, runLogin(context.Background(), opts, &cmdutil.FormatOptions{Mode: cmdutil.FormatText}, f, nil))

	got, _ := store.Get("prod", "api_key")
	assert.Equal(t, "sk-prod", got, "api key must be stored under the active profile")

	cfg, _ := f.Config()
	prof := cfg.Profiles["prod"]
	assert.Equal(t, "https://prod.example.com", prof.Host, "host must be preserved, not clobbered")
	assert.Equal(t, "existing@owner.com", prof.User, "existing User must NOT be wiped when server returns none")
	assert.NotEmpty(t, prof.APIKeyRef, "api-key ref must be set")
	assert.Equal(t, "prod", cfg.CurrentProfile, "active profile unchanged")
}

type failedLoginStore struct {
	*secrets.MemStore
	failRestore bool
}

func (s *failedLoginStore) Set(profile, key, value string) error {
	if key == "access" || (s.failRestore && key == "refresh" && value == "previous-refresh") {
		return errors.New("sensitive backend detail")
	}
	return s.MemStore.Set(profile, key, value)
}

func TestLoginAccessFailureNeverMixesPrincipals(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		previous, failRestore bool
	}{
		{"first login", false, false}, {"account switch", true, false}, {"rollback failed", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := iostreams.SetForTest(t)
			f, mem := newTestFactoryWithConfig(t, scriptedPrompter{})
			profile := config.Profile{Host: "https://example.test"}
			if tc.previous {
				profile.TokenRef = mem.Ref("demo", "access")
				profile.RefreshRef = mem.Ref("demo", "refresh")
				require.NoError(t, mem.Set("demo", "access", "previous-access"))
				require.NoError(t, mem.Set("demo", "refresh", "previous-refresh"))
			}
			seedActiveProfile(t, "demo", profile)
			f.Secrets = func() (secrets.Store, error) {
				return &failedLoginStore{MemStore: mem, failRestore: tc.failRestore}, nil
			}
			err := persistJWT(&LoginOptions{Profile: "demo"}, &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}, f,
				&sdk.LoginResponse{Success: true, Token: "replacement-access", RefreshToken: "replacement-refresh"})
			require.Error(t, err)
			require.Empty(t, out.String())
			require.NotContains(t, err.Error(), "sensitive")
			require.Contains(t, cmdutil.AsError(err).Hint, "auth login")
			for _, key := range []string{"access", "refresh"} {
				got, err := mem.Get("demo", key)
				if tc.previous && !tc.failRestore {
					require.NoError(t, err)
					require.Equal(t, "previous-"+key, got)
				} else {
					require.ErrorIs(t, err, secrets.ErrNotFound)
				}
			}
			cfg, err := config.Load()
			require.NoError(t, err)
			require.Equal(t, profile, cfg.Profiles["demo"])
		})
	}
}

func TestProfileStoreMismatchBlocksLoginExportAndRefresh(t *testing.T) {
	for _, tc := range []struct{ name, source, active string }{
		{"file to keyring", "file://", "keychain://"},
		{"keyring to file", "keychain://", "file://"},
		{"different file slot", "file://other/", "file://"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, _ := iostreams.SetForTest(t)
			f, mem := newTestFactoryWithConfig(t, scriptedPrompter{})
			store := &simulatedBackend{MemStore: mem, scheme: tc.active}
			f.Secrets = func() (secrets.Store, error) { return store, nil }
			profile := config.Profile{Host: "https://example.test", TokenRef: tc.source + "demo/access", RefreshRef: tc.source + "demo/refresh"}
			seedActiveProfile(t, "demo", profile)
			require.NoError(t, store.Set("demo", "access", "other-account"))
			require.NoError(t, store.Set("demo", "refresh", "other-refresh"))
			fopts := &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}
			login := &fakeLoginService{resp: &sdk.LoginResponse{Success: true, Token: "next-account", RefreshToken: "next-refresh"}}
			refresh := &fakeRefreshService{}
			for _, err := range []error{
				runToken(f, fopts),
				runRefresh(t.Context(), &RefreshOptions{}, fopts, f, stubSvc(refresh)),
				runLogin(t.Context(), &LoginOptions{Email: "requested", Password: "synthetic"}, fopts, f, login),
				persistAPIKey(&LoginOptions{Profile: "demo", Host: profile.Host, APIKey: "synthetic"}, fopts, f, nil),
				persistJWT(&LoginOptions{Profile: "demo", Host: profile.Host}, fopts, f, login.resp),
			} {
				require.Error(t, err)
				require.Equal(t, cmdutil.CodeLocalKeychainDenied, cmdutil.AsError(err).Code)
			}
			require.Empty(t, login.got.email)
			require.Empty(t, refresh.gotTok)
			require.Empty(t, out.String())
			got, err := mem.Get("demo", "access")
			require.NoError(t, err)
			require.Equal(t, "other-account", got)
			cfg, err := config.Load()
			require.NoError(t, err)
			require.Equal(t, profile, cfg.Profiles["demo"])
		})
	}
}

// Change the config destination after the secret write. The config that
// survives a process restart must still block consuming the replacement.
type interruptedLoginStore struct {
	*secrets.MemStore
	after func()
}

func (s *interruptedLoginStore) Set(profile, key, value string) error {
	if err := s.MemStore.Set(profile, key, value); err != nil {
		return err
	}
	if key == "access" || key == "api_key" {
		s.after()
	}
	return nil
}

func TestInterruptedProfileSaveBlocksCredentialsUntilRecovery(t *testing.T) {
	for _, mode := range []string{"jwt", "api_key"} {
		t.Run(mode, func(t *testing.T) {
			out, _ := iostreams.SetForTest(t)
			f, mem := newTestFactoryWithConfig(t, scriptedPrompter{})
			root := os.Getenv("XDG_CONFIG_HOME")
			blocked := filepath.Join(root, "blocked")
			require.NoError(t, os.WriteFile(blocked, nil, 0o600))
			first := config.Profile{Host: "https://example.test", User: "previous", TokenRef: mem.Ref("demo", "access"), RefreshRef: mem.Ref("demo", "refresh")}
			require.NoError(t, mem.Set("demo", "access", "previous-access"))
			require.NoError(t, mem.Set("demo", "refresh", "previous-refresh"))
			seedActiveProfile(t, "demo", first)
			store := &interruptedLoginStore{MemStore: mem, after: func() { t.Setenv("XDG_CONFIG_HOME", blocked) }}
			f.Secrets = func() (secrets.Store, error) { return store, nil }
			opts := &LoginOptions{Host: first.Host, Profile: "demo", APIKey: "replacement-key"}
			format := &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}
			resp := &sdk.LoginResponse{Token: "replacement-access", RefreshToken: "replacement-refresh", User: &sdk.AuthUser{Email: "next"}}
			var err error
			if mode == "jwt" {
				err = persistJWT(opts, format, f, resp)
			} else {
				err = persistAPIKey(opts, format, f, resp.User)
			}
			require.Error(t, err)
			require.Equal(t, cmdutil.CodeLocalFileIO, cmdutil.AsError(err).Code)
			t.Setenv("XDG_CONFIG_HOME", root)
			cfg, err := config.Load()
			require.NoError(t, err)
			require.True(t, cfg.Profiles["demo"].LoginPending)
			require.Equal(t, "previous", cfg.Profiles["demo"].User)
			file, err := config.Path()
			require.NoError(t, err)
			raw, err := os.ReadFile(file)
			require.NoError(t, err)
			require.NotContains(t, string(raw), "replacement-")
			require.Error(t, runToken(f, format))
			refresh := &fakeRefreshService{}
			require.Error(t, runRefresh(t.Context(), &RefreshOptions{}, format, f, stubSvc(refresh)))
			require.Empty(t, refresh.gotTok)
			require.Empty(t, out.String())
			store.after = func() {}
			if mode == "jwt" {
				require.NoError(t, persistJWT(opts, format, f, resp))
				cfg, err = config.Load()
				require.NoError(t, err)
				require.False(t, cfg.Profiles["demo"].LoginPending)
				require.Equal(t, "next", cfg.Profiles["demo"].User)
				require.NoError(t, runToken(f, format))
			} else {
				require.NoError(t, runLogout(&LogoutOptions{Yes: true}, format, f))
				cfg, err = config.Load()
				require.NoError(t, err)
				require.False(t, cfg.Profiles["demo"].LoginPending)
				for _, key := range []string{"access", "refresh", "api_key"} {
					_, err = mem.Get("demo", key)
					require.ErrorIs(t, err, secrets.ErrNotFound)
				}
			}
		})
	}
}

func TestModeChangeRetiresOnlyPreviousCredentials(t *testing.T) {
	_, _ = iostreams.SetForTest(t)
	f, mem := newTestFactoryWithConfig(t, scriptedPrompter{})
	opts := &LoginOptions{Profile: "demo", Host: "https://example.test", APIKey: "api-value"}
	seedActiveProfile(t, opts.Profile, config.Profile{Host: opts.Host})
	format := &cmdutil.FormatOptions{Mode: cmdutil.FormatJSON}
	for _, mode := range []string{"jwt", "jwt", "api", "api", "jwt"} {
		if mode == "jwt" {
			require.NoError(t, persistJWT(opts, format, f, &sdk.LoginResponse{Token: "access-value", RefreshToken: "refresh-value"}))
		} else {
			require.NoError(t, persistAPIKey(opts, format, f, nil))
		}
		for _, key := range []string{"access", "refresh", "api_key"} {
			got, err := mem.Get(opts.Profile, key)
			if (key == "api_key") == (mode == "api") {
				require.NoError(t, err)
				require.NotEmpty(t, got)
			} else {
				require.ErrorIs(t, err, secrets.ErrNotFound)
			}
		}
	}
}
