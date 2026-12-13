// Messages created on the Octo channel use its authorization-scoped artifact API.
// Web continuations in the same session retain the regular Web artifact API.
export function isChannelArtifactMessage(
  chatMode: string,
  platform?: string,
  messageChannel?: string,
): boolean {
  return chatMode === 'channel' || (platform?.trim().toLowerCase() === 'octo' && messageChannel?.trim().toLowerCase() === 'im')
}
