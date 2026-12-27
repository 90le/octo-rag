package agent

import (
	"context"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/stretchr/testify/require"
)

func TestBuildSystemPromptOctoDialogueAndIMGuidance(t *testing.T) {
	engine := newTestEngine(t, &mockChat{})

	plain := engine.buildSystemPrompt(context.Background())
	require.NotContains(t, plain, types.OctoDialogueGuidance)
	require.NotContains(t, plain, types.IMCurrentTurnGuidance)

	dialogueCtx := types.WithOctoDialogueTurn(context.Background(), true)
	dialoguePrompt := engine.buildSystemPrompt(dialogueCtx)
	require.Contains(t, dialoguePrompt, types.OctoDialogueGuidance)
	require.NotContains(t, dialoguePrompt, types.IMCurrentTurnGuidance)

	consoleCtx := types.WithOctoDialogueTurn(dialogueCtx, false)
	consolePrompt := engine.buildSystemPrompt(consoleCtx)
	require.NotContains(t, consolePrompt, types.OctoDialogueGuidance)

	imCtx := types.WithIMKnowledgeScope(dialogueCtx, []string{"kb-1"})
	imPrompt := engine.buildSystemPrompt(imCtx)
	require.Contains(t, imPrompt, types.OctoDialogueGuidance)
	require.Contains(t, imPrompt, types.IMCurrentTurnGuidance)
}
