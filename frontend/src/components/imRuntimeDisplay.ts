import type { IMChannelRuntimeEvent, IMChannelRuntimeStatus } from '@/api/agent'
import { channelLabels } from '../i18n/locales/channelLabels'

type RuntimeLabel = 'disabled' | 'online' | 'starting' | 'reconnecting' | 'disconnected' | 'enabled'
type Label = keyof typeof channelLabels['zh-CN']
type Translate = (key: Label, params?: Record<string, string | number>) => string

export function imRuntimeDisplay(
  enabled: boolean, runtime?: IMChannelRuntimeStatus,
  translate: (key: RuntimeLabel) => string = key => channelLabels['zh-CN'][key],
) {
  if (!enabled) return { label: translate('disabled'), theme: 'default' as const }
  switch (runtime?.state) {
    case 'online': return { label: translate('online'), theme: 'success' as const }
    case 'starting': return { label: translate('starting'), theme: 'primary' as const }
    case 'reconnecting': return { label: translate('reconnecting'), theme: 'warning' as const }
    case 'stopped': case 'unavailable': return { label: translate('disconnected'), theme: 'danger' as const }
    default: return { label: translate('enabled'), theme: 'default' as const }
  }
}

// Runtime diagnostics use stable reason codes. Older servers include the retry
// interval and uptime only in the message. Keep unknown diagnostics intact.
export function imRuntimeReason(
  runtime: IMChannelRuntimeStatus | IMChannelRuntimeEvent, translate: Translate, locale: string,
) {
  const event = 'event_type' in runtime
  const code = event ? runtime.reason_code : runtime.error_code
  const state = event ? runtime.event_type : runtime.state
  const message = runtime.message || ''
  if (locale === 'zh-CN' && message) return message
  if (event && state === 'recovered' && runtime.downtime_seconds) {
    return translate('recoveredHint', { seconds: runtime.downtime_seconds })
  }
  if (state === 'unavailable') return translate('unavailable')
  if (code === 'transport_unavailable') return translate('reconnectHint')
  if (code === 'authentication_rejected') return translate('authRejected')
  if (code === 'registration_rejected') return translate('registrationRejected')
  if (code === 'connection_rejected') return translate('rejected')
  const reason = code?.match(/^server_disconnect_(\d+)$/)?.[1]
  if (reason) {
    const description = translate('serverDisconnect', { code: reason })
    if (reason === '12') {
      if (event) {
        const times = message.match(/本次在线 (\d+) 秒），(\d+) 秒后/)
        if (times) return description + ' · ' + translate('kickEvent', { uptime: times[1], delay: times[2] })
      } else if (state === 'reconnecting') {
        const nextDelay = message.match(/下次重试 (\d+) 秒后/)?.[1]
        if (nextDelay) {
          return description + ' · ' + translate('kickRetry') + ' · ' + translate('nextRetry', { seconds: nextDelay })
        }
        const delay = message.match(/每 (\d+) 秒/)?.[1]
        return description + ' · ' + translate('kickRetry') + (delay ? ' · ' + translate('retryInterval', { seconds: delay }) : '')
      }
      if (state === 'stopped' || message.includes('已按配置停止')) return description + ' · ' + translate('kickStopped')
    }
    if (state === 'disconnected' || state === 'reconnecting') return description + ' · ' + translate('reconnecting')
    return description
  }
  if (!code && state === 'stopped' && message === '渠道已停止') return translate('stopped')
  return message || code || (event ? state : '')
}
