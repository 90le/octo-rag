import { get, post } from '@/utils/request'
import { controlPayload, MAX_TAKEOVER_BYTES, takeoverBytes } from '@/utils/teamActivity'
import { makeSteerClientId } from '@/utils/steerId'
import type { CollaborationAction, CollaborationStatus, CollaborationTaskStatus } from './streamTypes'

interface StatusResponse {
  success: boolean
  data: CollaborationStatus
}

function segment(id: string) {
  if (!id || id === '.' || id === '..' || /[/\\]/.test(id)) throw new Error('Missing identifier')
  return encodeURIComponent(id)
}

function groupURL(sessionId: string, groupId: string) {
  return `/api/v1/sessions/${segment(sessionId)}/collaboration/${segment(groupId)}`
}

function status(response: StatusResponse, groupId: string) {
  const snapshot = response?.data
  if (!response?.success || snapshot?.group_id !== groupId || !Number.isSafeInteger(snapshot.revision)
    || snapshot.revision < 0 || !Array.isArray(snapshot.tasks) || snapshot.tasks.some(task => !task?.id)) {
    throw new Error('Invalid collaboration status')
  }
  return snapshot
}

export async function getCollaborationStatus(sessionId: string, groupId: string, signal: AbortSignal) {
  return status(await get<StatusResponse>(groupURL(sessionId, groupId), {
    signal, timeout: 15_000,
  }), groupId)
}

export async function controlCollaborationTask(
  sessionId: string, groupId: string, task: CollaborationTaskStatus, action: CollaborationAction,
  content: string, signal: AbortSignal,
) {
  const url = `${groupURL(sessionId, groupId)}/tasks/${segment(task.id)}/control`
  return status(await post<StatusResponse>(url, controlPayload(task, action, content), {
    signal, timeout: 20_000,
  }), groupId)
}

export interface GoalRevision {
  expected: number
  goal: string
  keep: { task_id: string; run_id: string }[]
  no_files: boolean
}

export async function cancelCollaboration(
  sessionId: string, groupId: string, expected: number, signal: AbortSignal,
) {
  if (!Number.isSafeInteger(expected) || expected < 0) throw new Error('Missing group version')
  return status(await post<StatusResponse>(groupURL(sessionId, groupId) + '/cancel', { expected }, {
    signal, timeout: 20_000,
  }), groupId)
}

export async function reviseCollaborationGoals(
  sessionId: string, groupId: string, cmd: GoalRevision, signal: AbortSignal,
) {
  const size = takeoverBytes(cmd.goal)
  if (!Number.isSafeInteger(cmd.expected) || cmd.expected < 0 || !size || size > MAX_TAKEOVER_BYTES) {
    throw new Error('Invalid goal revision')
  }
  return status(await post<StatusResponse>(groupURL(sessionId, groupId) + '/goals', {
    request_id: makeSteerClientId(),
    expected: cmd.expected,
    goal: cmd.goal.trim(),
    keep: cmd.keep.map(({ task_id, run_id }) => ({ task_id, run_id })),
    no_files: cmd.no_files,
  }, { signal, timeout: 20_000 }), groupId)
}
