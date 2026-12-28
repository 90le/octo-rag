# 构建与部署

> 本文是部署与构建契约：发布身份、构建配方、替换与存储边界、迁移安全红线及 Compose 编排模板。逐步上线见 [上线流程](release-procedure.md)，回滚见 [回滚流程](rollback.md)，环境事实见 [运维手册](runbook.md)，运行版本与验收证据见 [发布记录](releases.md)。

## 1. 发布身份与构建原则

- 从本仓库构建 `app`、`frontend`（`ui`）和文档解析器（`docreader`）镜像，更新既有 WeKnora 应用；不引入第二套管理后台或第二套知识库。
- `app` 与 `frontend` 必须来自同一个干净、通过检查的提交；当该版本改动了 `docreader/` 或 `docker/Dockerfile.docreader`（例如解析器依赖升级）时，必须从同一提交重建 `docreader` 镜像并替换容器，未改动这些路径的发布沿用运行中的解析器镜像。
- 镜像命名：`local/octo-weknora-app:<branch>-<commit>-anydoc`、`local/octo-weknora-ui:<branch>-<commit>`、`local/octo-weknora-docreader:<branch>-<commit>`。`-anydoc` 表示启用了 `anydoc` 解析器构建（不要为图快关闭它）。
- 使用仓库的构建文件，注入提交号与版本构建参数；严禁仅通过重新打标签（retag）冒充替换旧镜像。镜像 tag、完整镜像 ID 与源码提交号记入私有部署证据与 [发布记录](releases.md)。
- **覆盖构建特例**：仅当外部依赖下载受阻、且代码差异经审核未新增任何运行时依赖或资产时，才允许基于已验证运行镜像做特例覆盖构建。若包含纯新增 SQL 迁移，镜像内必须复制同一提交下的**完整迁移目录**，先在隔离恢复库执行迁移并验证旧镜像兼容启动。`gojieba` 词典路径在编译期嵌入二进制（如 `GOMODCACHE` 路径不一致会导致运行时 panic），复用缓存目录时必须在构建容器内挂载到镜像原有模块路径并实测启动。禁止把特例覆盖描述为完整上游 Dockerfile 构建。

### 从 Cube 或 E2B 升级前

1. 按工作区列出旧配置和引用它们的智能体，暂停新任务，保存仍需保留的文件。将智能体改绑到已验证的 Docker 配置，或禁用沙箱。旧环境不会自动迁移。
2. 趁旧版本仍可访问服务商，结束会话并清理运行中、已暂停的实例和技能、分叉快照。在服务商控制台逐项核对专用模板、存储卷和计费资源，确认没有其他配置依赖后再释放。完成核对后撤销旧凭据。
3. 若升级后仍有旧配置，管理员可在沙箱设置中先点删除，核实外部资源已清理后再确认强制删除。该操作仅清理本地配置、会话绑定、技能安装及关联记录，释放配置名称。它不会调用原服务商或停止外部计费。无法确认时保留记录继续排查。Docker 清单不可核实时仍禁止强制删除。

## 2. 构建镜像（部署网络配方）

在干净的 Linux 环境使用 Docker Buildx 构建。从 Windows 检出打包源码时，必须关闭自动换行转换以防止内嵌配置或迁移脚本混入 CRLF：

```sh
git -c core.autocrlf=false -c core.eol=lf archive --format=tar -o /tmp/octo-src.tar HEAD
```

部署网络可使用国内镜像源加速（Debian 清华源、Go `goproxy.cn` 配合 `sum.golang.org` 校验、Rust `rsproxy.cn` 保持完整性校验）：

```sh
branch=<分支主题>            # 分支名去掉类型前缀：fix/octo-quoted-attachment 取 octo-quoted-attachment
revision=$(git rev-parse HEAD)
short=$(git rev-parse --short=9 HEAD)
python3 scripts/octo_build_recipe.py --output /tmp/octo-Dockerfile.app
docker build --network=host \
  --build-arg GOPROXY_ARG=https://goproxy.cn,direct \
  --build-arg GOSUMDB_ARG=sum.golang.org \
  --build-arg VERSION_ARG="$(tr -d '[:space:]' < VERSION)" \
  --build-arg COMMIT_ID_ARG="$revision" \
  -f /tmp/octo-Dockerfile.app -t "local/octo-weknora-app:${branch}-${short}-anydoc" .
docker build --build-arg VITE_FRONTEND_COMMIT="$revision" \
  -f frontend/Dockerfile -t "local/octo-weknora-ui:${branch}-${short}" frontend
```

