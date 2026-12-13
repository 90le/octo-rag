# docreader/AGENTS.md

文档解析 gRPC 服务指引（Python 3.13 + `uv`）。改动 `docreader/`、`packages/` 或 `docker/Dockerfile.docreader` 前必读。

## 1. 环境与验证命令

解析器运行在 Python 3.13（与 `docker/Dockerfile.docreader`、`docreader/pyproject.toml`、`docreader/uv.lock` 保持一致）：

```bash
uv sync --project docreader --locked --no-dev --python 3.13
uv run --project docreader --python 3.13 python -m compileall -q docreader
uv run --project docreader --python 3.13 python -m unittest discover -s docreader/tests -p "test_*.py" -v
```

在仓库根目录启动本地 gRPC 服务，就绪后运行 Go 客户端契约测试。镜像 CI 等待容器内 gRPC 健康检查通过，再访问映射到宿主机的 IPv4 回环地址。

```bash
uv run --project docreader --python 3.13 python -m docreader &
DOCREADER_REQUIRE_LIVE_TESTS=true go test -count=1 ./docreader/client ./docreader/proto
```

## 2. 安全与解析硬约束

- **非 root 与只读边界**：生产解析器镜像以非 root 用户（`uid 10001`）运行，Playwright 浏览器位于 `/opt/ms-playwright`，仅临时目录可写。
- **外部转换器无网隔离**：旧版 Office / ImageMagick / antiword 等原生转换必须经 `docreader/parser/office_process.py` 的 `SandboxExecutor` 在 seccomp 隔离下执行（禁止创建互联网套接字、清空敏感环境变量、强制超时与资源上限）。若容器宿主机不支持 seccomp 隔离，转换必须直接报错失败，**绝不退回无保护执行**。
- **按内容魔数识别与压缩包防炸弹**：解析 `.docx` / `.xlsx` / `.pptx` 前须通过 `archive_limits.py` 校验条目数与解压总体积；旧版 Office 必须先验证文件魔数内容，扩展名与内容不符的文件直接拒绝（不猜格式）。
- **依赖升级**：升级 `Pillow`、`pdfminer-six` 等库若 `uv lock` 受阻，先核对 `requires-python` 与基础镜像 Python 版本，切勿降级回避安全修复。

## 3. 已知不稳定测试与发布规则

- **已知偶发失败**：`test_large_pdf_buffers_are_released_after_rpc` 的 `concurrent ReadStream` 步骤在并发下内存峰值可能略超 32 MiB（上游固有波动）。若 CI 整次仅此一项失败且本 PR 未修改 PDF 流内存逻辑，用 `gh run rerun` 重跑，**禁止放宽阈值或跳过测试**。
- **独立镜像交付**：生产中 `docreader` 是独立容器，改动 `docreader/` 或 `docker/Dockerfile.docreader` 必须重建并替换解析器镜像（详见 [docs/ops/deploy.md](../docs/ops/deploy.md#解析器镜像)）。
