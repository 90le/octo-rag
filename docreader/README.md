# 业问 Octo 文档解析服务（DocReader）

DocReader 是独立的 Python gRPC 服务，负责解析文档、提取图片和渲染扫描页。Go 应用负责选择解析引擎、调用 OCR / VLM 和保存文件。详见[文档解析](../docs/product/features-reference.md#knowledge-and-parsing)。

## 本地解析一份文件

在仓库根目录运行。使用 Python 3.13 和 [uv 锁定的依赖](uv.lock)。第一条命令安装解析器依赖，第二条直接读取仓库内的 Markdown 样例，无需启动数据库、应用或 gRPC 服务。

```bash
uv sync --project docreader --locked --no-dev --python 3.13
uv run --project docreader --locked --no-dev --python 3.13 python -m docreader.scripts.parse_local docreader/testdata/test.md
```

此检查仅覆盖本地解析。验证 gRPC 和完整导入流程时还需检查服务连通性与实际的文档处理结果。

## 文档归档限制

- ZIP 文件最多 8192 项，中央目录最多 4 MiB。仅支持存储和 Deflate，拒绝分卷和 ZIP64 目录。单项解压、总计解压和旧版 Office 格式的转换结果各有一个上限：取上游默认值（分别为 64、256、128 MiB）和单文件上限 2 倍中的较大者，单文件上限读 `DOCREADER_GRPC_MAX_FILE_SIZE_MB`，没设时读 `MAX_FILE_SIZE_MB`。超出上限的文件解析失败，大文件可拆分后重试。

## Octo Compose 配置

从同一份 Octo 源码构建镜像，按[构建与部署](../docs/ops/deploy.md)准备私有环境文件。将 `OCTO_DOCREADER_IMAGE` 指向实际构建的镜像，配合 [Octo Compose 模板](../deploy/octo/compose.yaml)使用。根目录 `docker-compose.yml` 默认引用上游 `wechatopenai/weknora-docreader` 镜像。

| 配置项 | Octo 模板中的行为 |
| --- | --- |
| `DOCREADER_ADDR` | 应用通过内部服务地址 `docreader:50051` 访问解析器，gRPC 端口不发布到宿主机 |
| `GRPC_AUTH_TOKEN` | 应用与解析器共享一个令牌，在私有环境文件内指定。跨主机连接还需配置 TLS |
| `DOCREADER_GRPC_MAX_WORKERS` | 默认 4。引擎列表、版本和健康检查使用服务线程池。Read 和 ReadStream 共用另一个线程池，最多同时接收此数量的 PDF 请求，并额外留一个线程处理其他文件或回复繁忙。超额的 PDF 请求需稍后重试 |
| `DOCREADER_GRPC_MAX_FILE_SIZE_MB` | 单文件接收上限，未设置时沿用 `MAX_FILE_SIZE_MB`，默认 50 MiB。与上传入口和应用限制保持一致 |
| `DOCREADER_IMAGE_OUTPUT_DIR` | 容器内暂存路径为 `/tmp/docreader` |

## 解析器参数

下列参数由 [config.py](config.py) 读取。Octo 模板只透传其中一部分。使用额外参数时，需确认它们出现在 `docreader` 服务的 `environment` 中。只写入环境文件不会自动传给容器。

### 解析器资源控制

- `DOCREADER_MARKITDOWN_MAX_WORKERS`: MarkItDown 解析的最大并发数（默认：1，设为 0 可关闭限流）
- `DOCREADER_PDF_PROCESS_WORKERS` 控制内置 PDF 解析进程数。默认按 CPU 数取值，最少 2 个，最多 4 个。设为 0 或 1 时在服务进程内加锁执行，便于调试。
- `DOCREADER_PDF_MAX_TASKS_PER_CHILD` 控制每个子进程回收前执行的任务数，默认 32。一次普通解析算一个任务，流式解析的元数据和每批扫描页分别计数。子进程意外退出时，受影响的请求报错，下次请求自动重建进程池。
- `DOCREADER_PDF_RENDER_MAX_WORKERS` 限制整个进程池同时渲染扫描页的任务数，默认 1。设为 0 时仅受进程池大小限制。
- `DOCREADER_PDF_RENDER_DPI`: 扫描 PDF 渲染 DPI（默认：200）
- `DOCREADER_PDF_JPEG_QUALITY`: 扫描 PDF 输出 JPEG 质量（默认：85，范围会自动限制在 1-95）
- `DOCREADER_DOCX_MAX_PAGES`: DOCX 解析的最大页数（默认：0）
- `DOCREADER_ODL_MAX_WORKERS`: OpenDataLoader 解析的最大并发数（默认：1；每次转换会启动一个 JVM）
- `DOCREADER_ODL_HYBRID`: OpenDataLoader 混合模式引擎（如 `docling-fast`；默认：`off`，关闭混合模式）
- `DOCREADER_ODL_HYBRID_URL`: 混合模式服务地址（默认：`http://127.0.0.1:5002`；启动时会做 `/health` 检查）
- `DOCREADER_ODL_HYBRID_MODE`: 混合模式的工作模式（默认：`auto`）
- `DOCREADER_ODL_HYBRID_FALLBACK`: 混合模式失败时是否回退（默认：`false`）
- `DOCREADER_ODL_MARKDOWN_WITH_HTML`: OpenDataLoader 输出的 Markdown 是否保留 HTML（默认：`false`）
- `DOCREADER_PDF_RENDER_PARALLELISM` 仅用于在服务外直接调用解析器时的单份 PDF 多页并行渲染。gRPC 服务不会为单个文档再启动一组渲染进程。
- `DOCREADER_PDF_RENDER_MAX_EDGE`: 渲染 / 提取页图的最长边上限，单位 px（默认：2000）
- `DOCREADER_IMAGE_OUTPUT_DIR`: 临时图片输出目录（默认：`/tmp/docreader`；与 Go 应用通过共享卷配合）

启用进程池时，服务将每份 PDF 写入系统临时目录，子进程通过临时文件读取原文。请按并发请求数和单文件上限预留临时空间。普通读取结束或流关闭时，服务会删除对应文件。

### 上传 HTML 的正文抽取

- `DOCREADER_HTML_MAIN_CONTENT`: 上传的 `.html` / `.htm` 文件是否只索引正文（默认：`false`）。开启后用 trafilatura 抽取正文，与 URL 导入路径一致，导航栏 / 侧栏 / 页脚不再进入索引；抽取结果过短（< 250 字符）、不足整页转换的 15%，或抽取器额外重复正文段落时自动回退整页转换。默认关闭，升级后既有行为不变。 正文图片引用会保留在 Markdown 中，供 Go 侧解析；Python 侧不会下载远程图片。

### OCR / VLM

DocReader 自身不含 OCR 与 VLM 后端。扫描 PDF 会被渲染为 JPEG 图片后交由 Go App 侧调用 OCR/VLM 服务处理，相关配置请参考主项目文档。

DocReader 另提供 `PreprocessImage` RPC，用 RapidOCR 为拍摄的文档照片做几何预处理：检出文字行、求主导文字方向、由外侧支撑线拟合内容四边形、透视校正，最后按识别分数决定是否旋转 180°，返回 JPEG 编码的摆正结果。文字识别本身仍由 Go App 的 VLM 完成。

调用方可在 OCR 前单独调用此 RPC。`Read` 不会自动触发它。

每次处理在独立子进程里执行，不占用 `Read` / `ReadStream` 的工作线程。没有可用子进程时立即返回 `fallback_needed`，调用方沿用原图。一个子进程串行复用一套模型，空闲 60 秒后退出，释放模型内存。服务关闭、请求取消或超过本地与 RPC 中较短的截止时间时，终止并回收对应子进程，后续请求创建替代进程。内存监测读 `/proc`，因此只在 Linux 上可用；其他平台启动子进程时会直接失败，不会退回无监督执行。

| 环境变量 | 默认值 | 含义 |
|---|---:|---|
| `DOCREADER_PREPROCESS_MAX_WORKERS` | `1` | 每个 docreader 实例最多同时运行的预处理子进程 |
| `DOCREADER_PREPROCESS_TIMEOUT_SECONDS` | `30` | 单次处理上限，含启动、模型加载和编码；RPC 截止时间可以进一步缩短 |
| `DOCREADER_PREPROCESS_THREADS` | `2` | 每个 ONNX 模型的算子内线程数及 OpenCV/数值库线程设置；算子间线程数为 1 |
| `DOCREADER_PREPROCESS_MEMORY_MB` | `2048` | 每个子进程的内存预算，单位 MiB；Linux 同时设置硬地址空间上限 `RLIMIT_AS`，父进程监测 RSS，超额即终止 |
| `DOCREADER_PREPROCESS_MAX_PIXELS` | `16000000` | 解码前检查图片头的像素上限，过大的输入直接回退 |
| `DOCREADER_PREPROCESS_MAX_EDGE` | `2000` | 输出裁剪图的最长边，单位 px |
| `DOCREADER_PREPROCESS_PROBE_EDGE` | `2000` | 仅用于检测的工作图最长边；RapidOCR 自身也把检测器限在 2000，裁切仍回原图 |

所有限制必须为正数；非法值回落到默认值，`0` 不会关闭限制。编码后的输入最多 20 MiB。未调用此 RPC 时不启动子进程、不加载 RapidOCR 模型。

内存预算按子进程计算，部署时还需为主进程和普通解析预留空间。Linux 的地址空间上限包含共享库与映射文件，可能在 RSS 达到预算前拒绝分配；这类失败同样回退原图。提高并发会同时放大模型内存和 CPU 开销。

`PreprocessImageResponse.status` 区分 `busy`、`timeout`、`cancelled`、`memory_limit`、`image_too_large`、`worker_failed` 等回退原因。几何阈值由 `WEKNORA_PREPROCESS_*` 环境变量设定，子进程启动时记录到日志。

### 存储与外部引擎

- 在 Octo 应用中配置[存储后端](../docs/product/features-reference.md#retrieval-and-storage)，包括 MinIO、腾讯云 COS、阿里云 OSS 等。解析器无需这些存储服务的密钥。
- 在应用侧配置 MinerU 等远程解析引擎。自建 MinerU 由 Go 应用直连，给解析器设置 `MINERU_ENDPOINT` 不会改变调用地址。
- 解析器需要 HTTP 代理时使用 `DOCREADER_EXTERNAL_HTTP_PROXY` 和 `DOCREADER_EXTERNAL_HTTPS_PROXY`。仍兼容 `EXTERNAL_HTTP_PROXY` 和 `EXTERNAL_HTTPS_PROXY`。

## 原生格式转换

- Linux 上的原生 Office 转换依赖 libseccomp，禁止进程及子进程创建互联网套接字。隔离失败时不会退回无保护的原生转换。旧版 Office 转换要求识别到对应容器，改扩展名的 HTML、纯文本等文件请按实际格式上传。macOS 使用 sandbox-exec，其他平台请使用 Linux 容器。PPT 内嵌位图使用 Pillow，SVG 使用 librsvg，WMF 使用受限 ImageMagick。未知格式和 EMF 预览可能被跳过。

## 部署与认证

- **Octo Compose** 使用显式配置的 `GRPC_AUTH_TOKEN`，建议配置独立的强随机值。该模板没有自动生成令牌的初始化容器。根目录的上游 Compose 使用共享令牌卷，显式令牌优先。
- **服务端认证** 使用令牌或双向 TLS。配置 `DOCREADER_REQUIRE_AUTH=true` 可在两者均缺失时拒绝启动。为兼容历史隔离环境，解析器未设置此选项时仍可能无认证启动。单向 TLS 只校验服务端身份。跨主机通信需核对证书和网络访问范围。
- **容器权限** 使用镜像指定的 UID 10001。证书、字体和模型需对该用户可读，临时目录需可写。根据并发量核对内存和临时空间，保留现有卷挂载。多租户共享一个进程和临时目录时，敏感工作区应单独部署实例。

## 排查问题

在仓库根目录执行下列只读检查。将 `OCTO_ENV_FILE` 设为实际的私有环境文件路径，沿用启动时使用的 Compose 项目名。共享日志前请先脱敏。

```bash
docker compose -f deploy/octo/compose.yaml --env-file "$OCTO_ENV_FILE" ps docreader
docker compose -f deploy/octo/compose.yaml --env-file "$OCTO_ENV_FILE" logs --tail=100 docreader
```

| 问题 | 优先检查 |
| --- | --- |
| 无法连接 | 确认容器启动、应用与解析器使用同一令牌、服务地址和证书配置匹配。默认探针 `grpc_health_probe -addr=localhost:50051` 只检查健康状态，启用 TLS 后需同步调整探针 |
| 上传失败 | 对照入口代理、前端、应用和 gRPC 单文件上限，检查归档解压限制 |
| 图片缺失 | 检查应用侧的存储后端、访问地址和文件权限，再查看解析日志中是否有渲染失败记录 |
| 批量扫描 PDF 占用过高 | 核对 `DOCREADER_PDF_PROCESS_WORKERS` 和 `DOCREADER_PDF_RENDER_MAX_WORKERS`。用同一批文档对比调整前后的耗时、峰值内存和解析结果 |
