<template>
  <section class="octo-management">
    <nav v-if="screen !== 'directory'" class="breadcrumbs" :aria-label="tr('here')">
      <t-button variant="text" :disabled="editing" @click="home">‹ {{ tr('groups') }}</t-button>
      <template v-if="focusBot && screen !== 'bot'">
        <span>/</span><t-button variant="text" :disabled="editing" @click="openBot(focusBot)">{{ focusBot.name }}</t-button>
      </template>
      <template v-if="screen === 'scope'">
        <span>/</span><t-button variant="text" :disabled="editing" @click="backToGroup">{{ activeGroup?.display_name || tr('groupDetails') }}</t-button>
      </template>
      <span>/</span><span>{{ screen === 'scope' ? tr('settings') : screen === 'bot' ? focusBot?.name : activeGroup?.display_name }}</span>
    </nav>

    <t-alert v-if="error" theme="error" role="alert">{{ tr(error) }} <t-button variant="text" size="small" @click="refresh">{{ t('common.retry') }}</t-button></t-alert>

    <template v-if="screen === 'directory' || screen === 'bot'">
      <div class="heading">
        <div><h2>{{ screen === 'bot' ? focusBot?.name : tr('groups') }}</h2>
          <p v-if="screen === 'bot'">{{ focusBot?.account_id }} · {{ botStatus(focusBot) }} · {{ tr('groupsCount', { count: focusBot?.group_count ?? 0 }) }}</p>
          <p v-else>{{ tr('hint') }}</p>
        </div>
        <div class="actions">
          <t-button v-if="screen === 'directory'" variant="text" @click="connectOpen = true">{{ tr('connect') }}</t-button>
          <t-button @click="startAdd()">＋ {{ tr('add') }}</t-button>
        </div>
      </div>
      <div v-if="screen === 'directory'" class="mode" role="group" :aria-label="tr('view')">
        <button type="button" :aria-pressed="mode === 'group'" @click="setMode('group')">{{ tr('byGroup') }}</button>
        <button type="button" :aria-pressed="mode === 'bot'" @click="setMode('bot')">{{ tr('byBot') }}</button>
      </div>
      <div class="toolbar">
        <t-input v-model="query" clearable :maxlength="80" :placeholder="tr(showBots ? 'searchBot' : 'searchGroup')" :aria-label="tr('search')" />
        <select v-if="screen === 'directory'" v-model="filter" :aria-label="tr('filter')">
          <option value="">{{ tr(showBots ? 'allBots' : 'allGroups') }}</option>
          <option v-if="showBots" value="verified">{{ tr('verifiedBot') }}</option>
          <option v-else value="multiple">{{ tr('multiple') }}</option>
          <option value="pending">{{ t('channelTeam.area.pending') }}</option>
        </select>
      </div>
      <t-loading :loading="loading">
        <div class="table-wrap">
          <table v-if="showBots && bots.length" :aria-label="tr('botList')">
            <thead><tr><th>Bot</th><th>{{ tr('range') }}</th><th>{{ tr('identity') }}</th><th>{{ tr('actions') }}</th></tr></thead>
            <tbody><tr v-for="bot in bots" :key="bot.account_id">
              <td><strong>{{ bot.name }}</strong><small>{{ bot.account_id }}</small></td>
              <td>{{ tr('groupsCount', { count: bot.group_count }) }}</td><td>{{ botStatus(bot) }}</td>
              <td><t-button variant="text" @click="openBot(bot)">{{ tr('viewBot') }} ›</t-button></td>
            </tr></tbody>
          </table>
          <table v-else-if="!showBots && groups.length" :aria-label="tr('groupList')">
            <thead><tr><th>{{ tr('group') }}</th><th>{{ tr('range') }}</th><th>{{ tr('areaStatus') }}</th><th>{{ tr('actions') }}</th></tr></thead>
            <tbody><tr v-for="group in groups" :key="group.group_id">
              <td><strong>{{ group.display_name }}</strong><small>{{ group.group_id }}</small></td>
              <td><template v-if="screen !== 'bot'">{{ tr('botsCount', { count: group.bot_count }) }} · </template>{{ tr('subCount', { count: group.subarea_count }) }}</td>
              <td>{{ group.pending ? tr('pendingCount', { count: group.pending }) : tr('verified') }}</td>
              <td><t-button variant="text" @click="openGroup(group)">{{ tr('viewGroup') }} ›</t-button></td>
            </tr></tbody>
          </table>
          <p v-else-if="!loading && !error" class="empty">{{ tr(query || filter ? 'noMatch' : 'empty') }}</p>
        </div>
      </t-loading>
      <div class="pagination" :aria-label="tr('pages')">
        <span>{{ tr('total', { count: total }) }}</span>
        <t-button size="small" variant="outline" :disabled="offset === 0 || loading" @click="offset -= pageSize">{{ tr('prev') }}</t-button>
        <span>{{ tr('page', { count: 1 + offset / pageSize }) }}</span>
        <t-button size="small" variant="outline" :disabled="offset + pageSize >= total || loading" @click="offset += pageSize">{{ tr('next') }}</t-button>
      </div>
    </template>

    <template v-else-if="screen === 'group' && activeGroup">
      <div class="heading">
        <div><h2>{{ activeGroup.display_name }}</h2><p>{{ activeGroup.group_id }} · {{ tr('compare') }}</p></div>
        <div class="actions">
          <t-button variant="outline" :disabled="loading || (attachedComparisonCount < 2 && activeGroup.subarea_count < 1)" @click="openBatch">{{ tr('batch') }}</t-button>
          <t-button @click="startAdd()">＋ {{ tr('addBot') }}</t-button>
        </div>
      </div>
      <div class="area-layout" :class="{ 'choose-area': choosingArea }">
        <aside class="area-tree" ref="tree" :aria-label="tr('areas')">
          <t-input v-model="areaQuery" clearable :placeholder="tr('findArea')" :aria-label="tr('findArea')" :maxlength="80" />
          <button type="button" :aria-pressed="!areaId" @click="selectArea('')">{{ t('channelTeam.area.main') }}</button>
          <button v-for="item in areaOptions" :key="item.subarea_id" type="button"
            :aria-pressed="item.subarea_id === areaId" @click="selectArea(item.subarea_id)">{{ item.display_name }}</button>
          <t-button v-if="areas.length < areasTotal" variant="outline" :loading="areaLoading" @click="loadMoreAreas">{{ tr('moreAreas') }}</t-button>
          <small v-if="areaQuery && !areaLoading && !areas.length">{{ tr('emptyAreas') }}</small>
        </aside>
        <div class="area-content">
          <t-button class="compact" variant="text" @click="chooseArea">‹ {{ tr('chooseArea') }}</t-button>
          <label v-if="focusBot"><input v-model="onlyFocusedBot" type="checkbox"> {{ tr('onlyBot', { name: focusBot.name }) }}</label>
          <h3 class="section-title" ref="areaHeading" tabindex="-1">{{ areaId ? selectedArea?.display_name || areaId : t('channelTeam.area.main') }} · {{ tr('comparison') }}</h3>
          <t-loading :loading="loading">
            <div class="table-wrap">
              <table v-if="comparison.length" :aria-label="tr('areaBots')">
                <thead><tr><th>Bot</th><th>{{ tr('settings') }}</th><th>{{ tr('identity') }}</th><th>{{ tr('actions') }}</th></tr></thead>
                <tbody><tr v-for="row in comparison" :key="row.bot.account_id">
                  <td>
                    <strong>{{ row.bot.name }}</strong><small>{{ row.bot.account_id }}</small>
                    <small class="compact">{{ botStatus(row.bot) }}</small>
                  </td>
                  <td>
                    <template v-if="row.scope">
                      {{ !row.scope.subarea_id ? tr('mainSettings') : t(row.scope.inherit_parent ? 'channelTeam.area.inherit_parent' : 'channelTeam.area.standalone') }}
                      <small>{{ t('channelTeam.area.counts', { query: row.query_count, manage: row.manage_count }) }}</small>
                    </template>
                    <span v-else>{{ tr('notConnected') }}</span>
                  </td>
                  <td>{{ botStatus(row.bot) }}</td>
                  <td><t-button v-if="row.scope" variant="text" @click="openScope(row.scope, row.bot.name)">{{ tr('configure') }} ›</t-button>
                    <t-button v-else variant="text" :disabled="!row.bot.connected" @click="startAdd(row.bot.account_id)">{{ tr('attach') }}</t-button></td>
                </tr></tbody>
              </table>
              <p v-else-if="!loading && !error" class="empty">{{ tr('noBots') }}</p>
            </div>
          </t-loading>
          <div class="pagination" :aria-label="tr('botPages')">
            <span>{{ tr('totalBots', { count: total }) }}</span>
            <t-button size="small" variant="outline" :disabled="!offset || loading" @click="offset -= pageSize">{{ tr('prev') }}</t-button>
            <t-button size="small" variant="outline" :disabled="offset + pageSize >= total || loading" @click="offset += pageSize">{{ tr('next') }}</t-button>
          </div>
        </div>
      </div>
    </template>

    <OctoScopeEditor v-else-if="screen === 'scope' && scopeId" :key="scopeId" :scope-id="scopeId"
      :tenant-id="tenantId" :group-name="activeGroup?.display_name" :bot-name="scopeBotName"
      :allow-switch="true" @switch-bot="switchBot" @editing="editing = $event" @removed="onRemoved" />

    <OctoScopeCreateDialog v-model:visible="addOpen" :initial="addTarget" @saved="onAttached" />
    <OctoConnectionDialog v-model:visible="connectOpen" @saved="refresh" />
    <OctoScopeBatchDialog
      v-model:visible="batchOpen"
      :scopes="batchScopes"
      :kbs="batchKBs"
      :source-scope-id="batchSourceScopeId"
      @done="refresh"
    />
  </section>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { onBeforeRouteLeave, onBeforeRouteUpdate, useRoute, useRouter } from 'vue-router'
