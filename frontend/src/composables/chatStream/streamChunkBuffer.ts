export interface StreamChunkBufferOptions {
  /** Scroll callback invoked at most once per flushed frame when requested. */
  onScroll?: (force?: boolean) => void
  /** Optional custom frame scheduler (defaults to global requestAnimationFrame when present). */
  scheduleFrame?: (callback: () => void) => number
  /** Optional custom frame canceller (defaults to global cancelAnimationFrame when present). */
  cancelFrame?: (handle: number) => void
}

interface PendingDeltaEntry {
  delta: string
  apply: (mergedDelta: string) => void
}

export interface StreamChunkBuffer {
  /** Enqueue an incremental text delta; flushes synchronously when rAF is unavailable. */
  enqueue: (key: string, delta: string, apply: (mergedDelta: string) => void) => void
  /** Schedule a coalesced scroll-to-bottom for the current frame. */
  scheduleScroll: (force?: boolean) => void
  /** Immediately commit all buffered text deltas and any pending scroll. */
  flush: () => void
  /** Whether any text deltas or scroll requests are currently buffered. */
  hasPending: () => boolean
  /** Cancel any scheduled animation frame and clear buffered work. */
  dispose: () => void
}

/**
 * Coalesces high-frequency `answer` and `thinking` token deltas into at most one
 * reactive mutation and scroll per animation frame.
 *
 * When `requestAnimationFrame` is unavailable (e.g. Node `tsx --test` runs),
 * deltas and scroll requests flush synchronously so existing deterministic
 * synchronous tests pass without modification.
 */
export function createStreamChunkBuffer(options: StreamChunkBufferOptions = {}): StreamChunkBuffer {
  const pending = new Map<string, PendingDeltaEntry>()
  let rafHandle: number | null = null
  let scrollPending = false
  let scrollForce = false

  const getScheduler = () => {
    if (options.scheduleFrame) return options.scheduleFrame
    return typeof globalThis.requestAnimationFrame === 'function'
      ? (cb: () => void) => globalThis.requestAnimationFrame(cb)
      : null
  }

  const getCanceller = () => {
    if (options.cancelFrame) return options.cancelFrame
    return typeof globalThis.cancelAnimationFrame === 'function'
      ? (id: number) => globalThis.cancelAnimationFrame(id)
      : null
  }

  const cancelScheduledFrame = () => {
    if (rafHandle === null) return
    const canceller = getCanceller()
    canceller?.(rafHandle)
    rafHandle = null
  }

  const flush = () => {
    cancelScheduledFrame()
    if (pending.size > 0) {
      const entries = Array.from(pending.values())
      pending.clear()
      for (const entry of entries) {
        entry.apply(entry.delta)
      }
    }
    if (scrollPending) {
      const force = scrollForce
      scrollPending = false
      scrollForce = false
      options.onScroll?.(force)
    }
  }

  const scheduleFlush = () => {
    const scheduler = getScheduler()
    if (!scheduler) {
      flush()
      return
    }
    if (rafHandle !== null) return
    rafHandle = scheduler(() => {
      rafHandle = null
      flush()
    })
  }

  const enqueue = (key: string, delta: string, apply: (mergedDelta: string) => void) => {
    if (!delta) return
    const scheduler = getScheduler()
    if (!scheduler) {
      if (pending.size > 0) flush()
      apply(delta)
      return
    }
    const existing = pending.get(key)
    if (existing) {
      existing.delta += delta
      existing.apply = apply
    } else {
      pending.set(key, { delta, apply })
    }
    scheduleFlush()
  }

  const scheduleScroll = (force = false) => {
    const scheduler = getScheduler()
    if (!scheduler) {
      options.onScroll?.(force)
      return
    }
    scrollPending = true
    if (force) scrollForce = true
    scheduleFlush()
  }

  const hasPending = () => pending.size > 0 || scrollPending

  const dispose = () => {
    cancelScheduledFrame()
    pending.clear()
    scrollPending = false
    scrollForce = false
  }

  return {
    enqueue,
    scheduleScroll,
    flush,
    hasPending,
    dispose,
  }
}
