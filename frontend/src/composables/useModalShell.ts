import { nextTick, onBeforeUnmount, onMounted, watch } from 'vue'
import { DialogPlugin } from 'tdesign-vue-next'
import { useI18n } from 'vue-i18n'
import { registerUnsavedChanges } from '@/utils/unsavedChanges'

/**
 * 全屏"设置类"弹窗（Settings / AgentEditor / OrganizationSettings / KnowledgeBaseEditor）
 * 共用的壳层交互：
 *   - Esc 关闭（当有 TDesign 弹窗 / 抽屉 / 弹层叠在上面时不响应，让它们先关）
 *   - 遮罩点击关闭
 *   - 有未保存更改时先弹二次确认
 *
 * 用法：
 *   const shell = useModalShell({
 *     visible: () => props.visible,
 *     close: () => emit('update:visible', false),
 *     snapshot: () => formData.value,   // 可选：参与 dirty 比较的数据
 *   })
 *   // 数据加载完成 / 保存成功后：shell.markClean()
 *   // 模板：@click.self="shell.requestClose"，关闭按钮 @click="shell.requestClose"
 */
export interface ModalShellOptions {
  visible: () => boolean
  close: () => void
  /** 参与 dirty 比较的数据；不传则不做未保存提示 */
  snapshot?: () => unknown
  /** 加载期间表单不可编辑，初始化赋值不算未保存修改 */
  loading?: () => boolean
  /** 返回 true 时跳过 Esc（例如组件内部自绘的弹层正打开） */
  ignoreEscape?: () => boolean
}

function serialize(value: unknown): string {
  try {
    return JSON.stringify(value ?? null)
  } catch {
    return ''
  }
}

/** 页面上是否有 TDesign 的弹窗 / 抽屉 / 弹层处于打开状态 */
function hasOpenTDesignOverlay(): boolean {
  if (typeof document === 'undefined') return false
  return Array.from(document.querySelectorAll<HTMLElement>('.t-dialog__ctx, .t-drawer--open, .t-popup'))
    .some(el => el.style.display !== 'none' && el.getClientRects().length > 0)
}

type Shell = { trigger: HTMLElement | null; escape: () => void }
const stack: Shell[] = []
// TDesign can remove a dialog at document level before the event reaches window.
const escapeOwners = new WeakMap<KeyboardEvent, Shell>()
function captureEscape(event: KeyboardEvent) {
  const top = stack.at(-1)
  if (top && event.key === 'Escape' && !event.repeat && !event.isComposing && !hasOpenTDesignOverlay()) {
    escapeOwners.set(event, top)
  }
}
function handleEscape(event: KeyboardEvent) {
  const owner = escapeOwners.get(event)
  if (owner && owner === stack.at(-1) && !event.defaultPrevented) owner.escape()
}

export function useModalShell(options: ModalShellOptions) {
  const { t } = useI18n()
  let cleanSnapshot = serialize(options.snapshot?.())
  let confirming = false

  const markClean = () => {
    cleanSnapshot = serialize(options.snapshot?.())
  }

  const isDirty = () => {
    if (!options.snapshot || options.loading?.()) return false
    return serialize(options.snapshot()) !== cleanSnapshot
  }

  // Template handlers pass the DOM event as the first argument, so only call
  // afterClose when it really is a callback.
  const requestClose = (afterClose?: unknown) => {
    if (!options.visible() || confirming) return
    const close = () => {
      options.close()
      if (typeof afterClose === 'function') afterClose()
    }
    if (!isDirty()) {
      close()
      return
    }
    confirming = true
    const dialog = DialogPlugin.confirm({
      header: t('common.unsavedChanges.title'),
      body: t('common.unsavedChanges.body'),
      theme: 'warning',
      confirmBtn: { content: t('common.unsavedChanges.discard'), theme: 'danger' },
      cancelBtn: t('common.unsavedChanges.keepEditing'),
      onConfirm: () => {
        confirming = false
        dialog.destroy()
        close()
      },
      onClose: () => {
        confirming = false
        dialog.destroy()
      },
    })
  }

  const shell: Shell = {
    trigger: null,
    escape() {
      if (!options.ignoreEscape?.()) requestClose()
    },
  }
  function leave() {
    const index = stack.indexOf(shell)
    if (index < 0) return
    const trigger = shell.trigger
    shell.trigger = null
    stack.splice(index, 1)
    if (!stack.length) {
      window.removeEventListener('keydown', captureEscape, true)
      window.removeEventListener('keydown', handleEscape)
    }
    if (index !== stack.length) return
    const parent = stack.at(-1)
    void nextTick(() => {
      if (trigger?.isConnected && stack.at(-1) === parent) trigger.focus({ preventScroll: true })
    })
  }
  watch(options.visible, visible => {
    if (!visible) return leave()
    if (typeof window === 'undefined') return
    shell.trigger = typeof document !== 'undefined' && document.activeElement instanceof HTMLElement
      ? document.activeElement : null
    if (!stack.length) {
      window.addEventListener('keydown', captureEscape, true)
      window.addEventListener('keydown', handleEscape)
    }
    stack.push(shell)
  }, { immediate: true, flush: 'sync' })

  let unregister: (() => void) | null = null
  onMounted(() => {
    unregister = registerUnsavedChanges(() => options.visible() && isDirty())
  })
  onBeforeUnmount(() => {
    leave()
    unregister?.()
  })

  return { requestClose, markClean, isDirty }
}