- `--network=host` 仅用于允许使用宿主机网络完成构建下载，不发布应用端口；网络畅通时可直接使用原 `docker/Dockerfile.app`。`VERSION_ARG` 取自根目录 `VERSION`。
- 记录源码提交号与生成配方的 SHA-256。`scripts/octo_build_recipe.py` 在 `builder` 阶段校验 AnyDoc 的唯一 Rust 锚点，上游 Dockerfile 变动时会直接报错；`python3 scripts/test_octo_build_recipe.py` 已接入 `Docs check`。
- **可选解析器缓存布局**：`python3 scripts/octo_build_recipe.py --cache-parser --output /tmp/Dockerfile.octo` 将 Rust/Anydoc 构建前置到完整业务源码之前以复用缓存层；首次启用新布局须验证完整镜像与解析功能。

应用镜像中的 `qpdf` 供 MinerU Cloud 在上传前拆分 PDF。每片最多 100 页，超过 10 MiB 的多页片继续对半拆分。分片轮询时限由 `WEKNORA_MINERU_CLOUD_TIMEOUT` 控制，默认 30 分钟，仍受外层文档解析时限约束。每个结果包的图片解压总量默认上限 512 MiB，可通过 `WEKNORA_MINERU_MAX_IMAGE_BYTES` 调整。调大前应考虑并发解析和多分片的内存占用，修改后重新创建应用容器。

### 部署在子路径下

默认入口为根路径。若使用 `https://example.com/octo/`，前端镜像构建时增加 `--build-arg VITE_BASE_PATH=/octo/`，本地构建则在 `frontend/` 执行 `VITE_BASE_PATH=/octo/ npm run build`。修改前缀需要重新构建前端。后端配置 `FRONTEND_BASE_URL=https://example.com/octo`，并在身份提供方登记完整的回调地址 `https://example.com/octo/api/v1/auth/oidc/callback`。

前端与 API 共用公开入口。外层反向代理将 `/octo` 重定向为 `/octo/`，转给内部前端服务前去掉前缀。下面的 Nginx 示例假定已配置 `octo_frontend` 上游和 WebSocket 连接映射 `$connection_upgrade`。保留 `proxy_pass` 末尾斜杠，以便将 `/octo/api/v1/...` 转成 `/api/v1/...`。

```nginx
location = /octo { return 308 /octo/; }
location ^~ /octo/ {
    proxy_pass http://octo_frontend/;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto $scheme;
    proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
    proxy_http_version 1.1;
    proxy_set_header Upgrade $http_upgrade;
    proxy_set_header Connection $connection_upgrade;
    proxy_buffering off;
    proxy_read_timeout 3600s;
    proxy_send_timeout 3600s;
}
```

上线前分别核对真实身份提供方登录、失败回跳、切换空间、渠道与知识运营页面的直达和刷新，以及嵌入页和外部集成回调。

### 解析器镜像

应用容器通过 `WEKNORA_PADDLEOCR_VL_CLOUD_TIMEOUT` 分别限制 PaddleOCR-VL 云端上传和轮询时间，默认各 `600s`，两者仍受外层解析时限约束。远程视觉模型的单次补全预算可通过 `VLM_MAX_TOKENS` 设置为正整数，默认 5000。修改后重新创建应用容器。

文档解析服务（`docreader`）是独立 gRPC 服务，使用独立镜像（与 `app` 内嵌的 `anydoc` 不同）。以仓库根目录为构建上下文（需复制 `packages/`、`docreader/` 与 `LICENSE`）：

```sh
docker build --network=host \
  --build-arg APT_MIRROR=<Debian 镜像源> \
  --build-arg VERSION_ARG="$(tr -d '[:space:]' < VERSION)" \
  --build-arg COMMIT_ID_ARG="$revision" \
  -f docker/Dockerfile.docreader \
  -t "local/octo-weknora-docreader:${branch}-${short}" .
```

