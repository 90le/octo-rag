import { existsSync } from "node:fs";
import { join } from "node:path";
import { version } from "../../package.json";
import { BrandLogo } from "./brand-logo";
import { Icon } from "./ui";
import { homeAssets, productName, publisher, repositoryUrl as repo } from "../../shared/header";
import { ProductGallery, type GalleryShot, type GallerySlide } from "./product-gallery";
import { Header, ProductVideo } from "./interactive";
import { AdopterShowcase } from "./adopter-showcase";
import { clients, dataSources, modelProviders, IntegrationMark } from "./brands";
import s from "./home.module.css";

const release = `v${version}`;
const docs = "/docs/";
const guide = (path: string) => `${docs}${path}.html`;
const modes = [
  { number: "01", icon: "search", label: "RAG", title: "回答有据可查", description: "结合语义与关键词检索查找相关资料，回答附带来源引用，可打开原文核对。", tags: ["混合检索", "多模态解析", "原文引用"], link: "03-features/05-retrieval-engines" },
  { number: "02", icon: "agent", label: "Agent", title: "用知识和工具完成任务", description: "检索资料、调用 MCP 工具与技能，在沙箱或本机浏览器中完成任务。保留长期记忆，对话中可追加要求、分叉或回滚。", tags: ["多步推理", "技能与沙箱", "本机浏览器", "MCP 工具", "长期记忆"], link: "03-features/07-agent" },
  { number: "03", icon: "wiki", label: "Wiki", title: "把文档整理成 Wiki", description: "从原始文档生成相互链接的 Wiki 页面与知识图谱，支持浏览、编辑和版本回滚。", tags: ["自动组织", "知识图谱", "版本回滚"], link: "03-features/14-wiki" },
];
const releaseExtras = [
  { name: "附件按需读取", link: "03-features/18-chat-experience" },
  { name: "平台用户管理", link: "03-features/20-platform-admin" },
  { name: "Seafile 数据源", link: "03-features/25-seafile" },
  { name: "Docker 交互终端", link: "03-features/22-skills-sandbox" },
];

