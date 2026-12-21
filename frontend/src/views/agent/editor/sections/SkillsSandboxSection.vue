<template>
  <div v-show="currentSection === 'skills' && isAgentMode" class="section">
    <div class="section-header">
      <h2>{{ $t('agent.editor.skillsConfig') }}</h2>
      <p class="section-description">{{ $t('settings.skills.center.description') }}</p>
    </div>
    <SectionSaveNotice mode="mixed" />

    <div class="settings-group">
      <div v-if="!hostOnly" class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.sandboxBackend') }}</label>
          <p class="desc">{{ $t('agent.editor.sandboxBackendHint') }}</p>
        </div>
        <div class="setting-control sandbox-select-control">
          <t-select
            v-model="formData.config.sandbox_config_id"
            :placeholder="$t('agent.editor.sandboxBackendDefault')"
            class="sandbox-config-select"
            filterable
            :popup-props="{ overlayClassName: 'sandbox-config-select-popup' }" :disabled="readOnly">
            <t-option value="" :label="$t('agent.editor.sandboxBackendDefault')" />
            <t-option
              v-for="cfg in sandboxConfigOptions"
              :key="cfg.id"
              :value="cfg.id"
              :label="cfg.name"
            >
              <div class="sandbox-option">
                <div class="sandbox-option__row">
                  <span class="sandbox-option__name">{{ cfg.name }}</span>
                  <span v-if="cfg.sandbox_type" class="sandbox-option__type">{{ backendLabel(cfg.sandbox_type) }}</span>
                </div>
                <div v-if="sandboxTargetLine(cfg)" class="sandbox-option__target">{{ sandboxTargetLine(cfg) }}</div>
              </div>
            </t-option>
          </t-select>
          <p v-if="selectedSandboxSummary" class="sandbox-selected-meta">{{ selectedSandboxSummary }}</p>
          <div class="sandbox-select-links">
            <a href="javascript:void(0)" class="go-settings-link"
              @click.prevent="uiStore.openSettings('sandbox')">
              {{ $t('agent.editor.goSandboxSettings') }}
            </a>
            <template v-if="hasSandboxSelected && canInstallSkills">
              <span class="sandbox-select-links__sep" aria-hidden="true">·</span>
              <a
                href="javascript:void(0)"
                class="go-settings-link"
                @click.prevent="openSkillSettings"
              >
                {{ $t('agent.editor.goSkillSettings') }}
              </a>
            </template>
          </div>
          <p v-if="sandboxConfigOptions.length === 0" class="desc empty-hint">
            {{ $t('agent.editor.sandboxNoConfigs') }}
          </p>
        </div>
      </div>

      <div class="setting-row">
        <div class="setting-info">
          <label>{{ $t('agent.editor.skillsSelection') }}
            <t-button v-if="canInstallSkills && !readOnly" size="small" variant="text" theme="primary"
              @click="showSkillAdd = true">{{ $t('settings.skills.addSkill') }}</t-button>
            <t-button v-if="grantAgentId && !readOnly" size="small" variant="text" theme="primary"
              @click="showGrantCopy = true">{{ $t('settings.skills.center.copy') }}</t-button>
            <t-button v-if="grantAgentId && !readOnly" size="small" variant="text" theme="primary"
              @click="showSkillCollections = true">{{ $t('settings.skills.center.collections') }}</t-button>
          </label>
          <p class="desc">{{ skillsSelectionHint }}</p>
        </div>
        <div class="setting-control sandbox-select-control">
          <t-radio-group v-model="skillsSelectionMode" :disabled="readOnly">
            <t-radio-button value="all" :disabled="!canEnableSkills">{{ $t('agent.editor.skillsAll') }}</t-radio-button>
            <t-radio-button value="selected" :disabled="!canEnableSkills">{{ $t('agent.editor.skillsSelected') }}</t-radio-button>
            <t-radio-button value="none">{{ $t('agent.editor.skillsNone') }}</t-radio-button>
          </t-radio-group>
          <p v-if="!hasSandboxSelected && !hasPromptOption && sandboxConfigOptions.length > 1" class="desc empty-hint">
            {{ $t('agent.editor.skillsNeedSandbox') }}
          </p>
          <p v-else-if="hasSandboxSelected && skillCatalog.length === 0" class="desc empty-hint">
            <span>{{ $t('agent.editor.noSkillsAvailable') }}</span>
            <a
              v-if="canInstallSkills"
              href="javascript:void(0)"
              class="go-settings-link"
              @click.prevent="openSkillSettings"
            >
              {{ $t('agent.editor.goSkillSettings') }}
            </a>
          </p>
        </div>
      </div>

      <p v-if="skillSyncFailed || !catalogReady" class="desc" role="alert">
        {{ $t('settings.skills.center.stale') }}
        <t-button variant="text" @click="refreshBindings">{{ $t('common.retry') }}</t-button>
      </p>
      <div v-if="showCatalogSkillList" class="setting-row setting-row-vertical">
        <div class="setting-control setting-control-full">
          <t-checkbox-group
            v-model="formData.config.selected_skills"
            class="skill-pick-list" :disabled="readOnly">
            <section
              v-for="group in catalogSkillGroups"
              :key="group.key"
              class="skill-pick-group"
              :class="`skill-pick-group--${group.key}`"
            >
              <header class="skill-pick-group__header">
                <span class="skill-pick-group__bar" />
                <span class="skill-pick-group__title">{{ group.label }}</span>
                <span class="skill-pick-group__count">{{ group.skills.length }}</span>
              </header>
              <article
                v-for="skill in group.skills"
                :key="skill.name"
                class="skill-pick"
                :class="{
                  'skill-pick--ready': skill.selectable,
                  'skill-pick--pending': !skill.selectable,
                  'skill-pick--busy': isSkillBusy(skill),
                }"
              >
                <t-checkbox
                  v-if="skillsSelectionMode === 'selected' && !(grantAgentId && skill.bundle_sha256) && !canPreselect(skill)"
                  :value="skill.name"
                  :disabled="readOnly || !skill.selectable"
                  class="skill-pick__check"
                />
                <div class="skill-pick__badge" aria-hidden="true">
                  <t-icon :name="SKILL_ICON" size="16px" />
                </div>
                <div class="skill-pick__body">
                  <div class="skill-pick__title-row">
                    <span class="skill-name" :title="skill.name">{{ skill.name }}</span>
                    <span v-if="skill.version" class="skill-pick__hint">{{ skill.version }}</span>
                    <span v-if="pendingSkills[skill.id] && !skill.grant?.selected" class="skill-pick__hint skill-pick__hint--upgrade">
                      {{ $t('settings.skills.center.' + (pendingSkills[skill.id] === skill.bundle_sha256 ? 'unconfirmed' : 'conflict')) }}
                    </span>
                    <span v-if="skill.grant" class="skill-pick__hint">
                      {{ $t('settings.skills.center.granted') }} · {{ $t('settings.skills.center.' + skill.grant.execution) }}
                      · {{ $t('settings.skills.center.' + (skill.grant.selected ? 'selected' : 'idle')) }}
                      <template v-if="skill.grant.bundle_sha256 !== skill.bundle_sha256">
                        · {{ $t('settings.skills.center.obsolete') }}
                      </template>
                    </span>
                    <span
                      v-if="!skill.selectable"
                      class="skill-pick__hint"
                      :class="{ 'skill-pick__hint--busy': isSkillBusy(skill) }"
                    >
                      <t-icon :name="skillStatusIcon(skill)" size="14px" />
                      {{ skillStatusHint(skill) }}
                    </span>
                    <span
                      v-if="skill.selectable && skill.servedNote"
                      class="skill-pick__hint"
                      :class="{ 'skill-pick__hint--busy': isSkillBusy(skill) }"
                    >
                      <t-icon :name="isSkillBusy(skill) ? 'refresh' : 'error-circle'" size="14px" />
                      {{ skill.servedNote }}
                    </span>
                    <span
                      v-if="canUpgradeSkillRow(skill)"
                      class="skill-pick__hint skill-pick__hint--upgrade"
                    >
                      <t-icon name="arrow-up" size="14px" />
                      {{ skillUpgradeHint(skill) }}
                    </span>
                  </div>
                  <p
                    v-if="skill.description"
                    class="skill-desc"
                    :title="skill.description"
                  >{{ skill.description }}</p>
                </div>
                <t-button v-if="canPreselect(skill)" size="small" variant="text" theme="primary"
                  :disabled="saving" @click.stop="togglePreselection(skill)">
                  {{ $t('settings.skills.center.' + (preselected[skill.id] ? 'preselected' : 'preselect')) }}
                </t-button>
                <t-button v-else-if="grantAgentId && skill.bundle_sha256 && !readOnly"
                  size="small" variant="text" theme="primary" :disabled="saving || !catalogReady || skillSyncFailed"
                  @click.stop="grantItem = skill">
                  {{ $t('settings.skills.center.' + (!skill.grant ? 'enable' : skill.grant.selected ? 'disable' : 'select')) }}
                </t-button>
                <t-button
                  v-if="canInstallSkillRow(skill)"
                  size="small"
                  variant="text"
                  theme="primary"
                  :loading="installingCatalogId === skill.id"
                  :title="installsAnUpgrade(skill) ? (hostOnly ? $t('agent.editor.hostUpgradeOnThisComputer') : $t('agent.editor.upgradeOnThisSandbox')) : (hostOnly ? $t('agent.editor.hostInstallToThisComputer') : $t('agent.editor.installToThisSandbox'))"
                  @click.stop="installCatalogToCurrent(skill)"
                >
                  {{ installsAnUpgrade(skill) ? $t('settings.skills.upgrade') : $t('agent.editor.installShort') }}
                </t-button>
                <t-button
                  v-else-if="canUpgradeSkillRow(skill)"
                  size="small"
                  variant="text"
                  theme="primary"
                  :loading="installingCatalogId === skill.id"
                  :title="hostOnly ? $t('agent.editor.hostUpgradeOnThisComputer') : $t('agent.editor.upgradeOnThisSandbox')"
                  @click.stop="installCatalogToCurrent(skill)"
                >
                  {{ $t('settings.skills.upgrade') }}
                </t-button>
                <t-button
                  v-else-if="canInstallSkills && isSkillBusy(skill)"
                  size="small"
                  variant="text"
                  theme="primary"
                  :title="$t('agent.editor.viewInstallProgress')"
                  @click.stop="openSkillInstallProgress(skill)"
                >
                  {{ $t('agent.editor.viewInstallProgress') }}
                </t-button>
              </article>
            </section>
          </t-checkbox-group>
        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import SectionSaveNotice from '../SectionSaveNotice.vue'
import { SKILL_ICON } from '@/types/mention'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  backendLabel,
  canEnableSkills,
  canInstallSkillRow,
  canInstallSkills,
  canPreselect,
  canUpgradeSkillRow,
  catalogReady,
  catalogSkillGroups,
  currentSection,
  formData,
  grantAgentId,
  grantItem,
  hasPromptOption,
  hasSandboxSelected,
  hostOnly,
  installCatalogToCurrent,
  installingCatalogId,
  installsAnUpgrade,
  isAgentMode,
  isSkillBusy,
  openSkillInstallProgress,
  openSkillSettings,
  pendingSkills,
  preselected,
  readOnly,
  refreshBindings,
  sandboxConfigOptions,
  sandboxTargetLine,
  saving,
  selectedSandboxSummary,
  showCatalogSkillList,
  showGrantCopy,
  showSkillAdd,
  showSkillCollections,
  skillCatalog,
  skillStatusHint,
  skillStatusIcon,
  skillSyncFailed,
  skillUpgradeHint,
  skillsSelectionHint,
  skillsSelectionMode,
  togglePreselection,
  uiStore,
} = useAgentEditorContext()
</script>
