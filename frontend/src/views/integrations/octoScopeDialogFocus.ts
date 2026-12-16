import { ref, watch } from 'vue'

// TDesign handles Esc and stacked popups, but blurs the launcher as soon as it opens.
export function useScopeDialogFocus(isOpen: () => boolean) {
  const form = ref<HTMLElement>()
  let launcher: HTMLElement | null = null
  watch(isOpen, open => {
    if (open && typeof document !== 'undefined') launcher = document.activeElement as HTMLElement | null
  }, { flush: 'sync' })

  function opened() {
    if (!isOpen() || !form.value || document.activeElement !== document.body) return
    const first = form.value.querySelector<HTMLElement>('input:enabled, button:enabled')
    ;(first || form.value).focus({ preventScroll: true })
  }

  function closed() {
    if (isOpen()) return
    if (launcher?.isConnected && document.activeElement === document.body) launcher.focus({ preventScroll: true })
    launcher = null
  }

  return { form, opened, closed }
}
