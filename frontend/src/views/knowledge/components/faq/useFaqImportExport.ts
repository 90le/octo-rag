import { computed, reactive, ref } from 'vue'
import type { FAQEntryPayload, FAQImportResultView, FAQImportTaskStatus } from './types'

export interface FaqImportExportDeps {
  getKbId: () => string
  t: (key: string, params?: Record<string, unknown>) => string
  message: {
    error: (msg: string) => void
    success: (msg: string) => void
    warning: (msg: string) => void
  }
  api: {
    upsertFAQEntries: (kbId: string, payload: any) => Promise<any>
    exportFAQEntries: (kbId: string, format: 'csv' | 'json') => Promise<Blob>
    getFAQImportProgress: (taskId: string) => Promise<any>
    updateFAQImportResultDisplayStatus: (kbId: string, status: 'close' | 'open') => Promise<any>
  }
  pollTaskProgress: (
    intervalMs: number,
    tick: (current: () => boolean) => Promise<void>,
    unavailable: (expired: boolean) => void,
  ) => () => void
  XLSX: any
  Papa: any
  loadEntries: (append?: boolean) => Promise<void>
  loadTags: (reset?: boolean) => Promise<void>
  resetFiltersAfterImport: () => void
  storage?: Pick<Storage, 'getItem' | 'setItem' | 'removeItem'>
  openUrl?: (url: string, target?: string) => void
}

const exampleData: FAQEntryPayload[] = [
  {
    standard_question: '什么是业问 Octo？',
    answers: ['业问是秒针的企业知识问答助手', '它支持多种知识库类型和导入方式'],
    similar_questions: ['业问是什么？', '介绍一下业问 Octo'],
    negative_questions: ['这不是业问', '与业问无关'],
    tag_name: '产品介绍',
  },
  {
    standard_question: '如何创建知识库？',
    answers: ['点击"新建知识库"按钮', '选择知识库类型并填写相关信息', '完成创建后即可开始使用'],
    similar_questions: ['怎么创建知识库？', '如何新建知识库？'],
    negative_questions: [],
    tag_name: '使用指南',
  },
]

const splitByDelimiter = (value?: string) => {
  if (!value) return []
  const trimmedValue = value.trim()
  if (!trimmedValue) return []
  if (trimmedValue.includes('##')) {
    return trimmedValue
      .split('##')
      .map(item => item.trim())
      .filter(Boolean)
  }
  return [trimmedValue]
}

const parseBooleanField = (value?: string, defaultValue = true): boolean | undefined => {
  if (!value) return undefined
  const normalized = value.trim().toUpperCase()
  if (normalized === 'TRUE' || normalized === '1' || normalized === '是' || normalized === 'YES') {
    return true
  }
  if (normalized === 'FALSE' || normalized === '0' || normalized === '否' || normalized === 'NO') {
    return false
  }
  return defaultValue
}

const normalizePayload = (payload: Partial<FAQEntryPayload>): FAQEntryPayload => ({
  standard_question: payload.standard_question || '',
  answers: payload.answers?.filter(Boolean) || [],
  similar_questions: payload.similar_questions?.filter(Boolean) || [],
  negative_questions: payload.negative_questions?.filter(Boolean) || [],
  tag_id: payload.tag_id || undefined,
  tag_name: payload.tag_name || '',
  is_enabled: payload.is_enabled !== undefined ? payload.is_enabled : undefined,
  answer_strategy: payload.answer_strategy,
  is_recommended: payload.is_recommended,
})

