package types

import "testing"

func TestExplicitlyProhibitsPersistence(t *testing.T) {
	for _, token := range []string{
		"只在沙箱", "仅在沙箱", "保存在沙箱", "只留在沙箱", "仅留在沙箱", "仅限沙箱", "只存在沙箱", "只放在沙箱",
		"不要持久化", "不持久化", "禁止持久化", "不要落盘", "不落盘", "only save in sandbox", "keep in sandbox",
		"Do not persist", "DON'T PERSIST", "no persistence",
		"不要保存文件", "不保存修改", "不要保存", "不用保存", "不需要保存", "无需保存", "不保存", "别保存",
		"请勿保存", "切勿保存", "禁止保存", "不要留存", "不留存", "不要存储", "不存储", "DO NOT SAVE", "don't save", "no save",
	} {
		text := "创建文件，先不要发我，" + token
		if !ExplicitlyProhibitsPersistence(text) || WantsFileSaveOnly(text) {
			t.Errorf("expected ephemeral work: %q", text)
		}
	}
	for _, text := range []string{"创建文件，先不要发我", "生成报告并保存，但不要发送", "先暂存，不要发文件", "保存但不发送", "保存文件，不要发送", "分别保存文件，不要发送", "生成报告并保存，不要发送文件"} {
		if ExplicitlyProhibitsPersistence(text) || !WantsFileSaveOnly(text) {
			t.Errorf("save-only should remain persistent: %q", text)
		}
	}
}
