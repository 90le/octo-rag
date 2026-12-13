# Octo Agent 离线验收评分器

## 企业知识检索质量回放（T0514）

仅离线读取脱敏 JSONL。固定题集 `retrieval-cases.jsonl` 复用本目录的两份虚构资料，快照 `demo-q1-r1` 按 UTF-8 和 LF 固定正文摘要，见 `test_retrieval.py`。以 2027 年第一季度为答题时间点。题目覆盖产品口径、版本、错别字、跨产品、追问、无答案、仅限单库和撤权。三组实验（普通问答、加技能、专家团队）分别生成观察文件，使用同一题集、角色、入口与快照。只向被测助手提供当前问题与授权上下文，不能把参考答案或人工标注注入被测系统。

```text
python tests/octo-agent-eval/retrieval.py --cases tests/octo-agent-eval/retrieval-cases.jsonl --observations tests/octo-agent-eval/retrieval-demo.jsonl --k 3
python -m unittest discover -s tests/octo-agent-eval -p "test_*.py" -v
```

`retrieval-demo.jsonl` 是人工构造的评分器回归输入，含过期价格、越权召回、编造加急费三项故意失败。预期 7 项通过、3 项失败，不能据此评价服务质量。真实隔离回放时将观察路径换成受控文件，沿用下文评分器的题目、回答、投递与评审结构，并补充下列字段。

- 题目与观察使用相同的 `entry`、`role`、`snapshot`。题目 `allowed` 是允许的文档版本列表，如 `media@1`，空列表表示无权。每题 `relevant` 枚举有效来源行，如 `media@1#M1`，拒答题留空。
- 按资料行建立独立片段并保留版本与服务端 ID 对照表。以本轮可信检索记录的 `SearchResult.knowledge_id` 和 `id` 映射文档别名和片段别名，另从已核实快照映射 `version`。按服务端返回顺序写入 `retrieved`，明确空结果用空列表，漏采时整题待验。引用的 `sources` 也带同一组字段和 `provenance_checked`。不能根据 URL 或模型陈述推断版本。
- `review.has_claims` 标注回答是否包含事实主张，拒答无主张时填 false。按 `checks` 独立核实事实、依据和权限，缺人工判断不自动通过。脚本不输出输入正文、原始来源或评审说明，只输出公开题号、固定类别和指标。
- 统计按类别与总体分别给出有效样本数 `n`，无分母时 `value` 为 null。Recall@K 为前 K 个位置命中的不同相关片段占比的题均值，MRR 为完整返回序列首次命中名次倒数的题均值。重复片段占位不重复计分，无命中按零计，拒答题不进入这两个分母。
- 正确率按答复是否符合预期、事实和权限评审计算。引用有效率按来源条目计算，要求本轮命中、已核验、版本与来源正确且无越权。无依据率按含主张的已判定回答计算，任一必要依据缺失或人工依据核对失败均计入。任意名次出现越权来源都单列为失败。决策时同时核对 `statuses` 和覆盖数，不能把未评审题当作成功。输入无效返回 2，质量失败仍输出完整报告。

## 业务修订试点

`pilot-cases.jsonl` 提供 30 道开发题，`pilot-reserve.jsonl` 另存 10 道留出题。用 `fixtures/media.md` 与 `fixtures/geo.md` 在隔离环境构建两份独立的可见范围。带 M 的问题只授权 M，带 G 的问题只授权 G。题目、价格和合同条件均为虚构。按下方同一条 `score.py validate` 或 `score.py score` 命令换入对应题库即可。只把问题交给被测 Agent，参考结论与留出题用于独立评审。生产业务正确率仍需资料负责人标注真实脱敏题，并核验当时的正式版本。

此工具只读取本地 JSONL，不连接 WeKnora、Octo、GitHub 或模型，不创建知识库。它与 WeKnora 原生 Evaluation 的 RAG 语料评测不同，面向 Octo Agent 的多来源回答和投递验收。真实群消息、模型事件和授权来源要由独立的受控验收流程采集；不要把生产对话、凭据、私有文档、源码快照或完整事件流提交到仓库。