import { useAuthStore } from '@/stores/auth'
import {
  directoryAreas, directoryBots, directoryComparison, directoryGroups, listScopes, readOctoConfiguration,
  type OctoAreaEntry, type OctoBotEntry, type OctoComparison, type OctoGroupEntry, type OctoScope,
} from '@/api/octo'
import { listKnowledgeBases } from '@/api/knowledge-base'
import OctoConnectionDialog from './OctoConnectionDialog.vue'
import OctoScopeCreateDialog from './OctoScopeCreateDialog.vue'
import OctoScopeBatchDialog from './OctoScopeBatchDialog.vue'
import OctoScopeEditor from './OctoScopeEditor.vue'

const { t } = useI18n()
const tr = (key: string, values: Record<string, string | number> = {}) => t('channelTeam.directory.' + key, values)

const props = defineProps<{ initialScopeId?: string; initialAccount?: string }>()
const route = useRoute(), router = useRouter(), auth = useAuthStore()
const tenantId = computed(() => String(auth.effectiveTenantId || ''))
const screen = ref<'directory' | 'group' | 'bot' | 'scope'>('directory')
const mode = ref<'group' | 'bot'>('group')
const query = ref(''), filter = ref(''), offset = ref(0), total = ref(0), pageSize = 20
const groups = ref<OctoGroupEntry[]>([]), bots = ref<OctoBotEntry[]>([]), comparison = ref<OctoComparison[]>([])
const focusBot = ref<OctoBotEntry | null>(null), activeGroup = ref<OctoGroupEntry | null>(null)
const onlyFocusedBot = ref(false)
const choosingArea = ref(false)
const tree = ref<HTMLElement>()
const areaHeading = ref<HTMLElement>()
async function chooseArea() {
  choosingArea.value = true
  await nextTick()
  tree.value?.querySelector<HTMLButtonElement>('button[aria-pressed=true]')?.focus()
}
function selectArea(id: string) {
  areaId.value = id
  if (choosingArea.value) void nextTick(() => areaHeading.value?.focus())
  choosingArea.value = false
}
function switchBot() {
  if (editing.value) return
  onlyFocusedBot.value = false
  backToGroup()
}
const areaId = ref(''), areaQuery = ref(''), areas = ref<OctoAreaEntry[]>([]), areasTotal = ref(0)
const keptArea = ref<OctoAreaEntry | null>(null), areaLoading = ref(false)
const loading = ref(false), error = ref(''), editing = ref(false)
const scopeId = ref(''), scopeBotName = ref('')
const initialTenant = tenantId.value
function confirmLeave() {
  return !editing.value || tenantId.value !== initialTenant || !auth.hasRole('admin') ||
    window.confirm(tr('discard'))
}
onBeforeRouteLeave(to => {
  // A redirect after access is revoked must always be able to unmount this panel.
  if (to.name === 'knowledgeBaseList' || to.path.endsWith('/knowledge-bases')) return true
  return confirmLeave()
})
onBeforeRouteUpdate((to, from) => to.query.scope === from.query.scope && to.query.view === from.query.view || confirmLeave())
const addOpen = ref(false), connectOpen = ref(false), batchOpen = ref(false)
const batchScopes = ref<Array<{ id: string; label: string }>>([])
const batchKBs = ref<Array<{ id: string; name: string }>>([])
const batchSourceScopeId = ref('')
const attachedComparisonCount = computed(() => comparison.value.filter(r => Boolean(r.scope)).length)
const addTarget = ref<{ account_id?: string; group_id?: string; subarea_id?: string }>({})
const showBots = computed(() => screen.value === 'directory' && mode.value === 'bot')
const selectedArea = computed(() => areas.value.find(a => a.subarea_id === areaId.value) || (keptArea.value?.subarea_id === areaId.value ? keptArea.value : null))
const areaOptions = computed(() => selectedArea.value && !areas.value.some(a => a.subarea_id === areaId.value) ? [selectedArea.value, ...areas.value] : areas.value)
let request = 0, areaRequest = 0, deepLinkRequest = 0
let searchTimer: ReturnType<typeof setTimeout> | undefined, areaTimer: ReturnType<typeof setTimeout> | undefined
const listState = { group: { q: '', filter: '', offset: 0 }, bot: { q: '', filter: '', offset: 0 } }

