// A hung request must not keep the UI locked or publish a late result.
export function pollTaskProgress(
  intervalMs: number,
  tick: (current: () => boolean) => Promise<void>,
  unavailable: (expired: boolean) => void,
) {
  let inFlight = false
  let active = true
  let errors = 0
  const current = () => active
  const timer = setInterval(async () => {
    if (!active || inFlight) return
    inFlight = true
    try {
      await tick(current)
      errors = 0
    } catch (error: any) {
      const status = error?.$httpStatus ?? error?.response?.status ?? error?.status
      const expired = status === 404 || status === 410 || /not found|expired/i.test(error?.message ?? '')
      errors++
      if (expired || errors >= 3) fail(expired)
    } finally {
      inFlight = false
    }
  }, intervalMs)
  const deadline = setTimeout(fail, 30 * 60_000)
  function stop() {
    active = false
    clearInterval(timer)
    clearTimeout(deadline)
  }
  function fail(expired = false) {
    if (!active) return
    stop()
    unavailable(expired)
  }
  return stop
}
