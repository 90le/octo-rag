# 业问 Octo 的 Milvus 多语言 BM25 迁移

仅在使用 Milvus 且现有 Collection 仍为旧版单分析器时考虑本工具。旧索引可能无法为中文内容生成有效的 BM25 关键词。[迁移程序](main.go)按维度复制已有稠密向量与必要元数据，由 Milvus 根据正文和 `language` 生成新的 BM25 稀疏向量。源 Collection 保留不变。

## 先确认范围

- 从 Octo 的实际配置核对 Milvus 地址、数据库、Collection 前缀和距离度量。`weknora_embeddings` 是沿用上游的默认存储名称，不能根据产品名推断现有数据的位置。
- [迁移实现](../../internal/application/repository/retriever/milvus/migration.go)只处理符合 `{前缀}_{维度}` 的旧 Collection，跳过已经使用多语言分析器的源 Collection。如果来源混用两种结构，先逐维度核对覆盖范围，避免切换后遗漏已跳过的数据。
- 命令会写入目标，没有预演开关。先备份并在隔离副本上演练。正式迁移和切换前需单独授权、排空写入并制定恢复方案。工具不持续同步复制期间发生的新增、修改或删除。

## 在隔离副本上验证

在仓库根目录运行。将 `MILVUS_ADDRESS` 指向隔离副本，通过当前进程环境提供 `MILVUS_DB_NAME` 和必要的认证配置。`go run` 不会自动加载 `.env.local`。避免在命令行或日志中记录凭据。

```bash
go run ./cmd/milvus-migrate \
  --address "${MILVUS_ADDRESS:?请先核对隔离副本地址}" \
  --source weknora_embeddings \
  --target weknora_embeddings_multilingual
```

| 选项 | 实际行为 |
| --- | --- |
| `--source` | 省略时读取 `MILVUS_COLLECTION`，为空时使用 `weknora_embeddings` |
| `--target` | 必须与源前缀不同。默认值在解析命令行前按环境中的源前缀加 `_multilingual` 生成。显式传入 `--source` 时建议同时指定 `--target` |
| `--address`、`--database` | 分别对应 `MILVUS_ADDRESS`、`MILVUS_DB_NAME` |
| `--username`、`--password` | 可由 `MILVUS_USERNAME`、`MILVUS_PASSWORD` 提供 |
| `--metric-type` | 未指定且 `MILVUS_METRIC_TYPE` 为空时沿用源索引。显式值仅支持 `IP`、`COSINE`、`L2`，必须与源索引相同 |
| `--batch-size` | 默认每批 64 行，长文本可降到 32 行。复制不读取旧 BM25 稀疏向量 |

任务中断后记录已检查、已复制的 Collection 数与行数，再核对目标。重复运行会按主键写入，可能覆盖同名目标中的同键记录。只对本次迁移的目标重试。已有目标的度量或分析器不兼容时，选择新的空前缀。

## 核验和切换

逐维度对照行数与样本，验证中文和英文的关键词、向量和混合检索。仅在确认目标完整后，按[上线流程](../../docs/ops/release-procedure.md)将应用的 `MILVUS_COLLECTION` 改为所选目标前缀，保持 `MILVUS_METRIC_TYPE` 不变，重启相关服务并验证新写入和召回。切换后若有新写入，回切前先核对增量。保留原 Collection 和备份，清理单独评估。

## Windows PowerShell

依赖链中的 `pg_query_go` 需要 CGO。出现 `undefined: pg_query.Parse` 或 `undefined: pg_query.Deparse` 时，检查 `go env CGO_ENABLED CC CXX`。仓库不随附 GCC。安装与本机 Go 架构匹配的工具链并将其加入当前终端的 PATH 后，可以在当前窗口设置编译器。

```powershell
if (-not (Test-Path -LiteralPath './go.mod')) { throw '请先进入业问 Octo 仓库根目录' }
$env:CC = (Get-Command gcc.exe -ErrorAction Stop).Source
$env:CXX = (Get-Command g++.exe -ErrorAction Stop).Source
$env:CGO_ENABLED = '1'
go env CGO_ENABLED CC CXX
```

核对隔离环境变量后使用相同选项，PowerShell 中的地址参数写作 `--address $env:MILVUS_ADDRESS`，并在执行前确认该变量不为空。
