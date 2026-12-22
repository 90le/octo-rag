// Package skillruntime evaluates trusted observations against a declarative skill
// contract. It does not run probes, grant tools or read host state.
package skillruntime

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/mod/semver"
	"gopkg.in/yaml.v3"
)

// Manifest names the optional declaration at the root of the skill archive.
const Manifest = "octo-runtime.json"

var (
	// ErrInvalid rejects a malformed or unsafe runtime declaration.
	ErrInvalid = errors.New("invalid octo-runtime.json declaration")
	identifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._+-]{0,95}$`)
	digest     = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

// Requirement identifies a capability, never a shell command line.
// Bounds are optional, with inclusive minimum and exclusive maximum.
type Requirement struct {
	Kind string `json:"kind" yaml:"kind"`
	Name string `json:"name" yaml:"name"`
	Min  string `json:"min,omitempty" yaml:"min"`
	Max  string `json:"max,omitempty" yaml:"max"`
}

// Declaration describes the capabilities and templates required by one skill version.
type Declaration struct {
	Platforms []string          `json:"platforms" yaml:"platforms"`
	Offline   *bool             `json:"offline" yaml:"offline"`
	Requires  []Requirement     `json:"requires" yaml:"requires"`
	Templates map[string]string `json:"templates,omitempty" yaml:"templates"`
	Inputs    []string          `json:"inputs" yaml:"inputs"`
	Outputs   []string          `json:"outputs" yaml:"outputs"`
	CheckID   string            `json:"check_id" yaml:"check_id"`
}

func validIDs(ids []string) bool {
	return len(ids) > 0 && !slices.ContainsFunc(ids, func(s string) bool { return !identifier.MatchString(s) })
}

// Parse keeps old archives usable without treating them as independently tested.
func Parse(files map[string][]byte) (*Declaration, error) {
	data, ok := files[Manifest]
	if !ok {
		return nil, nil
	}
	if len(data) > 32768 || !json.Valid(data) {
		return nil, ErrInvalid
	}
	// YAML's strict struct decoder rejects duplicate mapping keys. Require JSON
	// as well, so YAML directives, tags and alias expansion are not accepted.
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true)
	var d Declaration
	if decoder.Decode(&d) != nil || json.Unmarshal(data, &d) != nil || !validIDs(d.Platforms) ||
		!validIDs(d.Inputs) || !validIDs(d.Outputs) || d.Offline == nil || d.Requires == nil ||
		!identifier.MatchString(d.CheckID) {
		return nil, ErrInvalid
	}
	seen := map[string]bool{}
	for _, r := range d.Requires {
		switch r.Kind {
		case "command", "library", "font", "renderer":
		default:
			return nil, ErrInvalid
		}
		key := r.Kind + "/" + r.Name
		if seen[key] || !identifier.MatchString(r.Name) || (r.Min != "" && !semver.IsValid(r.Min)) ||
			(r.Max != "" && !semver.IsValid(r.Max)) || (r.Min != "" && r.Max != "" && semver.Compare(r.Min, r.Max) >= 0) {
			return nil, ErrInvalid
		}
		seen[key] = true
	}
	for name, want := range d.Templates {
		content, found := files[name]
		if !found || !fs.ValidPath(name) || strings.ContainsAny(name, "\\:") || !digest.MatchString(want) || sum(content) != want {
			return nil, ErrInvalid
		}
	}
	return &d, nil
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

// Environment comes from the server's runtime inventory. Image is the actual
// immutable image digest (IM) or effective snapshot identity (Web). No secrets.
type Environment struct {
	NetworkFingerprint                                          string
	Tenant                                                      uint64
	Channel, ConfigID, Image, Platform, StagingPolicy, Verifier string
	Offline                                                     bool
	// Keys are kind/name. A known capability without version can satisfy
	// only an unversioned requirement. A nil inventory means no observation.
	Capabilities map[string]string
}

// Fingerprint binds probe results to an immutable execution environment.
func (env Environment) Fingerprint() string {
	if env.Tenant == 0 || (env.Channel != "octo-im" && env.Channel != "web") ||
		env.ConfigID == "" || env.Image == "" || env.NetworkFingerprint == "" || env.StagingPolicy == "" ||
		env.Verifier == "" {
		return ""
	}
	if env.Channel == "octo-im" && (!strings.HasPrefix(env.Image, "sha256:") || !digest.MatchString(strings.TrimPrefix(env.Image, "sha256:"))) {
		return ""
	}
	encoded, err := json.Marshal(env)
	if err != nil {
		return ""
	}
	return sum(encoded)
}

// Evidence is a single trusted probe result. It cannot be supplied by the
// skill, nor is it proof that a particular user may execute or send anything.
type Evidence struct {
	Fingerprint, BundleSHA256, CheckID string
	CheckedAt                          time.Time
	Passed                             bool
}

// Access represents independently verified permissions for this operation.
type Access struct {
	Read, Execute, Deliver bool
}

// Decision reports compatibility separately from runtime and delivery permissions.
type Decision struct {
	Status      string     `json:"status"`
	Reason      string     `json:"reason,omitempty"`
	Readable    bool       `json:"readable"`
	Executable  bool       `json:"executable"`
	Deliverable bool       `json:"deliverable"`
	Fingerprint string     `json:"fingerprint,omitempty"`
	CheckedAt   *time.Time `json:"checked_at,omitempty"`
}

// Evaluate returns conservative capability flags for this combination only.
// Satisfying the inventory is necessary but not sufficient to claim success.
func Evaluate(d *Declaration, bundle string, env Environment, proof *Evidence, access Access) Decision {
	out := Decision{Status: "untested"}
	if !access.Read || !digest.MatchString(bundle) {
		out.Reason = "unavailable"
		return out
	}
	out.Readable = true
	if d == nil {
		out.Reason = "undeclared"
		return out
	}
	out.Fingerprint = env.Fingerprint()
	if proof != nil && (proof.CheckedAt.IsZero() || out.Fingerprint == "" || proof.Fingerprint != out.Fingerprint ||
		proof.BundleSHA256 != bundle || proof.CheckID != d.CheckID) {
		out.Status, out.Reason = "stale", "evidence_changed"
		return out
	}
	if out.Fingerprint == "" {
		out.Reason = "unknown_environment"
		return out
	}
	if env.Platform == "" || env.Capabilities == nil {
		out.Reason = "unknown_inventory"
		return out
	}
	if !slices.Contains(d.Platforms, env.Platform) || (env.Channel == "octo-im" && !env.Offline) ||
		(env.Offline && (d.Offline == nil || !*d.Offline)) {
		out.Status, out.Reason = "failed", "platform_or_network"
		return out
	}
	for _, r := range d.Requires {
		version, ok := env.Capabilities[r.Kind+"/"+r.Name]
		if !ok {
			out.Status, out.Reason = "failed", "missing_dependency"
			return out
		}
		if (r.Min != "" || r.Max != "") && !semver.IsValid(version) {
			out.Reason = "unknown_version"
			return out
		}
		if (r.Min != "" && semver.Compare(version, r.Min) < 0) || (r.Max != "" && semver.Compare(version, r.Max) >= 0) {
			out.Status, out.Reason = "failed", "incompatible_version"
			return out
		}
	}
	if proof == nil {
		out.Reason = "not_probed"
		return out
	}
	out.CheckedAt = &proof.CheckedAt
	if !proof.Passed {
		out.Status, out.Reason = "failed", "probe_failed"
		return out
	}
	out.Status = "passed"
	out.Executable = access.Execute
	out.Deliverable = access.Execute && access.Deliver
	return out
}
