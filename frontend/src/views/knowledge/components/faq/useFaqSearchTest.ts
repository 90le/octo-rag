import { reactive, ref } from 'vue'
import type { FAQEntry } from './types'

export interface FaqSearchTestDeps {
  getKbId: () => string
  t: (key: string) => string
  message: {
    error: (msg: string) => void
    warning: (msg: string) => void
  }
  searchFAQEntries: (kbId: string, params: { query_text: string; vector_threshold: number; match_count: number }) => Promise<any>
}

export function useFaqSearchTest(deps: FaqSearchTestDeps) {
  const { getKbId, t, message, searchFAQEntries } = deps

  const searchDrawerVisible = ref(false)
  const searching = ref(false)
  const hasSearched = ref(false)
  const searchResults = ref<FAQEntry[]>([])
  const searchForm = reactive({
    query: '',
    vectorThreshold: 0.7,
    matchCount: 10,
  })

  const handleSearch = async () => {
    if (!searchForm.query.trim()) {
      message.warning(t('knowledgeEditor.faq.queryPlaceholder'))
      return
    }

    searching.value = true
    hasSearched.value = true
    try {
      const res = await searchFAQEntries(getKbId(), {
        query_text: searchForm.query.trim(),
        vector_threshold: searchForm.vectorThreshold,
        match_count: searchForm.matchCount,
      })
      const results = (res.data || []).map((entry: FAQEntry) => ({
        ...entry,
        similarCollapsed: true,
        negativeCollapsed: true,
        answersCollapsed: true,
        expanded: false,
      })) as FAQEntry[]

      searchResults.value = results.sort((a, b) => (b.score || 0) - (a.score || 0))
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
      searchResults.value = []
    } finally {
      searching.value = false
    }
  }

  const toggleResult = (result: FAQEntry) => {
    result.expanded = !result.expanded
  }

  return {
    searchDrawerVisible,
    searching,
    hasSearched,
    searchResults,
    searchForm,
    handleSearch,
    toggleResult,
  }
}
