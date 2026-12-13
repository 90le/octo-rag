# 业问 Octo 首页与技术站

本目录由秒针维护，包含产品首页、技术文档和静态站点构建工具。可单独复制 `website-docs/` 进行构建。工作区管理、运维、开发规范与上游迁移以主仓库的[项目文档](https://github.com/90le/octo-weknora/blob/main/docs/README.md)为准。

| 入口 | 内容 |
| --- | --- |
| `/` | 业问产品首页，提供群聊接入、回答复核、知识助理配置和私有部署入口 |
| `/docs/` | [快速上手](01-getting-started/03-quickstart.md)，含已有工作区和本地开发两种路径 |
| `/docs/models` | 上游历史评测数据，供模型初选参考 |
| [发布记录](https://github.com/90le/octo-weknora/releases) | 已发布的业问版本和可下载产物 |
| [更新日志](https://github.com/90le/octo-weknora/blob/main/CHANGELOG.md) | 「未发布」及各版本用户可见变化 |

## 修改和验证

- 产品名称、归属、仓库与标志路径集中在 `shared/header.ts`。明暗标志和图标位于 `public/brand/`，与主应用的 `frontend/public/brand/` 保持一致。Next 在开发和构建前将它们复制到忽略目录，VitePress 直接使用原文件。
- 接入命令按当前源码维护。保留 Go 导入路径、历史配置键、第三方包与真实上游署名。旧版本归档、案例与演示需注明来源。`MIGRATION.md` 记录上游文档搬迁背景，不随站点发布。
- 主仓库运行 `go test ./internal/productdocs` 检查内置文档的分类、正文和锚点。以下轻量检查从仓库根目录执行，仅需 Node.js，无需安装站点依赖。

```bash
node website-docs/scripts/check-links.mjs
node --test website-docs/homepage/scripts/sync-product-screenshots.test.mjs
```

## 本地开发

使用 Node.js 24 LTS（目录内提供 `.nvmrc`，使用 nvm 时可执行 `nvm use`）。首次获取源码后安装依赖（分别按文档和官网的锁文件安装）：

```bash
cd website-docs
npm run setup
npm run build
npm run preview
```

预览地址：`http://127.0.0.1:3000/`。修改源码后重新构建并刷新；可用 `npm run preview -- --port 8080` 指定其他端口。

```bash
npm run check
npm run test:integration
```

`npm run setup` 分别执行两份锁文件的 `npm ci`。`vitepress-plugin-mermaid` 2.0.17 的 peer 版本范围未包含当前锁定的 Mermaid 12。文档站在 `package.json` 中仅为该插件指定与主项目一致的 Mermaid 版本。升级插件时核对其兼容范围，原生支持后移除此覆盖。升级后同时跑图表语法检查和浏览器渲染检查。

集成检查需要安装 Google Chrome，并保持预览服务运行。检查会拦截并报告跨站资源请求，验证品牌、链接、主题同步、搜索、图表渲染、直达路由，以及 320 至 1920 像素宽度下首页和文档的横向溢出。可用 `SITE_TEST_URL` 指定待验证的站点根地址。

开发时可分别使用 `npm run dev:homepage`（官网）和 `npm run dev:docs`（文档）获得热更新；完整站内跳转请使用统一构建后的 `npm run preview`。

`npm run build:docs` 只编译文档，`npm run build:homepage` 只编译官网；正式发布使用 `npm run build`，输出会同时包含两者。`VERSION` 是这份站点构建使用的发布版本。

## 工程目录（相对于 website-docs）

- `homepage/`：Next.js 官网源码、品牌素材及独立依赖锁文件。
- `01-getting-started/` 至 `06-development/` 承载当前源码的技术参考。`07-releases/` 保留上游历史版本说明。
- `.vitepress/`：文档站配置与主题。
- `public/`、`sample-data/`：文档截图和示例。
- `shared/`：品牌变量、顶栏样式及共用图标。
- `scripts/`：统一构建、检查、预览和打包。
- `static-site/`：唯一的部署目录，由构建生成。
- `deploy/`、`Dockerfile`：Nginx 和 Docker 部署配置。
- `releases/`：生成的部署压缩包。
- `embed.go`：把 `01-getting-started/` 至 `07-releases/` 的正文编进业问服务端，供内置助手检索和引用。新增分类目录时，同步更新 `embed.go` 和 `internal/productdocs/library.go` 中的分类列表。服务端测试会检查每篇正文能否解析、站内链接与锚点是否有效。

品牌素材来源见 [homepage/BRAND-ASSETS.md](homepage/BRAND-ASSETS.md)。上游演示视频使用 GitHub 原始附件，播放需要访问 GitHub；页面、文档和截图随包部署。

## 参考截图的维护

文档使用 `Screenshot` 组件，首页复用对应图片。保留的上游界面截图只用于功能说明，具体入口请按本仓库的界面和正文核对。维护截图时使用演示数据，隐藏 Token、真实邮箱和内部地址。

当前 11 张截图已全部接入，画廊、多模态设置、Wiki 分组图谱、原文引用定位均已同步到首页。多模态截图展示图片向量开关，Seafile 截图展示凭据配置，模型目录截图展示列表，创建用户截图展示成功结果。下表记录截图内容与使用位置，未展示的操作由正文说明。

所有文档图片放在 `website-docs/public/screenshots/`：

| 文件名 | 拍摄内容 | 使用位置 |
| --- | --- | --- |
| `kb-image-gallery-detail.png` | 图片详情，展示原图、图片描述、识别文字与来源文档 | 知识库功能、版本说明、首页 |
| `kb-image-gallery.png` | 画廊瀑布流，展开来源文档多选筛选，包含图表与照片 | 知识库功能、版本说明、首页 |
| `kb-image-vector-settings.png` | 支持图片输入的向量模型、多模态设置和图片向量检索开关（可用腾讯 WeMM-Embedding 示例） | 知识库功能、版本说明、首页 |
| `chat-source-location.png` | 带引用的回答，以及原始 PDF/Office 文件中的对应高亮 | 会话体验、版本说明、首页 |
| `chat-mention-selector.png` | 输入框的 @ 资源选择菜单，展示分类、资源数量和搜索入口 | 版本说明 |
| `chat-attachment-read.png` | 含图片文档的附件卡片、正文按需阅读和图片观察结果 | 会话体验、版本说明 |
| `system-user-management.png` | 用户列表、启停状态、系统管理员标记和操作菜单 | 平台管理、版本说明 |
| `system-model-catalog.png` | 模型目录、来源标记、覆盖编辑或版本历史 | 版本说明 |
| `wiki-graph-groups.png` | 新图谱布局、主题说明与分组聚焦，保留切换分组和返回全图入口 | Wiki 功能、版本说明、首页 |
| `datasource-seafile.png` | Seafile 数据源与资料库/目录/文件选择 | Seafile 功能 |
| `system-admin-create-user.png` | 创建用户成功结果，使用演示账号并隐藏密码 | 平台管理 |

首页复用其中的 `kb-image-gallery.png`、`kb-image-gallery-detail.png`、`kb-image-vector-settings.png`、`wiki-graph-groups.png`、`chat-source-location.png`，更新时只需替换 `website-docs/public/screenshots/` 中的源图；首页的 `prebuild` / `predev` 会自动同步已有同名副本（终端截图的旧文件名也会对应同步）。添加全新首页截图时，先在 `website-docs/homepage/public/docs/_home/product/` 建立副本。完成后运行 `npm run build`，检查图片引用与本地资源校验结果；页面外观由维护者人工确认。

## 打包与预览静态站点

从 `website-docs/` 执行 `npm run build` 后，`npm run package:site` 会检查产物并生成 `releases/octo-site-v<版本>.tar.gz`。版本来自本目录的 `VERSION`，与主仓库和站点包版本同步。打包不会发布产品版本。

Nginx 可使用 [deploy/nginx.conf](deploy/nginx.conf) 作为模板，把 `root` 指向解压后包含 `index.html`、`404.html` 和 `docs/` 的独立目录。入口按域名根路径构建，需要转发 `/`、`/docs` 和 `/docs/` 下的资源，并保留文档 `.html` 路由和错误状态。未知路径必须返回 404。

使用 Docker 时，构建上下文选择 `website-docs/`。以下示例在该目录执行。`test:docker` 会启动临时容器，验证两个入口、静态资源、压缩、响应头与错误路由，并在结束后清理测试容器。

```bash
docker build -t octo-site:local .
npm run test:docker -- octo-site:local
```

镜像入口为 `docker-entrypoint.sh`，默认 Nginx 监听 80。需要调整容器内部监听端口时使用 `WEBSITE_NGINX_PORT`。若平台跳过容器入口，构建时用 `--build-arg WEBSITE_NGINX_PORT=<端口>` 设置镜像内默认值。

上线前在独立目录验证首页、快速上手、文档直达、搜索、深浅色及 404，保留前一份可用静态站点以便回退。实际切换按[上线流程](https://github.com/90le/octo-weknora/blob/main/docs/ops/release-procedure.md)执行。
