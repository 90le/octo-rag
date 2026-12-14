// Presentation only. Retry, approval and delivery remain domain decisions.
const phases = {
  pending: 'waiting', queued: 'waiting', scheduled: 'waiting', not_started: 'waiting',
  active: 'running', processing: 'running', running: 'running', finalizing: 'running', retrying: 'running',
  awaiting_approval: 'needs_input', waiting_user: 'needs_input',
  stalled: 'paused', paused: 'paused', partial: 'partial',
  completed: 'completed', done: 'completed', ready: 'completed', published: 'completed',
  failed: 'failed', cancelling: 'cancelling', canceled: 'cancelled', cancelled: 'cancelled',
} as const

export function taskPhase(raw: string) {
  return Object.hasOwn(phases, raw) ? phases[raw as keyof typeof phases] : 'unknown'
}

export function taskTag(raw: string) {
  switch (taskPhase(raw)) {
    case 'completed': return 'success'
    case 'failed': return 'danger'
    case 'paused':
    case 'partial':
    case 'needs_input': return 'warning'
    case 'running': return 'primary'
    default: return 'default'
  }
}

// One reader per mounted, permission-scoped view. Only coalesce an identical
// in-flight read; never cache a result or reuse a promise across A → B → A.
export function taskReader<T>() {
  let pending: { key: string; promise: Promise<T> } | undefined
  return {
    invalidate() { pending = undefined },
    read(key: string, fetch: () => Promise<T>) {
      if (pending?.key === key) return pending.promise
      const promise = fetch().finally(() => {
        if (pending?.promise === promise) pending = undefined
      })
      pending = { key, promise }
      return promise
    },
  }
}
