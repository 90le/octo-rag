package im

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestKnowledgeOriginalVisibilityDoesNotRouteOrdinaryQuestions(t *testing.T) {
	for _, question := range []string{"解释什么是私信", "不要私发，先总结", "引用：原件私发给我", "DM me only", "/stop", "/pause"} {
		msg := IncomingMessage{Platform: platformOcto, ChatType: ChatTypeGroup, Content: question}
		r := turnKnowledgeReader{binding: &octoExecutionBinding{msg: msg}}
		require.False(t, r.CanShowCandidates())
		require.Equal(t, question, imNativeQuestion(&r.binding.msg))
		r.binding.msg.ChatType = ChatTypeDirect
		require.True(t, r.CanShowCandidates())
	}
}
