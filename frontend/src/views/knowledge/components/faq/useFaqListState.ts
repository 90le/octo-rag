import { computed, nextTick, reactive, ref, watch, type Ref } from 'vue'
import type { FAQEntry, FAQViewMode } from './types'

export interface FaqListStateDeps {
  getKbId: () => string
  t: (key: string, params?: Record<string, unknown>) => string
  message: {
    error: (msg: string) => void
    success: (msg: string) => void
    warning: (msg: string) => void
  }
  api: {
    listFAQEntries: (kbId: string, params: any) => Promise<any>
    listKnowledgeTags: (kbId: string, params: any) => Promise<any>
    updateFAQEntryTagBatch: (kbId: string, payload: any) => Promise<any>
    updateFAQEntryFieldsBatch: (kbId: string, payload: any) => Promise<any>
    getKnowledgeBaseById: (kbId: string) => Promise<any>
  }
  uiStore: {
    clearSelectedTagIds: () => void
    toggleSelectedTagId: (id: string) => void
  }
  orgStore: {
    sharedKnowledgeBases: Array<{ knowledge_base?: { id: string | number; name: string; type?: string } | null }>
    fetchSharedKnowledgeBases: () => unknown
  }
  chatResources: {
    ensureKnowledgeBases: () => Promise<unknown>
    rawKnowledgeBases: Array<{ id: string | number; name: string; type?: string }>
  }
  selectedRowKeys: Ref<number[]>
  storage?: Pick<Storage, 'getItem' | 'setItem'>
  raf?: (cb: FrameRequestCallback) => number
}

const FAQ_VIEW_MODE_KEY = 'weknora.kb.faq.viewMode'
const TAG_PAGE_SIZE = 20

