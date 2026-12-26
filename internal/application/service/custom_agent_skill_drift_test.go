package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/Tencent/WeKnora/internal/application/repository"
	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/sirupsen/logrus"
	"github.com/stretchr/testify/require"
)

type skillDriftAgentRepo struct {
	interfaces.CustomAgentRepository
	agents map[string]*types.CustomAgent
}

func (r *skillDriftAgentRepo) CreateAgent(_ context.Context, agent *types.CustomAgent) error {
	if r.agents == nil {
		r.agents = make(map[string]*types.CustomAgent)
	}
	cp := *agent
	r.agents[agent.ID] = &cp
	return nil
}

func (r *skillDriftAgentRepo) GetAgentByID(_ context.Context, id string, tenantID uint64) (*types.CustomAgent, error) {
	if r.agents != nil {
		if a, ok := r.agents[id]; ok && a.TenantID == tenantID {
			cp := *a
			return &cp, nil
		}
	}
	return nil, repository.ErrCustomAgentNotFound
}

func (r *skillDriftAgentRepo) UpdateAgent(_ context.Context, agent *types.CustomAgent, _ time.Time) error {
	if r.agents == nil {
		return repository.ErrCustomAgentNotFound
	}
	cp := *agent
	r.agents[agent.ID] = &cp
	return nil
}

func skillDriftLogContext(tenantID uint64) (context.Context, *bytes.Buffer) {
	var buf bytes.Buffer
	log := logrus.New()
	log.SetOutput(&buf)
	log.SetLevel(logrus.WarnLevel)
	ctx := context.WithValue(context.Background(), types.TenantIDContextKey, tenantID)
	ctx = context.WithValue(ctx, types.LoggerContextKey, logrus.NewEntry(log))
	return ctx, &buf
}

func TestCustomAgentSaveLogsSkillPromptDriftWithoutBreakingSave(t *testing.T) {
	repo := &skillDriftAgentRepo{}
	svc := &customAgentService{repo: repo}

	t.Run("create selected mode logs missing skill only", func(t *testing.T) {
		ctx, logBuf := skillDriftLogContext(1)
		created, err := svc.CreateAgent(ctx, &types.CustomAgent{
			Name: "Selected Drift Agent",
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "selected",
				SelectedSkills:      []string{"allowed-skill"},
				SystemPrompt:        "Use skill://allowed-skill/SKILL.md and skill://missing-skill/SKILL.md.",
			},
		})
		require.NoError(t, err)
		require.NotNil(t, created)
		logs := logBuf.String()
		require.Contains(t, logs, "[CustomAgent] skill prompt drift detected on create")
		require.Contains(t, logs, "missing-skill")
		require.NotContains(t, logs, "allowed-skill")
	})

	t.Run("create none mode warns on any concrete skill ref", func(t *testing.T) {
		ctx, logBuf := skillDriftLogContext(1)
		created, err := svc.CreateAgent(ctx, &types.CustomAgent{
			Name: "Disabled Skills Drift Agent",
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "none",
				SystemPrompt:        "Use skill://pdf-tools/SKILL.md.",
			},
		})
		require.NoError(t, err)
		require.NotNil(t, created)
		logs := logBuf.String()
		require.Contains(t, logs, "[CustomAgent] skill prompt drift detected on create")
		require.Contains(t, logs, "pdf-tools")
	})

	t.Run("create all mode emits no save-time drift warning", func(t *testing.T) {
		ctx, logBuf := skillDriftLogContext(1)
		created, err := svc.CreateAgent(ctx, &types.CustomAgent{
			Name: "All Skills Agent",
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "all",
				SystemPrompt:        "Use skill://pdf-tools/SKILL.md.",
			},
		})
		require.NoError(t, err)
		require.NotNil(t, created)
		require.NotContains(t, logBuf.String(), "skill prompt drift detected")
	})

	t.Run("update custom agent warns on drift and clears when fixed", func(t *testing.T) {
		ctx, logBuf := skillDriftLogContext(1)
		created, err := svc.CreateAgent(ctx, &types.CustomAgent{
			ID:   "drift-update-agent",
			Name: "Update Drift Agent",
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "selected",
				SelectedSkills:      []string{"docx"},
				SystemPrompt:        "Use skill://docx/SKILL.md.",
			},
		})
		require.NoError(t, err)
		require.NotContains(t, logBuf.String(), "skill prompt drift detected")

		logBuf.Reset()
		updated, err := svc.UpdateAgent(ctx, &types.CustomAgent{
			ID:   created.ID,
			Name: created.Name,
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "selected",
				SelectedSkills:      []string{"docx"},
				SystemPrompt:        "Use skill://docx/SKILL.md and skill://stale-skill/SKILL.md.",
			},
		}, nil, "")
		require.NoError(t, err)
		require.NotNil(t, updated)
		logs := logBuf.String()
		require.Contains(t, logs, "[CustomAgent] skill prompt drift detected on update")
		require.Contains(t, logs, "stale-skill")

		logBuf.Reset()
		_, err = svc.UpdateAgent(ctx, &types.CustomAgent{
			ID:   created.ID,
			Name: created.Name,
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "selected",
				SelectedSkills:      []string{"docx", "stale-skill"},
				SystemPrompt:        "Use skill://docx/SKILL.md and skill://stale-skill/SKILL.md.",
			},
		}, nil, "")
		require.NoError(t, err)
		require.NotContains(t, logBuf.String(), "skill prompt drift detected")
	})

	t.Run("update builtin agent warns on create and update", func(t *testing.T) {
		const testBuiltinID = "builtin-test-skill-drift"
		prev, had := types.BuiltinAgentRegistry[testBuiltinID]
		types.BuiltinAgentRegistry[testBuiltinID] = func(tenantID uint64) *types.CustomAgent {
			return &types.CustomAgent{
				ID:        testBuiltinID,
				Name:      "Builtin Drift",
				IsBuiltin: true,
				TenantID:  tenantID,
				Config: types.CustomAgentConfig{
					AgentMode:           types.AgentModeSmartReasoning,
					SkillsSelectionMode: "none",
				},
			}
		}
		t.Cleanup(func() {
			if had {
				types.BuiltinAgentRegistry[testBuiltinID] = prev
			} else {
				delete(types.BuiltinAgentRegistry, testBuiltinID)
			}
		})

		ctx, logBuf := skillDriftLogContext(1)
		_, err := svc.UpdateAgent(ctx, &types.CustomAgent{
			ID: testBuiltinID,
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "selected",
				SelectedSkills:      []string{"allowed"},
				SystemPrompt:        "Use skill://removed/SKILL.md.",
			},
		}, nil, "")
		require.NoError(t, err)
		require.Contains(t, logBuf.String(), "[CustomAgent] skill prompt drift detected on builtin create")
		require.Contains(t, logBuf.String(), "removed")

		logBuf.Reset()
		_, err = svc.UpdateAgent(ctx, &types.CustomAgent{
			ID: testBuiltinID,
			Config: types.CustomAgentConfig{
				AgentMode:           types.AgentModeSmartReasoning,
				SkillsSelectionMode: "none",
				SystemPrompt:        "Use skill://removed/SKILL.md.",
			},
		}, nil, "")
		require.NoError(t, err)
		require.Contains(t, logBuf.String(), "[CustomAgent] skill prompt drift detected on builtin update")
		require.Contains(t, logBuf.String(), "removed")
	})
}