- `APT_MIRROR` 填镜像源根地址（不带 `debian` 路径，如 `https://mirrors.tuna.tsinghua.edu.cn`）。构建会下载 Python 依赖（PyPI）、`protoc`/`grpc_health_probe`（或在 `packages/` 放对应压缩包）与 Playwright WebKit（可通过 `PLAYWRIGHT_DOWNLOAD_HOST` 或 `PLAYWRIGHT_WEBKIT_DOWNLOAD_HOST` 指定内部制品库）。版本与锁文件对应见 [开发流程](../workflow/development.md#依赖安全更新)。
- 镜像默认通过 `python -m docreader` 启动。并行渲染 PDF 的子进程只加载渲染模块，流式解析仍每 16 页重建进程池以释放 PDFium 资源。自定义启动命令时保留镜像入口和此模块名，避免每个子进程重复加载服务与其他解析引擎。
- 容器内解析器以非 root 用户（`uid 10001`）运行、只能写临时目录，浏览器位于 `/opt/ms-playwright`。旧版 Office 转换在隔离下执行，要求容器运行环境允许进程加载 seccomp 过滤；不支持时会报 `converter isolation` 失败而不退回无保护转换。进入容器排查默认是 `10001`，需 root 权限请显式加 `-u root`。
- 启用 WPS 解析时，从应用的同一提交重建 DocReader 镜像并替换容器。gRPC 健康检查通过后，用 `ListEngines` 确认支持 `wps`、`et`、`dps`。在隔离环境分别用三种格式的样本核对 `Read` 和 `ReadStream` 提取的正文。另用需要转换的旧版文件验证隔离转换，不能只测改名的 OOXML 文件。

### 隔离构建证据

应用镜像的 migrate 工具版本跟随根模块的直接依赖，Go 默认启用校验数据库。解析镜像与 CI 使用相同版本的 uv，更新时须一并核对锁文件和构建配方测试。

从同一完整提交运行 `python scripts/octo.py modes --tree <提交> --json`。用 `--export <新归档>` 导出，解入空目录，在 POSIX 构建机用同一提交和 `--root <解包目录>` 核对文件模式。保存版本、完整提交、配方摘要、基础镜像摘要、工具版本及产物 ID。复用缓存时核对依赖层命中、源码层刷新和镜像内的提交标识。锁文件校验不覆盖独立下载的编译工具和基础镜像。

在隔离环境按实际进程身份验证。应用以 `appuser` 读取配置和提示词，前端由实际工作进程返回首页及其引用的静态资源，解析器以 `10001` 读取合成样本并核对正文与图片。记录通过与失败项。配方检查、容器启动或健康响应不能代替这些验证。

## 3. 替换与持久存储边界

应用容器可设置 `WEKNORA_AGENT_MCP_DIRECTORY_MAX_AGE` 指定 MCP 工具目录的刷新间隔，默认 1 小时，接受 Go 时长或秒数。负数关闭按时长刷新。服务版本、说明或工具定义变化仍可触发刷新。

- **替换边界**：仅重建受影响的容器（`app`、`frontend`，有变更时加上 `docreader`），保留既有卷挂载、网络、密钥、Embedding 适配器、PostgreSQL 与解析器配置。**禁止执行 `docker compose down -v`。** 公共 Octo 知识助理仅由原生 WeKnora IM 接收，不读取其他 Bot/运行时配置、凭据或工作区。
- **持久化目录**：应用数据、源码快照（`DATASOURCE_SNAPSHOT_DIR`）、Git 缓存、解析临时目录（`TMPDIR`）、构建缓存与私有发布证据必须位于持久数据卷内；`TMPDIR` 必须解析到持久卷挂载路径内。
- **磁盘与文件系统**：不要只因外盘空间更大就迁移容器运行时，目标文件系统必须兼容 OverlayFS；切流期间严禁格式化活跃数据卷或大范围 prune 镜像/卷。完整镜像构建前容器快照所在文件系统建议保留 ≥20 GiB 可用空间，低于 10 GiB 停止构建；用 `df` 核对物理可用空间，不轻信 `docker system df` 的逻辑可回收统计。若缺少支持 OverlayFS 的本地目录而采用预分配 ext4 loop 镜像，须预先规划内外容量监控、离线备份、完整停服、失败闭环先挂载后启动 containerd 及重启校验。

### Docker Desktop 的可选兼容模式

仅限专用的本地开发容器。默认仍拒绝补充 GID 0。Docker Desktop 在默认位置挂载的套接字若为 `root:root 0660`，可显式设置 `OCTO_DOCKER_DESKTOP_SOCKET=enabled` 并重新创建 app 容器。该模式会让应用用户加入容器内的 root 补充组，可访问此组获授权的其他文件，且套接字授予 Docker 控制能力。不要在生产环境或资料挂载代理部署中启用。关闭时取消变量并重建容器以清除之前的组成员关系。入口脚本不修改套接字属主或权限。

## 4. 数据库迁移与运行时安全红线

- Go 构建时嵌入 PostgreSQL 与 SQLite 的版本化 SQL。应用内迁移读取编译时嵌入的脚本，Compose 的独立 `octo-migrate` 与应用共享相同的内嵌迁移与升级逻辑。生产须保持 `AUTO_MIGRATE=false`，禁止通过 `ALLOW_MIGRATION_FAILURE` 绕过启动失败。
- **独立升级**。生产禁用应用自动迁移。用候选 app 的 `migrate` 服务运行 `octo-migrate up`，连接参数由环境提供。PG 179 → 181 与 Lite 95 → 97 的两份 SQL、存量归属校验和版本更新同事务，其余迁移沿用原有边界。禁止使用裸 `migrate up` 或 `goto` 跨越该批次。仍须独立完成排空、备份、结构检查与 `schema_migrations` 回读。
- PostgreSQL 检索器仅在显式设置 `AUTO_MIGRATE=true` 时，才会在首次写入或检索某个向量维度后检查并按需创建 HNSW 索引。生产环境保持 `false`，避免请求触发后台建索引。
- **严禁自动清理 dirty**：`AUTO_RECOVER_DIRTY=false` 必须保持关闭；发现 dirty、未知或冲突的 schema 状态立即中止，查明半完成迁移后再手工处理。
- **down 迁移不是通用回滚**：改过编号的 Octo up 迁移可能遇到升级前已存在的对象，对应的 down 脚本可能误删旧对象和数据。结构性迁移只能恢复切流前的一致性恢复点（覆盖 PostgreSQL、文档文件，及受影响时的 Milvus/etcd、Neo4j）。
- **关键运行开关**：`DISABLE_REGISTRATION=true` 强制关闭公开与邀请注册；`OCTO_PRESERVE_DELETING_KNOWLEDGE=false` 允许运维巡检把长时间没有进展的“删除中”文档改判为失败并注明原因，把它们从文档列表里清出去（不停止队列内待执行删除任务，切换前仍须按 [上线流程](release-procedure.md) 排空）。
- **PostgreSQL 连接**：应用与独立迁移服务共用 `DB_SSLMODE`，可选 `disable`（默认）、`require`、`verify-ca` 或 `verify-full`。若启用证书验证，请为两个容器都提供相应的根证书。运行脚本时，`DB_URL` 中显式指定的 `sslmode` 优先。
- **外部依赖实测**：Embedding 适配器（`deploy/octo/`）须配置独立上游端点并实测真实向量生成与检索；启用 Neo4j 时须确认 APOC 提供图谱写入/重处理/删除所需过程（HTTP 200 不代表可用）。
- **四层验收分离**：源码检查、自动化测试、隔离环境验收与真实环境验收必须分开记录；未验证组合写入 [发布记录](releases.md) 与 [验收台账](acceptance.md)。

嵌入授权缓存使用签名并检查到期时间。所有实例应同时升级且使用相同的 `SYSTEM_SIGNING_KEY`，未单独配置时使用有效的 `SYSTEM_AES_KEY`。升级或轮换密钥后，宿主应重新交换短期授权。旧版未签名记录不再接受。

### 图谱切换准备

第 2 次生产发布窗口切换前，在 `compose.env` 中显式设置 `GRAPH_ENGINE=neo4j`，保留原 URI、认证、APOC 和卷。变更后须按发布流程重建 app 容器并检查进程环境，单纯重启旧容器不会更新变量。未配置引擎时，仅当 `NEO4J_ENABLE=true` 且 `NEO4J_URI` 非空才沿用 Neo4j，其他情况默认走业务数据库。设置 `GRAPH_ENGINE=disabled` 可停用图谱。容器启动时会为旧抽取入口同步进程内的 `NEO4J_ENABLE`。系统信息显示 PostgreSQL、SQLite、Neo4j 或 Not Enabled，实际可用性仍须通过入库和查询验证。

1. 先保全一致恢复点，在隔离副本演练。保持 `AUTO_MIGRATE=false` 和 `AUTO_RECOVER_DIRTY=false`。获授权后独立迁移并回读 `schema_migrations`，确认 PostgreSQL 192 或 SQLite 108 且 dirty 为 false。新增四张表及索引，兼容 v1.3.0，PG 已安装且可见的 pg_trgm 使用 GIN，否则使用 B-tree。
2. 单独构建 `go build -o neo4j-to-pg ./cmd/neo4j-to-pg`。通过受控环境传入目标 `DB_URL` 和源 `NEO4J_URI`、`NEO4J_USERNAME`、`NEO4J_PASSWORD`，使用只读源账号。暂停图谱写入和相关删除，等待任务排空。用 `neo4j-to-pg --dry-run --kb <知识库ID>` 预览，去掉 `--kb` 会遍历所有未软删除的目标知识库。缺失及已删除库跳过。
3. 获回填授权后运行 `neo4j-to-pg --verify --kb <知识库ID>`。按文档事务写入，中断可重跑。仅导入有分块引用的节点和两端有引用的同文档关系。单分块节点的属性随分块保存，多分块属性和旧关系用空分块 ID 记录文档级来源。多分块属性额外计一条提及，关系按每份文档一条证据计数。相关实体在该文档中的全部真实分块均可见时，才返回文档级属性或关系。用 `--dry-run --verify` 只读复核归一化后的实体、提及、关系、证据四项数量。数量不符会非零退出，工具不会删除目标多余数据。试用过按交集推断关系分块的旧工具时，请用干净的隔离副本重新验证。计数相同仍需抽检证据、方向、草稿过滤、共享实体和权限范围内的两跳结果。
4. 逐库通过并单独获切换授权后，所有实例同步改为 `GRAPH_ENGINE=postgres` 并重启，验证新入库、查询、停用和删除。没有双写。恢复写入前可切回保留的 Neo4j，已有新增写入时须先核对差异和一致恢复点，禁止以 down 脚本回滚生产。

### 检索切换准备

保留 `deploy/octo/` 中的 Milvus 服务、卷和 `RETRIEVE_DRIVER=milvus`。保持 `AUTO_MIGRATE=false`、`AUTO_RECOVER_DIRTY=false`。PG `000191` 只加索引，SQLite `000107` 为空操作，兼容 v1.3.0 读写。先在隔离恢复库演练，生产迁移与切流分别授权。

1. 核对目标业务库使用 ParadeDB，已安装 `vector`（目标 0.8.4）和 `pg_search`，保全一致恢复点。独立迁移空库时，历史 `000002` 默认创建表和扩展。普通 pgvector 测试库缺少 `pg_search` 时须从初始连接设置 `app.skip_embedding=true` 跳过该步骤。新迁移在无表时跳过，无 `pg_search` 时只处理 HNSW。历史已跳过建表的库须在升级前单独审核并补建空表及其依赖，按顺序对照 PG `000002`、`000007`、`000059`、`000112`，确认含 `tag_id`、`is_enabled` 和唯一键 `(source_id, source_type)`。不要改写版本号或在有数据的库重跑历史脚本。
2. 大表先用下方查询核查索引。已有效且就绪的等价 2560 维 HNSW 可沿用任意名称，只有缺失时才单独在事务外执行并发建索引语句。普通建索引会阻塞写入。确认 BM25 的 `content` 分词器为 `chinese_lindera`。缺失 BM25 时先在尚未承接流量的目标表构建并验证，无法隔离写入时停止升级。遇到同名无效或不兼容的索引先处理。再由候选版本的独立 `octo-migrate up` 升级，回读版本 191、dirty 为 false，复查两类索引是否有效且就绪。

```sql
SELECT version, dirty FROM schema_migrations;
SELECT indisvalid, indisready, pg_get_indexdef(indexrelid)
FROM pg_index WHERE indrelid = 'embeddings'::regclass
AND (indexrelid IN (to_regclass('embeddings_embedding_idx_2560'), to_regclass('embeddings_search_idx'))
     OR pg_get_indexdef(indexrelid) LIKE '%USING hnsw%halfvec(2560)%');

-- 仅当没有有效且就绪的等价索引时执行
CREATE INDEX CONCURRENTLY IF NOT EXISTS embeddings_embedding_idx_2560 ON embeddings
USING hnsw ((embedding::halfvec(2560)) halfvec_cosine_ops)
WITH (m = 16, ef_construction = 64) WHERE (dimension = 2560);
```

3. 通过受控环境注入 `DB_URL`（含 SSL 配置）、`MILVUS_ADDRESS`、`MILVUS_COLLECTION` 前缀及相应数据库、认证和度量配置。确认源集合已加载，核实源、目标与全部知识库归属。预检和对比使用只读账号。

```bash
go run ./cmd/milvus-migrate --to-pg --dry-run
go run ./cmd/milvus-migrate --to-pg --batch-size 64
go run ./cmd/milvus-migrate --verify-parity --samples 10
```

4. 每次读取 `<前缀>_<dimension>`，默认 `--dimension 2560`。其他维度分别执行。每批独立写入，已有源键不覆盖。发现 Milvus 源键重复时，工具会在写入当前批次前停止，已提交的批次保留。先对源端去重并检查目标行，再用原命令重扫。预检检查字段长度，列出缺失与同键差异（含 halfvec 精度下的向量）。对比模式始终只读，按维度逐库对账，包括禁用行和仅目标端存在的库。全局和各库分别报告源键 `(source_id, source_type)` 的唯一数 `unique` 和重复行数 `duplicates`。核对时内存随唯一键数量增长。即使总行数一致，跨批或跨库重复也会使对比失败。

   两端各用原检索器，按库从启用且有文本的行抽样，以原向量和首 32 个字符分别查询。BM25 沿用应用的跨维度查询，先补齐全部维度。重合率为两个 Top-10 中相同源键数除以较大集合的大小，再对样本取平均，延迟为每端平均毫秒数。缺样本、双端空结果、查询不完整或数据不符返回非零。重合率与延迟按上线前约定的阈值逐库人工验收，另测真实问题、发布态和权限。
5. 回填不复制后续变更或删除。切换前须追平增量、重建差异项并复核删除和停用状态，在一致数据边界复验。无法保证追平时保留原路由。第二次生产窗口获准后才可在候选实例试用 `RETRIEVE_DRIVER=postgres`，核对知识库显式绑定及真实读写，保留旧实例和数据供回切。回切前确认两端写入一致。窗口完成并由 PR-12 另行处理前不得退役 Milvus。

## 5. Compose 编排模板

若 MCP 与管理页面使用不同地址，在前端容器配置 `MCP_BASE_URL` 并重新创建前端容器。该值仅调整客户端示例与页面展示的地址，可包含路径前缀。留空时优先使用构建变量 `VITE_MCP_BASE_URL`，再回退到 API 所在地址。反向代理仍需将对应的 `/mcp/` 请求转发至后端。

`deploy/octo/compose.yaml` 是自包含、全变量驱动的 Octo 编排模板，覆盖实际使用的服务集：`app`、`frontend`、`docreader`、PostgreSQL（ParadeDB）、Redis 7、Milvus standalone（内嵌 etcd）、Neo4j（首次启动下载 APOC Core 需联网，离线环境改用只读挂载 `/plugins` jar）和 Embedding 适配器（`deploy/octo/embedding-adapter.py`）。变量样例见 `deploy/octo/compose.env.example`（仅向宿主机发布 `FRONTEND_PORT`，文件固定在 `app-data` 持久卷）。

模板**不覆盖**：独立沙箱虚拟机（`deploy/octo/sandbox-limit.py` 所在 VM）、独立 Nginx 入口容器、TLS 终止、服务器资料空间私有绑定挂载与生产真实取值。

启动前必填配置：
- `SYSTEM_AES_KEY` 优先按 32 字节原文读取，也接受解码后恰好 32 字节的十六进制或 Base64 编码。非空无效配置会阻止服务端启动。升级时沿用原配置，勿转换编码，签名回退依赖原始文本。
- `:?` 强校验（缺失即拒绝启动）：`DB_USER`、`DB_PASSWORD`、`DB_NAME`、`REDIS_PASSWORD`、`NEO4J_PASSWORD`、`SYSTEM_AES_KEY`（解码后恰好 32 字节，丢失不可解密已存密文）、`OCTO_EMBEDDING_UPSTREAM`（HTTPS 且不带凭据）。
- 占位默认值（`:-`，启动前必须替换为本仓库构建镜像）：`OCTO_APP_IMAGE`、`OCTO_UI_IMAGE`、`OCTO_DOCREADER_IMAGE`。
- 固定安全基线：`AUTO_MIGRATE=false`、`AUTO_RECOVER_DIRTY=false`、`DISABLE_REGISTRATION=true`、`OCTO_PRESERVE_DELETING_KNOWLEDGE=false`、`WEKNORA_SANDBOX_DOCKER_ENABLED=false`。

Redis 启动时从标准输入读取口令配置，健康检查通过 `REDISCLI_AUTH` 认证。Neo4j 健康检查从运行环境中的 `NEO4J_AUTH` 读取账号和口令，在容器内交给 `cypher-shell`。两项检查均不把口令放入命令行。容器环境仍包含凭据，应限制容器检查和日志访问权限。

可用 `WEKNORA_TENANT_DEFAULT_STORAGE_QUOTA_MB` 和 `WEKNORA_TENANT_DEFAULT_STORAGE_QUOTA_GB` 设置新空间配额。MB 为正数时优先，各项以系统设置中已保存的值为准。详见[新空间的存储配额](../product/configuration.md#新空间的存储配额)。

### 启动前核对环境和旧卷

开发、测试和生产分别指定项目名、变量文件、凭据、网络及数据卷。检查当前终端导出的变量是否覆盖环境文件。先以 `docker compose -p <项目名> -f deploy/octo/compose.yaml --env-file <该环境变量文件> config --quiet` 校验，再在本地核对实际镜像、端口、卷与挂载目标。不要把解析出的密钥和完整配置写入日志。每条后续命令沿用同一项目名和文件。

已有环境沿用原项目名，不能根据仓库或检出目录名推断。对照原容器挂载与新配置，逐项核实数据库、文件、缓存、向量库、图库和自定义绑定。卷缺失、项目名变化、挂载不一致或已有库意外为空时停止，不启动、不初始化、不迁移。模板会按项目名创建新卷，语法检查无法发现数据错位。

已有 Compose 项目可用 [离线检查](../../deploy/octo/compose_guard.py) 比对快照。先在受限目录设置 `umask 077`，将旧环境和候选环境的 `docker compose … config --format json` 分别保存为独立文件。再取旧项目各容器的 `docker inspect` 数组，以及旧库中 `SELECT version,dirty,(SELECT count(*) FROM tenants) FROM schema_migrations` 的 `psql -At` 结果。所有原始输入留在本机，禁止写入仓库、工单或 CI 日志。

```sh
python3 deploy/octo/compose_guard.py --project "$PROJECT" \
  --before "$OLD_CONFIG" --candidate "$NEW_CONFIG" \
  --containers "$LIVE_INSPECT" --database "$OLD_STATE" \
  --other "$DEV_CONFIG" --other "$TEST_CONFIG"
```

每个 `--other` 代表另一套独立环境。工具只读文件，拒绝项目、数据库身份、关键密钥、网络或持久化挂载漂移，拒绝空租户表、dirty 或缺失的旧库结果。密钥轮换、卷重命名和非标准挂载应单独审查。没有提供的其他环境无法比对，陈旧快照也不能证明当前状态。仍须人工核对库版本、实际数据量、文件内容、绑定目录、端口和凭据来源。

以下顺序只用于确认的新环境。已有环境升级按[上线流程](release-procedure.md)处理。

```sh
docker compose -p <项目名> -f deploy/octo/compose.yaml --env-file <该环境变量文件> up -d postgres
docker compose -p <项目名> -f deploy/octo/compose.yaml --env-file <该环境变量文件> --profile migrate run --rm migrate
docker compose -p <项目名> -f deploy/octo/compose.yaml --env-file <该环境变量文件> exec postgres \
  psql -U <DB_USER> -d <DB_NAME> -c "SELECT * FROM schema_migrations"
docker compose -p <项目名> -f deploy/octo/compose.yaml --env-file <该环境变量文件> up -d
```

### 隔离验证与交接

- [Compose 工作流](../../.github/workflows/octo-compose.yml) 中的 `Octo compose config` 检查模板、环境快照负例和模拟清理清单。`Octo compose smoke` 启动 PostgreSQL、Redis、Milvus、Neo4j、Embedding 适配器，独立迁移空库并回读版本，收尾只停止本项目服务，保留卷。
- `Octo release recovery drill` 使用系统 PostgreSQL 和合成数据。非管理员用户准备 Go 与 PostgreSQL 工具（含 `initdb`、`pg_ctl`、`pg_dump`、`pg_restore` 和 `createdb`），在仓库根目录运行 `OCTO_ISOLATED_DRILL=1 go test -v -count=1 ./deploy/octo/drill`。临时实例只监听回环地址，不接收外部库地址。核对四项排空查询、上一版备份摘要、独立恢复、失败后两组变更共同撤销、历史 dirty 拒绝升级、重新恢复后升级、重复执行无变化、模拟读者回切和候选库新增写入。此项跳过嵌入扩展，未切换应用容器。
- [镜像演练](../../.github/workflows/octo-image-drill.yml) 在构建文件相关 PR 自动运行，也可以用 `gh workflow run octo-image-drill.yml --ref <已核对的分支>` 单独触发。三个 `Octo image drill` 作业从同一提交的独立检出开始，先检查工程上下文、Git 文件模式、配方与依赖锁文件，再分别构建两次，核对缓存命中、镜像 ID 和来源。运行阶段禁用外部网络。应用检查入口降权、提示词、迁移目录、样本与 PDF 工具，前端以 Nginx 工作用户读取静态资源并核对首页，解析器以实际身份通过 gRPC 解析合成 Markdown。镜像只留在临时执行器。

- [新旧镜像升级与回切](../../.github/workflows/octo-upgrade.yml) 仅在 GitHub 托管临时机上运行。演练脚本变更 PR 以目标分支提交为候选；手动运行时取所选提交，先确认目标批次为 PG 179 → 181。候选使用演练分支的 Compose 配置，旧版与恢复容器沿用旧配置并回补 IPv4 健康探针，避免仅监听 IPv4 的 Nginx 因 localhost 解析到 IPv6 被判为异常。固定从 v1.2.1 源码及候选源码各构建 app、frontend、DocReader，不推送镜像。三个独立项目使用内部网络、临时凭据、PostgreSQL 检索和合成数据，不开放宿主端口。旧版创建测试账号和会话，停写后保存逻辑备份和冷卷。候选从逻辑备份升级，注入最后一个索引冲突检查原子回退。切换后核对 UI、登录、文档引用、协作拆分和新增写入。另起空卷恢复旧版并复查候选增量仍在。卷和镜像随临时机销毁，不覆盖真实渠道、外部模型、Milvus 与图数据库的恢复。

按同一提交汇总各作业、镜像 ID、数据库版本和恢复点摘要。人工步骤包括确认演练分支、复核失败与跳过项、交接证据和核实真实部署环境。单镜像检查不覆盖三镜像联动、模板内 `migrate` 服务、真实业务检索、外部渠道、持久卷快照或生产流量回切。首次用于新环境时按[上线流程](release-procedure.md)逐项验收。

## 6. 不属于 Octo 交付路径的部分

以下仍属于上游 WeKnora 交付配置，不用于 Octo 发布：

- `.github/workflows/docker-image.yml`：向 Docker Hub 推送 `weknora-*` 镜像（受仓库守卫限制仅在上游运行）。
- 根目录 `docker-compose.yml` 与 `.env.example`：上游全量编排（Octo 变量段仅作参考），不含 Embedding 适配器等 Octo 服务；Octo 编排在 `deploy/octo/compose.yaml`。
- `Makefile` 里的上游镜像目标（`DOCKER_IMAGE`）。
