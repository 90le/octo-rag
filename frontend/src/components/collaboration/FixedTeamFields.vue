<template>
  <div class="fixed">
    <t-input v-model="team.scenario" :placeholder="tr('scenario')" :aria-label="tr('scenario')" :maxlength="500" />
    <t-textarea v-model="team.instructions" :placeholder="tr('instructions')" :aria-label="tr('instructions')" :maxlength="3000" />
    <label>{{ tr('coordinator') }}</label>
    <t-select v-model="team.coordinator_agent_id" clearable filterable :options="leaders"
      :aria-label="tr('coordinator')" :placeholder="tr('entry')" />
    <p v-if="!team.coordinator_agent_id">{{ tr('entry') }}</p>
    <div v-for="seat in team.seats" :key="seat.name" class="seat">
      <div class="row">
        <strong>{{ title(seat) }}</strong>
        <t-button size="small" theme="danger" variant="text" @click="remove(seat.name)">{{ t('agentTeam.removeMember') }}</t-button>
      </div>
      <t-input v-model="seat.role" :maxlength="500" :aria-label="t('agentTeam.role')" :placeholder="t('agentTeam.role')" />
      <details>
        <summary>{{ tr('advanced') }}</summary>
        <t-checkbox v-model="seat.optional">{{ tr('optional') }}</t-checkbox>
        <template v-if="seat.kind === 'local'">
          <t-select v-model="seat.depends_on" multiple clearable :options="others(seat)"
            :aria-label="tr('depends')" :placeholder="tr('depends')" />
          <t-select v-model="seat.review_of" clearable :options="others(seat)"
            :aria-label="tr('review')" :placeholder="tr('review')" />
        </template>
      </details>
    </div>
    <t-select :value="''" filterable :options="available" :loading="loading" :disabled="team.seats.length >= MAX_TEAM_MEMBERS"
      :placeholder="t('agentTeam.addMember')" :aria-label="t('agentTeam.addMember')" @change="add" />
    <p v-if="failed" role="alert">{{ t('agentTeam.server.failed') }}
      <t-button variant="text" @click="load">{{ t('common.retry') }}</t-button>
    </p>
    <p v-else-if="!loading && !valid" role="alert">{{ tr('invalid') }}</p>
    <p v-if="team.seats.length">{{ tr('preview') }} · {{ leaders.find(l => l.value === team.coordinator_agent_id)?.label || (team.coordinator_agent_id ? t('agentTeam.unavailable') : tr('entry')) }}
      → {{ team.seats.map(s => title(s) + ' · ' + s.role).join(' / ') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { listInternalExperts } from '@/api/internalExpert'
import { relayTargets } from '@/api/octoRelay'
import type { FixedTeam, TeamSeat } from '@/api/teamTemplates'
import { MAX_TEAM_MEMBERS, nextMemberName, type TeamResources } from '@/utils/agentTeam'
import { validRoster, type Candidate } from '@/utils/fixedTeam'

const team = defineModel<FixedTeam>({ required: true })
const props = defineProps<{ lead: string; products: boolean; resources: TeamResources }>()
const { t } = useI18n()
const tr = (key: string) => t('agentTeam.fixed.' + key)
const catalog = ref<Candidate[]>([])
const failed = ref(false), loading = ref(true)
let active = true
onBeforeUnmount(() => { active = false })
onMounted(load)
async function load() {
  failed.value = false
  loading.value = true
  catalog.value = []
  try {
    const { data } = await listInternalExperts()
    const rows: Candidate[] = data.filter(e => e.status === 'published' && e.allow_delegation && e.permissions.includes('invoke'))
      .map(e => ({ kind: 'local', label: e.name, ref: e.agent_id, revision: e.revision }))
    if (props.products) {
      for (let offset = 0; active; offset += 100) {
        const page = await relayTargets(offset)
        for (const bot of page.data) {
          if (bot.enabled) rows.push({ kind: 'octo_product', label: bot.name || bot.id, ref: bot.id, revision: bot.revision })
        }
        if (page.data.length < 100) break
      }
    }
    if (active) catalog.value = rows
  } catch { failed.value = true }
  finally { loading.value = false }
}
const choices = computed(() => catalog.value.filter(c => c.kind === 'octo_product' ||
  (c.ref !== props.lead && props.resources.agents.some(a => a.value === c.ref)))
  .map(c => ({ ...c, coordinator: c.kind === 'local' && props.resources.coordinators?.includes(c.ref) })))
const valid = computed(() => !loading.value && !failed.value && validRoster(team.value, props.lead, choices.value))
defineExpose({ valid })
const title = (s: TeamSeat) => [tr(s.kind), s.display_name || s.ref, 'v' + s.revision].join(' · ')
const others = (seat: TeamSeat) => team.value.seats.filter(s => s !== seat).map(s => ({ label: title(s), value: s.name }))
const unused = computed(() => choices.value.filter(c => !team.value.seats.some(s => s.kind === c.kind && s.ref === c.ref)))
const leaders = computed(() => unused.value.filter(c => c.coordinator).map(c => ({ label: c.label, value: c.ref })))
const available = computed(() => unused.value.filter(c => c.kind !== 'local' || team.value.coordinator_agent_id !== c.ref)
  .map(c => ({ label: tr(c.kind) + ' · ' + c.label + ' · v' + c.revision, value: c.kind + ':' + c.ref })))
function add(value: unknown) {
  const c = choices.value.find(x => x.kind + ':' + x.ref === value)
  if (!c || !available.value.some(o => o.value === value) || team.value.seats.length >= MAX_TEAM_MEMBERS) return
  team.value.seats.push({ name: nextMemberName(team.value.seats), display_name: c.label,
    kind: c.kind, ref: c.ref, revision: c.revision, role: '' })
}
function remove(name: string) {
  team.value.seats = team.value.seats.filter(s => s.name !== name)
  for (const seat of team.value.seats) {
    seat.depends_on = seat.depends_on?.filter(d => d !== name)
    if (seat.review_of === name) delete seat.review_of
  }
}
</script>

<style scoped>
.fixed, .seat, details[open] { display: grid; gap: 8px; grid-template-columns: minmax(0, 1fr); }
.seat { border-top: 1px solid var(--td-component-border); padding: 10px 0; }
.row { display: flex; justify-content: space-between; align-items: center; gap: 8px; }
summary { cursor: pointer; }
p, summary { margin: 0; color: var(--td-text-color-secondary); font-size: var(--app-text-sm); }
p, strong { overflow-wrap: anywhere; }
p[role=alert] { color: var(--td-error-color); }
</style>
