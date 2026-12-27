package types

import (
	"context"
	"regexp"
	"testing"
)

func TestOctoDialogueTurnContext(t *testing.T) {
	ctx := context.Background()
	if HasOctoDialogueTurn(ctx) {
		t.Fatal("expected empty context not to have dialogue turn")
	}
	nonConsole := WithOctoDialogueTurn(ctx, true)
	if !HasOctoDialogueTurn(nonConsole) {
		t.Fatal("expected active dialogue turn")
	}
	consoleChild := WithOctoDialogueTurn(nonConsole, false)
	if HasOctoDialogueTurn(consoleChild) {
		t.Fatal("expected console child turn to clear inherited dialogue marker")
	}
}

func TestHasHistoricalPreviewCommandParityWithRegex(t *testing.T) {
	re := regexp.MustCompile(`(?i)(?:确认(?:操作|执行|保存)?|取消(?:操作)?|confirm|cancel)\s+OP-[0-9a-f-]{36}`)
	id := "01234567-89ab-cdef-0123-456789abcdef"
	cases := []string{
		"",
		"确认 OP-" + id,
		"请确认操作\nOP-" + id,
		"确认执行\tOP-" + id,
		"确认保存   OP-" + id,
		"取消 OP-" + id,
		"取消操作\r\nOP-" + id,
		"please CONFIRM op-" + id,
		"Cancel\fOp-01234567-89AB-CDEF-0123-456789ABCDEF",
		"确认 OP-0123456789abcdef0123456789abcdef0123", // 36 chars of [0-9a-f-]
		"确认 OP-" + id[:35],                           // 35 chars -> false
		"确认 OP-zzzzzzzz-89ab-cdef-0123-456789abcdef", // non-hex -> false
		"确认OP-" + id,                                 // missing whitespace -> false
		"确认 删除 OP-" + id,                             // non-matching command -> false
		"hello op-short then confirm OP-" + id,       // second op- matches
	}
	for _, tc := range cases {
		want := re.MatchString(tc)
		got := HasHistoricalPreviewCommand(tc)
		if got != want {
			t.Errorf("HasHistoricalPreviewCommand(%q) = %v, want %v", tc, got, want)
		}
	}
}