function botStatus(bot?: OctoBotEntry | null) { return !bot?.connected ? tr('noConnection') : bot.verified ? tr('verifiedBot') : t('channelTeam.area.pending') }
function setMode(next: 'group' | 'bot') {
  if (next === mode.value) return
  remember(); mode.value = next; restore()
}
function remember() { listState[mode.value] = { q: query.value, filter: filter.value, offset: offset.value } }
function restore() { const s = listState[mode.value]; query.value = s.q; filter.value = s.filter; offset.value = s.offset }
function clearDeepLink() {
  if (route.query.scope) { const next = { ...route.query }; delete next.scope; void router.replace({ query: next }) }
}
function home() {
  if (route.query.account) {
    const next = { ...route.query }
    delete next.account
    delete next.scope
    void router.replace({ query: next })
  } else clearDeepLink()
  deepLinkRequest++; screen.value = 'directory'; focusBot.value = null; activeGroup.value = null
  restore()
}
function openBot(bot: OctoBotEntry) {
  ++deepLinkRequest
  if (screen.value === 'directory') remember()
  clearDeepLink(); focusBot.value = bot; screen.value = 'bot'; query.value = ''; filter.value = ''; offset.value = 0
}
function openGroup(group: OctoGroupEntry) {
  ++deepLinkRequest
  if (screen.value === 'directory') { remember(); focusBot.value = null }
  clearDeepLink(); activeGroup.value = group; onlyFocusedBot.value = !!focusBot.value; keptArea.value = null
  screen.value = 'group'; selectArea(''); areaQuery.value = ''; offset.value = 0
}
function backToGroup() { choosingArea.value = false; clearDeepLink(); screen.value = 'group'; offset.value = 0 }
function openScope(scope: OctoScope, bot: string) {
  ++deepLinkRequest
  if (scope.subarea_id) keptArea.value = { subarea_id: scope.subarea_id, display_name: scope.display_name }
  if (route.query.scope !== scope.id) void router.replace({ query: { ...route.query, scope: scope.id } })
  scopeId.value = scope.id; scopeBotName.value = bot; areaId.value = scope.subarea_id; editing.value = false; screen.value = 'scope'
}
function startAdd(account?: string) {
  addTarget.value = {
    account_id: account || focusBot.value?.account_id,
    group_id: screen.value === 'group' ? activeGroup.value?.group_id : undefined,
    subarea_id: screen.value === 'group' ? areaId.value : undefined,
  }
  addOpen.value = true
}
let batchLoadSeq = 0
async function openBatch() {
  if (!activeGroup.value) return
  const groupId = activeGroup.value.group_id
  const seq = ++batchLoadSeq
  batchKBs.value = []
  const attached = comparison.value.filter(r => Boolean(r.scope))
  batchSourceScopeId.value = attached[0]?.scope?.id || ''
  batchScopes.value = attached.map(r => ({
    id: r.scope!.id,
    label: (r.scope!.subarea_id ? tr('sub') + ' · ' + r.scope!.display_name : t('channelTeam.area.main')) + ' · ' + (r.bot.name || r.scope!.account_id),
  }))
  batchOpen.value = true
  try {
    const [kbsRes, firstScopes] = await Promise.all([listKnowledgeBases(), listScopes(0)])
    if (seq !== batchLoadSeq) return
    const currentTenant = tenantId.value
    batchKBs.value = ((kbsRes.data || []) as Array<{ id: string; name: string; tenant_id?: string | number }>)
      .filter(kb => String(kb.tenant_id ?? currentTenant) === currentTenant)
      .map(kb => ({ id: kb.id, name: kb.name }))
    const allScopes: OctoScope[] = [...(firstScopes.data || [])]
    let nextOffset = firstScopes.data?.length || 0
    while (firstScopes.data && firstScopes.data.length >= 100 && nextOffset < 1000 && seq === batchLoadSeq) {
      const page = await listScopes(nextOffset)
      if (!page.data?.length) break
      allScopes.push(...page.data)
      if (page.data.length < 100) break
      nextOffset += page.data.length
    }
    if (seq !== batchLoadSeq) return
    const groupScopes = allScopes.filter(s => s.group_id === groupId)
    if (groupScopes.length) {
      batchScopes.value = groupScopes.map(s => ({
        id: s.id,
        label: (s.subarea_id ? tr('sub') + ' · ' + s.display_name : t('channelTeam.area.main')) + ' · ' + s.account_id,
      }))
    }
  } catch {
    // Keep comparison-derived scope targets if metadata lookup fails.
  }
}
function onAttached(scope: OctoScope) {
  if (screen.value === 'directory') remember()
  if (activeGroup.value?.group_id !== scope.group_id) {
    activeGroup.value = { group_id: scope.group_id, display_name: scope.subarea_id ? scope.group_id : scope.display_name, bot_count: 0, subarea_count: 0, pending: 0 }
  }
  if (focusBot.value?.account_id !== scope.account_id) focusBot.value = null
  openScope(scope, focusBot.value?.name || comparison.value.find(r => r.bot.account_id === scope.account_id)?.bot.name || '')
}
function onRemoved(scope: OctoScope) {
  if (!scope.subarea_id) { home(); return }
  // The subarea might still exist for another Bot. Refresh the group and
  // select its main area to avoid leaving a now-empty subarea selected.
  areaId.value = ''; keptArea.value = null; backToGroup()
}
async function loadList() {
  const version = ++request
  if (screen.value === 'scope') { loading.value = false; error.value = ''; return }
  const params = { limit: pageSize, offset: offset.value, q: query.value.trim(), filter: screen.value === 'directory' ? filter.value : '' }
  loading.value = true; error.value = ''; groups.value = []; bots.value = []; comparison.value = []
  try {
    if (screen.value === 'group' && activeGroup.value) {
      const { data } = await directoryComparison({
        limit: pageSize, offset: offset.value, group_id: activeGroup.value.group_id, subarea_id: areaId.value,
        account_id: onlyFocusedBot.value ? focusBot.value?.account_id : undefined,
      })
      if (version === request) { comparison.value = data.items; total.value = data.total }
    } else if (showBots.value) {
      const { data } = await directoryBots(params)
      if (version === request) { bots.value = data.items; total.value = data.total }
    } else {
      const { data } = await directoryGroups({ ...params, account_id: screen.value === 'bot' ? focusBot.value?.account_id : undefined })
      if (version === request) { groups.value = data.items; total.value = data.total }
    }
  } catch { if (version === request) { error.value = 'listFailed'; total.value = 0 } }
  finally { if (version === request) loading.value = false }
}
async function loadAreas(append = false) {
  const version = ++areaRequest, group = activeGroup.value
  if (screen.value !== 'group' || !group) { areaLoading.value = false; return }
  if (!append) { areas.value = []; areasTotal.value = 0 }
  areaLoading.value = true
  try {
    const { data } = await directoryAreas({ group_id: group.group_id, q: areaQuery.value.trim(), offset: append ? areas.value.length : 0, limit: pageSize })
    if (version === areaRequest) { areas.value = append ? [...areas.value, ...data.items] : data.items; areasTotal.value = data.total }
  } catch { if (version === areaRequest) error.value = 'areaFailed' }
  finally { if (version === areaRequest) areaLoading.value = false }
}
function loadMoreAreas() { if (!areaLoading.value) void loadAreas(true) }
function refresh() { void loadList(); if (screen.value === 'group') void loadAreas() }
watch([screen, mode, filter, offset, areaId, onlyFocusedBot], () => { clearTimeout(searchTimer); void loadList() }, { immediate: true })
watch([mode, filter, areaId, onlyFocusedBot], () => { offset.value = 0 }, { flush: 'sync' })
watch(query, () => {
  offset.value = 0; ++request; clearTimeout(searchTimer)
  searchTimer = setTimeout(loadList, 220)
})
watch([screen, activeGroup], () => { clearTimeout(areaTimer); void loadAreas() })
watch(areaQuery, () => { ++areaRequest; clearTimeout(areaTimer); areaTimer = setTimeout(() => void loadAreas(), 220) })
watch(selectedArea, value => { if (value) keptArea.value = value })
// Invalidate an old bookmark even if the new URL has no account or area.
watch([() => props.initialAccount, () => props.initialScopeId], () => { ++deepLinkRequest }, { flush: 'sync' })
watch([() => props.initialAccount, () => props.initialScopeId], async ([account, id], previous) => {
  // Removing an area while returning to the comparison must keep the selected area.
  if (previous?.[0] === account && previous?.[1] && !id && screen.value === 'group') return
  if (!account || props.initialScopeId) {
    if (!account && !props.initialScopeId && screen.value === 'bot') home()
    return
  }
  const version = ++deepLinkRequest
  try {
    let offset = 0
    while (version === deepLinkRequest) {
      const { data } = await directoryBots({ q: account, limit: 100, offset })
      if (version !== deepLinkRequest) return
      const bot = data.items.find(item => item.account_id === account)
      if (bot) { openBot(bot); return }
      if (!data.items.length || offset + data.items.length >= data.total) break
      offset += data.items.length
    }
    if (version === deepLinkRequest) error.value = 'botMissing'
  } catch {
    if (version === deepLinkRequest) error.value = 'botFailed'
  }
}, { immediate: true })
watch(() => props.initialScopeId, async (id) => {
  if (!id) {
    if (screen.value === 'scope') {
      editing.value = false
      if (props.initialAccount) {
        screen.value = 'directory'
        focusBot.value = null
      } else home()
    }
    return
  }
  if (screen.value === 'scope' && scopeId.value === id) return
  const version = ++deepLinkRequest
  if (screen.value === 'scope') {
    // Do not continue displaying or editing the old scope under a new URL.
    editing.value = false
    screen.value = 'directory'
    scopeId.value = ''
  }
  try {
    const { data } = await readOctoConfiguration(id)
    if (version !== deepLinkRequest) return
    const s = data.scope
    if (s.id !== id) throw new Error()
    if (s.account_id !== focusBot.value?.account_id) {
      focusBot.value = null
      onlyFocusedBot.value = false
    }
    activeGroup.value = { group_id: s.group_id, display_name: s.subarea_id ? s.group_id : s.display_name, bot_count: 0, subarea_count: 0, pending: 0 }
    openScope(s, '')
  } catch { if (version === deepLinkRequest) error.value = 'scopeFailed' }
}, { immediate: true })
onBeforeUnmount(() => { ++request; ++areaRequest; ++deepLinkRequest; ++batchLoadSeq; clearTimeout(searchTimer); clearTimeout(areaTimer) })
</script>