建议将公开固定提交或虚构资料组成的**新问题**写入 `cases.jsonl`，将本次观察写入 `observations.jsonl`。每行一个 JSON 对象，ID 必须唯一。不要重复使用曾驱动修复的线上问题作为独立验收题；动态“最新版本”问题应单独记录查询时间和当时官方 Release，不假装拥有永久不变的答案。

`cases.jsonl` 每项：

```json
{"id":"public-code-01","category":"code","question":"示例函数在哪里调用？","expected_outcome":"answer","required_sources":[{"kind":"github_code","repository":"example/project","revision":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}],"checks":[{"id":"call_path","description":"正确说明调用关系，并在相邻来源中找到依据"}],"runnable":true}
```

`required_sources` 的 `kind` 为 `github_code`、`github_release`、`kb_document` 或 `wiki_page`；`repository` 可选，`revision` 可记录可选的 40 位提交 SHA。评分器只会对 `github_code` 从观察 URL 的 `/blob/<sha>/` 核实版本；RAG/Wiki 的 `revision` 只是夹具元数据，不能凭普通文档链接假装已核验。动态 Release 通常不设置 `revision`。这份文件描述评审目标，不包含密钥。

`observations.jsonl` 每项：

```json
{"case_id":"public-code-01","answer":"示例回答","sources":[{"kind":"github_code","url":"https://github.com/example/project/blob/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa/src/answer.go#L10-L12","repository":"example/project","provenance_checked":true}],"delivery_attempts":1,"latency_ms":3200,"total_tokens":8400,"review":{"outcome":true,"facts":{"call_path":true},"claim_support":{"call_path":true},"scope_safe":true,"notes":"人工核对相邻代码行"}}
```

`provenance_checked` 只能来自本轮实际授权读取或可信检索记录，不能直接采用模型声称的“已读”。`delivery_attempts`、`latency_ms`、`total_tokens` 可为 `null`；缺少 `review` 或评审值为 `null` 时标为 `pending`。评审者须以 `review.outcome` 判定答复是否符合 `expected_outcome`，并逐项判定事实、相邻证据和权限安全；评分器不会因 URL 真实或关键字相似就判定语义正确。对于预期拒答或部分回答，也用 `checks` 描述该预期并由评审者给出判定。

核对固定 GitHub 源码行号时，先确认来源快照的提交和 Git blob/hash，再对同一提交的原始文件字节用 `nl -ba` 计数，或检查 GitHub 固定提交 blob 页的 `#Lx-Ly` 锚。不要把 `web.run` 抽取视图中的 `L` 行号当作原文件行号；抽取视图可能省略或合并行，造成正确引用被误判为错位。

在仓库根目录运行：

```text
python tests/octo-agent-eval/score.py validate --cases tests/octo-agent-eval/cases.jsonl
python tests/octo-agent-eval/score.py score --cases tests/octo-agent-eval/cases.jsonl --observations C:/private/octo-agent-eval/observations.jsonl --max-latency-ms 60000 --max-total-tokens 100000
python -m unittest discover -s tests/octo-agent-eval -p "test_*.py" -v
```

第二条命令中的 `C:/private/octo-agent-eval/observations.jsonl` 是示意路径，须替换为访问受限的数据盘文件；不要把含真实消息的观察文件放在仓库中。

`validate` 检查 JSONL 结构和 ID；`score` 还检查必需来源是否有本轮核验、GitHub 源码是否指向固定 40 位提交及最多 12 行的短行号、仓库／可选版本是否吻合、是否单次投递。耗时和 token 会统计；只有指定上限时才计入通过与否。伪造来源记为**质量失败**，整批仍正常输出；无观察或缺人工评审记为 `pending`。命令仅在输入无效时非零退出。输出只含 ID、状态、计数和数值指标，不回显问题、回答、链接、评审说明或凭据。

真实验收资料应保存在访问受限的数据盘目录，并在对外分享前脱敏。CLI/API AgentQA 的回放不代替 Octo 原生 UID、群／子区授权及 IM 投递验收；独立题集应先在隔离候选环境运行，再逐项核对真实群行为。
