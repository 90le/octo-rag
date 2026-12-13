import { watch, type Ref } from 'vue'

/** Bind each terminal/desktop instance to its original session. A synchronous
 * revocation also catches a same-tick A → B → A route change before Vue has
 * replaced the DOM. Aborting a ticket is best effort, so recheck after await. */
export function useSandboxConnection(
  sessionId: Ref<string>, canUseRuntime: (id: string) => boolean, dispose: () => void,
) {
  const id = sessionId.value
  const controller = new AbortController()
  const current = () => !controller.signal.aborted && !!id && id === sessionId.value && canUseRuntime(id)
  watch(current, allowed => { if (!allowed) dispose() }, { flush: 'sync' })
  return { current, signal: controller.signal, cancel: () => controller.abort() }
}

export function httpStatusFromRejected(err: unknown): number | undefined {
  if (typeof err !== 'object' || err === null) return undefined
  const payload = err as {
    $httpStatus?: unknown
    status?: unknown
    response?: { status?: unknown }
  }
  if (typeof payload.$httpStatus === 'number') return payload.$httpStatus
  if (typeof payload.status === 'number') return payload.status
  if (typeof payload.response?.status === 'number') return payload.response.status
  return undefined
}
