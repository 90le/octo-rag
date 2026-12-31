package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Tencent/WeKnora/internal/skills/skillruntime"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/workspace"
	"golang.org/x/text/cases"
	"gorm.io/gorm"
)

var (
	// ErrWorkspaceConflict covers stale heads and reuse of an operation with different input.
	ErrWorkspaceConflict = errors.New("workspace revision conflict")
	// ErrWorkspaceUnavailable deliberately hides existence, authorization and storage details.
	ErrWorkspaceUnavailable = errors.New("workspace revision unavailable")
	// ErrWorkspaceSourceProvenance marks a workspace revision or commit rejection
	// caused by revoked or invalid knowledge source evidence rather than a
	// sandbox runtime outage. Always joined with ErrWorkspaceUnavailable for
	// backwards compatibility with callers checking ErrWorkspaceUnavailable.
	ErrWorkspaceSourceProvenance = errors.New("workspace source provenance rejected")
	// ErrWorkspaceManifest denotes invalid or incomplete server-prepared content.
	ErrWorkspaceManifest = errors.New("invalid workspace manifest")
	workspaceHash        = regexp.MustCompile("^[a-f0-9]{64}$")
)

func errWorkspaceProvenance() error {
	return errors.Join(ErrWorkspaceUnavailable, ErrWorkspaceSourceProvenance)
}

// WorkspaceScope must come from the trusted session mapping. Generation changes
// on rebinding, account changes, forks or session recreation, never a filename.
type WorkspaceScope struct {
	TenantID                                                                           uint64
	ProjectID, SessionID, Subject, AgentID, Channel, Generation                        string
	ConnectionID, BotID, BotGeneration, ConversationID, ConversationKind, SubchannelID string
}

