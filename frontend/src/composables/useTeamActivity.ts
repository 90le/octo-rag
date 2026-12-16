import { computed, onUnmounted, ref, shallowRef, watch } from 'vue'
import { controlCollaborationTask, getCollaborationStatus } from '@/api/chat/collaborationControl'
import type { CollaborationAction, CollaborationStatus, CollaborationTaskStatus } from '@/api/chat/streamTypes'
import { MAX_TAKEOVER_BYTES, sameControl, takeoverBytes, taskDetails } from '@/utils/teamActivity'

export interface TeamActivityScope {
  sessionId: string
  snapshot: CollaborationStatus
  admin: boolean
  parentDone: boolean
  expanded: boolean
}

/** One panel is keyed to one viewer, workspace, conversation and group.
 * SSE carries live activity. Read private details only while expanded and
 * resync after a state transition, not after every progress heartbeat. */
export function useTeamActivity(scope: TeamActivityScope, merge: (status: CollaborationStatus) => void) {
  const authorized = shallowRef<CollaborationStatus>()
  const busy = ref<'read' | 'write'>()
  const notice = ref('')
  const editing = shallowRef<CollaborationTaskStatus>()
  const draft = ref('')
  const size = computed(() => takeoverBytes(draft.value))
  const details = computed(() => taskDetails(scope.snapshot, authorized.value, scope.admin))
  const actionsFor = (id: string) => scope.parentDone ? [] : details.value.get(id)?.actions || []
  const canSubmit = computed(() => !!editing.value && !busy.value && size.value > 0
    && size.value <= MAX_TAKEOVER_BYTES && actionsFor(editing.value.id).includes('takeover'))
  let controller: AbortController | undefined
  let refreshTimer: ReturnType<typeof setTimeout> | undefined
  let closed = false
  let refreshAfterRequest = false

  function queueRefresh() {
    clearTimeout(refreshTimer)
    refreshTimer = setTimeout(() => { void request() }, 500)
  }

  function cancelDraft() {
    draft.value = ''
    editing.value = undefined
  }

  function startDraft(id: string) {
    if (busy.value || editing.value || !actionsFor(id).includes('takeover')) return
    editing.value = scope.snapshot.tasks.find(task => task.id === id)
  }

  function accept(snapshot: CollaborationStatus) {
    if (closed || snapshot.group_id !== scope.snapshot.group_id) return
    // A retry cannot restore a denied graph from a stale or partial read.
    if (notice.value === 'denied') {
      if (snapshot.revision < scope.snapshot.revision || (snapshot.revision === scope.snapshot.revision &&
        scope.snapshot.tasks.some(task => !snapshot.tasks.some(other => other.id === task.id &&
          other.run_id === task.run_id && other.session_id === task.session_id)))) return
      notice.value = ''
    }
    // A concurrent SSE event can be newer. The transcript reducer fences its
    // revision; taskDetails separately checks task/run/control identity.
    if (scope.expanded) authorized.value = snapshot
    if (snapshot.revision > scope.snapshot.revision) {
      // Component events and the shared message model carry public fields only.
      merge({ ...snapshot, tasks: snapshot.tasks.map(({ usage: _usage, ...task }) => task) })
    }
  }

  async function request(task?: CollaborationTaskStatus, action?: CollaborationAction) {
    if (closed || busy.value || !scope.expanded) return
    clearTimeout(refreshTimer)
    const sessionId = scope.sessionId
    const groupId = scope.snapshot.group_id
    const abort = new AbortController()
    controller = abort
    busy.value = action ? 'write' : 'read'
    if (notice.value !== 'denied') notice.value = ''
    let conflict = false
    try {
      const next = task && action
        ? await controlCollaborationTask(sessionId, groupId, task, action, draft.value, abort.signal)
        : await getCollaborationStatus(sessionId, groupId, abort.signal)
      if (closed || abort.signal.aborted) return
      if (action === 'takeover') cancelDraft()
      accept(next)
    } catch (error: unknown) {
      if (closed || abort.signal.aborted) return
      authorized.value = undefined
      const status = Number((error as { status?: number })?.status)
      if ([401, 403, 404].includes(status) || notice.value === 'denied') {
        cancelDraft()
        notice.value = 'denied'
      } else if (action && status === 409) {
        conflict = true
        cancelDraft()
      } else {
        // An interrupted response may already have changed the run. Require a
        // successful status read before enabling another action. Never replay.
        notice.value = action ? 'controlError' : 'loadError'
      }
    } finally {
      if (controller === abort) {
        controller = undefined
        busy.value = undefined
        if (refreshAfterRequest && authorized.value && authorized.value.revision < scope.snapshot.revision) queueRefresh()
        refreshAfterRequest = false
      }
    }
    if (conflict && !closed && scope.expanded) {
      await request()
      if (!notice.value && !closed) notice.value = 'stale'
    }
  }

  function perform(id: string, action: CollaborationAction) {
    const task = scope.snapshot.tasks.find(item => item.id === id)
    if (!task || !actionsFor(id).includes(action)) return
    if (action === 'takeover' && (!sameControl(task, editing.value) || !canSubmit.value)) return
    return request(task, action)
  }

  function clear() {
    clearTimeout(refreshTimer)
    controller?.abort()
    refreshAfterRequest = false
    controller = undefined
    busy.value = undefined
    authorized.value = undefined
    if (notice.value !== 'denied') notice.value = ''
    cancelDraft()
  }

  watch([() => scope.admin, () => scope.sessionId, () => scope.snapshot.group_id], clear, { flush: 'sync' })

  watch(() => scope.expanded, open => {
    if (!open) clear()
    else void request()
  }, { immediate: true })

  watch(() => JSON.stringify([scope.snapshot.status, scope.parentDone, ...scope.snapshot.tasks.map(task =>
    [task.id, task.run_id, task.session_id, task.prompt_id, task.status, task.control_version, task.actions])]), () => {
    if (!scope.expanded || closed) return
    if (editing.value && (scope.parentDone || !scope.snapshot.tasks.some(task =>
      sameControl(task, editing.value) && task.actions?.includes('takeover')))) cancelDraft()
    if (busy.value) refreshAfterRequest = true
    else if (authorized.value && authorized.value.revision < scope.snapshot.revision) queueRefresh()
  })

  onUnmounted(() => {
    closed = true
    clear()
  })
  return { busy, notice, details, actionsFor, editing, draft, size, canSubmit, startDraft, cancelDraft,
    perform, refresh: () => request() }
}
