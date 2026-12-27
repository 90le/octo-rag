import { computed, nextTick, reactive, ref, watch, type Ref } from 'vue'
import { marked, Renderer, type Tokens } from 'marked'
import type { WikiPage, WikiPageIssue } from '@/api/wiki'
import { resolveWikiBacklinkTitle } from './wikiBacklinkTitles'
import { createWikiMarkdownRenderer, renderWikiMermaid } from './wikiMermaid'

export interface WikiPageReaderDeps {
  getKbId: () => string
  getView: () => 'browser' | 'graph' | undefined
  t: (key: string, params?: Record<string, unknown>) => string
  message: {
    success: (msg: string) => void
    error: (msg: string) => void
    warning: (msg: string) => void
  }
  api: {
    getWikiPage: (kbId: string, slug: string) => Promise<any>
    updateWikiPage: (kbId: string, slug: string, payload: any) => Promise<any>
    deleteWikiPage: (kbId: string, slug: string) => Promise<any>
    createWikiPage: (kbId: string, payload: any) => Promise<any>
    listWikiIssues: (kbId: string, slug: string, status: string) => Promise<any>
    updateWikiIssueStatus: (kbId: string, issueId: string, status: string) => Promise<any>
    getKnowledgeDetails: (id: string) => Promise<any>
  }
  assistant: {
    open: (opts: { query: string; focus?: { wikiIssueIds: string[] } }) => void
  }
  sanitizeMarkdownHTML: (html: string) => string
  hydrateProtectedFileImages: (el: HTMLElement, access: { mode: 'knowledgeBase'; kbId: string }) => Promise<void>
  pages: Ref<WikiPage[]>
  activeSystemView: Ref<'' | 'index'>
  openIndexView: () => Promise<void>
  loadPages: () => Promise<void>
  loadStats: () => void
  updateSidebarPageTitle: (slug: string, title: string) => void
  onGraphSearchSelect: (slug: string) => void
  logError?: (...args: unknown[]) => void
}

