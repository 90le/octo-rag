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

func TestPrivateOriginalDottedExtensions(t *testing.T) {
	scope := &ExecutionScope{OpenOriginals: "policy"}
	for _, tc := range []struct {
		question string
		want     bool
	}{
		{"请将 Q1.xls 私聊发给我", true},
		{"请把 report.docx 私信给我", true},
		{"请将 README.md 私聊发给我", true},
		{"这个功能仅本人可见吗.", false},
		{"1.0 版本支持私聊吗", false},
		{"Pro. 仅本人可见", false},
		{"请分别咨询 ADM、魔方 Pro 和 Mixreach.", false},
	} {
		msg := IncomingMessage{Platform: platformOcto, ChatType: ChatTypeGroup, Content: tc.question, Extra: map[string]string{}}
		msg.ProtectPrivateOriginal(scope)
		require.Equal(t, tc.want, msg.PrivateOriginalReply(), tc.question)
	}
}
