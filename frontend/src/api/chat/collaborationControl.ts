import { get, post } from '@/utils/request'
import { controlPayload } from '@/utils/teamActivity'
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
