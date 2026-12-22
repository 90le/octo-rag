package service

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/Tencent/WeKnora/internal/agent"
	"github.com/Tencent/WeKnora/internal/agent/tools"
	"github.com/Tencent/WeKnora/internal/sandbox"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

// A named provider resolution in this fixture would already be a regression,
// even if the resulting manager never received a shell command.
type promptBaselineResolver struct {
	calls atomic.Int32
}

func (r *promptBaselineResolver) Resolve(context.Context, uint64, string) (sandbox.Manager, error) {
	r.calls.Add(1)
	return sandbox.NewDisabledManager(), nil
}

func TestPromptSkillBaselineWithoutSandbox(t *testing.T) {
	for _, channel := range []string{"octo-im", "web"} {
		t.Run(channel, func(t *testing.T) {
			fx, db, ctx := skillCenterFixture(t)
			admin := skillActivationAdmin(ctx)
			catalog, err := fx.svc.RegisterCatalogFromArchive(admin, 7, skillCenterManifest("1.0"))
			require.NoError(t, err)
			batch := SkillGrantBatch{
				Action: "enable", AgentIDs: []string{"alpha"},
				Skills: []SkillGrantItem{{catalog.ID, catalog.BundleSHA256}},
			}
			require.NoError(t, fx.svc.ChangeSkillGrants(admin, 7, batch))

			// Run as the caller, not the administrator who granted the skill.
			if channel == "octo-im" {
				ctx = types.WithIMKnowledgeScope(ctx, nil)
			}
			a := activationAgent(t, db, "alpha")
			require.Empty(t, a.Config.SandboxConfigID)
			sessions := sessionService{tenantSkillRepo: fx.svc.skills}
			cfg := &types.AgentConfig{}
			sessions.configureSkillsFromAgent(ctx, cfg, a)
			turn := sessions.skillEngineContext(ctx, a, cfg, true)
			resolver := &promptBaselineResolver{}
			service := agentService{sandboxResolver: resolver}
			model := &fakeAgentChatModel{}
			engine, err := service.CreateAgentEngine(turn, cfg, model, nil, nil, channel, "message")
			require.NoError(t, err)
			manager := engine.(*agent.AgentEngine).GetSkillsManager()
			require.NotNil(t, manager)
			doc, err := manager.LoadSkill(turn, catalog.Name)
			require.NoError(t, err)
			require.Equal(t, "Use plain language 1.0.", doc.Instructions)
			require.Empty(t, doc.BasePath)

			_, err = engine.Execute(turn, channel, "message", "Summarize this sentence.", nil)
			require.NoError(t, err)
			require.True(t, toolOffered(model.lastToolNames, tools.ToolReadFile))
			for _, name := range []string{
				tools.ToolShellExec, tools.ToolShellExecAsync, tools.ToolExecuteApprovedSkill,
				tools.ToolWriteSandboxFile, tools.ToolEditSandboxFile,
			} {
				require.False(t, toolOffered(model.lastToolNames, name), name)
			}

			batch.Action = "disable"
			require.NoError(t, fx.svc.ChangeSkillGrants(admin, 7, batch))
			_, err = manager.LoadSkill(turn, catalog.Name)
			require.Error(t, err, "withdrawal must invalidate the already loaded instruction")
			require.Zero(t, resolver.calls.Load())
			require.Empty(t, fx.sessionCalls)
			require.Empty(t, fx.commands)
		})
	}
}
