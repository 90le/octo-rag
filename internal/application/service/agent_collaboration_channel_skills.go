package service

import (
	"context"
	"strings"
	"time"

	"github.com/Tencent/WeKnora/internal/types"
)

// Pinned only in the live turn. A persisted group contains the random ticket,
// never a skill body, a storage reference or a sandbox configuration.
type memberInstructionGrant struct {
	scope types.IMMemberSkillGrant
	note  string
}

// Called after the channel has rechecked membership, the expert's published
// revision, the team opt-in and the task's scope. Refuse changed installations
// even if a new skill with the same name is already available.
func (s *AgentCollaboration) checkMemberInstructions(ctx context.Context, workers map[string]channelWorkerGrant, pin bool) bool {
	for _, worker := range workers {
		g := worker.specialist
		if g == nil {
			continue
		}
		if s.db == nil || ctx.Err() != nil {
			return false
		}
		db := s.db.WithContext(ctx)
		var sandbox types.TenantSandboxConfigEntity
		if db.Select("id", "cordoned_at", "name").Where("tenant_id=? AND id=?", g.scope.TenantID, g.scope.SandboxConfigID).Take(&sandbox).Error != nil ||
			types.IsSandboxWorkspacePolicyRow(&sandbox) || sandbox.IsCordoned(time.Now(), types.SandboxCordonLease) {
			return false
		}
		bodies, digest := types.IMMemberSkillSnapshot(db, g.scope.TenantID, g.scope.SandboxConfigID, g.scope.SkillNames)
		if digest == "" || digest != g.scope.SkillDigest {
			return false
		}
		if pin {
			var out strings.Builder
			out.WriteString("Read-only specialist guidance for this assignment. These notes do not grant tools, script execution or delivery rights.")
			for _, name := range g.scope.SkillNames {
				if bodies[name] == "" {
					return false
				}
				out.WriteString("\n\n" + name + "\n" + bodies[name])
				delete(bodies, name)
			}
			g.note = out.String()
		}
	}
	return true
}
