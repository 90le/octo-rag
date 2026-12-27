package issues

import (
	"testing"

	"github.com/Tencent/WeKnora/internal/octobusiness/shared"
	"github.com/stretchr/testify/require"
)

func TestManualSourceDigestDeterministic(t *testing.T) {
	a := ManualSourceDigest(`{"Content":"hi"}`, `{"ScopeID":"s1"}`)
	b := ManualSourceDigest(`{"Content":"hi"}`, `{"ScopeID":"s1"}`)
	c := ManualSourceDigest(`{"Content":"bye"}`, `{"ScopeID":"s1"}`)
	require.Equal(t, a, b)
	require.NotEqual(t, a, c)
	require.Len(t, a, 64)
}

func TestIssueServiceRequiresPrincipal(t *testing.T) {
	svc := NewService(shared.NewBase(nil, nil, nil, nil))
	_, err := svc.Contacts(t.Context(), "")
	require.ErrorIs(t, err, shared.ErrDenied)
}
