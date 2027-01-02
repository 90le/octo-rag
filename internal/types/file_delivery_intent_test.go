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

func TestExplicitlyProhibitsFileDeliveryAvoidsContentGuidanceFalsePositives(t *testing.T) {
	// Ordinary content/style guidance must NEVER falsely prohibit file delivery.
	for _, allowed := range []string{
		"不要发散太多，整理一份对比调研报告",
		"不要用传统模板，重新整理这份表格并导出 Excel",
		"不要重复发现的旧问题，生成一份分析报告",
		"不要公开内部敏感数据，整理成 PPT 发给我",
		"不要对外泄露客户信息，输出一份调研报告",
		"不要分享给无关人员，导出汇总表",
		"不要给我讲废话，直接生成一份汇报文档",
		"不要生成虚假数据，整理五模块对比报告",
		"不要随便二次开发，帮我整理一份方案文档",
		"请分析这份文档，不要写成流水账",
	} {
		if ExplicitlyProhibitsFileDelivery(allowed) {
			t.Errorf("content guidance falsely prohibited file delivery: %q", allowed)
		}
	}

	// Genuine explicit delivery prohibitions still hold.
	for _, prohibited := range []string{
		"不要生成",
		"文件不要生成，也不要发送",
		"先不要发",
		"不要把文件发了",
		"不要发送文件",
		"整理成文档，但不要对外发文件",
		"不要把附件上传",
		"只保存文件，不要发给我",
	} {
		if !ExplicitlyProhibitsFileDelivery(prohibited) {
			t.Errorf("explicit prohibition should block file delivery: %q", prohibited)
		}
	}
}