export function useWikiPageReader(deps: WikiPageReaderDeps) {
  const {
    getKbId,
    getView,
    t,
    message,
    api,
    assistant,
    sanitizeMarkdownHTML,
    hydrateProtectedFileImages,
    pages,
    activeSystemView,
    openIndexView,
    loadPages,
    loadStats,
    updateSidebarPageTitle,
    onGraphSearchSelect,
  } = deps
  const logError = deps.logError ?? ((...args: unknown[]) => console.error(...args))

  class WikiRenderer extends Renderer {
    override link(token: Tokens.Link): string {
      if (/^(?![a-z][a-z\d+.-]*:|\/)[^?#]*\.md(?:[?#]|$)/i.test(token.href)) {
        return this.parser.parseInline(token.tokens)
      }
      return super.link(token)
    }
  }
  const wikiRenderer = createWikiMarkdownRenderer(new WikiRenderer())

  const kbFileAccess = computed(() => ({
    mode: 'knowledgeBase' as const,
    kbId: getKbId(),
  }))

  const selectedPage = ref<WikiPage | null>(null)
  const navHistory = ref<WikiPage[]>([])
  const navFromSystemView = ref<'' | 'index'>('')
  const readerBodyRef = ref<HTMLElement | null>(null)

  const pageIssues = ref<WikiPageIssue[]>([])
  const showIssuesBox = ref(false)
  const showGlobalIssuesDrawer = ref(false)
  const globalIssues = ref<WikiPageIssue[]>([])

  const imagePreviewVisible = ref(false)
  const imagePreviewUrl = ref('')

  function closeImagePreview() {
    imagePreviewVisible.value = false
    imagePreviewUrl.value = ''
  }

  const readingAssistantActions = computed(() => {
    const source = JSON.stringify({ knowledge_base_id: getKbId(), wiki_slug: selectedPage.value?.slug })
    return [
      { key: 'summary', label: t('assistant.actions.readSummary'), query: t('assistant.prompts.readSummary', { source }) },
      { key: 'steps', label: t('assistant.actions.readSteps'), query: t('assistant.prompts.readSteps', { source }) },
      { key: 'faq', label: t('assistant.actions.extractFaq'), query: t('assistant.prompts.extractFaq', { source }) },
    ]
  })

  function slugDisplayName(slug: string): string {
    return resolveWikiBacklinkTitle(slug, selectedPage.value?.in_link_titles ?? {}, pages.value)
  }

  function renderMarkdown(content: string): string {
    const preprocessed = content.replace(/\[\[([^\]]+)\]\]/g, (_, inner: string) => {
      const pipeIdx = inner.indexOf('|')
      const slug = pipeIdx > 0 ? inner.substring(0, pipeIdx).trim() : inner.trim()
      const display = pipeIdx > 0 ? inner.substring(pipeIdx + 1).trim() : slugDisplayName(slug)
      return `<a href="#" class="wiki-content-link" data-slug="${slug}">${display}</a>`
    })

    const html = marked.parse(preprocessed, { breaks: true, async: false, renderer: wikiRenderer }) as string
    return sanitizeMarkdownHTML(html)
  }

  function stripDuplicateLeadingTitle(content: string, title: string): string {
    if (!content || !title) return content
    const lines = content.split('\n')
    let i = 0
    while (i < lines.length && lines[i].trim() === '') i++
    if (i >= lines.length) return content
    const headingMatch = lines[i].match(/^#\s+(.+?)\s*$/)
    if (!headingMatch) return content
    const heading = headingMatch[1].trim()
    const pageTitle = title.trim()
    if (heading !== pageTitle && heading.toLowerCase() !== pageTitle.toLowerCase()) return content
    i++
    while (i < lines.length && lines[i].trim() === '') i++
    return lines.slice(i).join('\n')
  }

  const renderedContent = computed(() => {
    if (!selectedPage.value) return ''
    const body = stripDuplicateLeadingTitle(selectedPage.value.content || '', selectedPage.value.title)
    return renderMarkdown(body)
  })

  const backLabel = computed(() => {
    if (navHistory.value.length > 0) {
      return navHistory.value[navHistory.value.length - 1].title
    }
    if (navFromSystemView.value === 'index') {
      return t('knowledgeEditor.wikiBrowser.indexTitle')
    }
    return ''
  })

  const sourceRefTitleCache = reactive<Record<string, string>>({})
  let sourceRefTitleRequestSeq = 0

  function parseSourceRefEntry(entry: string): { id: string; title: string } {
    const pipeIdx = entry.indexOf('|')
    if (pipeIdx > 0) {
      return { id: entry.substring(0, pipeIdx), title: entry.substring(pipeIdx + 1) }
    }
    const cached = sourceRefTitleCache[entry]
    if (cached) {
      return { id: entry, title: cached }
    }
    return {
      id: entry,
      title: entry.length > 20 ? entry.substring(0, 8) + '...' : entry,
    }
  }

  const parsedSourceRefs = computed(() => {
    if (!selectedPage.value?.source_refs?.length) return []
    return selectedPage.value.source_refs.map(parseSourceRefEntry)
  })

  async function hydrateSourceRefTitles(refs: string[]) {
    const ids = refs.filter((r) => r.indexOf('|') < 0 && !sourceRefTitleCache[r])
    if (!ids.length) return
    const seq = ++sourceRefTitleRequestSeq
    for (const id of ids) {
      try {
        const res = await api.getKnowledgeDetails(id)
        if (seq !== sourceRefTitleRequestSeq) return
        const data = (res as any)?.data ?? res
        const title = data?.title || data?.file_name || data?.fileName
        if (title) sourceRefTitleCache[id] = title
      } catch {
        // Keep truncated-ID fallback
      }
    }
  }

  watch(
    () => selectedPage.value?.source_refs,
    (refs) => {
      if (refs?.length) hydrateSourceRefTitles(refs)
    },
    { immediate: true },
  )

  async function hydrateBody(el: HTMLElement | null) {
    if (!el) return
    await hydrateProtectedFileImages(el, kbFileAccess.value)
    await renderWikiMermaid(el)
  }

  async function refreshReaderBody() {
    await nextTick()
    if (readerBodyRef.value) {
      await hydrateBody(readerBodyRef.value)
    }
  }

  watch(renderedContent, refreshReaderBody)

  function handleContentClick(e: MouseEvent) {
    const target = e.target as HTMLElement
    if (target.classList.contains('wiki-content-link')) {
      e.preventDefault()
      const slug = target.getAttribute('data-slug')
      if (slug) navigateToSlug(slug)
    } else if (target.tagName.toLowerCase() === 'img') {
      e.preventDefault()
      imagePreviewUrl.value = target.getAttribute('src') || ''
      if (imagePreviewUrl.value) {
        imagePreviewVisible.value = true
      }
    }
  }

  async function loadPageIssues(slug: string) {
    try {
      const res = await api.listWikiIssues(getKbId(), slug, 'pending')
      pageIssues.value = (res as any).data || (res as any) || []
      showIssuesBox.value = false
    } catch (e) {
      console.error('Failed to load wiki issues:', e)
      pageIssues.value = []
      showIssuesBox.value = false
    }
  }

  async function selectPage(page: WikiPage) {
    try {
      if (selectedPage.value && selectedPage.value.id !== page.id) {
        navHistory.value.push(selectedPage.value)
      } else if (!selectedPage.value && activeSystemView.value) {
        navFromSystemView.value = activeSystemView.value
      }
      activeSystemView.value = ''
      const res = await api.getWikiPage(getKbId(), page.slug)
      selectedPage.value = (res as any).data || (res as any)
      await loadPageIssues(page.slug)
    } catch (e) {
      console.error('Failed to load wiki page:', e)
    }
  }

  async function navigateToSlug(slug: string) {
    try {
      if (selectedPage.value && selectedPage.value.slug !== slug) {
        navHistory.value.push(selectedPage.value)
      } else if (!selectedPage.value && activeSystemView.value) {
        navFromSystemView.value = activeSystemView.value
      }
      activeSystemView.value = ''
      const res = await api.getWikiPage(getKbId(), slug)
      selectedPage.value = (res as any).data || (res as any)
      await loadPageIssues(slug)
    } catch (e) {
      logError(`Failed to navigate to ${slug}:`, e)
    }
  }

  function goBack() {
    const prev = navHistory.value.pop()
    if (prev) {
      selectedPage.value = prev
      loadPageIssues(prev.slug)
      return
    }
    if (navFromSystemView.value) {
      const view = navFromSystemView.value
      navFromSystemView.value = ''
      selectedPage.value = null
      if (view === 'index') openIndexView()
    }
  }

  async function refreshSelectedPage() {
    if (!selectedPage.value) return
    const slug = selectedPage.value.slug
    try {
      const res = await api.getWikiPage(getKbId(), slug)
      selectedPage.value = (res as any).data || (res as any)
      await loadPageIssues(slug)
    } catch (e) {
      console.error(`Failed to refresh wiki page ${slug}:`, e)
    }
  }

  async function loadGlobalIssues() {
    try {
      const res = await api.listWikiIssues(getKbId(), '', 'pending')
      globalIssues.value = (res as any).data || (res as any) || []
    } catch (e) {
      console.error('Failed to load global wiki issues:', e)
      globalIssues.value = []
    }
  }

  watch(showGlobalIssuesDrawer, (val) => {
    if (val) void loadGlobalIssues()
  })

  async function navigateToSlugAndFix(slug: string) {
    showGlobalIssuesDrawer.value = false
    if (getView() === 'graph') {
      onGraphSearchSelect(slug)
    } else {
      await navigateToSlug(slug)
      showIssuesBox.value = true
    }
  }

  async function handleGlobalIssueIgnore(issueId: string) {
    try {
      await api.updateWikiIssueStatus(getKbId(), issueId, 'ignored')
      const res = await api.listWikiIssues(getKbId(), '', 'pending')
      globalIssues.value = (res as any).data || (res as any) || []
      loadStats()
    } catch (e) {
      console.error('Failed to update issue status:', e)
    }
  }

  async function handleIssueIgnore(issueId: string) {
    try {
      await api.updateWikiIssueStatus(getKbId(), issueId, 'ignored')
      if (selectedPage.value) {
        await loadPageIssues(selectedPage.value.slug)
      }
    } catch (e) {
      console.error('Failed to update issue status:', e)
    }
  }

  function triggerFixIssue(issue: WikiPageIssue) {
    if (!selectedPage.value) return
    showIssuesBox.value = false
    assistant.open({
      query: t('knowledgeEditor.wikiBrowser.issueFixPromptSingle', { description: issue.description }),
      focus: { wikiIssueIds: [issue.id] },
    })
  }

  function triggerAutoFix() {
    if (!selectedPage.value || pageIssues.value.length === 0) return
    showIssuesBox.value = false
    assistant.open({
      query: t('knowledgeEditor.wikiBrowser.issueFixPromptAll', { count: pageIssues.value.length }),
      focus: { wikiIssueIds: pageIssues.value.map(issue => issue.id) },
    })
  }

  // Editing / revisions / create page
  const editingPage = ref(false)
  watch(editingPage, (editing) => {
    if (!editing) refreshReaderBody()
  })

  const savingPage = ref(false)
  const editForm = ref({ title: '', summary: '', content: '' })
  const editBaseVersion = ref(0)
  const editConflictVersion = ref<number | null>(null)
  const showRevisionDrawer = ref(false)

  const showCreatePageDialog = ref(false)
  const creatingPage = ref(false)
  const createPageForm = ref({ title: '', slug: '', pageType: 'concept', content: '' })
  const createPageSlugTouched = ref(false)

  watch(() => selectedPage.value?.slug, () => {
    editingPage.value = false
    editConflictVersion.value = null
  })

  function startEditPage() {
    if (!selectedPage.value) return
    editForm.value = {
      title: selectedPage.value.title,
      summary: selectedPage.value.summary || '',
      content: selectedPage.value.content || '',
    }
    editBaseVersion.value = selectedPage.value.version
    editConflictVersion.value = null
    editingPage.value = true
  }

  function cancelEditPage() {
    editingPage.value = false
    editConflictVersion.value = null
  }

  async function savePageEdit(versionOverride?: number) {
    if (!selectedPage.value) return
    const slug = selectedPage.value.slug
    savingPage.value = true
    try {
      const res = await api.updateWikiPage(getKbId(), slug, {
        title: editForm.value.title,
        summary: editForm.value.summary,
        content: editForm.value.content,
        version: versionOverride ?? editBaseVersion.value,
      })
      const updated = ((res as any).data || res) as WikiPage
      selectedPage.value = { ...selectedPage.value, ...updated }
      editingPage.value = false
      editConflictVersion.value = null
      updateSidebarPageTitle(slug, updated.title)
      message.success(t('knowledgeEditor.wikiBrowser.editSaveSuccess'))
    } catch (e: any) {
      if (e?.status === 409) {
        editConflictVersion.value = e?.current_version ?? 0
      } else {
        message.error(e?.message || t('knowledgeEditor.wikiBrowser.editSaveFailed'))
      }
    } finally {
      savingPage.value = false
    }
  }

  async function overwriteSavePage() {
    if (!selectedPage.value) return
    try {
      const res = await api.getWikiPage(getKbId(), selectedPage.value.slug)
      const latest = ((res as any).data || res) as WikiPage
      await savePageEdit(latest.version)
    } catch (e) {
      console.error('Failed to fetch latest version for overwrite save:', e)
      message.error(t('knowledgeEditor.wikiBrowser.editSaveFailed'))
    }
  }

  async function reloadLatestIntoEditor() {
    await refreshSelectedPage()
    startEditPage()
  }

  async function confirmDeletePage() {
    if (!selectedPage.value) return
    const slug = selectedPage.value.slug
    try {
      await api.deleteWikiPage(getKbId(), slug)
      message.success(t('knowledgeEditor.wikiBrowser.deletePageSuccess'))
      selectedPage.value = null
      editingPage.value = false
      loadPages()
    } catch (e: any) {
      message.error(e?.message || t('knowledgeEditor.wikiBrowser.deletePageFailed'))
    }
  }

  function openRevisionDrawer() {
    if (!selectedPage.value) return
    showRevisionDrawer.value = true
  }

  function onPageReverted(page: WikiPage) {
    selectedPage.value = page
    editingPage.value = false
    updateSidebarPageTitle(page.slug, page.title)
  }

  function openCreatePageDialog() {
    createPageForm.value = { title: '', slug: '', pageType: 'concept', content: '' }
    createPageSlugTouched.value = false
    showCreatePageDialog.value = true
  }

  function syncCreatePageSlug() {
    if (createPageSlugTouched.value) return
    const base = createPageForm.value.title
      .toLowerCase()
      .trim()
      .replace(/[^a-z0-9\s_-]/g, '')
      .replace(/\s+/g, '-')
      .replace(/-{2,}/g, '-')
      .replace(/^-|-$/g, '')
    createPageForm.value.slug = base ? `${createPageForm.value.pageType}/${base}` : ''
  }

  async function submitCreatePage() {
    const title = createPageForm.value.title.trim()
    const slug = createPageForm.value.slug.trim().replace(/^\/+|\/+$/g, '')
    if (!title || !slug) {
      message.warning(t('knowledgeEditor.wikiBrowser.newPageMissingFields'))
      return
    }
    if (!/^[\p{L}\p{N}][\p{L}\p{N}\s_\-/]*$/u.test(slug)) {
      message.warning(t('knowledgeEditor.wikiBrowser.newPageSlugHint'))
      return
    }
    creatingPage.value = true
    try {
      await api.createWikiPage(getKbId(), {
        slug,
        title,
        page_type: createPageForm.value.pageType,
        content: createPageForm.value.content,
      })
      showCreatePageDialog.value = false
      message.success(t('knowledgeEditor.wikiBrowser.newPageSuccess'))
      loadPages()
      navigateToSlug(slug)
    } catch (e: any) {
      message.error(e?.message || t('knowledgeEditor.wikiBrowser.newPageFailed'))
    } finally {
      creatingPage.value = false
    }
  }

  function editSourceVisible(source?: string): boolean {
    return source === 'user' || source === 'agent' || source === 'revert'
  }

  function editSourceLabel(source?: string): string {
    switch (source) {
      case 'user':
        return t('knowledgeEditor.wikiBrowser.editSourceUser')
      case 'agent':
        return t('knowledgeEditor.wikiBrowser.editSourceAgent')
      case 'revert':
        return t('knowledgeEditor.wikiBrowser.editSourceRevert')
      default:
        return t('knowledgeEditor.wikiBrowser.editSourcePipeline')
    }
  }

  function editSourceIcon(source?: string): string {
    switch (source) {
      case 'user':
        return 'user'
      case 'agent':
        return 'tools'
      case 'revert':
        return 'rollback'
      default:
        return 'file-code'
    }
  }

  return {
    selectedPage,
    navHistory,
    navFromSystemView,
    backLabel,
    readerBodyRef,
    pageIssues,
    showIssuesBox,
    showGlobalIssuesDrawer,
    globalIssues,
    imagePreviewVisible,
    imagePreviewUrl,
    closeImagePreview,
    readingAssistantActions,
    parsedSourceRefs,
    renderedContent,
    editingPage,
    savingPage,
    editForm,
    editConflictVersion,
    showRevisionDrawer,
    showCreatePageDialog,
    creatingPage,
    createPageForm,
    createPageSlugTouched,
    slugDisplayName,
    renderMarkdown,
    hydrateBody,
    refreshReaderBody,
    handleContentClick,
    selectPage,
    navigateToSlug,
    goBack,
    refreshSelectedPage,
    loadGlobalIssues,
    navigateToSlugAndFix,
    handleGlobalIssueIgnore,
    handleIssueIgnore,
    triggerFixIssue,
    triggerAutoFix,
    startEditPage,
    cancelEditPage,
    savePageEdit,
    overwriteSavePage,
    reloadLatestIntoEditor,
    confirmDeletePage,
    openRevisionDrawer,
    onPageReverted,
    openCreatePageDialog,
    syncCreatePageSlug,
    submitCreatePage,
    editSourceVisible,
    editSourceLabel,
    editSourceIcon,
  }
}
