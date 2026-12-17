// These are hard runtime bounds. A chat override can narrow the parent policy.
export const maxParallelSubtasks = 4
export const minSubtaskSeconds = 10
export const maxSubtaskSeconds = 3600
export const defaultCollaborationSeconds = 600
export const collaborationTimeoutPresets = [defaultCollaborationSeconds, 1800, maxSubtaskSeconds] as const

export function validCollaborationLimits(
  concurrency: number,
  seconds: number,
  concurrencyLimit = maxParallelSubtasks,
  secondsLimit = maxSubtaskSeconds,
) {
  return Number.isInteger(concurrency) && concurrency >= 1 && concurrency <= Math.min(concurrencyLimit, maxParallelSubtasks) &&
    Number.isInteger(seconds) && seconds >= minSubtaskSeconds && seconds <= Math.min(secondsLimit, maxSubtaskSeconds)
}