const productShotExists = (src: string) => existsSync(join(process.cwd(), "public", src));
type SlideSource = Omit<GallerySlide, "shots"> & ({ image: string; alt: string } | { shots: Omit<GalleryShot, "available">[] });
const withAvailability = (slide: SlideSource): GallerySlide => {
  const shots = "shots" in slide ? slide.shots : [{ image: slide.image, alt: slide.alt }];
  return { name: slide.name, icon: slide.icon, title: slide.title, description: slide.description, link: slide.link, external: slide.external, shots: shots.map(shot => ({ ...shot, available: productShotExists(`${homeAssets}/product/${shot.image}.png`) })) };
};
const releaseSlides = [
  { name: "画廊", icon: "monitor", shots: [{ label: "浏览图片", icon: "monitor", image: "kb-image-gallery", alt: "知识库画廊：图片瀑布流与来源文档筛选" }, { label: "查看详情", icon: "file", image: "kb-image-gallery-detail", alt: "画廊图片详情：查看原图、图片描述、识别文字与来源文档" }], title: "文档图片，集中浏览", description: "集中浏览文档图片，按来源、描述和图片属性筛选，查看原图与出处。", link: guide("03-features/02-knowledge-base") + "#image-gallery" },
  { name: "多模态 Embedding", icon: "search", image: "kb-image-vector-settings", title: "文字与图片，共同检索", description: <>让图片、图表与文字共同参与知识检索，用自然语言查找相关内容。支持<a className={s.inlineRepoLink} href="https://github.com/Tencent/WeMM-Embedding" target="_blank" rel="noreferrer" aria-label="腾讯 WeMM-Embedding GitHub 仓库（新窗口）"><Icon name="github" />腾讯 WeMM-Embedding<Icon name="external" /></a>、Qwen3-VL-Embedding 等模型。</>, alt: "多模态 Embedding：知识库图像处理中的图片向量检索开关", link: guide("03-features/02-knowledge-base") + "#multimodal-embedding" },
  { name: "Wiki 图谱", icon: "channels", image: "wiki-graph-groups", title: "知识关系，按主题展开", description: "关联页面按主题分组，在全图与分组之间切换，沿关系找到值得继续阅读的内容。", alt: "Wiki 图谱全景：主题分组、页面关系与节点类型图例", link: guide("03-features/14-wiki") + "#wiki-graph" },
  { name: "原文引用定位", icon: "trace", image: "chat-source-location", title: "从回答，回到原文", description: "点击回答中的引用，在原始文档中定位对应段落，对照上下文核对答案。", alt: "回答引用与原始文档中的对应段落高亮", link: guide("03-features/18-chat-experience") },
].map(withAvailability);
const browserSlides = [
  { name: "执行任务", icon: "browser", title: "在自己的浏览器里完成任务",
    description: "让智能体打开网页、查询信息、填写表单。任务过程实时可见，可随时暂停；遇到登录或验证码时由你接手，完成后继续。",
    image: "local-browser-task", alt: "智能体操作本机浏览器，对话中显示任务预览与暂停控制",
    link: guide("05-clients/09-local-browser"),
  },
  { name: "连接扩展", icon: "plug", title: "连接 Chrome 或 Edge，开始使用",
    description: "安装腾讯开源的 BrowserSkill 扩展，在工具箱中连接本机浏览器，查看连接状态，再将网页操作交给智能体。",
    image: "browser-connection", alt: "工具箱的浏览器连接页，BrowserSkill 扩展已连接",
    link: guide("05-clients/09-local-browser"),
    external: { label: "BrowserSkill", href: "https://github.com/Tencent/BrowserSkill", logo: "browserskill.png" },
  },
].map(withAvailability);
const wikiSlides = [
  { name: "知识图谱", icon: "channels", image: "wiki-graph-groups", title: "从整体关系，聚焦一组页面", description: "关联页面分组展示，配上主题说明。聚焦感兴趣的分组，沿链接阅读相关内容，随时返回全图。", alt: "Wiki 图谱：关联页面分组、主题说明和分组聚焦入口", link: guide("03-features/14-wiki") + "#wiki-graph" },
  { name: "页面浏览", icon: "wiki", image: "wiki-browser", title: "按主题整理，保留出处", description: "开启 Wiki 后，从知识库文档中提取人物、产品和概念，生成带来源引用的页面，按目录浏览。", alt: "Wiki 浏览器：按主题组织的目录、年假页面、关联条目和原始文档引用" },
  { name: "版本历史", icon: "history", image: "wiki-revision-history", title: "随时编辑，改动可回溯", description: "直接修订页面，也可让智能体协助维护。查看版本差异，必要时恢复到历史内容。", alt: "Wiki 版本历史：年假页面的历史版本列表、内容差异和回滚入口" },
].map(withAvailability);
const sandboxSlides = [
  { name: "会话级沙箱", icon: "sandbox", image: "skill-sandbox-chat", title: "在同一沙箱中继续执行任务", description: "支持 Docker、E2B、Cube。同一会话的多轮任务共用一个工作区，生成的文件可预览和下载；macOS Lite 还可绑定本机项目目录。", alt: "上游参考界面，智能体根据知识库生成 Word 文档，并在对话旁打开产物预览", link: guide("03-features/22-skills-sandbox") },
  { name: "图形桌面与终端", icon: "monitor", shots: [
    { label: "图形桌面", icon: "monitor", image: "sandbox-desktop", alt: "上游参考界面，对话右侧沙箱面板的桌面页签，显示沙箱内的 XFCE 图形桌面与文件管理器" },
    { label: "交互终端", icon: "terminal", image: "sandbox-terminal", alt: "上游参考界面，对话右侧的沙箱终端，列出工作区 output 目录中生成的 Word 文件" },
  ], title: "打开桌面和终端，看清每一步", description: "在对话旁连接 Docker、E2B 或 Cube 的交互终端；使用 E2B、Cube 的桌面模板时，还可打开图形桌面并亲自操作。", link: guide("03-features/22-skills-sandbox") },
  { name: "技能目录", icon: "skills", image: "skill-catalog", title: "安装、管理和复用技能", description: "从 ClawHub、SkillHub、Git 或 ZIP 安装技能，在空间内管理和复用；macOS Lite 也支持安装并运行本机技能。", alt: "上游参考界面，工具箱的技能管理页，列出 docx、pptx、pdf 技能及其安装到的沙箱", link: guide("03-features/22-skills-sandbox") },
].map(withAvailability);

