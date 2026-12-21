package cmdutil

import (
	"context"
	"errors"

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

	if err := PersistTokens(store, profileName, resp.AccessToken, resp.RefreshToken); err != nil {
		return "", err
	}
	return resp.AccessToken, nil
}

// PersistTokens is shared by login and refresh. File storage commits one
// record. Keyrings expose independent slots: keep the new refresh token
// when access storage fails, since rotation may invalidate the old one.
func PersistTokens(store secrets.Store, profile, access, refresh string) error {
	if pair, ok := store.(interface {
		SetTokenPair(string, string, string) error
	}); ok {
		if err := pair.SetTokenPair(profile, access, refresh); err != nil {
			return NewError(CodeLocalKeychainDenied, "save token pair").WithHint(identity.Text("check credential storage and run `octo-rag auth login` if the previous refresh token has expired"))
		}
		return nil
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
		if refresh != "" {
			failure.WithHint(identity.Text("refresh token saved. Restore credential storage access and run `octo-rag auth refresh` for this profile"))
		}
		return failure
	}
	return nil
}
