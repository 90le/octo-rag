// Real dialogs against an isolated, synthetic workspace. No external traffic.
import assert from 'node:assert/strict'
import { resolve } from 'node:path'
import test from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { createServer } from 'vite'
import vue from '@vitejs/plugin-vue'

const enabled = process.env.BROWSERSKILL_TEST_CHROMIUM && process.env.BROWSERSKILL_TEST_PLAYWRIGHT
const root = fileURLToPath(new URL('../../../', import.meta.url))
const fixture = {
  name: 'internal-expert-fixture',
  enforce: 'pre',
  resolveId(id) {
    const path = id.replaceAll('\\', '/')
    if (path === '/expert.js') return '\0entry'
    if (/\/(?:stores\/auth|utils\/request|api\/(?:agent|knowledge-base|organization|tenant\/members|chat)|components\/settings\/useConfirmDelete)(?:\.ts)?$/.test(path)) return '\0services'
    if (/\/(?:document-preview|EmptyState)\.vue$/.test(path)) return '\0empty'
  },
  load(id) {
    if (id === '\0empty') return 'export default {render: () => null}'
    if (id === '\0entry') return `
      import { createApp, h, ref } from 'vue'
      import { createI18n } from 'vue-i18n'
      import { createRouter, createMemoryHistory } from 'vue-router'
      import TDesign from 'tdesign-vue-next'
      import 'tdesign-vue-next/dist/tdesign.css'
      import '/src/assets/theme/theme.css'
      import messages from '/src/i18n/locales/zh-CN.ts'
      import Team from '/src/components/collaboration/AgentTeamSettings.vue'
      import Expert from '/src/views/agent/InternalExpertDialog.vue'
      import Roles from '/src/views/agent/AgentRoleSettings.vue'
      import Shell from '/src/components/SettingsModalShell.vue'
      import { useModalShell } from '/src/composables/useModalShell.ts'
      import Library from '/src/views/artifacts/ArtifactLibrary.vue'
      const router = createRouter({history:createMemoryHistory(), routes:[{path:'/',component:Library},
        {name:'agentList',path:'/agents',component:Expert}]})
      router.afterEach(to => {window.opened = to.query})
      const Editor = { setup() {
        const visible = ref(false), section = ref('basic'), saved = {allow_as_subagent:false}
        const config = ref({...saved})
        const shell = useModalShell({visible:()=>visible.value, close:()=>{visible.value=false}})
        const navGroups = [{key:'config',label:'设置',items:[{key:'basic',label:'基础信息'},{key:'collaboration',label:'协作与专家'}]}]
        return () => [h('button',{id:'editor',onClick:()=>{visible.value=true}},'打开'),
          h(Shell,{visible:visible.value, title:'编辑智能体', overlayClass:'agent-editor-shell',navGroups,
            modelValue:section.value,'onUpdate:modelValue':s=>{section.value=s},onClose:shell.requestClose},
            {default:()=> section.value==='collaboration' ? h('div',{class:'content-wrapper'},[h(Roles,{saved,modelValue:config.value,
              'onUpdate:modelValue':value=>{config.value=value;window.draft=value}})]) : ''})]
      } }
      const params = new URLSearchParams(location.search)
      const props = params.has('kb') ? { kbId: 'kb' } : params.has('agent') ? { agentId: 'a' } : {}
      const team = {scope:'9:a',leadAgentId:'a',editMembers:true, loadResources:async()=>{},
        resources:{agents:[],skills:[],models:[],knowledgeBases:[]}}
      createApp({render: () => params.has('roles') ? h(Editor) : params.has('team') ? h(Team,team) : h(params.has('files') ? Library : Expert, props)})
        .use(createI18n({legacy:false, locale:'zh-CN', messages:{'zh-CN':messages}})).use(TDesign).use(router).mount('#app')
    `
    if (id === '\0services') return `
      import { reactive } from 'vue'
      const auth = window.auth = reactive({ admin:!location.search.includes('viewer'), user:{id:'me'}, effectiveTenantId:9, hasRole(){return this.admin} })
      export const useAuthStore = () => auth
      export const useConfirmDelete = () => () => {}
      export const downloadArtifact = () => {}
      export const listAgents = async () => ({data:[{id:'a',name:'产品支持助手',tenant_id:9,config:{kb_selection_mode:'selected',knowledge_bases:['kb']}}]})
      export const listKnowledgeBases = async () => ({data:[{id:'kb',name:'产品使用手册',tenant_id:9},{id:'foreign',name:'其他空间',tenant_id:10}]})
      export const listMyOrganizations = async () => ({success:true,data:{organizations:[{id:'org',name:'产品部'}]}})
      export const fetchAllTenantMembers = async () => [{status:'active',user_id:'u',username:'成员'}]
      const expert = '/api/v1/octo/experts'
      const artifacts = '/api/v1/artifacts'
      const rows = [{id:'e',agent_id:'a',revision:1,name:'运营流程专家',responsibility:'',status:'draft',
        knowledge_base_ids:location.search.includes('agent')?[]:['kb'],positive_examples:[],negative_examples:[],
        permissions:auth.admin?['edit','publish']:['discover']}]
      const writes = window.writes = []
      const file = {session_id:'s',message_id:'m',index:0,file_name:'用户调研周报.md',file_size:1024,
        favorite:false,source_path:'report.md',version_count:2,im_channel_artifact:true,delivery_state:'failed',
        created_at:new Date().toISOString(),expires_at:new Date(Date.now()+86400000).toISOString()}
      const old = {...file,message_id:'old',delivery_state:'sent'}
      const ok = data => ({success:true,data})
      export async function get(path, options) {
        if(path==='/api/v1/octo/team-templates?lead_agent_id=a') return ok({items:[],can_share:false})
        if(path===expert) return ok(rows.slice())
        if(path===expert+'/e/dependencies') return ok({revision:3,teams:1,channels:2})
        if(path===artifacts+'/usage') return ok({file_count:2,logical_bytes:2048,scope:'accessible_artifact_versions'})
        if(path===artifacts && options.params.center==='true'){
          const history = options.params.session_id === 's' && options.params.index===0
          return {...ok(history ? [file,old] : [file]),total:history?2:1,source_options:[]}
        }
        throw Error('unexpected read')
      }
      export async function post(path, body) {
        writes.push([path,body])
        if(path===expert+'/e' && body.revision===1) {
          if(body.draft.knowledge_base_ids.join()!=='kb'||body.draft.agent_id!=='a')throw Error('bad draft')
          rows[0]={...rows[0],...body.draft,revision:2}
          return ok(rows[0])
        }
        if(path===expert+'/e/simulate') {
          const matched=body.question==='如何导出报表？'
          return ok({revision:2,matched,sent:false,simulation_token:matched?'proof':'',teams:1,channels:2})
        }
        if(path===expert+'/e/publish' && body.revision===2 && body.simulation_token==='proof'){
          rows[0]={...rows[0],revision:3,status:'published'};return ok(rows[0])
        }
        if(path===expert+'/e/pause' && body.revision===3){
          rows[0]={...rows[0],revision:4,status:'paused'};return ok(rows[0])
        }
        if(path===artifacts+'/favorite')return ok({favorite:body.favorite})
        throw Error('unexpected write')
      }
      export {post as put,post as del,post as getDown}
    `
  },
  configureServer(server) {
    server.middlewares.use((req, res, next) => {
      if (req.url.split('?')[0] !== '/') return next()
      res.setHeader('Content-Type', 'text/html; charset=utf-8')
      res.end('<style>body{margin:0;font:14px var(--app-font-family)}#app{height:100vh}</style><div id="app"></div><script src="/tdesign-icons/0.4.1/fonts/index.js"></script><script type="module" src="/expert.js"></script>')
    })
  },
}

