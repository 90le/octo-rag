# 业问 Octo Lite 与标准版

需要在一台电脑上管理文档、检索知识和问答时，可使用 Octo Lite。需要跨成员共享、多个工作空间或独立的高精度文档解析服务时，选择标准版。

| 维度 | Lite | 标准版 |
| --- | --- | --- |
| 空间与账号 | 本机单空间，可直接使用 | 多空间，支持账号与组织管理 |
| 共享空间 | 无成员邀请和跨成员共享 | 可共享知识库、智能体并按空间隔离检索 |
| 文档解析 | 内置 Simple，可配置 Cloud 等解析服务 | 可配置多种解析引擎 |
| 部署 | 桌面应用或本地 Web 服务，无需单独运行数据库和消息队列 | 按部署方式配置数据库、队列和文档服务 |
| 数据 | 本地存储。使用外部模型或云解析时，相关内容会发往配置的服务 | 按部署及服务配置决定 |
| 访问范围 | 默认仅本机，桌面版可调整监听范围 | 由部署地址、网关和权限策略决定 |

## 桌面版

窗口和关于菜单显示业问 Octo Lite，英文产品名为 Octo Lite。关于窗口和更新检查指向 [90le/octo-weknora](https://github.com/90le/octo-weknora)。客户端基于 Tencent/WeKnora，保留原许可和来源信息。

为兼容已有安装和升级脚本，安装包前缀 `WeKnora-Lite-App_`、可执行文件名 `WeKnora Lite` 与 macOS 应用包名 `WeKnora Lite.app` 沿用旧名称。请保留应用包名和原数据目录。升级不要求手工重命名文件。

- 更新时只自动选择匹配目标版本、平台和架构的桌面安装包。macOS 在没有对应架构的镜像时可使用通用镜像。无法唯一匹配时，可从对话框进入项目发布页自行选择。
- macOS 从应用包内的 `Contents/Resources` 加载配置。默认数据库位于 `~/Library/Application Support/WeKnora Lite/data/weknora.db`，日志位于 `~/Library/Logs/WeKnora Lite/WeKnora Lite.log`。
- Windows 新安装使用秒针的英文名称 `Miaozhen` 和 `Octo Lite` 作为目录名。检测到原默认路径已有桌面程序时，安装器沿用原路径，确保更新后仍可从原位置启动。
- 桌面版默认上传目录为 `~/.weknora/data/files`。用户配置目录内的 `WeKnora Lite` 保存偏好和签名相关文件。升级前请将本机资料与配置一并备份，勿在公共仓库中提交。
- 桌面版按可执行文件路径定位配置根目录。环境中已有值优先，其次加载 `ENV_FILE` 指定文件，再由配置根目录下的 `.env.lite` 和 `.env` 依次补齐缺失项。

## 本地 Web 服务

从发行包启动 `WeKnora-lite` 之前，可复制 `.env.lite.example` 为 `.env.lite` 并按需配置。该可执行文件用于启动 Web 服务，与访问现有服务的 `octo` 命令行客户端用途不同。

- Lite 服务先在程序所在目录查找 `.env.lite`，再查找当前目录。它不会自动补读 `.env`。无需执行 `source`。
- 可用 `ENV_FILE` 明确指定配置文件。命令行或服务管理器中已有的环境变量优先。
- `.env.lite` 里的 `LOG_LEVEL` 和 `LOG_PATH` 在加载配置后生效。
- 标准版服务只读取明确指定的环境文件。

## 本地打包

在 macOS 仓库根目录运行 `bash scripts/package-mac-app.sh`，生成 `dist/WeKnora Lite.app`。本地 Web 服务使用 `bash scripts/package-lite.sh`。打包所需的 Go、Node.js 和桌面版 Wails 环境需提前准备。构建脚本会重新生成前端和本地产物，打包本身不会创建 GitHub Release。
