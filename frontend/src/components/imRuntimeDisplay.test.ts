import { test } from 'node:test'
import assert from 'node:assert/strict'
import { channelLabels } from '../i18n/locales/channelLabels'
import { imRuntimeDisplay, imRuntimeReason } from './imRuntimeDisplay'
test('configured enablement never implies a verified live connection',()=>{
  assert.equal(imRuntimeDisplay(true).label,'已启用')
  assert.equal(imRuntimeDisplay(true,{state:'initialized'}).label,'已启用')
  assert.equal(imRuntimeDisplay(true,{state:'online'}).label,'已连接')
  assert.equal(imRuntimeDisplay(false,{state:'online'}).label,'已停用')
  assert.equal(imRuntimeDisplay(true,{state:'stopped'}).theme,'danger')
  assert.equal(imRuntimeDisplay(true,{state:'reconnecting'}).theme,'warning')
})

test('runtime diagnostics follow the selected locale and keep the server reason and timing', () => {
  const en = channelLabels['en-US']
  const translate = (key: keyof typeof en, params: Record<string, string | number> = {}) =>
    en[key].replace(/\{(\w+)\}/g, (_, name: string) => String(params[name]))
  const runtime = {
    state: 'reconnecting', error_code: 'server_disconnect_12',
    message: '服务端断开连接（原因码 12）；可能存在其他接收端占用，正在每 15 秒自动恢复连接',
  }
  assert.equal(imRuntimeDisplay(true, runtime, translate).label, 'Reconnecting')
  assert.equal(imRuntimeReason(runtime, translate, 'zh-CN'), runtime.message)
  assert.match(imRuntimeReason(runtime, translate, 'en-US'), /code 12.*15 s/)
  const expBackoffRuntime = {
    state: 'reconnecting', error_code: 'server_disconnect_12',
    message: '服务端断开连接（原因码 12）；正在按退避策略自动恢复连接（下次重试 8 秒后）',
  }
  assert.equal(imRuntimeReason(expBackoffRuntime, translate, 'zh-CN'), expBackoffRuntime.message)
  assert.match(imRuntimeReason(expBackoffRuntime, translate, 'en-US'), /code 12.*Next retry in 8 s/)
  const event = {
    id: '1', tenant_id: 1, channel_id: 'test', platform: 'octo', event_type: 'recovered',
    reason_code: 'server_disconnect_12', downtime_seconds: 18, created_at: '2026-01-01',
  }
  assert.match(imRuntimeReason(event, translate, 'en-US'), /reconnected after 18 s/)
  assert.equal(imRuntimeReason({ state: 'stopped', message: 'provider detail' }, translate, 'en-US'), 'provider detail')
})
