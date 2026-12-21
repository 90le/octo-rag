package cmdutil

import (
	"context"
	"errors"
	"strings"

	"github.com/Tencent/WeKnora/cli/internal/config"
	"github.com/Tencent/WeKnora/cli/internal/identity"
	"github.com/Tencent/WeKnora/cli/internal/secrets"
	sdk "github.com/Tencent/WeKnora/client"
)

// Refresher is the narrow SDK surface RefreshAndPersist depends on.
// *sdk.Client satisfies it implicitly; tests inject fakes.
type Refresher interface {
	RefreshToken(ctx context.Context, refreshToken string) (*sdk.RefreshTokenResponse, error)
}

// RefreshAndPersist reads the stored refresh token for profileName, exchanges it
// for a new access + refresh pair via refresher, and writes both back to the
// secrets store. Returns the new access token (the refresh is already
// persisted as a side-effect, so callers only need the access value to
// retry the original request).
//
// Single canonical implementation shared by `octo-rag auth refresh` and the
// AuthRetryTransport's refresh closure - both used to inline the same
// six-step sequence with subtly diverging error wording.
func RefreshAndPersist(ctx context.Context, store secrets.Store, refresher Refresher, profileName string) (string, error) {
	refresh, err := store.Get(profileName, "refresh")
	// A read failure means the local store is unusable (keychain denied,
	// unreadable file) — a different failure from "no refresh token stored",
	// and it must not send agents down the re-login path.
	if err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return "", NewError(CodeLocalKeychainDenied, "load refresh token")
	}
	if errors.Is(err, secrets.ErrNotFound) || refresh == "" {
		return "", &Error{
			Code:    CodeAuthTokenExpired,
			Message: "refresh token missing for profile " + profileName,
			Hint:    identity.Text("run `octo-rag auth login` to re-authenticate"),
		}
	}

	resp, err := refresher.RefreshToken(ctx, refresh)
	if err != nil {
		// Preserve the HTTP classification through a transport retry without
		// copying a response body that might echo the rejected credential.
		var apiErr *sdk.APIError
		if errors.As(err, &apiErr) {
			return "", WrapHTTP(&sdk.APIError{StatusCode: apiErr.StatusCode, Code: apiErr.Code}, "refresh access token")
		}
		if ctx.Err() != nil {
			return "", WrapHTTP(ctx.Err(), "refresh access token")
		}
		return "", NewError(ClassifyHTTPError(err), "refresh access token")
	}
	if resp == nil || !resp.Success || resp.AccessToken == "" || resp.RefreshToken == "" {
		return "", &Error{
			Code:    CodeAuthTokenExpired,
			Message: "refresh token rejected",
			Hint:    identity.Text("run `octo-rag auth login` to re-authenticate"),
		}
	}

	if err := persistTokens(store, profileName, resp.AccessToken, resp.RefreshToken, true); err != nil {
		return "", err
	}
	return resp.AccessToken, nil
}

// ErrLoginCleanup marks a partial keyring login whose rollback could not
// be verified. The pending profile must remain blocked in this case.
var ErrLoginCleanup = errors.New("login cleanup incomplete")

// PersistLoginTokens replaces credentials during interactive login. Unlike
// a rotation, a replacement can belong to a different user.
func PersistLoginTokens(store secrets.Store, profile, access, refresh string) error {
	return persistTokens(store, profile, access, refresh, false)
}

