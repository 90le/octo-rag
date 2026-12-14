# 业问 · Octo RAG 产品与 API 参考

发布方为秒针。回到[文档索引](../README.md)或查看[当前产品配置](../product/configuration.md)。本手册包含通用能力、可选组件和历史版本的说明。实际启用范围以工作区权限与产品配置为准。部署遵循[构建与部署](../ops/deploy.md)，版本变更见[更新日志](../../CHANGELOG.md)。

## 维护方式

- 在编号目录内编辑公开 Markdown，增删页时同步本索引。服务端通过 [embed.go](embed.go) 读取同一份内容，随应用重新构建。不得放入内部资料、凭据或运维记录。
- 保留已引用的路径和章节锚点。使用相对链接和标准图片语法，截图存放于 `screenshots/`，不嵌入服务端。新增类别需同步 `internal/productdocs` 的目录与嵌入声明。
- [API 说明](04-api/01-api-overview.md)提供用法，接口契约见 [Swagger](../swagger.yaml)。核对变更时运行 `python scripts/check_docs.py` 与 `go test ./internal/productdocs`。历史发布说明仅供兼容查询，默认搜索排除它们。草稿保存在手册目录之外，标有 `draft: true` 的页面也不会参与助手检索。

## 快速开始

- [业问 · Octo RAG 产品介绍](01-getting-started/01-introduction.md)
- [安装部署](01-getting-started/02-installation.md)
- [快速上手](01-getting-started/03-quickstart.md)
- [配置详解](01-getting-started/04-configuration.md)
- [常见问题与升级排障](01-getting-started/05-troubleshooting.md)
- [ParadeDB 存量库升级](01-getting-started/06-paradedb-upgrade.md)

## 架构

- [总体架构](02-architecture/01-overview.md)
- [Go 后端设计](02-architecture/02-backend-design.md)
- [文档入库流程（Document Ingestion Pipeline）](02-architecture/03-document-pipeline.md)
- [检索问答全流程（RAG Pipeline）](02-architecture/04-rag-pipeline.md)
- [异步任务系统](02-architecture/05-async-tasks.md)

## 功能模块

- [租户、用户与认证授权](03-features/01-tenant-auth.md)
- [知识库与知识管理](03-features/02-knowledge-base.md)
- [文档解析服务 docreader](03-features/03-document-parsing.md)
- [分块机制（Chunking）](03-features/04-chunking.md)
- [检索引擎与向量存储（Retrieval Engines）](03-features/05-retrieval-engines.md)
- [模型管理](03-features/06-models.md)
- [Agent 引擎](03-features/07-agent.md)
- [MCP（Model Context Protocol）集成](03-features/08-mcp.md)
- [知识图谱](03-features/09-knowledge-graph.md)
- [数据源导入（Data Source）](03-features/10-datasource.md)
- [网络搜索与网页抓取](03-features/11-web-search.md)
- [IM 集成（IM Integration）](03-features/12-im-integration.md)
- [网页嵌入（Embed Channel）](03-features/13-embed-channel.md)
- [Wiki 能力](03-features/14-wiki.md)
- [评估能力（Evaluation）](03-features/15-evaluation.md)
- [可观测性与审计](03-features/16-observability.md)
- [FAQ 能力](03-features/17-faq.md)
- [会话与对话体验](03-features/18-chat-experience.md)
- [存储后端（Storage Backends）](03-features/19-storage-backends.md)
- [平台管理与系统管理员](03-features/20-platform-admin.md)
- [图片与文件的对外访问](03-features/21-file-access.md)
- [RAG 效果调优手册：从问题样本到可验证改进](03-features/22-rag-quality-playbook.md)
- [技能目录与沙箱](03-features/22-skills-sandbox.md)
- [跨会话长期记忆](03-features/23-memory.md)
- [飞书云盘接入](03-features/24-feishu-drive.md)
- [Seafile 接入](03-features/25-seafile.md)
- [Nextcloud data source](03-features/26-nextcloud.md)

## API 参考

- [API 总览](04-api/01-api-overview.md)
- [API 参考：Agent、MCP 与技能](04-api/02-api-agent-mcp.md)
- [API 参考：认证与用户](04-api/02-api-auth.md)
- [API 参考：IM、Embed 与文件服务](04-api/02-api-channels.md)
- [API 参考：会话、消息与聊天](04-api/02-api-chat.md)
- [API 参考：分块与标签](04-api/02-api-chunks.md)
- [API 参考：FAQ 与 Wiki](04-api/02-api-faq-wiki.md)
- [API 参考：基础设施与数据源](04-api/02-api-infra.md)
- [API 参考：知识库与知识](04-api/02-api-knowledge.md)
- [API 参考：长期记忆](04-api/02-api-memory.md)
- [API 参考：模型与初始化](04-api/02-api-model-system.md)
- [API 参考：组织与共享](04-api/02-api-org.md)
- [API 参考：沙箱、技能与个人变量](04-api/02-api-sandbox-skills.md)
- [API 参考：系统与平台管理](04-api/02-api-system.md)
- [API 参考：租户（空间）与成员](04-api/02-api-tenant.md)

## 客户端

- [Web 前端（frontend/）](05-clients/01-frontend.md)
- [Octo RAG CLI](05-clients/02-cli.md)
- [Go SDK](05-clients/03-go-sdk.md)
- [微信小程序迁移说明](05-clients/04-miniprogram.md)
- [业问 Octo 桌面客户端（Lite）](05-clients/05-desktop.md)
- [Chrome 插件（知识管理助手）](05-clients/06-chrome-extension.md)
- [OpenClaw 第三方技能](05-clients/07-claw-skill.md)
- [从 DeepSeek Harness 插件迁移到知识接口](05-clients/08-deepseek-harness.md)
- [本机浏览器接入与部署](05-clients/09-local-browser.md)

## 开发指南

- [开发指南](06-development/01-dev-guide.md)
- [数据库与迁移](06-development/02-database-schema.md)
- [扩展点指南](06-development/03-extension-points.md)
- [沙箱部署与排障](06-development/04-sandbox-deployment.md)
- [对话提示词拼装与可编辑范围](06-development/05-agent-prompts.md)
- [WeMM Transformers 部署](06-development/06-wemm-transformers.md)

## 版本发布

- [上游 v0.8.0 版本说明](07-releases/v0.8.0.md)
- [上游 v0.8.2 版本说明](07-releases/v0.8.2.md)
- [上游 v0.8.3 版本说明](07-releases/v0.8.3.md)