func workspaceID(s string) bool {
	return s != "" && len(s) <= 128 && utf8.ValidString(s) && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (s WorkspaceScope) valid() bool {
	if s.TenantID == 0 || !workspaceID(s.ProjectID) || !workspaceID(s.SessionID) || !workspaceID(s.Subject) ||
		!workspaceID(s.AgentID) || !workspaceID(s.Generation) {
		return false
	}
	if s.Channel == "web" {
		return s.ConnectionID == "" && s.BotID == "" && s.BotGeneration == "" && s.ConversationID == "" &&
			s.ConversationKind == "" && s.SubchannelID == ""
	}
	if s.Channel != "im" || !workspaceID(s.ConnectionID) || !workspaceID(s.BotID) || !workspaceID(s.BotGeneration) ||
		!workspaceID(s.ConversationID) {
		return false
	}
	switch s.ConversationKind {
	case "private", "group":
		return s.SubchannelID == ""
	case "subchannel":
		return workspaceID(s.SubchannelID)
	default:
		return false
	}
}

// WorkspaceRuntime pins identity only. No environment variables, receipts or authority.
type WorkspaceRuntime struct {
	SkillID, BundleSHA256, EnvironmentFingerprint, TemplateSHA256 string
}

// NewWorkspaceRuntime records the effective environment, not the caller's preferred template.
func NewWorkspaceRuntime(id, bundle, template string, env skillruntime.Environment) WorkspaceRuntime {
	return WorkspaceRuntime{SkillID: id, BundleSHA256: bundle, EnvironmentFingerprint: env.Fingerprint(), TemplateSHA256: template}
}

// WorkspaceFile references an immutable catalog object. Paths belong to the
// revision. Changing a filename alone does not produce a new content version.
type WorkspaceFile struct {
	SourceDeps                                      *types.WorkspaceSourceDeps `json:"source_deps,omitempty"`
	FileID, VersionID, Path, Kind, Resource, SHA256 string
	Size                                            int64
	Dependencies                                    map[string]string
	Sources                                         []types.KnowledgeOriginalRef
	SourceRefs                                      []types.WorkspaceSourceRef `json:"source_refs,omitempty"`
}

// WorkspaceCommit is the complete desired tree. ExpectedRevision controls
// concurrency; BaseRevision identifies the selected source (possibly older).
type WorkspaceCommit struct {
	EmptyReset                                                   bool `json:"empty_reset,omitempty"`
	OperationID, TurnID, Creator, BaseRevision, ExpectedRevision string
	Runtime                                                      *WorkspaceRuntime
	Files                                                        []WorkspaceFile
}

// WorkspaceDeliveryRef identifies the exact artifact proposed for association.
// This input reaches the authorization callback only, never the revision body.
type WorkspaceDeliveryRef struct {
	MessageID     string
	ArtifactIndex int
	SHA256        string
}

// WorkspaceManifest is a snapshot; a restored base receives a new revision ID.
type WorkspaceManifest struct {
	Delivery *WorkspaceDeliveryRef `json:"-"`
	WorkspaceCommit
	RevisionID string
	Sequence   int64
	CreatedAt  time.Time
}

// workspaceAuthorizer is required even for retries. It must check live identity,
// rights to every supplied resource and provenance, and the current write fence.
// Use tx for DB reads; do not re-enter the pool while holding the project lock.
type workspaceAuthorizer func(ctx context.Context, tx *gorm.DB, scope WorkspaceScope, action string, manifest *WorkspaceManifest) (WorkspaceDecision, error)

func workspaceDigest(body []byte) string {
	sum := sha256.Sum256(body)
	return hex.EncodeToString(sum[:])
}

// WorkspaceVersionID includes explicit dependency versions and inherited sources.
func WorkspaceVersionID(f WorkspaceFile) string {
	f.Path, f.VersionID = "", ""
	if d := f.SourceDeps; d != nil && len(d.DocIDs)+len(d.KBIDs) == 0 {
		f.SourceDeps = nil
	}
	b, _ := json.Marshal(f)
	return workspaceDigest(b)
}

func safeWorkspacePath(value string) bool {
	return workspace.IsSafePersistentPath(value)
}

func validateWorkspaceCommit(scope WorkspaceScope, c WorkspaceCommit) error {
	if !workspaceID(c.OperationID) || !workspaceID(c.TurnID) || c.Creator != scope.Subject ||
		len(c.Files) > 4096 {
		return ErrWorkspaceManifest
	}
	if c.EmptyReset {
		if len(c.Files) != 0 || !workspaceID(c.ExpectedRevision) || c.BaseRevision != "" || c.Runtime != nil {
			return ErrWorkspaceManifest
		}
		return nil
	}
	if (c.ExpectedRevision == "") != (c.BaseRevision == "") || len(c.Files) == 0 {
		return ErrWorkspaceManifest
	}
	if r := c.Runtime; r != nil && (!workspaceID(r.SkillID) || !workspaceHash.MatchString(r.BundleSHA256) ||
		!workspaceHash.MatchString(r.EnvironmentFingerprint) || (r.TemplateSHA256 != "" && !workspaceHash.MatchString(r.TemplateSHA256))) {
		return ErrWorkspaceManifest
	}
	versions := map[string]string{}
	paths := map[string]bool{}
	fold := cases.Fold()
	for _, f := range c.Files {
		_, valid := types.ParseResourcePath(f.Resource)
		key := fold.String(f.Path)
		if !valid || strings.TrimSpace(f.Resource) != f.Resource || !workspaceID(f.FileID) || !workspaceID(f.Kind) ||
			versions[f.FileID] != "" || paths[key] || !safeWorkspacePath(f.Path) || f.Size < 0 || f.Size > 1<<40 ||
			!workspaceHash.MatchString(f.SHA256) || f.VersionID != WorkspaceVersionID(f) || len(f.SourceRefs) > 4096 || !validWorkspaceDeps(f.SourceDeps) {
			return ErrWorkspaceManifest
		}
		paths[key] = true
		versions[f.FileID] = f.VersionID
		for _, src := range f.Sources {
			if src.TenantID != scope.TenantID || !workspaceID(src.KnowledgeBaseID) || !workspaceID(src.KnowledgeID) ||
				!workspaceID(src.PolicyRevision) || !workspaceID(src.SourceRevision) || !workspaceID(src.ResourceID) ||
				!workspaceHash.MatchString(src.SHA256) || !workspaceHash.MatchString(src.SourceSHA256) || src.Size < 0 {
				return ErrWorkspaceManifest
			}
		}
		for _, src := range f.SourceRefs {
			if validateWorkspaceSourceRef(scope, src) != nil {
				return ErrWorkspaceManifest
			}
		}
	}
	for _, f := range c.Files {
		for fileID, version := range f.Dependencies {
			if fileID == f.FileID || version == "" || versions[fileID] != version {
				return ErrWorkspaceManifest
			}
		}
		prefix := fold.String(f.Path)
		for {
			i := strings.LastIndex(prefix, "/")
			if i < 0 {
				break
			}
			prefix = prefix[:i]
			if paths[prefix] {
				return ErrWorkspaceManifest
			}
		}
	}
	return nil
}