func persistTokens(store secrets.Store, profile, access, refresh string, rotating bool) error {
	if pair, ok := store.(interface {
		SetTokenPair(string, string, string) error
	}); ok {
		if err := pair.SetTokenPair(profile, access, refresh); err != nil {
			return NewError(CodeLocalKeychainDenied, "save token pair").WithHint(identity.Text("check credential storage and run `octo-rag auth login` if the previous refresh token has expired"))
		}
		return nil
	}
	var previous string
	if !rotating {
		var err error
		previous, err = store.Get(profile, "refresh")
		if err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return NewError(CodeLocalKeychainDenied, "read previous login state")
		}
	}
	if refresh != "" {
		if err := store.Set(profile, "refresh", refresh); err != nil {
			return NewError(CodeLocalKeychainDenied, "save refresh token").WithHint(identity.Text("unlock credential storage and run `octo-rag auth login` if the previous refresh token has expired"))
		}
	} else if err := store.Delete(profile, "refresh"); err != nil && !errors.Is(err, secrets.ErrNotFound) {
		return NewError(CodeLocalKeychainDenied, "clear obsolete refresh token")
	}
	if err := store.Set(profile, "access", access); err != nil {
		failure := NewError(CodeLocalKeychainDenied, "save access token")
		if rotating {
			// Rotation may have invalidated the previous refresh token.
			return failure.WithHint(identity.Text("refresh token saved. Restore credential storage access and run `octo-rag auth refresh` for this profile"))
		}
		// Login can switch principals. Never keep the replacement refresh
		// token with the previous user's access token after a failed login.
		var rollback error
		if previous != "" {
			rollback = store.Set(profile, "refresh", previous)
		} else {
			rollback = store.Delete(profile, "refresh")
		}
		if rollback != nil && (previous != "" || !errors.Is(rollback, secrets.ErrNotFound)) {
			// If restoration is unavailable, retire both slots. Don't tell
			// the caller to refresh a potentially mixed account.
			if cleanup := deleteTokenPair(store, profile); cleanup != nil {
				failure.Cause = ErrLoginCleanup
				return failure.WithHint("Credential cleanup failed. Do not use this profile until the keyring has been cleared and you have logged in again.")
			}
		}
		return failure.WithHint(identity.Text("restore keyring access and run `octo-rag auth login` again"))
	}
	return nil
}

// CheckProfileStore rejects implicit changes of backend or slot. Login
// and cleanup can use this check to repair an interrupted replacement.
func CheckProfileStore(store secrets.Store, p config.Profile, profile string) error {
	// A failed keyring probe can select the file fallback (or vice versa).
	// A missing slot in that other backend proves nothing about the original.
	// Only compare known backend schemes; custom stores own their references.
	known := func(s string) bool { return strings.HasPrefix(s, "keychain://") || strings.HasPrefix(s, "file://") }
	for key, ref := range map[string]string{"access": p.TokenRef, "refresh": p.RefreshRef, "api_key": p.APIKeyRef} {
		if ref == "" {
			continue
		}
		active := store.Ref(profile, key)
		if known(ref) && known(active) && ref != active {
			return NewError(CodeLocalKeychainDenied, "the original credential store is unavailable").
				WithHint("Restore the original keyring or file storage before retrying this command.")
		}
	}
	return nil
}

// CheckProfileCredentials is required before any stored credential is
// loaded, exported or exchanged, including a transport's automatic retry.
func CheckProfileCredentials(store secrets.Store, p config.Profile, profile string) error {
	if err := CheckProfileStore(store, p, profile); err != nil {
		return err
	}
	if p.LoginPending {
		return NewError(CodeLocalKeychainDenied, "credential replacement did not complete").
			WithHint(identity.Text("run `octo-rag auth login` again or clear the profile with `octo-rag auth logout`"))
	}
	return nil
}

// ClearProfileSecrets removes referenced credentials before logout or
// profile removal drops the references required for a retry.
func ClearProfileSecrets(store secrets.Store, p config.Profile, profile string) error {
	if err := CheckProfileStore(store, p, profile); err != nil {
		return err
	}
	failure := NewError(CodeLocalKeychainDenied, "could not remove stored credentials").
		WithHint("Restore credential storage access and retry the original command with explicit confirmation.")
	if p.TokenRef != "" || p.RefreshRef != "" {
		if err := deleteTokenPair(store, profile); err != nil {
			return failure
		}
	}
	if p.APIKeyRef != "" {
		if err := store.Delete(profile, "api_key"); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			return failure
		}
	}
	return nil
}

func deleteTokenPair(store secrets.Store, profile string) error {
	if pair, ok := store.(interface{ DeleteTokenPair(string) error }); ok {
		err := pair.DeleteTokenPair(profile)
		if errors.Is(err, secrets.ErrNotFound) {
			return nil
		}
		return err
	}
	// Attempt both slots even if one fails. Removing either prevents
	// automatic refresh from mixing identities after an interrupted login.
	var failure error
	for _, key := range []string{"refresh", "access"} {
		if err := store.Delete(profile, key); err != nil && !errors.Is(err, secrets.ErrNotFound) {
			failure = err
		}
	}
	return failure
}