test('internal expert simulation gates publishing and artifact history selects the exact original', { skip: !enabled }, async () => {
  const { chromium } = await import(pathToFileURL(process.env.BROWSERSKILL_TEST_PLAYWRIGHT).href)
  const cacheDir = resolve(root, '../.scratch/vite-internal-expert')
  const server = await createServer({
    root, cacheDir, configFile: false, plugins: [fixture, vue()],
    resolve: { alias: { '@': resolve(root, 'src') } },
    optimizeDeps: { noDiscovery: true, include: ['vue', 'vue-router', 'vue-i18n', 'tdesign-vue-next'] },
    server: { host: '127.0.0.1', port: 0, hmr: false, fs: { allow: [root, cacheDir] } },
  })
  let browser
  try {
    await server.listen()
    const origin = 'http://127.0.0.1:' + server.httpServer.address().port
    browser = await chromium.launch({ executablePath: process.env.BROWSERSKILL_TEST_CHROMIUM, headless: true })
    const page = await browser.newPage({ viewport: { width: 1120, height: 860 } })
    page.setDefaultTimeout(12000)
    const errors = []
    page.on('pageerror', error => errors.push(error.message))
    await page.route('**/*', route => {
      const url = new URL(route.request().url())
      return url.origin === origin && !url.pathname.startsWith('/api/') ? route.continue() : route.abort()
    })
    const shot = async name => {
      if (!process.env.OCTO_REVIEW_SCREENSHOTS) return
      await page.waitForTimeout(380)
      await page.screenshot({ path: resolve(process.env.OCTO_REVIEW_SCREENSHOTS, name + '.png') })
    }
    const button = name => page.getByRole('button', {name,exact:true})
    await page.goto(origin + '/?agent', {timeout:60000})
    assert.deepEqual(errors, [])
    await button('协作与专家').waitFor()
    assert.equal(await button('新建专家').count(), 0)
    assert.equal(await button('保存草稿').count(), 0)
    await page.getByText('接受委派 · 沿用原范围').waitFor()
    await button('协作与专家').click()
    await page.waitForFunction(() => window.opened?.section === 'collaboration')
    assert.deepEqual(await page.evaluate(() => window.opened), {edit:'a',section:'collaboration'})
    assert.deepEqual(await page.evaluate(() => window.writes), [])
    await page.goto(origin + '/?agent')
    await button('编辑').click()
    await button('保存草稿').waitFor()
    assert.equal(await button('保存草稿').isDisabled(), true)
    await page.getByText('已有专家的共享与授权').waitFor()
    await page.getByText(/请填写或检查 知识库/).waitFor()
    await shot('expert-required')
    await page.goto(origin + '/?kb')
    await button('协作与专家').waitFor()
    await button('编辑').click()
    await page.getByText('产品使用手册', {exact:true}).first().waitFor()
    const areas = page.locator('.expert-fields textarea')
    await page.getByText(/请填写或检查 负责范围/).waitFor()
    await areas.nth(0).fill('解答产品配置、\n报表生成及导出问题。')
    assert.equal(await button('保存草稿').isDisabled(), false)
    await areas.nth(1).fill('ABC如何导出？')
    await areas.nth(2).fill('abc如何导出？')
    await page.getByText(/忽略大小写后不可重复/).waitFor()
    assert.equal(await button('保存草稿').isDisabled(), true)
    await areas.nth(1).fill('如何导出报表？')
    await areas.nth(2).fill('怎样申请财务报销？')
    await shot('expert-draft')
    await page.locator('summary').click()
    await button('+ 添加授权').click()
    const pickers = page.locator('.grant .t-select')
    await pickers.first().click()
    await page.getByText('产品部', {exact:true}).click()
    await page.getByText('发现', {exact:true}).click()
    assert.equal(await button('保存草稿').isDisabled(), false)
    await page.getByText('维护', {exact:true}).click()
    assert.equal(await button('保存草稿').isDisabled(), true)
    await page.getByText('维护', {exact:true}).click()
    await pickers.last().click()
    await page.getByText('成员', {exact:true}).last().click()
    await shot('expert-grants')
    await button('保存草稿').click()
    assert.equal(await page.evaluate(() => window.writes[0][1].draft.responsibility), '解答产品配置、 报表生成及导出问题。')
    await button('怎样申请财务报销？').click()
    await button('模拟匹配').click()
    await page.getByText(/未匹配/).waitFor()
    assert.equal(await button('发布').isDisabled(), true)
    await button('如何导出报表？').click()
    await button('模拟匹配').click()
    await page.getByText(/匹配成功/).waitFor()
    await button('怎样申请财务报销？').click()
    assert.equal(await button('发布').isDisabled(), true)
    await button('如何导出报表？').click()
    await button('模拟匹配').click()
    await page.getByText(/匹配成功/).waitFor()
    await shot('expert-simulated')
    await button('发布').click()
    await page.getByText('已发布',{exact:true}).waitFor()
    await shot('expert-directory')
    await button('停用专家').click()
    await page.getByText(/当前依赖/).waitFor()
    await button('停用专家').click()
    await page.getByText('已停用',{exact:true}).waitFor()
    assert.equal(await page.evaluate(() => window.writes.length), 6)
    assert.deepEqual(await page.evaluate(() => window.writes[0][1].draft.grants),
      [{organization_id:'org',user_id:'u',permissions:['discover']}])
    await page.goto(origin + '/?viewer')
    await page.getByText('运营流程专家').waitFor()
    for (const action of ['新建专家','编辑','模拟匹配','停用专家']) assert.equal(await button(action).count(), 0)
    await page.keyboard.press('Escape')
    await page.locator('.expert-body').waitFor({state:'hidden'})
    assert.deepEqual(await page.evaluate(() => window.writes), [])
    await page.goto(origin + '/?viewer&kb')
    await page.getByText('运营流程专家').waitFor()
    assert.equal(await page.locator('.expert-fields').count(), 0)
    await page.goto(origin + '/?roles')
    await page.setViewportSize({width:375,height:760})
    await page.locator('#editor').click()
    await button('协作与专家').focus()
    await page.keyboard.press('Space')
    const roles = page.locator('.role-setting')
    await roles.first().waitFor()
    assert.equal(await roles.nth(1).getByText('沿用原范围').count(), 0)
    await roles.first().getByText('禁用').click()
    await page.waitForFunction(() => window.draft?.allow_as_entry === false)
    assert.deepEqual(await page.evaluate(() => window.draft),{allow_as_entry:false,allow_as_subagent:false})
    await roles.first().getByText('沿用原范围').click()
    await page.waitForFunction(() => !('allow_as_entry' in window.draft))
    await roles.nth(3).locator('input').fill('市场部')
    await page.waitForFunction(() => window.draft.department_tag === '市场部')
    assert.equal(await page.locator('.settings-body').evaluate(el => el.scrollWidth <= el.clientWidth + 1), true)
    assert.ok(await page.locator('.agent-roles').evaluate(el =>
      el.getBoundingClientRect().left - el.closest('.settings-modal').getBoundingClientRect().left >= 12))
    await shot('agent-roles-narrow')
    await page.keyboard.press('Escape')
    await page.locator('.settings-modal').waitFor({state:'hidden'})
    assert.equal(await page.evaluate(() => document.activeElement.id), 'editor')
    await page.setViewportSize({width:1120,height:860})
    await page.goto(origin + '/?team')
    await page.locator('.team-trigger').click()
    await page.getByText(/渠道接入 → 外部智能体/).waitFor()
    await page.getByText(/例如添加 reviewer/).waitFor()
    await shot('team-help')
    assert.deepEqual(await page.evaluate(() => window.writes), [])
    await page.goto(origin + '/?files')
    await page.locator('.artifact-open').click()
    await page.getByLabel('历史版本').selectOption({index:1})
    await page.locator('.version-tools').getByText(/已发送/).waitFor()
    await page.locator('.preview-header').getByRole('button',{name:'收藏此版本'}).click()
    await page.locator('.preview-header').getByRole('button',{name:'取消收藏'}).waitFor()
    assert.deepEqual(await page.evaluate(() => window.writes), [['/api/v1/artifacts/favorite',
      {session_id:'s',message_id:'old',index:0,favorite:true}]])
    await button('重发或修改说明').click()
    await shot('artifact-history')
    await page.keyboard.press('Escape')
    await page.getByText(/更多筛选/).click()
    await shot('artifact-files')
    assert.deepEqual(errors, [])
  } finally {
    await browser?.close()
    await server.close()
  }
})
