package im

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"

	"github.com/Tencent/WeKnora/internal/types"
	"github.com/Tencent/WeKnora/internal/types/interfaces"
	"github.com/stretchr/testify/require"
)

type recoveryAnswerMessages struct {
	interfaces.MessageService
	mu      sync.Mutex
	updated *types.Message
}

func (m *recoveryAnswerMessages) UpdateMessage(_ context.Context, msg *types.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	copyMsg := *msg
	m.updated = &copyMsg
	return nil
}

func (m *recoveryAnswerMessages) snapshot() *types.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.updated == nil {
		return nil
	}
	copyMsg := *m.updated
	return &copyMsg
}

func TestRecoveredTeamAnswerConfirmsSendBeforeCompletion(t *testing.T) {
	for _, tc := range []struct {
		name         string
		sendErr      error
		confirmErr   error
		completeErr  error
		wantOrder    []string
		wantComplete bool
	}{
		{name: "success", wantOrder: []string{"send", "confirm", "complete"}, wantComplete: true},
		{name: "send failed", sendErr: errors.New("send rejected"), wantOrder: []string{"send", "withhold"}},
		{name: "authorization changed before persistence", confirmErr: ErrScopeDenied, wantOrder: []string{"send", "confirm", "withhold"}},
		{name: "completion write failed", completeErr: errors.New("db unavailable"), wantOrder: []string{"send", "confirm", "complete", "withhold"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			messages := &recoveryAnswerMessages{}
			service := &Service{messageService: messages}
			answer := &types.Message{
				ID: "assistant", SessionID: "session", Role: "assistant", IsCompleted: true,
				Content:             "private recovered answer",
				KnowledgeReferences: types.References{{ID: "block", KnowledgeID: "doc", KnowledgeBaseID: "kb"}},
				Artifacts:           types.MessageArtifacts{{FileName: "private.xlsx"}},
				AgentSteps:          types.AgentSteps{{Thought: "private step"}},
			}
			var order []string
			err := deliverRecoveredTeamAnswer(
				func() error {
					order = append(order, "send")
					return tc.sendErr
				},
				func() error {
					order = append(order, "confirm")
					return tc.confirmErr
				},
				func() error {
					order = append(order, "complete")
					if tc.completeErr != nil {
						return tc.completeErr
					}
					return messages.UpdateMessage(context.Background(), answer)
				},
				func() {
					order = append(order, "withhold")
					service.withholdRecoveredTeamAnswer(context.Background(), answer)
				},
			)
			if tc.sendErr != nil {
				require.ErrorIs(t, err, tc.sendErr)
			} else if tc.confirmErr != nil {
				require.ErrorIs(t, err, tc.confirmErr)
			} else if tc.completeErr != nil {
				require.ErrorIs(t, err, tc.completeErr)
			} else {
				require.NoError(t, err)
			}
			require.True(t, reflect.DeepEqual(tc.wantOrder, order), "order=%v want=%v", order, tc.wantOrder)
			stored := messages.snapshot()
			require.NotNil(t, stored)
			if tc.wantComplete {
				require.True(t, stored.IsCompleted)
				require.Equal(t, "private recovered answer", stored.Content)
				require.False(t, stored.DerivedOutputWithheld())
				return
			}
			require.False(t, stored.IsCompleted)
			require.True(t, stored.IsFallback)
			require.True(t, stored.DerivedOutputWithheld())
			require.NotContains(t, stored.Content, "private")
			require.Empty(t, stored.KnowledgeReferences)
			require.Empty(t, stored.Artifacts)
			require.Empty(t, stored.AgentSteps)
			require.Nil(t, stored.ContextCheckpoint)
			require.Nil(t, stored.SandboxCheckpoint)
		})
	}
}
