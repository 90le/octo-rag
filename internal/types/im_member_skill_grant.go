package types

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"

	"gorm.io/gorm"
)

// IMMemberSkillGrant is issued by the trusted team resolver, never decoded
// from a task, restored transcript or model request. It permits instruction
// disclosure only. No sandbox, script, credential or tool authority travels.
type IMMemberSkillGrant struct {
	SkillDigest                                                      string
	TenantID                                                         uint64
	SessionID, LeadAgentID, Name, AgentID, SandboxConfigID, ExpertID string
	SkillNames                                                       []string
	Revision                                                         int64
}

// IMMemberSkillSnapshot checks the same installation and content at template
// approval, team resolution, and worker execution. Never persist the bodies.
func IMMemberSkillSnapshot(db *gorm.DB, tenant uint64, sandbox string, names []string) (map[string]string, string) {
	if db == nil || tenant == 0 || sandbox == "" || len(names) == 0 {
		return nil, ""
	}
	var rows []TenantSkillEntity
	if db.Select("id", "name", "version", "updated_at", "installed_snapshot_id", "bundle_sha256", "instructions").Where(
		"tenant_id=? AND sandbox_config_id=? AND enabled=? AND status=? AND name IN ?",
		tenant, sandbox, true, SkillStatusReady, names,
	).Order("id").Find(&rows).Error != nil || len(rows) != len(names) {
		return nil, ""
	}
	bodies := make(map[string]string, len(rows))
	total := 0
	for i := range rows {
		r := &rows[i]
		total += len(r.Instructions)
		if r.ID == "" || total > 64<<10 || strings.TrimSpace(r.Instructions) == "" || bodies[r.Name] != "" {
			return nil, ""
		}
		r.UpdatedAt = r.UpdatedAt.UTC()
		bodies[r.Name] = r.Instructions
	}
	raw, err := json.Marshal(rows)
	if err != nil {
		return nil, ""
	}
	digest := sha256.Sum256(raw)
	return bodies, hex.EncodeToString(digest[:])
}

type imMemberSkillKey struct{}

// WithIMMemberSkillGrants pins the allowed member instructions for this turn.
func WithIMMemberSkillGrants(ctx context.Context, grants []IMMemberSkillGrant) context.Context {
	frozen := slices.Clone(grants)
	for i := range frozen {
		frozen[i].SkillNames = slices.Clone(grants[i].SkillNames)
	}
	return context.WithValue(ctx, imMemberSkillKey{}, frozen)
}

// IMMemberSkillGrantFor matches one exact admitted roster slot.
func IMMemberSkillGrantFor(ctx context.Context, lead string, member CollaborationMember) (IMMemberSkillGrant, bool) {
	var found IMMemberSkillGrant
	c := ChannelCollaborationFromContext(ctx)
	if c == nil || c.TenantID == 0 || c.SessionID == "" || lead == "" || member.AgentID == "" || member.AgentID == lead || member.Name == "" || len(member.SkillNames) == 0 || !IMSandboxRequestsFromContext(ctx).Skills {
		return found, false
	}
	grants, _ := ctx.Value(imMemberSkillKey{}).([]IMMemberSkillGrant)
	for _, g := range grants {
		if g.Name != member.Name {
			continue
		}
		if found.Name != "" || g.SkillDigest == "" || g.AgentID != member.AgentID || g.SessionID != c.SessionID || g.TenantID != c.TenantID || g.LeadAgentID != lead || g.Revision <= 0 || g.ExpertID == "" || g.SandboxConfigID == "" || !slices.Equal(g.SkillNames, member.SkillNames) {
			return IMMemberSkillGrant{}, false
		}
		found = g
	}
	found.SkillNames = slices.Clone(found.SkillNames)
	return found, found.Name != ""
}
