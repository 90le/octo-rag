# 业问 Octo 隔离沙箱的文档依赖

[sandbox-artifacts.Dockerfile](sandbox-artifacts.Dockerfile) 以固定摘要的上游 `wechatopenai/weknora-sandbox` 为基础，安装 Word、Excel、PowerPoint 和 PDF 处理库。[依赖锁](sandbox-artifacts-requirements.lock)记录 Python wheel 的版本和哈希。基础镜像与依赖变更需要分别核对，特别是 Python 版本、目标架构和可用 wheel。

[sandbox-pro-pptx.Dockerfile](sandbox-pro-pptx.Dockerfile) 可选装 Chromium、Playwright、pptxgenjs、离线 ECharts、中日韩字体、LibreOffice Impress 和 PDF 预览工具。它需要单独联网构建。镜像提供运行依赖，实际 Skill、终端和文件投递权限仍由服务端校验。

## 构建文档镜像

从仓库根目录在 Linux 构建环境中执行。以下命令只把构建文件、锁和下载的 wheel 放进临时构建目录。镜像源和 PyPI 需要可达，安装 wheel 的构建步骤使用离线网络。不要将平台凭据、用户资料、Skill 包或宿主机配置复制到构建目录。

```sh
set -eu
build_dir="$(mktemp -d)"
mkdir "$build_dir/wheels"
cp deploy/octo/sandbox-artifacts.Dockerfile deploy/octo/sandbox-artifacts-requirements.lock "$build_dir/"
base_image="$(sed -n 's/^ARG BASE_IMAGE=//p' "$build_dir/sandbox-artifacts.Dockerfile")"
case "$base_image" in
  wechatopenai/weknora-sandbox@sha256:*) ;;
  *) echo "请核对基础镜像及固定摘要" >&2; exit 1 ;;
esac
docker run --rm --entrypoint python3 --user "$(id -u):$(id -g)" \
  -v "$build_dir:/work" -w /work "$base_image" \
  -m pip download --no-cache-dir --no-deps --only-binary=:all: --require-hashes \
  -r sandbox-artifacts-requirements.lock -d wheels
docker build --network none -f "$build_dir/sandbox-artifacts.Dockerfile" \
  -t local/octo-sandbox:documents "$build_dir"
docker image inspect local/octo-sandbox:documents --format '{{.Id}}'
```

## 可选的演示文稿依赖

在同一构建环境执行。显式传入本次构建的基础镜像，避免误用 Dockerfile 中的历史本地标签。这里的额外依赖通过系统、Node 和 Python 软件源安装，前面的 wheel 锁不覆盖这一步。

```sh
docker build --build-arg BASE_IMAGE=local/octo-sandbox:documents \
  -t local/octo-sandbox:pro-pptx - < deploy/octo/sandbox-pro-pptx.Dockerfile
docker image inspect local/octo-sandbox:pro-pptx --format '{{.Id}}'
```

## 验收与启用

1. 在目标隔离 Docker 引擎核对最终镜像内容、不可变本地镜像 ID、运行用户、资源限制和回退镜像。为 `OCTO_IM_SANDBOX_CLEAN_IMAGE_ID` 提供目标引擎上的本地 ID。基础镜像仓库摘要和标签均不能代替它。
2. 在无网、无宿主挂载、只读根文件系统的同等隔离环境中验证依赖导入、文档生成、取消和投递权限。运行库可用不代表真实会话已验收。
3. 容器停止后 `/workspace` 和 `/tmp` 的 tmpfs 会清空。成品需在同轮会话锁内完成授权登记和持久化。核对产物后清理本次临时构建目录，保留验证及回退记录。

资源上限和授权流程见 [IM 沙箱](../../docs/product/im-sandbox.md)，环境变更按[上线流程](../../docs/ops/release-procedure.md)处理。
