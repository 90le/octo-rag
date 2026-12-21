import { onBeforeUnmount } from 'vue'

// Keep unrelated requests independent. An older response must not clear a
// newer request's loading state or update a view that has left the workspace.
export function useOpsRequests() {
  const versions = new Map<string, number>()
  let mounted = true

  function begin(channel: string) {
    const version = (versions.get(channel) ?? 0) + 1
    versions.set(channel, version)
    return () => mounted && versions.get(channel) === version
  }

  onBeforeUnmount(() => {
    mounted = false
    versions.clear()
  })

  return { begin, active: () => mounted }
}
