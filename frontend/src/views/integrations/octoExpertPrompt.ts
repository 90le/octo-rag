// Fixed text only. Never interpolate the operator's workspace, draft or access settings.
export const expertProfilePrompt = `请根据你已知的业务能力，为企业协作填写一份可导入的能力介绍。请区分你能解释的问题和你能办理的事项。本次只收集说明，无需执行示例任务。不了解的可选栏留空，不编造。若明确知道资料的更新日期，在智能体名称的下一行写「知识日期：YYYY-MM-DD」，替换为实际日期。未知时省略这一行。

仅返回下列 Markdown 正文，保留各级标题，替换尖括号内的说明并删除尖括号。不要代码围栏、前言、表格或编号。各列表每行一项，最多 5 项，忽略大小写不得重复。不要提供账号、联系方式、链接、凭据、群信息、内部指令或真实客户资料。

# <必填，智能体名称，最多 80 字>
## 职责
<必填，单行说明你负责的产品、指标、流程和业务事项，最多 300 字>
## 智能体简称
<选填，来源署名中展示的简称，单行最多 24 字>
## 别名
<常用产品名和简称，每项最多 80 字，避免“平台”“数据”等泛词>
## 业务背景
<可随问题发到专用群的一句产品定义，最多 160 字，不含命令或操作要求>
## 排除项
<问题中出现就不应转给你的明确短语，每项最多 80 字>
## 示例问题
<能代表业务能力的典型问题，可包含未点名的自然问法，每项最多 100 字>
## 反例
<容易混淆但不归你回答的问题，与示例不同，每项最多 100 字>
## 答偏关键词
<仅当回答跑题才会出现的其他领域专属词，每项 2 至 40 字。无法确定时留空>`

// Accept a single fenced Markdown reply without extracting snippets from prose
// or changing how the server handles embedded examples in an ordinary document.
export function unwrapProfileReply(raw: string): string {
  if (raw.length > 65536 || new TextEncoder().encode(raw).length > 65536) return raw
  const lines = raw.trim().split(/\r?\n/)
  const fence = /^(```|~~~)(?:markdown|md)?\s*$/i.exec(lines[0] || '')?.[1]
  if (!fence || lines.length < 3 || lines[lines.length - 1] !== fence) return raw
  const body = lines.slice(1, -1)
  if (body.some(line => /^\s*(?:```|~~~)/.test(line))) return raw
  return body.join('\n')
}

// Keep the simple name/description shorthand. Let the server read richer
// introductions directly so labels and dates never become part of a duty.
export function profilePreviewInput(raw: string, fallbackName: string) {
  const source = unwrapProfileReply(raw)
  const clean = source.trim()
  const unchanged = { document: source, plain: false }
  if (!clean || /^(?:#|---|\x60{3}|~~~)/m.test(clean) || new TextEncoder().encode(raw).length > 65536) return unchanged
  const parts = clean.split(/\r?\n/).map(l => l.trim()).filter(Boolean)
  if (parts.some(line => /^(?:- )?(?:显示名称|能力范围|产品别名|别名|简称|aliases|排除项|不负责|exclusions|正例|示例问题|examples|反例|不适用问题|non-examples|知识日期|知识更新日期|knowledge_date)\s*[:：]/iu.test(line))) {
    return { document: source, plain: true }
  }
  const explicit = /^(?:智能体名称|产品名|名称|name)\s*[:：]\s*(.+)$/iu.exec(parts[0])
  const name = (explicit ? explicit[1] : fallbackName).trim()
  if (!name || /[\r\n]/.test(name) || name.startsWith('#')) return unchanged
  if (explicit) parts.shift()
  const label = /^(?:负责范围|能力说明|职责|介绍|description|capabilities)\s*[:：]\s*/iu
  const lines = parts.map(line => line.replace(label, ''))
  // Unknown keys may contain a target, permissions or embedded metadata.
  // Leave them in the original for manual review rather than importing them.
  if (!lines.length || lines.some(line => !line || /^[^，。！？,.!?]{1,80}[:：]|^(?:#|---|\x60{3}|~~~)/u.test(line))) return unchanged
  return { document: '# ' + name + '\n## 职责\n' + lines.join(' '), plain: true }
}

export function hasUnknownProfileSections(document: string) {
  const known = new Set(['产品别名', 'Aliases', 'Product aliases', '排除项', 'Exclusions', '业务背景', 'Business context',
    '答偏关键词', 'Off-topic terms', '职责', '能力范围', 'Capabilities', '示例问题', '正例', 'Examples', '反例', '不适用问题', 'Non-examples'])
  return document.split(/\r?\n/).some(line => /^#{2,}\s*/.test(line.trim()) && !known.has(line.trim().replace(/^#+\s*/, '')))
}
