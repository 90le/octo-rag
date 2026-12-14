// Package identity centralizes the names accepted by the Octo CLI. The aliases
// run the same command tree and share the existing profile and project stores.
package identity

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	// Primary is the product's normal command name.
	Primary = "octo-rag"
	// Alternate is opt-in only. Never install over the Octo messaging client.
	Alternate = "octo"
	// Legacy preserves existing shell scripts and agent registrations.
	Legacy = "weknora"

	// A separate Octo messaging client already uses OCTO_TOKEN.
	prefix       = "OCTO_RAG_"
	legacyPrefix = "WEKNORA_"
)

// Command returns a known executable name, never an arbitrary argv[0] string.
func Command() string {
	name := strings.TrimSuffix(strings.ToLower(filepath.Base(os.Args[0])), ".exe")
	switch name {
	case Alternate, Legacy:
		return name
	default:
		return Primary
	}
}

var (
	legacyText    = commandText(Legacy, legacyPrefix)
	alternateText = commandText(Alternate, prefix)
)

func commandText(name, envPrefix string) *strings.Replacer {
	return strings.NewReplacer(
		Primary+" ", name+" ", "`"+Primary+"`", "`"+name+"`",
		`"`+Primary+`"`, `"`+name+`"`, Primary+",", name+",", Primary+"'s", name+"'s",
		prefix, envPrefix,
	)
}

// Text renders *static* command help, skill templates and hints for the
// selected alias. Call before formatting in user arguments or server output.
func Text(template string) string {
	switch Command() {
	case Legacy:
		return legacyText.Replace(template)
	case Alternate:
		return alternateText.Replace(template)
	default:
		return template
	}
}

func prefixes() (string, string) {
	if Command() == Legacy {
		return legacyPrefix, prefix
	}
	return prefix, legacyPrefix
}

// Pick connection data as one unit. In particular, do not pair a credential
// from one namespace with a host or KB supplied by the other.
var connectionKeys = [...]string{"HOST", "PROFILE", "TOKEN", "API_KEY", "EXTERNAL_USER_TOKEN", "EMPLOYEE_TOOLS", "KB_ID", "BASE_URL"}

func hasConnection(p string) bool {
	for _, k := range connectionKeys {
		if strings.TrimSpace(os.Getenv(p+k)) != "" {
			return true
		}
	}
	return false
}

// MixedConnection reports an ambiguous combination of namespaces. A complete
// preferred connection wins even when a second CLI profile is in the shell.
func MixedConnection() bool {
	first, second := prefixes()
	if !hasConnection(first) || !hasConnection(second) {
		return false
	}
	// Never select a different namespace when an explicit employee identity is present.
	if os.Getenv(first+"EXTERNAL_USER_TOKEN") != "" || os.Getenv(second+"EXTERNAL_USER_TOKEN") != "" {
		return true
	}
	return strings.TrimSpace(os.Getenv(first+"HOST")) == "" ||
		(strings.TrimSpace(os.Getenv(first+"TOKEN")) == "" && strings.TrimSpace(os.Getenv(first+"API_KEY")) == "")
}

// Key reports the actual env var name, also used in config diagnostics.
func Key(suffix string) string {
	first, second := prefixes()
	for _, key := range connectionKeys {
		if suffix == key {
			if !hasConnection(first) && hasConnection(second) {
				return second + suffix
			}
			return first + suffix
		}
	}
	if os.Getenv(first+suffix) == "" && os.Getenv(second+suffix) != "" {
		return second + suffix
	}
	return first + suffix
}

// Env returns the effective value for a CLI setting without changing the
// process environment inherited by any child.
func Env(suffix string) string { return os.Getenv(Key(suffix)) }
