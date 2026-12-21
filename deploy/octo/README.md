# Octo 部署辅助组件（Embedding 适配器、沙箱准入与发布清理）

## Embedding 适配器（`embedding-adapter.py`）

启动 `python embedding-adapter.py` 前必须设置 `OCTO_EMBEDDING_UPSTREAM`（多模态 embedding 上游的完整 HTTPS URL）。该变量缺失、格式非法、非 HTTPS、携带凭据或含 fragment 时服务拒绝启动；真实端点配置在仓库之外，适配器不跟随上游重定向。

- 默认监听 `:8090`（`GET /health` 健康检查）。
- `POST /v1/embeddings` 要求提供 Bearer 凭据并转发给上游；接受模型 `qwen3-vl-embedding`，支持单条字符串、最多 64 条非空字符串批量、单轮文本 `user` 消息或批量独立单轮对话。
- 单次请求体最多 1 MiB。仅接受单个十进制 `Content-Length`，不接受分块传输。长度无效返回 400，本地或上游拒绝超大请求时返回 413。
- 输入按每组 10 条分批转发，每批上游响应最多 2 MiB，要求返回向量维度为 2560。响应越界或向量含非有限数值时返回 502，不回显上游正文。

## 沙箱准入限制（`sandbox-limit.py`）

`sandbox-limit.py` 是专用于独立 Octo 沙箱虚拟机的 Docker 准入插件，将该虚拟机同时运行的容器数限制为 4 个。禁止安装在生产应用宿主机守护进程上；部署前先按沙箱单容器配额规划隔离虚拟机容量。

## 发布后清理（`release-clean.sh`）

`release-clean.sh --config <环境配置文件> [--apply]` 用于上线或回滚后控制部署机磁盘占用：清理超出上限的构建缓存、生产项目以外的停用容器、无容器使用的旧镜像标签与卷、过期的临时工作目录及残留临时文件。

- 必须先不带 `--apply` 运行并逐项核对清单，无误后再加 `--apply`。
- 正在被运行中容器、生产 Compose 项目或 systemd 单元引用的路径与卷绝不碰，并保留最新的若干发布目录与镜像标签。
- 环境配置（Compose 工程名、工作根目录、保留规则、保留天数）属于特定部署环境，存放在部署机私有位置，执行时机与位置见 [上线流程](../../docs/ops/release-procedure.md#清理) 与 [运维手册](../../docs/ops/runbook.md#磁盘与清理)。
- `test-release-clean.sh` 使用模拟 Docker 与假工作根目录验证清理逻辑与幂等性。

## 离线测试

在本目录运行以下命令（均使用本地回环与模拟对象，不访问真实上游或生产容器）：

```text
python -B -m unittest -v test_embedding_adapter
python -B -m unittest -v test_sandbox_limit
python -B -m unittest -v test_compose_guard
bash test-release-clean.sh
```
