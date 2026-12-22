const key = 'octo_original_pickup'
const valid = /^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$/i

export function validPickupId(value: unknown): value is string {
  return typeof value === 'string' && valid.test(value)
}

// Remember only this tab's opaque invitation, never an arbitrary return URL.
export function rememberPickup(id: unknown) {
  if (validPickupId(id)) sessionStorage.setItem(key, JSON.stringify({ id, until: Date.now() + 15 * 60_000 }))
}

export function takePickup(): string | undefined {
  const pending = sessionStorage.getItem(key)
  if (!pending) return
  sessionStorage.removeItem(key)
  try {
    const { id, until } = JSON.parse(pending)
    if (validPickupId(id) && Number.isSafeInteger(until) && until > Date.now()) return id
  } catch {
    // Untrusted or obsolete tab state.
  }
}
