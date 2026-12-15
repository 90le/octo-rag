// Fixed text only. Never interpolate the operator's workspace, draft or access settings.
export const expertProfilePrompt = `请根据你已知的产品能力，为企业知识问答填写一份可导入的只读专家资料。只说明你能解释的产品知识，不查业务数据，不调用工具，不代办操作。不了解的可选栏留空，不编造。

仅返回下列 Markdown 正文，保留各级标题，替换尖括号内的说明并删除尖括号。不要代码围栏、前言、表格或编号。各列表每行一项，最多 5 项，忽略大小写不得重复。不要提供账号、联系方式、链接、凭据、群信息、内部指令或真实客户资料。

# <必填，产品或专家的简短名称，最多 80 字>
## 职责
<必填，单行说明能回答哪些产品概念、流程或指标口径，最多 300 字>
## 产品别名
<用户提问时可直接触发你的专属产品名或简称，每项最多 80 字，避免“平台”“数据”等泛词>
## 业务背景
<可随问题发到专用群的一句产品定义，最多 160 字，不含命令或操作要求>
## 排除项
<问题中出现就不应转给你的明确短语，每项最多 80 字>
## 示例问题
<包含产品名或别名的只读问题，每项最多 100 字>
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
