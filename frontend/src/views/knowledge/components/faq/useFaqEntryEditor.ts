import { computed, reactive, ref } from 'vue'
import type { FormInstanceFunctions, FormRules } from 'tdesign-vue-next'
import type { FAQEntry, FAQEntryPayload } from './types'

export interface FaqEntryEditorDeps {
  getKbId: () => string
  t: (key: string, params?: Record<string, unknown>) => string
  message: {
    error: (msg: string) => void
    success: (msg: string) => void
  }
  confirmDelete: (opts: { body: string; onConfirm: () => Promise<void> }) => void
  api: {
    createFAQEntry: (kbId: string, payload: FAQEntryPayload) => Promise<any>
    updateFAQEntry: (kbId: string, entryId: number, payload: FAQEntryPayload) => Promise<any>
    deleteFAQEntries: (kbId: string, ids: number[]) => Promise<any>
  }
  loadEntries: (append?: boolean) => Promise<void>
}

export function useFaqEntryEditor(deps: FaqEntryEditorDeps) {
  const { getKbId, t, message, confirmDelete, api, loadEntries } = deps

  const editorVisible = ref(false)
  const editorMode = ref<'create' | 'edit'>('create')
  const currentEntryId = ref<number | null>(null)
  const editorForm = reactive<FAQEntryPayload>({
    standard_question: '',
    similar_questions: [],
    negative_questions: [],
    answers: [],
    tag_id: undefined,
  })
  const editorFormRef = ref<FormInstanceFunctions>()
  const savingEntry = ref(false)

  const answerInput = ref('')
  const similarInput = ref('')
  const negativeInput = ref('')

  const faqAnswerSelection = computed(() => ({
    field: t('knowledgeEditor.faq.answers'),
    text: JSON.stringify({
      standard_question: editorForm.standard_question,
      draft_answer: answerInput.value,
      existing_answers: editorForm.answers,
    }, null, 2),
  }))

  const faqAssistantSelection = computed(() => ({
    field: t('knowledgeEditor.faq.similarQuestions'),
    text: JSON.stringify({
      standard_question: editorForm.standard_question,
      existing_similar_questions: [...editorForm.similar_questions, similarInput.value].filter(Boolean),
      negative_questions: [...editorForm.negative_questions, negativeInput.value].filter(Boolean),
      answers: [...editorForm.answers, answerInput.value].filter(Boolean),
    }, null, 2),
  }))

  const editorRules: FormRules<FAQEntryPayload> = {
    standard_question: [
      { required: true, message: t('knowledgeEditor.messages.nameRequired') },
    ],
    answers: [
      {
        validator: (val: string[]) => Array.isArray(val) && val.length > 0,
        message: t('knowledgeEditor.faq.answerRequired'),
      },
    ],
  }

  const resetEditorForm = () => {
    editorForm.standard_question = ''
    editorForm.similar_questions = []
    editorForm.negative_questions = []
    editorForm.answers = []
    editorForm.tag_id = undefined
    answerInput.value = ''
    similarInput.value = ''
    negativeInput.value = ''
  }

  const openEditor = (entry?: FAQEntry) => {
    if (entry) {
      editorMode.value = 'edit'
      currentEntryId.value = entry.id
      editorForm.standard_question = entry.standard_question
      editorForm.similar_questions = [...(entry.similar_questions || [])]
      editorForm.negative_questions = [...(entry.negative_questions || [])]
      editorForm.answers = [...(entry.answers || [])]
      editorForm.tag_id = entry.tag_id || undefined
    } else {
      editorMode.value = 'create'
      currentEntryId.value = null
      resetEditorForm()
    }
    answerInput.value = ''
    similarInput.value = ''
    negativeInput.value = ''
    editorVisible.value = true
  }

  const handleEditorClose = () => {
    resetEditorForm()
    answerInput.value = ''
    similarInput.value = ''
    negativeInput.value = ''
    editorFormRef.value?.clearValidate?.()
  }

  const addAnswer = () => {
    const trimmed = answerInput.value.trim()
    if (trimmed && editorForm.answers.length < 5 && !editorForm.answers.includes(trimmed)) {
      editorForm.answers.push(trimmed)
      answerInput.value = ''
    }
  }

  const removeAnswer = (index: number) => {
    editorForm.answers.splice(index, 1)
  }

  const addSimilar = () => {
    const trimmed = similarInput.value.trim()
    if (trimmed && editorForm.similar_questions.length < 10 && !editorForm.similar_questions.includes(trimmed)) {
      editorForm.similar_questions.push(trimmed)
      similarInput.value = ''
    }
  }

  const removeSimilar = (index: number) => {
    editorForm.similar_questions.splice(index, 1)
  }

  const addNegative = () => {
    const trimmed = negativeInput.value.trim()
    if (trimmed && editorForm.negative_questions.length < 10 && !editorForm.negative_questions.includes(trimmed)) {
      editorForm.negative_questions.push(trimmed)
      negativeInput.value = ''
    }
  }

  const removeNegative = (index: number) => {
    editorForm.negative_questions.splice(index, 1)
  }

  const handleSubmitEntry = async () => {
    if (!editorFormRef.value) return
    const result = await editorFormRef.value.validate?.()
    if (result !== true) return

    const kbId = getKbId()
    savingEntry.value = true
    try {
      const payload: FAQEntryPayload = {
        standard_question: editorForm.standard_question,
        similar_questions: [...editorForm.similar_questions],
        negative_questions: [...editorForm.negative_questions],
        answers: [...editorForm.answers],
        tag_id: editorForm.tag_id || undefined,
      }
      if (editorMode.value === 'create') {
        await api.createFAQEntry(kbId, payload)
        message.success(t('knowledgeEditor.messages.createSuccess'))
      } else if (currentEntryId.value) {
        await api.updateFAQEntry(kbId, currentEntryId.value, payload)
        message.success(t('knowledgeEditor.messages.updateSuccess'))
      }
      editorVisible.value = false
      await loadEntries()
    } catch (error: any) {
      message.error(error?.message || t('common.operationFailed'))
    } finally {
      savingEntry.value = false
    }
  }

  const handleMenuEdit = (entry: FAQEntry) => {
    entry.showMore = false
    openEditor(entry)
  }

  const handleMenuDelete = (entry: FAQEntry) => {
    entry.showMore = false
    confirmDelete({
      body: t('knowledgeEditor.faq.confirmDelete'),
      onConfirm: async () => {
        try {
          await api.deleteFAQEntries(getKbId(), [entry.id])
          message.success(t('knowledgeEditor.faqImport.deleteSuccess'))
          await loadEntries()
        } catch (error: any) {
          message.error(error?.message || t('common.operationFailed'))
        }
      },
    })
  }

  return {
    editorVisible,
    editorMode,
    editorForm,
    editorFormRef,
    savingEntry,
    answerInput,
    similarInput,
    negativeInput,
    faqAnswerSelection,
    faqAssistantSelection,
    editorRules,
    openEditor,
    handleEditorClose,
    addAnswer,
    removeAnswer,
    addSimilar,
    removeSimilar,
    addNegative,
    removeNegative,
    handleSubmitEntry,
    handleMenuEdit,
    handleMenuDelete,
  }
}
