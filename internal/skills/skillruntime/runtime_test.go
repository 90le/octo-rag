package skillruntime

import (
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const declaration = `{"platforms":["linux-amd64"],"offline":true,"requires":[{"kind":"command","name":"python3","min":"v3.11","max":"v4"},{"kind":"font","name":"noto-cjk"}],"inputs":["csv"],"outputs":["html"],"check_id":"office-v1"}`

func TestRuntimeDeclaration(t *testing.T) {
	d, err := Parse(nil)
	require.NoError(t, err)
	require.Nil(t, d)
	for _, invalid := range []string{
		"", "null", "{}", strings.Repeat(" ", 32768) + declaration,
		strings.Replace(declaration, "python3", "python3 -c probe", 1),
		strings.Replace(declaration, "command", "shell", 1),
		strings.Replace(declaration, "v3.11", "v4", 1),
		strings.Replace(declaration, "v3.11", "latest", 1),
		strings.Replace(declaration, "office-v1", "../../probe", 1),
		strings.Replace(declaration, "{", `{"check_id":"other",`, 1),
		strings.Replace(declaration, "{", `{"probe":"sh run.sh",`, 1),
		strings.Replace(declaration, "{", `{"passed":true,`, 1),
	} {
		_, err = Parse(map[string][]byte{Manifest: []byte(invalid)})
		require.ErrorIs(t, err, ErrInvalid)
	}
	template := []byte("fixture")
	withTemplate := strings.Replace(declaration, "{", `{"templates":{"assets/template": "`+sum(template)+`"},`, 1)
	files := map[string][]byte{Manifest: []byte(withTemplate), "assets/template": template}
	_, err = Parse(files)
	require.NoError(t, err)
	files["assets/template"] = []byte("changed")
	_, err = Parse(files)
	require.ErrorIs(t, err, ErrInvalid)
}

func TestRuntimeCompatibility(t *testing.T) {
	d, err := Parse(map[string][]byte{Manifest: []byte(declaration)})
	require.NoError(t, err)
	env := Environment{
		Tenant: 7, NetworkFingerprint: "im-none", Channel: "octo-im", ConfigID: "office", Platform: "linux-amd64", Image: "sha256:" + strings.Repeat("a", 64),
		Offline: true, StagingPolicy: "im-v1", Verifier: "smoke-1",
		Capabilities: map[string]string{"command/python3": "v3.11.0", "font/noto-cjk": ""},
	}
	bundle := sum([]byte("archive"))
	grant := Access{Read: true, Execute: true, Deliver: true}
	require.Equal(t, "undeclared", Evaluate(nil, bundle, env, nil, grant).Reason)
	require.Equal(t, "unknown_environment", Evaluate(d, bundle, Environment{}, nil, grant).Reason)
	require.Equal(t, "not_probed", Evaluate(d, bundle, env, nil, grant).Reason)
	proof := Evidence{Fingerprint: env.Fingerprint(), BundleSHA256: bundle, CheckID: d.CheckID, CheckedAt: time.Now(), Passed: true}
	ready := Evaluate(d, bundle, env, &proof, grant)
	require.Equal(t, "passed", ready.Status)
	require.True(t, ready.Readable && ready.Executable && ready.Deliverable)
	readOnly := Evaluate(d, bundle, env, &proof, Access{Read: true})
	require.True(t, readOnly.Readable)
	require.False(t, readOnly.Executable)
	require.False(t, readOnly.Deliverable)
	noSend := Evaluate(d, bundle, env, &proof, Access{Read: true, Execute: true})
	require.True(t, noSend.Executable)
	require.False(t, noSend.Deliverable)
	require.False(t, Evaluate(d, bundle, env, &proof, Access{}).Readable)
	for _, change := range []func(*Environment){
		func(e *Environment) { e.Tenant++ },
		func(e *Environment) { e.Channel = "web" },
		func(e *Environment) { e.ConfigID = "other" },
		func(e *Environment) { e.Image = "sha256:" + strings.Repeat("b", 64) },
		func(e *Environment) { e.Capabilities["command/python3"] = "v3.12.0" },
		func(e *Environment) { e.StagingPolicy = "im-v2" },
		func(e *Environment) { e.Verifier = "smoke-2" },
		func(e *Environment) { e.Platform = "linux-arm64" },
		func(e *Environment) { e.Offline = false },
		func(e *Environment) { e.NetworkFingerprint = "" },
	} {
		other := env
		other.Capabilities = maps.Clone(env.Capabilities)
		change(&other)
		got := Evaluate(d, bundle, other, &proof, grant)
		require.Equal(t, "stale", got.Status)
		require.False(t, got.Executable || got.Deliverable)
	}
	require.Equal(t, "stale", Evaluate(d, sum(nil), env, &proof, grant).Status)
	proof.CheckID = "other"
	require.Equal(t, "stale", Evaluate(d, bundle, env, &proof, grant).Status)
	proof.CheckID = d.CheckID
	proof.Passed = false
	require.Equal(t, "probe_failed", Evaluate(d, bundle, env, &proof, grant).Reason)
	env.Capabilities["command/python3"] = "v4.0.0"
	require.Equal(t, "incompatible_version", Evaluate(d, bundle, env, nil, grant).Reason)
	env.Capabilities["command/python3"] = ""
	require.Equal(t, "unknown_version", Evaluate(d, bundle, env, nil, grant).Reason)
	delete(env.Capabilities, "command/python3")
	require.Equal(t, "missing_dependency", Evaluate(d, bundle, env, nil, grant).Reason)
}
