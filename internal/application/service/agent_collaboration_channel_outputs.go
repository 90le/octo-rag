package service

import (
	"context"
	"encoding/json"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/agent/collaboration"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"gorm.io/gorm"
)

// ChannelTaskOutput is a parent-only projection, never a public status or a
// worker tool. A final answer can be exported as text but cannot name files.
type ChannelTaskOutput struct {
	RunID  string
	Answer string
	Files  types.MessageArtifacts
}

// ReadChannelTaskOutputs reconstructs the IM scope from this turn's trusted
// capability. The worker leases have already ended by the time QA returns.
func ReadChannelTaskOutputs(ctx context.Context, db *gorm.DB, sessionID, messageID string) ([]ChannelTaskOutput, error) {
	chCap := types.ChannelCollaborationFromContext(ctx)
	scope, err := channelCollaborationScope(ctx, chCap, sessionID, messageID)
	if err != nil || db == nil || chCap.Reauthorize(ctx) != nil {
		return nil, collaboration.ErrScope
	}
	g, err := collaboration.NewStore(db).Read(ctx, scope)
	if err != nil || g.Scope != scope || g.Status != "completed" || g.LocalOwner == "" || len(g.Members) > types.MaxCollaborationMembers {
		return nil, collaboration.ErrScope
	}
	revision := revisionFrom(ctx)
	var out []ChannelTaskOutput
	for _, m := range g.Members {
		if m == nil || m.Inherited || len(m.Runs) == 0 || m.SessionID == "" || m.SessionID == sessionID {
			continue
		}
		if revision != nil && (m.Name != revision.Member || m.AgentID != revision.AgentID) {
			continue
		}
		run := m.Runs[len(m.Runs)-1]
		if run == nil || run.ID == "" || run.CancelRequested || run.Inherited || !run.Result.CanDeliverArtifacts(run.State) {
			continue
		}
		// Finish publishes the answer into the mailbox and clears the duplicate in
		// Run.Result. Only the terminal event for this member's latest run counts.
		var result collaboration.Result
		found := false
		for _, e := range g.Events {
			if e.RunID != run.ID || e.From != m.Name || e.Kind != "succeeded" {
				continue
			}
			var payload struct {
				SessionID string               `json:"session_id"`
				Result    collaboration.Result `json:"result"`
			}
			if found || json.Unmarshal([]byte(e.Content), &payload) != nil || payload.SessionID != m.SessionID || !payload.Result.CanDeliverArtifacts(e.Kind) {
				return nil, collaboration.ErrScope
			}
			result = payload.Result
			found = true
		}
		if !found {
			continue
		}
		if revision != nil && (!revision.matches(scope, m.SessionID, run.ID) || len(result.Artifacts) != 1) {
			return nil, collaboration.ErrScope
		}
		item := ChannelTaskOutput{RunID: run.ID, Answer: result.Answer}
		if !slices.EqualFunc(run.Result.Artifacts, result.Artifacts, sameChannelFile) {
			return nil, collaboration.ErrScope
		}
		if len(result.Artifacts) > 0 {
			if len(result.Artifacts) > 5 || result.MessageID != run.ID || run.Result.MessageID != run.ID {
				return nil, collaboration.ErrScope
			}
			files, err := verifiedChannelFiles(ctx, db, scope, m.SessionID, run.ID, result.Artifacts)
			if err != nil {
				return nil, err
			}
			// Recheck after resolving the committed child version. Never call
			// the channel (which may need its own DB connection) inside the
			// transaction which inserts a new delegated file.
			if revision != nil {
				if _, err := revision.read(ctx); err != nil {
					return nil, err
				}
			}
			item.Files = files
		}
		out = append(out, item)
	}
	return out, nil
}

func sameChannelFile(a, b types.MessageArtifact) bool {
	return !a.Deleted() && !b.Deleted() && a.URL == b.URL && a.FileName == b.FileName &&
		a.FileSize == b.FileSize && a.ContentHash == b.ContentHash
}

// Runtime-provided file references need a matching tenant, delegated session,
// completed child message, stable position and content digest. A resource URL
// in the answer, a name, or another session's object is never sufficient.
func verifiedChannelFiles(ctx context.Context, db *gorm.DB, scope collaboration.Scope, child, id string, want types.MessageArtifacts) (types.MessageArtifacts, error) {
	if db == nil || child == "" || child == scope.SessionID || id == "" || len(want) == 0 || len(want) > 5 {
		return nil, collaboration.ErrScope
	}
	var rows []types.MessageArtifactRecord
	err := db.WithContext(ctx).Table("message_artifacts AS a").Select("a.*").
		Joins("JOIN messages m ON m.id=a.message_id AND m.session_id=a.session_id").
		Joins("JOIN sessions s ON s.id=m.session_id").
		Where("s.id=? AND s.tenant_id=? AND s.user_id=? AND s.kind=? AND s.deleted_at IS NULL", child, scope.TenantID, scope.UserID, types.SessionKindAgentDelegated).
		Where("m.id=? AND m.role='assistant' AND m.is_completed=? AND m.is_fallback=? AND m.deleted_at IS NULL", id, true, false).
		Order("a.position").Limit(6).Find(&rows).Error
	if err != nil || len(rows) != len(want) {
		return nil, collaboration.ErrScope
	}
	files := make(types.MessageArtifacts, len(rows))
	for i, row := range rows {
		file := row.Artifact()
		if row.Position != i || !sameChannelFile(file, want[i]) || file.URL == "" ||
			file.FileSize <= 0 || file.FileSize > 20<<20 || len(file.ContentHash) != 64 || file.CreatedAt.IsZero() ||
			!file.CreatedAt.Add(time.Duration(types.ArtifactRetentionDays())*24*time.Hour).After(time.Now()) {
			return nil, collaboration.ErrScope
		}
		revision := revisionFrom(ctx)
		if strings.HasPrefix(file.SourcePath, revisionPrefix) || revision != nil {
			if revision == nil || !revision.matches(scope, child, id) || file.SourcePath != revisionPrefix+revision.InputHash || file.FileName != revision.OutputName {
				return nil, collaboration.ErrScope
			}
		}
		file.SourcePath = ""
		files[i] = file
	}
	return files, nil
}

// CopyChannelArtifact creates a separate object owned by the parent message.
// A child's cleanup must not invalidate the original retained by the channel.
func (c *ArtifactCollector) CopyChannelArtifact(ctx context.Context, sessionID, messageID string, tenant uint64, source types.MessageArtifact, data []byte, authorize func(context.Context) error) (types.MessageArtifact, error) {
	sid, ok := types.SessionIDFromContext(ctx)
	tid, valid := types.SessionTenantIDFromContext(ctx)
	if !ok || !valid || sid != sessionID || tid != tenant || tenant == 0 || messageID == "" || c == nil || c.fileService == nil || authorize == nil ||
		source.Deleted() || source.URL == "" || source.FileName == "" || source.FileName != path.Base(source.FileName) || strings.ContainsAny(source.FileName, "\\\r\n\x00") ||
		len(data) == 0 || len(data) > 20<<20 || int64(len(data)) != source.FileSize || artifactContentHash(data) != source.ContentHash {
		return types.MessageArtifact{}, collaboration.ErrScope
	}
	file, ok := c.persistBytes(ctx, sessionID, messageID, tenant, sandbox.RemoteDirEntry{Name: source.FileName}, data, source.ContentHash, authorize)
	if !ok {
		return types.MessageArtifact{}, collaboration.ErrScope
	}
	return file, nil
}
