package types

import (
	"context"
	"strings"
)

// Only the native channel's verified creation path can set this marker. A
// subsequent user binding does not change where a conversation originated.
type octoSessionCreationKey struct{}

// WithOctoSessionCreation marks a session created by the trusted Octo adapter.
func WithOctoSessionCreation(ctx context.Context) context.Context {
	return context.WithValue(ctx, octoSessionCreationKey{}, true)
}

// IsOctoSessionCreation reports whether the trusted adapter initiated creation.
func IsOctoSessionCreation(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	native, _ := ctx.Value(octoSessionCreationKey{}).(bool)
	return native
}

// SessionAllowsWebSandbox is a negative gate, never an ownership check.
// A persisted mapping (even when retired) is checked separately by the
// service. The old description can only restrict access, never grant it.
func SessionAllowsWebSandbox(s *Session) bool {
	if s == nil || (s.WebSandboxAllowed != nil && !*s.WebSandboxAllowed) || s.OwnerAuthSource == AuthSourceIM {
		return false
	}
	octo := func(platform string) bool { return strings.EqualFold(strings.TrimSpace(platform), "octo") }
	if octo(s.IMPlatform) || (s.IMOrigin != nil && octo(s.IMOrigin.Platform)) {
		return false
	}
	switch strings.TrimSpace(s.Description) {
	case "Auto-created from octo IM integration", "Thread-based session from octo IM":
		return false
	}
	return true
}
