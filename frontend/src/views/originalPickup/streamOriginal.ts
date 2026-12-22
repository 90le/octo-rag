import { sha256 } from '@noble/hashes/sha2.js'
import { bytesToHex } from '@noble/hashes/utils.js'

export interface Pickup {
  name: string
  size: number
  sha256: string
  expires_at: string
  delivery_state: 'sent' | 'unknown'
  pickup_state: 'pending' | 'partial' | 'streamed' | 'confirmed'
}

interface Target {
  write(data: Uint8Array<ArrayBuffer>): Promise<void>
  abort(): Promise<void>
  close(): Promise<void>
}

export function checkPickup(p: Pickup): boolean {
  return typeof p?.name === 'string' && !!p.name && Number.isSafeInteger(p.size) && p.size > 0 &&
    typeof p.sha256 === 'string' && /^[a-f0-9]{64}$/.test(p.sha256) &&
    typeof p.expires_at === 'string' && Number.isFinite(Date.parse(p.expires_at)) &&
    ['sent', 'unknown'].includes(p.delivery_state) && ['pending', 'partial', 'streamed', 'confirmed'].includes(p.pickup_state)
}

export class Unavailable extends Error {}
export class InvalidFile extends Error {}

// Resume once on a broken response stream, retaining only the hash state
// and the number of bytes already written to the same temporary file.
export async function streamOriginal(
  file: Pickup,
  target: Target,
  request: (headers: Record<string, string>) => Promise<Response>,
  signal: AbortSignal,
  progress: (offset: number) => void,
  onClosing?: () => void,
) {
  const hash = sha256.create()
  const etag = '"' + file.sha256 + '"'
  let offset = 0
  try {
    if (!checkPickup(file)) throw new InvalidFile()
    for (let attempt = 0; attempt < 2; attempt++) {
      signal.throwIfAborted()
      const response = await request(offset ? { Range: 'bytes=' + offset + '-', 'If-Range': etag } : {})
      const headers = response.headers
      const range = 'bytes ' + offset + '-' + (file.size - 1) + '/' + file.size
      if (!response.body || response.status !== (offset ? 206 : 200) ||
        headers.get('etag') !== etag || headers.get('content-length') !== String(file.size - offset) ||
        (offset && headers.get('content-range') !== range) ||
        (headers.get('content-encoding') && headers.get('content-encoding') !== 'identity')) {
        await response.body?.cancel().catch(() => {})
        throw new InvalidFile()
      }
      const reader = response.body.getReader()
      try {
        while (true) {
          signal.throwIfAborted()
          let item: ReadableStreamReadResult<Uint8Array>
          try {
            item = await reader.read()
          } catch (error) {
            if (!attempt && !signal.aborted && offset < file.size) break
            throw error
          }
          if (item.done) break
          signal.throwIfAborted()
          if (offset + item.value.length > file.size) throw new InvalidFile()
          // Some DOM typings allow a shared backing store for read chunks,
          // but the file writer only accepts a non-shared BufferSource.
          await target.write(new Uint8Array(item.value))
          hash.update(item.value)
          offset += item.value.length
          progress(offset)
        }
      } finally {
        await reader.cancel().catch(() => {})
        reader.releaseLock()
      }
      if (offset === file.size) break
    }
    signal.throwIfAborted()
    if (offset !== file.size || bytesToHex(hash.digest()) !== file.sha256) throw new InvalidFile()
    onClosing?.()
    await target.close()
  } catch (error) {
    await target.abort().catch(() => {})
    throw error
  } finally {
    hash.destroy()
  }
}

// The HTTP response can finish before the server persists both ranges.
// Only 409 authorizes an automatic retry. Never repeat the file transfer.
export async function confirmReceipt(
  send: () => Promise<Response>,
  signal: AbortSignal,
  wait: () => Promise<void> = () => new Promise(resolve => setTimeout(resolve, 1000)),
) {
  for (let attempt = 0; attempt <= 5; attempt++) {
    signal.throwIfAborted()
    const response = await send()
    signal.throwIfAborted()
    if (response.status === 204) return
    if (response.status !== 409 || attempt === 5) throw new Error('unconfirmed')
    await response.body?.cancel()
    await wait()
  }
}