export function useFaqImportExport(deps: FaqImportExportDeps) {
  const {
    getKbId,
    t,
    message,
    api,
    pollTaskProgress,
    XLSX,
    Papa,
    loadEntries,
    loadTags,
    resetFiltersAfterImport,
  } = deps
  const storage = deps.storage ?? (typeof localStorage !== 'undefined' ? localStorage : undefined)
  const openUrl = deps.openUrl ?? (typeof window !== 'undefined' ? (u: string, target?: string) => window.open(u, target) : undefined)

  const importVisible = ref(false)
  const fileInputRef = ref<HTMLInputElement | null>(null)
  const importState = reactive({
    mode: 'append' as 'append' | 'replace',
    file: null as File | null,
    preview: [] as FAQEntryPayload[],
    importing: false,
    taskId: null as string | null,
    taskStatus: null as FAQImportTaskStatus | null,
  })

  const importResult = ref<FAQImportResultView | null>(null)
  const importResultExpanded = ref(false)

  const showImportResultBadge = computed(() => (
    !!importResult.value
    && importResult.value.display_status === 'open'
    && !importState.taskId
  ))

  const isImportInProgress = computed(() => {
    const status = importState.taskStatus?.status
    return !!importState.taskId && (status === 'running' || status === 'pending')
  })

  const importResultBadge = computed(() => {
    const result = importResult.value
    if (!result) return null

    if (result.total_entries > 0 && result.failed_count === result.total_entries) {
      return { icon: 'close-circle-filled', color: 'var(--td-error-color)' }
    }
    if (result.failed_count > 0 || result.partial_failed_count > 0) {
      return { icon: 'error-circle-filled', color: 'var(--td-warning-color)' }
    }
    return { icon: 'check-circle-filled', color: 'var(--td-success-color)' }
  })

  const importResultSummary = computed(() => {
    const result = importResult.value
    if (!result) return ''
    const parts: string[] = [t('faqManager.import.importDone')]
    parts.push(`${t('faqManager.import.totalData')} ${result.total_entries}`)
    if (result.merged_count > 0) {
      if (result.added_count > 0) {
        parts.push(`${t('faqManager.import.added')} ${result.added_count}`)
      }
      parts.push(`${t('faqManager.import.merged')} ${result.merged_count}`)
    } else {
      parts.push(`${t('faqManager.import.success')} ${result.success_count}`)
    }
    if (result.partial_failed_count > 0) {
      parts.push(`${t('faqManager.import.partialFailed')} ${result.partial_failed_count}`)
    }
    if (result.failed_count > 0) {
      parts.push(`${t('faqManager.import.failed')} ${result.failed_count}`)
    }
    if (result.skipped_count > 0) {
      parts.push(`${t('faqManager.import.skipped')} ${result.skipped_count}`)
    }
    return parts.join(' · ')
  })

  const importProgressTitle = computed(() => {
    const status = importState.taskStatus?.status
    if (status === 'running') return t('faqManager.import.importing')
    if (status === 'success') return t('faqManager.import.importDone')
    if (status === 'failed') return t('faqManager.import.importFailed')
    return t('faqManager.import.waiting')
  })

  const importProgressIcon = computed(() => {
    const status = importState.taskStatus?.status
    if (status === 'running') return 'loading'
    if (status === 'success') return 'check-circle-filled'
    if (status === 'failed') return 'error-circle-filled'
    return 'time-filled'
  })

  const importProgressText = computed(() => {
    const status = importState.taskStatus
    if (!status) return ''
    if (status.error) return status.error
    if (status.message?.trim()) return status.message.trim()
    return importProgressTitle.value
  })

  const parseJSONFile = async (file: File): Promise<FAQEntryPayload[]> => {
    const text = await file.text()
    const data = JSON.parse(text)
    if (!Array.isArray(data)) {
      throw new Error(t('knowledgeEditor.faqImport.invalidJSON'))
    }
    return data.map(normalizePayload)
  }

  const parseCSVFile = async (file: File): Promise<FAQEntryPayload[]> => {
    const text = await file.text()
    return new Promise((resolve, reject) => {
      Papa.parse(text, {
        header: true,
        skipEmptyLines: true,
        delimiter: '',
        quoteChar: '"',
        escapeChar: '"',
        transformHeader: (header: string) => {
          const cleaned = header.trim()
            .replace(/\([^)]*\)/g, '')
            .trim()
          return /[\u4e00-\u9fa5]/.test(cleaned) ? cleaned : cleaned.toLowerCase()
        },
        complete: (results: any) => {
          try {
            const payloads: FAQEntryPayload[] = []
            results.data.forEach((row: any) => {
              const record: Record<string, string> = {}
              Object.keys(row).forEach((key) => {
                record[key] = String(row[key] || '').trim()
              })

              const isDisabled = parseBooleanField(record['是否停用'], false)
              const answerAll = parseBooleanField(record['是否全部回复'], false)
              const notRecommended = parseBooleanField(record['是否禁止被推荐'], false)
              payloads.push(
                normalizePayload({
                  standard_question: record['问题'] || record['standard_question'] || record['question'] || '',
                  answers: splitByDelimiter(record['机器人回答'] || record['answers']),
                  similar_questions: splitByDelimiter(record['相似问题'] || record['similar_questions']),
                  negative_questions: splitByDelimiter(record['反例问题'] || record['negative_questions']),
                  tag_id: record['tag_id'] ? Number(record['tag_id']) : undefined,
                  tag_name: record['标签'] || record['分类'] || record['tag_name'] || '',
                  is_enabled: isDisabled !== undefined ? !isDisabled : undefined,
                  answer_strategy: answerAll === undefined ? undefined : answerAll ? 'all' : 'random',
                  is_recommended: notRecommended === undefined ? undefined : !notRecommended,
                }),
              )
            })
            resolve(payloads)
          } catch (error) {
            reject(error)
          }
        },
        error: (error: Error) => {
          reject(new Error(`CSV parse failed: ${error.message}`))
        },
      })
    })
  }

  const parseExcelFile = async (file: File): Promise<FAQEntryPayload[]> => {
    const data = await file.arrayBuffer()
    const workbook = XLSX.read(data, { type: 'array' })
    const sheetName = workbook.SheetNames[0]
    const worksheet = workbook.Sheets[sheetName]
    const json = XLSX.utils.sheet_to_json(worksheet, {
      defval: '',
      raw: false,
    }) as Record<string, string>[]
    return json.map((row) => {
      const normalizedRow: Record<string, string> = {}
      Object.keys(row).forEach((key) => {
        const normalizedKey = key.trim()
          .replace(/\([^)]*\)/g, '')
          .trim()
        const finalKey = /[\u4e00-\u9fa5]/.test(normalizedKey) ? normalizedKey : normalizedKey.toLowerCase()
        normalizedRow[finalKey] = String(row[key] || '').trim()
      })

      const isDisabled = parseBooleanField(normalizedRow['是否停用'], false)
      const answerAll = parseBooleanField(normalizedRow['是否全部回复'], false)
      const notRecommended = parseBooleanField(normalizedRow['是否禁止被推荐'], false)
      return normalizePayload({
        standard_question: normalizedRow['问题'] || normalizedRow['standard_question'] || normalizedRow['question'] || '',
        answers: splitByDelimiter(normalizedRow['机器人回答'] || normalizedRow['answers']),
        similar_questions: splitByDelimiter(normalizedRow['相似问题'] || normalizedRow['similar_questions']),
        negative_questions: splitByDelimiter(normalizedRow['反例问题'] || normalizedRow['negative_questions']),
        tag_id: normalizedRow['tag_id'] ? Number(normalizedRow['tag_id']) : undefined,
        tag_name: normalizedRow['标签'] || normalizedRow['分类'] || normalizedRow['tag_name'] || '',
        is_enabled: isDisabled !== undefined ? !isDisabled : undefined,
        answer_strategy: answerAll === undefined ? undefined : answerAll ? 'all' : 'random',
        is_recommended: notRecommended === undefined ? undefined : !notRecommended,
      })
    })
  }

  let cancelImportPoll: (() => void) | undefined
  let closeProgressTimer: ReturnType<typeof setTimeout> | undefined
  let importGeneration = 0

  const getImportGeneration = () => importGeneration

  const stopPolling = () => {
    importGeneration++
    cancelImportPoll?.()
    cancelImportPoll = undefined
    clearTimeout(closeProgressTimer)
    closeProgressTimer = undefined
  }

  const getStorageKey = () => `faq_import_task_${getKbId()}`
  const getLastCompletedTaskKey = () => `faq_import_last_completed_${getKbId()}`

  const saveTaskIdToStorage = (taskId: string) => {
    if (!getKbId()) return
    try {
      storage?.setItem(getStorageKey(), taskId)
    } catch (error) {
      console.error('Failed to save taskId to localStorage:', error)
    }
  }

  const getTaskIdFromStorage = (): string | null => {
    if (!getKbId()) return null
    try {
      return storage?.getItem(getStorageKey()) ?? null
    } catch (error) {
      console.error('Failed to get taskId from localStorage:', error)
      return null
    }
  }

  const clearTaskIdFromStorage = () => {
    if (!getKbId()) return
    try {
      storage?.removeItem(getStorageKey())
    } catch (error) {
      console.error('Failed to clear taskId from localStorage:', error)
    }
  }

  const saveLastCompletedTaskId = (taskId: string) => {
    if (!getKbId()) return
    try {
      storage?.setItem(getLastCompletedTaskKey(), taskId)
    } catch (error) {
      console.error('Failed to save last completed taskId:', error)
    }
  }

  const getLastCompletedTaskId = (): string | null => {
    if (!getKbId()) return null
    try {
      return storage?.getItem(getLastCompletedTaskKey()) ?? null
    } catch {
      return null
    }
  }

  const loadImportResult = async () => {
    if (!getKbId()) return
    const lastTaskId = getLastCompletedTaskId()
    if (!lastTaskId) {
      importResult.value = null
      return
    }
    try {
      const res: any = await api.getFAQImportProgress(lastTaskId)
      const data = res?.data
      if (data && data.status === 'completed') {
        if (data.display_status === 'close') {
          importResult.value = null
          return
        }
        importResult.value = {
          total_entries: data.total,
          success_count: data.success_count || 0,
          failed_count: data.failed_count || 0,
          skipped_count: data.skipped_count || 0,
          partial_failed_count: data.partial_failed_count || 0,
          merged_count: data.merged_count || 0,
          added_count: data.added_count || 0,
          message: data.message || '',
          import_mode: data.import_mode || 'append',
          imported_at: data.imported_at,
          task_id: data.task_id,
          failed_entries_url: data.failed_entries_url,
          success_entries: data.success_entries,
          display_status: data.display_status || 'open',
          processing_time: data.processing_time || 0,
        }
      } else {
        importResult.value = null
      }
    } catch (error) {
      console.error('Failed to load FAQ import result:', error)
      importResult.value = null
    }
  }

  const handleCloseProgress = () => {
    stopPolling()
    importState.taskId = null
    importState.taskStatus = null
    clearTaskIdFromStorage()
  }

  const handleCancelImport = () => {
    stopPolling()
    importState.importing = false
    importState.taskId = null
    importState.taskStatus = null
    importVisible.value = false
  }

  const startPolling = (taskId: string) => {
    stopPolling()
    saveTaskIdToStorage(taskId)
    let lastProcessed = 0

    cancelImportPoll = pollTaskProgress(3000, async current => {
      const res: any = await api.getFAQImportProgress(taskId)
      if (!current()) return
      const progressData = res?.data
      if (!progressData?.status) throw new Error('Missing task status')
      if (progressData.status === 'expired') throw new Error('Task expired')

      let status = progressData.status
      if (status === 'processing') status = 'running'
      else if (status === 'completed') status = 'success'

      const progress = progressData.progress || 0
      const total = progressData.total || 0
      const processed = progressData.processed || 0
      const error = progressData.error || ''
      const msg = progressData.message || ''

      importState.taskStatus = {
        status,
        progress,
        total,
        processed,
        message: msg,
        error,
      }

      if (status !== 'success' && status !== 'failed' && processed > lastProcessed) {
        lastProcessed = processed
        await loadEntries()
        if (!current()) return
        await loadTags(true)
      }

      if (status === 'success' || status === 'failed') {
        stopPolling()
        const generation = importGeneration
        if (status === 'success') {
          if (importState.taskId) {
            saveLastCompletedTaskId(importState.taskId)
          }
          const allEntriesFailed = progressData.total > 0 && progressData.failed_count === progressData.total
          const parts = [
            t('faqManager.import.importDone'),
            `${t('faqManager.import.totalData')}: ${progressData.total}`,
            `${t('faqManager.import.success')}: ${progressData.success_count}`,
            `${t('faqManager.import.failed')}: ${progressData.failed_count}`,
          ]
          if (progressData.merged_count > 0) {
            parts.push(`${t('faqManager.import.added')}: ${progressData.added_count ?? 0}`)
            parts.push(`${t('faqManager.import.merged')}: ${progressData.merged_count}`)
          }
          if (progressData.partial_failed_count > 0) {
            parts.push(`${t('faqManager.import.partialFailed')}: ${progressData.partial_failed_count}`)
          }
          const summary = parts.join(' / ')
          if (allEntriesFailed) {
            message.error(summary)
          } else if (progressData.failed_count > 0 || progressData.partial_failed_count > 0) {
            message.warning(summary)
          } else {
            message.success(summary)
          }
          resetFiltersAfterImport()
          await loadEntries()
          if (generation !== importGeneration) return
          await loadTags(true)
          if (generation !== importGeneration) return
          await loadImportResult()
          if (generation !== importGeneration) return
          closeProgressTimer = setTimeout(() => {
            if (importState.taskStatus?.status === 'success') {
              handleCloseProgress()
            }
          }, 3000)
        } else {
          message.error(error || t('common.operationFailed'))
        }
      }
    }, expired => {
      if (expired) handleCloseProgress()
      else handleCancelImport()
      importState.importing = false
      message.warning(t('knowledgeBase.taskProgressUnavailable'))
    })
  }

  const restoreImportTask = async () => {
    if (!getKbId()) return
    const generation = importGeneration
    const savedTaskId = getTaskIdFromStorage()
    if (!savedTaskId) return

    try {
      const res: any = await api.getFAQImportProgress(savedTaskId)
      if (generation !== importGeneration) return
      const progressData = res?.data

      if (progressData) {
        let status = progressData.status
        if (status === 'processing') status = 'running'
        else if (status === 'completed') status = 'success'

        importState.taskId = savedTaskId
        importState.taskStatus = {
          status,
          progress: progressData.progress || 0,
          total: progressData.total || 0,
          processed: progressData.processed || 0,
          message: progressData.message || '',
          error: progressData.error || '',
        }

        if (status === 'pending' || status === 'running') {
          startPolling(savedTaskId)
        } else {
          clearTaskIdFromStorage()
        }
      } else {
        clearTaskIdFromStorage()
      }
    } catch (error: any) {
      if (generation !== importGeneration) return
      console.error('Failed to restore import task:', error)
      if ([404, 410].includes(error?.$httpStatus ?? error?.response?.status ?? error?.status) || error?.message?.includes('not found')) {
        clearTaskIdFromStorage()
      }
    }
  }

  const openImportDialog = () => {
    if (importState.taskStatus?.status === 'running' || importState.taskStatus?.status === 'pending') {
      message.warning(t('faqManager.import.importInProgress'))
      return
    }
    stopPolling()
    importVisible.value = true
    importState.file = null
    importState.preview = []
    importState.mode = 'append'
    importState.importing = false
  }

  const processFile = async (file: File) => {
    importState.file = file
    try {
      let parsed: FAQEntryPayload[] = []
      if (file.name.endsWith('.json')) {
        parsed = await parseJSONFile(file)
      } else if (file.name.endsWith('.csv')) {
        parsed = await parseCSVFile(file)
      } else if (file.name.endsWith('.xlsx') || file.name.endsWith('.xls')) {
        parsed = await parseExcelFile(file)
      } else {
        message.warning(t('knowledgeEditor.faqImport.unsupportedFormat'))
        importState.preview = []
        return
      }
      importState.preview = parsed
    } catch (error: any) {
      message.error(error?.message || t('knowledgeEditor.faqImport.parseFailed'))
      importState.preview = []
    }
  }

  const handleFileChange = async (event: Event) => {
    const target = event.target as HTMLInputElement
    const file = target.files?.[0]
    if (!file) return
    await processFile(file)
  }

  const handleFileDrop = async (event: DragEvent) => {
    const file = event.dataTransfer?.files[0]
    if (!file) return
    await processFile(file)
  }

  const closeImportResult = async () => {
    importResultExpanded.value = false
    const kbId = getKbId()
    if (!kbId) return
    try {
      await api.updateFAQImportResultDisplayStatus(kbId, 'close')
      if (importResult.value) {
        importResult.value.display_status = 'close'
      }
    } catch (error) {
      console.error('Failed to close import result:', error)
    }
  }

  const downloadFailedEntries = () => {
    if (!importResult.value?.failed_entries_url) {
      message.warning(t('faqManager.import.noFailedRecords'))
      return
    }
    openUrl?.(importResult.value.failed_entries_url, '_blank')
  }

  const formatImportTime = (timeStr?: string) => {
    if (!timeStr) return ''
    try {
      const date = new Date(timeStr)
      return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')} ${String(date.getHours()).padStart(2, '0')}:${String(date.getMinutes()).padStart(2, '0')}`
    } catch {
      return timeStr
    }
  }

  const handleImport = async () => {
    if (!importState.file || !importState.preview.length) {
      message.warning(t('knowledgeEditor.faqImport.selectFile'))
      return
    }

    if (importState.taskStatus?.status === 'success' || importState.taskStatus?.status === 'failed') {
      if (importState.taskStatus.status === 'success') {
        handleCancelImport()
      } else {
        importState.taskId = null
        importState.taskStatus = null
        importState.importing = false
      }
      return
    }

    stopPolling()
    const generation = importGeneration
    importState.importing = true
    try {
      const res: any = await api.upsertFAQEntries(getKbId(), {
        entries: importState.preview,
        mode: importState.mode,
      })

      if (generation !== importGeneration) return
      const taskId = res?.data?.task_id
      if (taskId) {
        importState.taskId = taskId
        importState.taskStatus = {
          status: 'pending',
          progress: 0,
          total: importState.preview.length,
          processed: 0,
          message: t('faqManager.import.progressHint'),
        }
        startPolling(taskId)
        importVisible.value = false
        importState.file = null
        importState.preview = []
        importState.importing = false
      } else {
        message.success(t('knowledgeEditor.faqImport.importSuccess'))
        importVisible.value = false
        await loadEntries()
        importState.importing = false
      }
    } catch (error: any) {
      if (generation !== importGeneration) return
      message.error(error?.message || t('common.operationFailed'))
      importState.importing = false
      stopPolling()
    }
  }

  const downloadExampleOptions = computed(() => [
    { content: t('knowledgeEditor.faqImport.downloadExampleJSON'), value: 'json' },
    { content: t('knowledgeEditor.faqImport.downloadExampleCSV'), value: 'csv' },
    { content: t('knowledgeEditor.faqImport.downloadExampleExcel'), value: 'excel' },
  ])

  const downloadBlob = (blob: Blob, filename: string) => {
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = filename
    document.body.appendChild(link)
    link.click()
    document.body.removeChild(link)
    URL.revokeObjectURL(url)
  }

  const handleDownloadExample = (data: { value: string }) => {
    switch (data.value) {
      case 'json': {
        const jsonStr = JSON.stringify(exampleData, null, 2)
        downloadBlob(new Blob([jsonStr], { type: 'application/json;charset=utf-8' }), 'faq_example.json')
        break
      }
      case 'csv': {
        const headers = ['标签(必填)', '问题(必填)', '相似问题(选填-多个用##分隔)', '反例问题(选填-多个用##分隔)', '机器人回答(必填-多个用##分隔)', '是否全部回复(选填-默认FALSE)', '是否停用(选填-默认FALSE)', '是否禁止被推荐(选填-默认False 可被推荐)']
        const rows = exampleData.map((item) => [
          item.tag_name || '',
          item.standard_question,
          item.similar_questions.join('##'),
          item.negative_questions.join('##'),
          item.answers.join('##'),
          'FALSE',
          'FALSE',
          'FALSE',
        ])
        const csvContent = [
          headers.join('\t'),
          ...rows.map((row) => row.map((cell) => {
            if (cell.includes('\t') || cell.includes('\n') || cell.includes('"')) {
              return `"${cell.replace(/"/g, '""')}"`
            }
            return cell
          }).join('\t')),
        ].join('\n')
        downloadBlob(new Blob(['\ufeff' + csvContent], { type: 'text/csv;charset=utf-8' }), 'faq_example.csv')
        break
      }
      case 'excel': {
        const worksheet = XLSX.utils.json_to_sheet(
          exampleData.map((item) => ({
            '标签(必填)': item.tag_name || '',
            '问题(必填)': item.standard_question,
            '相似问题(选填-多个用##分隔)': item.similar_questions.join('##'),
            '反例问题(选填-多个用##分隔)': item.negative_questions.join('##'),
            '机器人回答(必填-多个用##分隔)': item.answers.join('##'),
            '是否全部回复(选填-默认FALSE)': 'FALSE',
            '是否停用(选填-默认FALSE)': 'FALSE',
            '是否禁止被推荐(选填-默认False 可被推荐)': 'FALSE',
          })),
        )
        const workbook = XLSX.utils.book_new()
        XLSX.utils.book_append_sheet(workbook, worksheet, 'FAQ')
        XLSX.writeFile(workbook, 'faq_example.xlsx')
        break
      }
    }
  }

  const exportLoading = ref(false)
  const handleExportFAQ = async (format: 'csv' | 'json') => {
    const kbId = getKbId()
    if (!kbId) {
      message.warning(t('knowledgeBase.selectKnowledgeBase'))
      return
    }

    exportLoading.value = true
    try {
      const blob = await api.exportFAQEntries(kbId, format)
      downloadBlob(blob, `faq_export_${new Date().toISOString().slice(0, 10)}.${format}`)
      message.success(t('knowledgeEditor.faqExport.exportSuccess'))
    } catch (error: any) {
      console.error('Export failed:', error)
      message.error(t('knowledgeEditor.faqExport.exportFailed'))
    } finally {
      exportLoading.value = false
    }
  }
  const handleExportCSV = () => handleExportFAQ('csv')
  const handleExportJSON = () => handleExportFAQ('json')

  const resetImportForKbSwitch = () => {
    stopPolling()
    importState.taskId = null
    importState.taskStatus = null
    importState.importing = false
    return importGeneration
  }

  return {
    importVisible,
    fileInputRef,
    importState,
    importResult,
    importResultExpanded,
    showImportResultBadge,
    isImportInProgress,
    importResultBadge,
    importResultSummary,
    importProgressIcon,
    importProgressText,
    openImportDialog,
    processFile,
    handleFileChange,
    handleFileDrop,
    stopPolling,
    handleCancelImport,
    restoreImportTask,
    loadImportResult,
    closeImportResult,
    downloadFailedEntries,
    formatImportTime,
    handleImport,
    downloadExampleOptions,
    handleDownloadExample,
    exportLoading,
    handleExportCSV,
    handleExportJSON,
    resetImportForKbSwitch,
    getImportGeneration,
  }
}