export default function Home() {
  return <div className={s.site}>
    <a className={s.skipLink} href="#main">跳至正文</a>
    <Header />
    <main id="main">
      <section className={`${s.shell} ${s.hero}`} aria-labelledby="hero-title">
        <a href={`${repo}/releases`} className={s.releaseLink}><span>{release}</span> 查看业问版本与升级说明 <Icon name="arrow" /></a>
        <div className={s.heroGrid}>
          <h1 id="hero-title">回答有出处，<br /><em>问题有人跟进。</em></h1>
          <div className={s.heroAside}>
            <p className={s.eyebrow}>{publisher} · {productName}</p>
            <p className={s.heroDescription}>把团队资料接入工作区，在群聊里核对原文。遇到答不上的问题，转给同事复核，再把结果送回原会话。</p>
            <div className={s.actions}><a className={s.primary} href={docs}>开始使用 <Icon name="arrow" /></a><a className={s.secondary} href={repo} target="_blank" rel="noreferrer"><Icon name="github" /> GitHub</a></div>
            <p className={s.heroNote}><a className={s.textLink} href="#get-started">开发接入与私有部署 <Icon name="arrow" /></a></p>
          </div>
        </div>
        <nav className={s.teamPaths} aria-label="业问工作区指南">
          <a href={guide("03-features/12-im-integration")}><Icon name="channels" /><strong>接入群聊</strong><span>选择机器人，绑定可查询的资料。</span></a>
          <a href={`${repo}/blob/main/docs/product/knowledge-ops.md`}><Icon name="trace" /><strong>复核回答</strong><span>回看证据，分配问题并跟进处理。</span></a>
          <a href={`${repo}/blob/main/docs/product/configuration.md`}><Icon name="agent" /><strong>配置知识助理</strong><span>为不同渠道选择模型、技能与工具。</span></a>
        </nav>
        <div className={s.trustBar}><span><Icon name="github" /> MIT License</span><span><Icon name="server" /> 支持私有化部署</span><span><Icon name="model" /> 自由选择模型与存储</span></div>
      </section>
      <section id="capabilities" className={`${s.chapter}`} data-tone="base" aria-labelledby="capabilities-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>01 / KNOWLEDGE AT WORK</p><h2 id="capabilities-title">知识问答、任务执行与自动 Wiki</h2></div><p>查询资料用 RAG，处理多步任务用 Agent，<br />整理知识用 Wiki。三种能力共享同一知识库。</p></div>
        <div className={s.modeGrid}>{modes.map(mode => <article className={s.mode} key={mode.label}>
          <div className={s.modeTop}><Icon name={mode.icon} /><span>{mode.number} / {mode.label.toUpperCase()}</span></div>
          <h3>{mode.title}</h3><p>{mode.description}</p><ul className={s.tags}>{mode.tags.map(tag => <li key={tag}>{tag}</li>)}</ul>
          <a className={s.textLink} href={mode.label === "Wiki" ? "#wiki" : guide(mode.link)}>了解 {mode.label} <Icon name="arrow" /></a>
        </article>)}</div>
      </div></section>
      <section id="release" className={`${s.chapter} ${s.chapterTint}`} data-tone="subtle" aria-labelledby="release-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>02 / SOURCES &amp; CITATIONS</p><h2 id="release-title">图文检索、原文核对与知识组织</h2></div><a className={s.textLink} href={`${repo}/blob/main/CHANGELOG.md`}>查看更新日志 <Icon name="arrow" /></a></div>
        <ProductGallery id="release-gallery" label="图文检索" slides={releaseSlides} layout="compact" />
        <div className={s.releaseExtras}><span>相关操作</span>{releaseExtras.map(item => <a className={s.textLink} key={item.name} href={guide(item.link)}>{item.name} <Icon name="arrow" /></a>)}</div>
      </div></section>
      <section id="agent-workflow" className={`${s.chapter}`} data-tone="base" aria-labelledby="agent-workflow-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>03 / YOUR LOCAL BROWSER</p><h2 id="agent-workflow-title">让智能体操作你自己的浏览器</h2></div><a className={s.textLink} href={guide("05-clients/09-local-browser")}>连接本机浏览器 <Icon name="arrow" /></a></div>
        <ProductGallery id="browser-gallery" label="本机浏览器" slides={browserSlides} layout="compact" />
      </div></section>
      <section id="skills-sandbox" className={`${s.chapter} ${s.chapterTint}`} data-tone="subtle" aria-labelledby="skills-sandbox-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>04 / SKILLS &amp; SANDBOX</p><h2 id="skills-sandbox-title">智能体可以运行技能，也能生成文件。</h2></div><a className={s.textLink} href={guide("03-features/22-skills-sandbox")}>了解技能与沙箱 <Icon name="arrow" /></a></div>
        <ProductGallery id="sandbox-gallery" label="技能与沙箱" slides={sandboxSlides} />
      </div></section>
      <section id="wiki" className={`${s.chapter} ${s.wiki}`} data-tone="base" aria-labelledby="wiki-title"><div className={s.shell}>
        <div className={s.sectionHeading}>
          <div><p className={s.eyebrow}>05 / AUTOMATIC WIKI</p><h2 id="wiki-title">把文档整理成可浏览的 Wiki。</h2></div>
          <a className={s.textLink} href={guide("03-features/14-wiki")}>了解 Wiki 的使用方式 <Icon name="arrow" /></a>
        </div>
        <ProductGallery id="wiki-gallery" label="Wiki" slides={wikiSlides} />
      </div></section>
      <section id="ecosystem" className={`${s.chapter} ${s.chapterTint}`} data-tone="subtle" aria-labelledby="ecosystem-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>06 / INTEGRATIONS</p><h2 id="ecosystem-title">数据源与工具集成</h2></div><p>同步飞书、Confluence、GitLab 等平台的资料，<br />通过 IM、浏览器插件、MCP Server 或 API 查询和使用。</p></div>
        <div className={s.ecosystem}>
          <div className={s.ecosystemColumn}><Icon name="sources" /><h3>导入与同步资料</h3><p>上传文件、导入网页，或连接外部数据源。</p><div className={s.integrations}>{dataSources.map(item => <span key={item.name}><IntegrationMark item={item} /></span>)}</div><a className={s.textLink} href={guide("03-features/10-datasource")}>数据源集成 <Icon name="arrow" /></a></div>
          <div className={s.ecosystemCore}><BrandLogo /><span>团队知识库与智能体</span><div>理解 · 检索 · 推理 · 行动</div></div>
          <div className={s.ecosystemColumn}><Icon name="channels" /><h3>在常用工具中访问</h3><p>在业问群聊和企业微信中提问，也能通过浏览器插件或 MCP 客户端访问。</p><div className={s.integrations}>{clients.map(item => <span key={item.name}><IntegrationMark item={item} /></span>)}</div><a className={s.textLink} href={guide("03-features/12-im-integration")}>客户端与渠道 <Icon name="arrow" /></a><div className={s.mcpEntry}><h4>通过 MCP Server 共享知识</h4><p>让 Claude、Cursor 等 AI 工具连接团队知识库，直接检索资料和提问。</p><a className={s.textLink} href={guide("03-features/08-mcp")}>配置 MCP 端点 <Icon name="arrow" /></a></div></div>
        </div>
        <div className={s.models}><span>按用途选择模型 <a className={s.textLink} href={guide("03-features/06-models")}>查看全部 <Icon name="arrow" /></a></span>{modelProviders.map(item => <p key={item.name}><IntegrationMark item={item} /></p>)}</div>
      </div></section>
      <section id="enterprise" className={`${s.chapter}`} data-tone="base" aria-labelledby="enterprise-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>07 / BUILT FOR YOUR TEAM</p><h2 id="enterprise-title">私有化部署，<br />按团队需要管理权限。</h2></div><p>配置数据存储与成员权限，<br />查看操作记录和任务运行状态。</p></div>
        <div className={s.enterpriseGrid}><article><Icon name="server" /><h3>部署与存储</h3><p>使用项目的部署模板接入数据库、向量检索和文件存储。独立配置对话、向量和解析服务。</p></article><article><Icon name="shield" /><h3>空间与资源权限</h3><p>多空间隔离与四级角色矩阵。API Key 按能力和知识库限定范围，支持 OIDC 身份集成，可限制服务只访问白名单域名。</p></article><article><Icon name="trace" /><h3>审计与运行监控</h3><p>空间审计日志、运行时任务队列面板与 Langfuse 追踪，帮助团队定位问题、管理运行状态。</p></article></div>
      </div></section>
      <section id="get-started" className={`${s.chapter} ${s.chapterTint} ${s.closing}`} data-tone="subtle" aria-labelledby="closing-title"><div className={s.shell}>
        <div className={s.sectionHeading}><div><p className={s.eyebrow}>GET STARTED</p><h2 id="closing-title">选择适合你的使用方式。</h2></div></div>
        <div className={s.startGrid}>
          <article className={s.startCard}>
            <div className={s.startLabel}><Icon name="search" /><span>团队成员</span></div>
            <h3>完成首次问答</h3>
            <p>在已有工作区选择知识库，提出问题，再通过引用查看原文。</p>
            <a className={s.textLink} href={guide("01-getting-started/03-quickstart")}>快速上手 <Icon name="arrow" /></a>
          </article>
          <article className={s.startCard}>
            <div className={s.startLabel}><Icon name="terminal" /><span>开发者</span></div>
            <h3>从命令行检索</h3>
            <p>在本地构建 Octo CLI，选择工作区，使用已有权限搜索知识库。</p>
            <a className={s.textLink} href={guide("05-clients/02-cli")}>查看 CLI 指南 <Icon name="arrow" /></a>
          </article>
          <article className={s.startCard}>
            <div className={s.startLabel}><Icon name="server" /><span>管理员</span></div>
            <h3>部署业问</h3>
            <p>从同一提交构建应用、前端和解析器，按部署要求配置服务。</p>
            <a className={s.textLink} href={guide("01-getting-started/02-installation")}>查看部署文档 <Icon name="arrow" /></a>
          </article>
        </div>
      </div></section>
      <section className={s.chapter} data-tone="base" aria-labelledby="upstream-title"><div className={s.shell}>
        <div className={s.sectionHeading}>
          <div><p className={s.eyebrow}>UPSTREAM</p><h2 id="upstream-title">了解上游项目</h2></div>
          <p>业问基于 <a className={s.textLink} href="https://github.com/Tencent/WeKnora">Tencent/WeKnora</a> 二次开发。下方视频和社区案例来自上游。</p>
        </div>
        <ProductVideo />
      </div></section>
      <AdopterShowcase />
    </main>
    <footer className={`${s.shell} ${s.footer}`}><a className={s.brand} href="/" aria-label={`${productName} 首页`}><BrandLogo /></a><p>{publisher} · {productName} · MIT License</p><nav aria-label="页脚导航"><a href={docs}>文档</a><a href={repo} target="_blank" rel="noreferrer">GitHub <Icon name="external" /></a><a href={`${repo}/blob/main/CHANGELOG.md`} target="_blank" rel="noreferrer">更新日志</a></nav></footer>
  </div>;
}