<style scoped>
.octo-management > .heading > div, .breadcrumbs > *, .area-tree { min-width: 0; max-width: 100%; }
.octo-management > :is(.heading, .breadcrumbs, .area-layout, .pagination, .table-wrap) :deep(.t-button) {
  max-width: 100%; min-height: 30px; height: auto; white-space: normal;
}
.octo-management > :is(.heading, .breadcrumbs, .area-layout, .pagination, .table-wrap) :deep(.t-button__text) {
  white-space: normal; overflow-wrap: anywhere;
}
.octo-management { min-width: 0; overflow-wrap: anywhere; color: var(--td-text-color-primary); }
.heading,.toolbar,.actions,.breadcrumbs,.pagination,.mode { display: flex; gap: 8px; flex-wrap: wrap; align-items: center; }
.heading { justify-content: space-between; margin-bottom: 18px; }
.heading h2 { margin: 0; }
.heading p { margin: 5px 0 0; }
.heading p,small,.pagination,.empty,.breadcrumbs { color: var(--td-text-color-secondary); }
.breadcrumbs { margin-bottom: 12px; }
.mode { border-bottom: 1px solid var(--td-component-border); margin-bottom: 14px; }
.mode button { border: 0; border-bottom: 2px solid transparent; background: transparent; color: inherit; font: inherit; padding: 9px 14px; cursor: pointer; }
.mode button[aria-pressed='true'] { color: var(--td-brand-color); border-color: var(--td-brand-color); font-weight: 600; }
.toolbar { margin: 12px 0; }
.toolbar :deep(.t-input__wrap) { flex: 1 1 210px; max-width: 540px; }
select { max-width: min(100%, 280px); min-height: 32px; font: inherit; color: inherit; padding: 4px 8px; border: 1px solid var(--td-component-border); border-radius: var(--app-radius-sm); background: var(--td-bg-color-container); }
.area-layout { display: grid; grid-template-columns: 210px minmax(0, 1fr); gap: 24px; }
.area-content { min-width: 0; }
.area-tree { border-right: 1px solid var(--td-component-border); padding-right: 16px; display: flex; flex-direction: column; gap: 4px; }
.area-tree button[aria-pressed] { color: inherit; border: 0; cursor: pointer; text-align: left; padding: 9px 24px; border-radius: var(--td-radius-default); font: inherit; background: transparent; overflow-wrap: anywhere; }
.area-tree button:first-of-type { font-weight: 600; padding-left: 10px; margin-top: 8px; }
.area-tree button[aria-pressed=true] { color: var(--td-brand-color); background: var(--td-brand-color-light); }
.section-title { margin: 3px 0 14px; }
.compact { display: none; }
.table-wrap { border: 1px solid var(--td-component-border); border-radius: var(--app-radius-md); overflow-x: auto; }
table { width: 100%; border-collapse: collapse; }
th,td { padding: 10px 12px; text-align: left; border-bottom: 1px solid var(--td-component-border); overflow-wrap: anywhere; }
th { font-weight: 500; background: var(--td-bg-color-secondarycontainer); }
td:last-child,th:last-child { text-align: right; }
tr:last-child td { border-bottom: 0; }
small { display: block; }
.pagination { justify-content: flex-end; margin-top: 10px; }
.empty { padding: 14px; margin: 0; }
@media (max-width: 650px) { th,td { padding: 8px 6px; } .heading { align-items: flex-start; } }
@media (max-width: 650px) {
  .area-layout { display: block; }
  .compact { display: inline-flex; margin-bottom: 8px; }
  .choose-area .area-content, .area-layout:not(.choose-area) .area-tree,
  .area-content th:nth-child(3), .area-content td:nth-child(3) { display: none; }
  .area-tree { border: 0; padding-right: 0; }
  .area-content td:last-child { min-width: 66px; }
  .area-content td:first-child { width: 33%; }
  .pagination { font-size: 12px; gap: 5px; }
}
</style>
