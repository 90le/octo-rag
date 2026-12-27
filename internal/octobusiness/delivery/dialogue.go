package delivery

import "github.com/Tencent/WeKnora/internal/types"

// HasHistoricalPreviewCommand identifies the Octo action snapshot that must
// stay on the client. It does not reflect the current proposal status.
func HasHistoricalPreviewCommand(text string) bool {
	return types.HasHistoricalPreviewCommand(text)
}

// IMCurrentTurnGuidance covers scoped IM even when no business principal is attached.
const IMCurrentTurnGuidance = types.IMCurrentTurnGuidance

// DialogueGuidance also applies when the channel uses a custom system prompt.
const DialogueGuidance = types.OctoDialogueGuidance