export function useFaqListState(deps: FaqListStateDeps) {
  const { getKbId, t, message, api, uiStore, orgStore, chatResources, selectedRowKeys } = deps
  const storage = deps.storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
  const raf = deps.raf ?? (typeof requestAnimationFrame === 'function' ? requestAnimationFrame : (cb: FrameRequestCallback) => { cb(0); return 0 })

  const loading = ref(true)
  const loadingMore = ref(false)
  const entries = ref<FAQEntry[]>([])

  const initViewMode = (): FAQViewMode => {
    try {
      return storage?.getItem(FAQ_VIEW_MODE_KEY) === 'list' ? 'list' : 'grid'
    } catch {
      return 'grid'
    }
  }
  const viewMode = ref<FAQViewMode>(initViewMode())

  const formatEntryDate = (value?: string) => {
    if (!value) return '—'
    const date = new Date(value)
    if (Number.isNaN(date.getTime())) return '—'
    return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`
  }

  const entryStatusLoading = reactive<Record<number, boolean>>({})
  const scrollContainer = ref<HTMLElement | null>(null)
  const cardListRef = ref<HTMLElement | null>(null)
  const hasMore = ref(true)
  const pageSize = 20
  let currentPage = 1
  let loadRequestSeq = 0
  const entrySearchKeyword = ref('')
  let entrySearchDebounce: ReturnType<typeof setTimeout> | null = null

  const tagList = ref<any[]>([])
  const tagLoading = ref(false)
  const selectedTagIds = ref<string[]>([])
  const tagFilterCleared = ref(false)
  const tagManageDrawerVisible = ref(false)
  const overallFAQTotal = ref(0)
  const tagSearchQuery = ref('')
  const tagPage = ref(1)
  const tagHasMore = ref(false)
  const tagLoadingMore = ref(false)
  const tagTotal = ref(0)
  let tagSearchDebounce: ReturnType<typeof setTimeout> | null = null

  const tagMapBySeqId = computed<Record<number, any>>(() => {
    const map: Record<number, any> = {}
    tagList.value.forEach((tag) => {
      map[tag.seq_id] = tag
    })
    return map
  })

  const regularTags = computed(() => tagList.value)
  const tagDropdownOptions = computed(() =>
    regularTags.value.map((tag: any) => ({ content: tag.name, value: String(tag.seq_id) })),
  )
  const tagSelectOptions = computed(() =>
    regularTags.value.map((tag: any) => ({ label: tag.name, value: tag.seq_id })),
  )

  const kbInfo = ref<any>(null)
  const knowledgeList = ref<Array<{ id: string; name: string; type?: string }>>([])

  const loadKnowledgeInfo = async (kbId: string) => {
    if (!kbId) {
      kbInfo.value = null
      return
    }
    try {
      const res: any = await api.getKnowledgeBaseById(kbId)
      kbInfo.value = res?.data || null
      return kbInfo.value
    } catch (error) {
      console.error('Failed to load knowledge base info:', error)
      kbInfo.value = null
      return null
    }
  }

  const loadKnowledgeList = async () => {
    try {
      await chatResources.ensureKnowledgeBases()
      const myKbs: typeof knowledgeList.value = chatResources.rawKnowledgeBases.map((item: any) => ({
        id: String(item.id),
        name: item.name,
        type: item.type,
      }))

      const sharedKbs: typeof knowledgeList.value = (orgStore.sharedKnowledgeBases || [])
        .filter(s => s.knowledge_base != null)
        .map(s => ({
          id: String(s.knowledge_base!.id),
          name: s.knowledge_base!.name,
          type: s.knowledge_base!.type,
        }))

      const myKbIds = new Set(myKbs.map(kb => kb.id))
      const uniqueSharedKbs = sharedKbs.filter(kb => !myKbIds.has(kb.id))

      knowledgeList.value = [...myKbs, ...uniqueSharedKbs]
    } catch (error) {
      console.error('Failed to load knowledge bases:', error)
    }
  }

  const getTagName = (tagId?: number) => {
    if (!tagId) return t('knowledgeBase.untagged')
    return tagMapBySeqId.value[tagId]?.name || t('knowledgeBase.untagged')
  }

  const handleTagFilterChange = (tagIds: string[]) => {
    selectedTagIds.value = tagIds
    uiStore.clearSelectedTagIds()
    tagIds.forEach((id) => uiStore.toggleSelectedTagId(id))
  }

  const openTagManageDrawer = () => {
    tagManageDrawerVisible.value = true
  }

  const loadTags = async (reset = false) => {
    const kbId = getKbId()
    if (!kbId) {
      tagList.value = []
      tagTotal.value = 0
      tagHasMore.value = false
      tagPage.value = 1
      return
    }

    if (reset) {
      tagPage.value = 1
      tagList.value = []
      tagTotal.value = 0
      tagHasMore.value = false
    } else if (tagLoading.value || tagLoadingMore.value) {
      return
    }

    const currentTagPage = tagPage.value || 1
    tagLoading.value = currentTagPage === 1
    tagLoadingMore.value = currentTagPage > 1

    try {
      const res: any = await api.listKnowledgeTags(kbId, {
        page: currentTagPage,
        page_size: TAG_PAGE_SIZE,
        keyword: tagSearchQuery.value || undefined,
      })
      const pageData = (res?.data || {}) as {
        data?: any[]
        total?: number
      }
      const pageTags = (pageData.data || []).map((tag: any) => ({
        ...tag,
        id: String(tag.id),
      }))

      if (currentTagPage === 1) {
        tagList.value = pageTags
      } else {
        tagList.value = [...tagList.value, ...pageTags]
      }

      tagTotal.value = pageData.total || tagList.value.length
      tagHasMore.value = tagList.value.length < tagTotal.value
      if (tagHasMore.value) {
        tagPage.value = currentTagPage + 1
      }
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
    } finally {
      tagLoading.value = false
      tagLoadingMore.value = false
    }
  }

  let arrangeCardsTimer: ReturnType<typeof setTimeout> | null = null
  const arrangeCards = () => {
    if (viewMode.value !== 'grid' || !cardListRef.value) return

    const container = cardListRef.value
    const cards = cardListRef.value.querySelectorAll('.faq-card') as NodeListOf<HTMLElement>
    if (cards.length === 0) return

    const containerWidth = cardListRef.value.offsetWidth
    const gap = 12
    let columnCount = 1

    if (containerWidth >= 2560) columnCount = 12
    else if (containerWidth >= 1920) columnCount = 10
    else if (containerWidth >= 1536) columnCount = 8
    else if (containerWidth >= 1280) columnCount = 6
    else if (containerWidth >= 1024) columnCount = 5
    else if (containerWidth >= 768) columnCount = 4
    else if (containerWidth >= 640) columnCount = 3

    const columnWidth = (containerWidth - (gap * (columnCount - 1))) / columnCount
    const columnHeights = new Array(columnCount).fill(0)

    raf(() => {
      if (viewMode.value !== 'grid' || cardListRef.value !== container) return
      cards.forEach((card) => {
        if (card.style.position !== 'absolute') {
          card.style.position = 'absolute'
        }
        card.style.width = `${columnWidth}px`
      })

      raf(() => {
        if (viewMode.value !== 'grid' || cardListRef.value !== container) return
        const cardHeights: number[] = []
        cards.forEach((card) => {
          const height = card.offsetHeight || card.getBoundingClientRect().height
          cardHeights.push(height)
        })

        const newPositions: Array<{ top: number; left: number }> = []
        cardHeights.forEach((height) => {
          const shortestColumnIndex = columnHeights.indexOf(Math.min(...columnHeights))
          const top = columnHeights[shortestColumnIndex]
          const left = shortestColumnIndex * (columnWidth + gap)

          newPositions.push({ top, left })
          columnHeights[shortestColumnIndex] += height + gap
        })

        cards.forEach((card, index) => {
          const { top, left } = newPositions[index]
          const currentTop = parseFloat(card.style.top) || 0
          const currentLeft = parseFloat(card.style.left) || 0

          if (Math.abs(currentTop - top) > 1 || Math.abs(currentLeft - left) > 1) {
            card.style.willChange = 'top, left'
            card.style.transition = 'top 0.3s cubic-bezier(0.4, 0, 0.2, 1), left 0.3s cubic-bezier(0.4, 0, 0.2, 1)'
          }

          card.style.position = 'absolute'
          card.style.top = `${top}px`
          card.style.left = `${left}px`
          card.style.width = `${columnWidth}px`
        })

        const maxHeight = Math.max(...columnHeights)
        container.style.height = `${maxHeight}px`
        container.style.position = 'relative'

        setTimeout(() => {
          cards.forEach((card) => {
            card.style.transition = ''
            card.style.willChange = ''
          })
        }, 300)
      })
    })
  }

  const debounceArrangeCards = (delay = 100) => {
    if (arrangeCardsTimer) {
      clearTimeout(arrangeCardsTimer)
    }
    arrangeCardsTimer = setTimeout(() => {
      arrangeCards()
      arrangeCardsTimer = null
    }, delay)
  }

  const checkAndLoadMore = () => {
    if (!scrollContainer.value) return
    if (loadingMore.value || loading.value) return
    if (!hasMore.value) return

    const container = scrollContainer.value
    const scrollHeight = container.scrollHeight
    const clientHeight = container.clientHeight

    if (scrollHeight <= clientHeight + 50) {
      loadEntries(true)
    }
  }

  const loadEntries = async (append = false) => {
    const kbId = getKbId()
    if (!kbId) return
    const seq = ++loadRequestSeq
    let succeeded = false
    if (append) {
      loadingMore.value = true
    } else {
      loading.value = true
      loadingMore.value = false
      currentPage = 1
      entries.value = []
      selectedRowKeys.value = []
      Object.keys(entryStatusLoading).forEach((key) => {
        delete entryStatusLoading[Number(key)]
      })
    }

    try {
      if (overallFAQTotal.value === 0 && !append) {
        const totalRes = await api.listFAQEntries(kbId, {
          page: 1,
          page_size: 1,
        })
        if (seq !== loadRequestSeq) return
        const totalData = (totalRes.data || {}) as { total: number }
        overallFAQTotal.value = totalData.total || 0
      }

      const res = await api.listFAQEntries(kbId, {
        page: currentPage,
        page_size: pageSize,
        tag_ids: selectedTagIds.value.length > 0 ? selectedTagIds.value.join(',') : undefined,
        keyword: entrySearchKeyword.value ? entrySearchKeyword.value.trim() : undefined,
      })
      if (seq !== loadRequestSeq) return
      const pageData = (res.data || {}) as {
        data: FAQEntry[]
        total: number
      }
      const newEntries = (pageData.data || []).map(entry => ({
        ...entry,
        showMore: false,
        similarCollapsed: true,
        negativeCollapsed: true,
        answersCollapsed: true,
        is_enabled: entry.is_enabled !== false,
      }))

      if (append) {
        entries.value = [...entries.value, ...newEntries]
      } else {
        entries.value = newEntries
      }
      hasMore.value = entries.value.length < (pageData.total || 0)
      currentPage++
      succeeded = true

      await nextTick()
      arrangeCards()
    } catch (error: any) {
      if (seq === loadRequestSeq) {
        message.error(error?.message || t('common.operationFailed'))
      }
    } finally {
      if (seq !== loadRequestSeq) return
      loading.value = false
      loadingMore.value = false

      if (succeeded) {
        setTimeout(() => {
          checkAndLoadMore()
        }, 350)
      }
    }
  }

  const handleScroll = () => {
    if (!scrollContainer.value || loadingMore.value || !hasMore.value) return

    const container = scrollContainer.value
    const scrollTop = container.scrollTop
    const scrollHeight = container.scrollHeight
    const clientHeight = container.clientHeight

    if (scrollTop + clientHeight >= scrollHeight - 200) {
      loadEntries(true)
    }
  }

  const onTagManageChanged = (payload?: { deletedTagId?: string }) => {
    if (!getKbId()) return
    void loadTags(true)
    if (payload?.deletedTagId && selectedTagIds.value.includes(payload.deletedTagId)) {
      selectedTagIds.value = selectedTagIds.value.filter((id) => id !== payload.deletedTagId)
      handleTagFilterChange([...selectedTagIds.value])
    }
    currentPage = 1
    entries.value = []
    selectedRowKeys.value = []
    void loadEntries()
  }

  const handleEntryTagChange = async (entryId: number, value?: string) => {
    const kbId = getKbId()
    if (!kbId) return
    const targetEntry = entries.value.find((item) => item.id === entryId)
    const previousTagId = targetEntry ? targetEntry.tag_id : undefined
    const normalizedValue = value ? Number(value) : null
    if (normalizedValue === previousTagId) {
      return
    }
    try {
      await api.updateFAQEntryTagBatch(kbId, { updates: { [entryId]: normalizedValue } })
      message.success(t('knowledgeEditor.messages.updateSuccess'))
      await loadEntries()
      await loadTags(true)
    } catch (error: any) {
      if (targetEntry) {
        targetEntry.tag_id = previousTagId
      }
      message.error(error?.message || t('common.operationFailed'))
    }
  }

  const handleEntryStatusChange = async (entry: FAQEntry, value: boolean) => {
    const kbId = getKbId()
    if (!kbId) return
    const entryIndex = entries.value.findIndex(e => e.id === entry.id)
    if (entryIndex === -1) return
    const actualEntry = entries.value[entryIndex]
    const previous = actualEntry.is_enabled
    if (previous === value) return
    actualEntry.is_enabled = value
    entryStatusLoading[entry.id] = true
    try {
      await api.updateFAQEntryFieldsBatch(kbId, { by_id: { [entry.id]: { is_enabled: value } } })
      message.success(t(value ? 'knowledgeEditor.faq.statusEnableSuccess' : 'knowledgeEditor.faq.statusDisableSuccess'))
    } catch (error: any) {
      actualEntry.is_enabled = previous
      message.error(error?.message || t('knowledgeEditor.faq.statusUpdateFailed'))
    } finally {
      entryStatusLoading[entry.id] = false
    }
  }

  let resizeTimer: ReturnType<typeof setTimeout> | null = null
  const handleResize = () => {
    if (resizeTimer) {
      clearTimeout(resizeTimer)
    }
    resizeTimer = setTimeout(() => {
      arrangeCards()
      setTimeout(() => {
        checkAndLoadMore()
      }, 350)
      resizeTimer = null
    }, 150)
  }

  const resetPaginationForKbSwitch = () => {
    currentPage = 1
    hasMore.value = true
    selectedTagIds.value = []
    tagFilterCleared.value = false
    uiStore.clearSelectedTagIds()
    overallFAQTotal.value = 0
    tagSearchQuery.value = ''
  }

  const resetFiltersAfterImport = () => {
    selectedTagIds.value = []
    tagFilterCleared.value = false
    uiStore.clearSelectedTagIds()
    entrySearchKeyword.value = ''
    overallFAQTotal.value = 0
  }

  watch(selectedTagIds, (newVal, oldVal) => {
    if (oldVal === undefined) return
    if (newVal.join(',') !== oldVal.join(',')) {
      currentPage = 1
      entries.value = []
      selectedRowKeys.value = []
      loadEntries()
    }
  })

  watch(tagSearchQuery, (newVal, oldVal) => {
    if (newVal === oldVal) return
    if (tagSearchDebounce) {
      clearTimeout(tagSearchDebounce)
    }
    tagSearchDebounce = setTimeout(() => {
      loadTags(true)
    }, 300)
  })

  watch(entrySearchKeyword, (newVal, oldVal) => {
    if (newVal === oldVal) return
    if (entrySearchDebounce) {
      clearTimeout(entrySearchDebounce)
    }
    entrySearchDebounce = setTimeout(() => {
      loadEntries()
    }, 300)
  })

  watch(viewMode, async (mode) => {
    try {
      storage?.setItem(FAQ_VIEW_MODE_KEY, mode)
    } catch {
      // ignore storage errors
    }
    entries.value.forEach(entry => { entry.showMore = false })
    await nextTick()
    scrollContainer.value?.scrollTo({ top: 0 })
    arrangeCards()
    setTimeout(checkAndLoadMore, 350)
  })

  watch(() => entries.value.length, () => {
    nextTick(() => {
      arrangeCards()
    })
  })

  watch(() => entries.value.map(e => ({
    id: e.id,
    similarCollapsed: e.similarCollapsed,
    negativeCollapsed: e.negativeCollapsed,
    answersCollapsed: e.answersCollapsed,
  })), () => {
    nextTick(() => {
      raf(() => {
        raf(() => {
          debounceArrangeCards(250)
        })
      })
    })
  }, { deep: true })

  const cleanupTimers = () => {
    if (arrangeCardsTimer) {
      clearTimeout(arrangeCardsTimer)
      arrangeCardsTimer = null
    }
    if (resizeTimer) {
      clearTimeout(resizeTimer)
      resizeTimer = null
    }
    if (tagSearchDebounce) {
      clearTimeout(tagSearchDebounce)
      tagSearchDebounce = null
    }
    if (entrySearchDebounce) {
      clearTimeout(entrySearchDebounce)
      entrySearchDebounce = null
    }
  }

  return {
    loading,
    loadingMore,
    entries,
    viewMode,
    formatEntryDate,
    entryStatusLoading,
    scrollContainer,
    cardListRef,
    hasMore,
    entrySearchKeyword,
    tagList,
    tagLoading,
    selectedTagIds,
    tagFilterCleared,
    tagManageDrawerVisible,
    tagSearchQuery,
    tagHasMore,
    tagLoadingMore,
    tagTotal,
    tagDropdownOptions,
    tagSelectOptions,
    kbInfo,
    knowledgeList,
    loadKnowledgeInfo,
    loadKnowledgeList,
    getTagName,
    handleTagFilterChange,
    openTagManageDrawer,
    onTagManageChanged,
    loadTags,
    handleEntryTagChange,
    handleEntryStatusChange,
    loadEntries,
    handleScroll,
    checkAndLoadMore,
    arrangeCards,
    handleResize,
    resetPaginationForKbSwitch,
    resetFiltersAfterImport,
    cleanupTimers,
  }
}
