import { computed, onUnmounted, ref, shallowRef, watch } from 'vue'
import {
  cancelCollaboration, controlCollaborationTask, getCollaborationStatus, reviseCollaborationGoals,
  type GoalRevision,
} from '@/api/chat/collaborationControl'
import type { CollaborationAction, CollaborationStatus, CollaborationTaskStatus } from '@/api/chat/streamTypes'
import { canKeepTask, MAX_TAKEOVER_BYTES, sameControl, sameTeamControls, takeoverBytes, taskDetails, taskErrorCode, teamIncidents } from '@/utils/teamActivity'

export interface TeamActivityScope {
  sessionId: string
  snapshot: CollaborationStatus
  admin: boolean
  parentDone: boolean
  expanded: boolean
}

type TeamWrite =
  | { kind: 'cancel'; expected: number }
  | { kind: 'goal'; revision: GoalRevision }
  | { kind: 'task'; task: CollaborationTaskStatus; action: CollaborationAction }

type GroupDraft = { kind: 'goal' | 'cancel'; expected: number; snapshot: CollaborationStatus }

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
  const groupDraft = shallowRef<GroupDraft>()
  const keep = ref<string[]>([])
  const noFiles = ref(false)
  const requiresText = computed(() => authorized.value?.no_files === true)
  const active = computed(() => {
    const current = scope.snapshot
    const verified = authorized.value
    return !!verified && scope.expanded && !scope.parentDone && current.status === 'active'
      && verified.status === 'active' && verified.group_id === current.group_id
      && current.tasks.length > 0 && verified.revision <= current.revision && verified.tasks.length === current.tasks.length
      && (current.plan_revision === undefined || verified.plan_revision === current.plan_revision)
      && current.tasks.every(task => details.value.has(task.id)
        && verified.tasks.some(other => sameControl(task, other) && task.status === other.status))
  })
  const canCancel = computed(() => active.value && authorized.value?.can_cancel === true)
  const canRevise = computed(() => active.value && authorized.value?.can_revise_goals === true
    && Number.isSafeInteger(authorized.value.plan_revision) && authorized.value.plan_revision! >= 0)
  const keepable = computed(() => authorized.value?.tasks.filter(canKeepTask) || [])
  const canConfirm = computed(() => {
    const pending = groupDraft.value
    if (!pending || busy.value || !sameTeamControls(scope.snapshot, pending.snapshot)) return false
    if (pending.kind === 'cancel') return canCancel.value
    return canRevise.value && pending.expected === authorized.value?.plan_revision
      && size.value > 0 && size.value <= MAX_TAKEOVER_BYTES
      && keep.value.every(id => keepable.value.some(task => task.id === id))
  })
  const incidents = computed(() => teamIncidents(scope.snapshot, authorized.value))
  const errorCodes = computed(() => {
    const codes = new Map<string, string>()
    for (const task of authorized.value?.tasks || []) {
      const code = taskErrorCode(task)
      if (code && details.value.has(task.id) && scope.snapshot.tasks.some(item =>
        sameControl(item, task) && item.status === task.status)) codes.set(task.id, code)
    }
    return codes
  })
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
    groupDraft.value = undefined
    keep.value = []
    noFiles.value = false
  }

  function startDraft(id: string) {
    if (busy.value || editing.value || groupDraft.value || !actionsFor(id).includes('takeover')) return
    editing.value = scope.snapshot.tasks.find(task => task.id === id)
  }

  function startGroup(kind: 'goal' | 'cancel') {
    if (busy.value || editing.value || groupDraft.value) return
    if (kind === 'cancel' ? !canCancel.value : !canRevise.value) return
    groupDraft.value = { kind, snapshot: scope.snapshot,
      expected: kind === 'cancel' ? scope.snapshot.revision : authorized.value!.plan_revision! }
    if (kind === 'goal') {
      keep.value = keepable.value.map(task => task.id)
      noFiles.value = requiresText.value
    }
  }

  function confirmGroup() {
    const pending = groupDraft.value
    if (!pending || !canConfirm.value) return
    if (pending.kind === 'cancel') return request({ kind: 'cancel', expected: pending.expected })
    return request({ kind: 'goal', revision: {
      expected: pending.expected, goal: draft.value, no_files: requiresText.value || noFiles.value,
      keep: keepable.value.filter(task => keep.value.includes(task.id))
        .map(task => ({ task_id: task.id, run_id: task.run_id })),
    } })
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
      merge({ group_id: snapshot.group_id, revision: snapshot.revision, status: snapshot.status,
        ...(snapshot.plan_revision === undefined ? {} : { plan_revision: snapshot.plan_revision }),
        ...(snapshot.no_files === true ? { no_files: true } : {}),
        tasks: snapshot.tasks.map(({ usage: _usage, error: _error, ...task }) => task) })
    }
  }

  async function request(write?: TeamWrite) {
    if (closed || busy.value || !scope.expanded) return
    clearTimeout(refreshTimer)
    const sessionId = scope.sessionId
    const groupId = scope.snapshot.group_id
    const abort = new AbortController()
    controller = abort
    busy.value = write ? 'write' : 'read'
    if (notice.value !== 'denied') notice.value = ''
    let conflict = false
    try {
      let next: CollaborationStatus
      if (!write) next = await getCollaborationStatus(sessionId, groupId, abort.signal)
      else if (write.kind === 'task') {
        next = await controlCollaborationTask(sessionId, groupId, write.task, write.action, draft.value, abort.signal)
      } else if (write.kind === 'cancel') {
        next = await cancelCollaboration(sessionId, groupId, write.expected, abort.signal)
      } else {
        next = await reviseCollaborationGoals(sessionId, groupId, write.revision, abort.signal)
      }
      if (closed || abort.signal.aborted) return
      if (write) cancelDraft()
      accept(next)
    } catch (error: unknown) {
      if (closed || abort.signal.aborted) return
      authorized.value = undefined
      const status = Number((error as { status?: number })?.status)
      if ([401, 403, 404].includes(status) || notice.value === 'denied') {
        cancelDraft()
        notice.value = 'denied'
      } else if (write && status === 409) {
        conflict = true
        cancelDraft()
      } else {
        // An interrupted response may already have changed the run. Require a
        // successful status read before enabling another action. Never replay.
        if (write) cancelDraft()
        notice.value = write ? 'controlError' : 'loadError'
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
    if (groupDraft.value || !task || !actionsFor(id).includes(action)) return
    if (action === 'takeover' && (!sameControl(task, editing.value) || !canSubmit.value)) return
    return request({ kind: 'task', task, action })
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

  watch([() => scope.snapshot, () => scope.parentDone], ([next, done], [prev, wasDone]) => {
    if (!scope.expanded || closed || (done === wasDone && sameTeamControls(next, prev))) return
    if (groupDraft.value && busy.value !== 'write') {
      cancelDraft()
      notice.value = 'stale'
    }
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
    perform, refresh: () => request(), canCancel, canRevise, canConfirm, groupDraft, keep, noFiles,
    requiresText, keepable, incidents, errorCodes, startGroup, confirmGroup }
}
