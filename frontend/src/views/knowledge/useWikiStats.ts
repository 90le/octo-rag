import { shallowRef, watch } from 'vue'
import type { WikiStats } from '@/api/wiki'

// The KB header stays mounted across document, reader and graph tabs.
// Keep requests and timers local to this viewer and the selected KB.
export function useWikiStats(
  currentKB: () => string,
  read: (id: string, signal: AbortSignal) => Promise<WikiStats>,
  viewer: () => string = () => '',
) {
  const stats = shallowRef<WikiStats | null>(null)
  let refresh: (() => void) | undefined
  let scheduleProbes: (() => void) | undefined

  watch([currentKB, viewer], ([id], _, onCleanup) => {
    stats.value = null
    if (!id) return
    const controller = new AbortController()
    const { signal } = controller
    let timer: ReturnType<typeof setTimeout> | undefined
    let probes: ReturnType<typeof setTimeout>[] = []
    let loading = false
    let refreshPending = false
    const clearProbes = () => {
      probes.forEach(handle => clearTimeout(handle))
      probes = []
    }

    async function fetchStats(manual = false) {
      if (signal.aborted) return
      if (loading) {
        // A retry or edit may have committed after the in-flight read started.
        if (manual) refreshPending = true
        return
      }
      clearTimeout(timer)
      loading = true
      try {
        const result = await read(id, signal)
        if (!signal.aborted && currentKB() === id && result) stats.value = result
      } catch (error) {
        if (!signal.aborted && [401, 403, 404].includes((error as { status?: number })?.status ?? 0)) {
          stats.value = null
          clearProbes()
          controller.abort()
        }
        // Keep the last valid snapshot. An active queue must survive a failed poll.
      } finally {
        loading = false
        if (!signal.aborted && currentKB() === id) {
          if (refreshPending) {
            refreshPending = false
            void fetchStats()
          } else if (stats.value && (stats.value.is_active || stats.value.pending_tasks > 0)) {
            clearProbes()
            timer = setTimeout(fetchStats, 5000)
          }
        }
      }
    }

    refresh = () => { void fetchStats(true) }
    scheduleProbes = () => {
      // Upload and reparse may return before a Wiki task has been enqueued.
      clearProbes()
      probes = [500, 2000, 5000, 10000].map(delay => setTimeout(fetchStats, delay))
    }
    onCleanup(() => {
      controller.abort()
      clearTimeout(timer)
      clearProbes()
      refresh = scheduleProbes = undefined
    })
    void fetchStats()
  }, { immediate: true, flush: 'sync' })

  return {
    stats,
    fetchWikiStatusOnce: () => refresh?.(),
    scheduleWikiStatusProbes: () => scheduleProbes?.(),
  }
}
