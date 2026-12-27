import { computed, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { Router } from 'vue-router';
import type { CustomAgent } from '@/api/agent';
import type { SkillCatalogItem, SkillGrant } from '@/api/skill';
import type { SandboxConfigRecord } from '@/api/system';
import { toolboxLocation } from '../../../config/toolbox';
import type { useAuthStore } from '@/stores/auth';
import type { useChatResourcesStore } from '@/stores/chatResources';
import type { useDeploymentCapabilitiesStore } from '@/stores/deploymentCapabilities';
import type { useEditorResourcesStore } from '@/stores/editorResources';
import { HOST_SKILL_TARGET_ID, hostSkillTargetRecord, hostSkillsOnly } from '../../../utils/skillTarget';
import { installUpgradable, servedPreviousText, upgradeVersions } from '../../../utils/skillUpgrade';
import type { AgentEditorDraft, CatalogSkillRow } from './agentEditorContext';

export interface UseAgentSkillBindingsParams {
  props: { visible: boolean; agent?: CustomAgent | null; readOnly?: boolean };
  editorMode: ComputedRef<'create' | 'edit'>;
  editorAgent: ComputedRef<CustomAgent | null>;
  formData: Ref<AgentEditorDraft>;
  authStore: ReturnType<typeof useAuthStore>;
  chatResources: ReturnType<typeof useChatResourcesStore>;
  editorResources: ReturnType<typeof useEditorResourcesStore>;
  deploymentCapabilities: ReturnType<typeof useDeploymentCapabilitiesStore>;
  router: Router;
  t: (key: string, params?: Record<string, unknown>) => string;
  getEditorInitGeneration: () => number;
  getSyncInstalledSkills: () => (force?: boolean, preserveSelection?: boolean) => Promise<void>;
  MessagePlugin: { warning: (msg: string) => void; success: (msg: string) => void; error: (msg: string) => void };
  installSkillCatalog: (skillId: string, sandboxIds: string[]) => Promise<any>;
  isNamedSandboxBackend: (sandboxType?: string) => boolean;
}

export function useAgentSkillBindings({
  props,
  editorMode,
  editorAgent,
  formData,
  authStore,
  chatResources,
  editorResources,
  deploymentCapabilities,
  router,
  t,
  getEditorInitGeneration,
  getSyncInstalledSkills,
  MessagePlugin,
  installSkillCatalog,
  isNamedSandboxBackend,
}: UseAgentSkillBindingsParams) {
  const skillCatalog = ref<SkillCatalogItem[]>([]);
  const catalogReady = ref(false);
  const installingCatalogId = ref('');
  const skillsSelectionMode = ref<'all' | 'selected' | 'none'>('none');
  const hostOnly = computed(() => hostSkillsOnly(
    deploymentCapabilities.isSupported('settings.sandbox.remote'),
    deploymentCapabilities.isSupported('settings.sandbox.host'),
  ));
  // Where this agent's skills install and run.
  const skillTargetId = computed(() =>
    hostOnly.value ? HOST_SKILL_TARGET_ID : (formData.value.config.sandbox_config_id || ''),
  );
  const hasSandboxSelected = computed(() => !!skillTargetId.value);
  const showSkillAdd = ref(false);
  const showGrantCopy = ref(false);
  const showSkillCollections = ref(false);
  const grantItem = ref<SkillCatalogItem | null>(null);
  const skillGrants = ref<SkillGrant[]>([]);
  const grantAgentId = computed(() => props.visible && authStore.hasRole('admin') && editorMode.value === 'edit'
    && editorAgent.value?.tenant_id === authStore.effectiveTenantId ? editorAgent.value?.id : undefined);
  const hasPromptGrant = computed(() => skillGrants.value.some(row => row.execution === 'prompt'));
  const hasPromptOption = computed(() => hasPromptGrant.value || skillCatalog.value.some(item => item.execution === 'prompt'));
  const preselected = ref<Record<string, string>>({});
  const pendingSkills = ref<Record<string, string>>({});
  const skillSyncFailed = ref(false);

  function canPreselect(skill: SkillCatalogItem) {
    return editorMode.value === 'create' && canInstallSkills.value && !props.readOnly
      && skill.execution === 'prompt' && !!skill.bundle_sha256;
  }

  function togglePreselection(skill: SkillCatalogItem) {
    if (!canPreselect(skill) || !skill.bundle_sha256) return;
    if (preselected.value[skill.id]) delete preselected.value[skill.id];
    else {
      if (Object.keys(preselected.value).length >= 50) return MessagePlugin.warning(t('settings.skills.center.batchHint'));
      skillsSelectionMode.value = 'selected';
      preselected.value[skill.id] = skill.bundle_sha256;
    }
  }

  let skillRequest = 0;
  let selectionSync = 0;
  const nextSkillRequest = () => ++skillRequest;
  const getSkillRequest = () => skillRequest;
  const nextSelectionSync = () => ++selectionSync;
  const getSelectionSync = () => selectionSync;

  async function closeSkillAction() {
    showSkillAdd.value = false;
    grantItem.value = null;
    if (props.visible) await getSyncInstalledSkills()(true);
  }

  watch([grantAgentId, () => props.visible, () => authStore.effectiveTenantId], () => {
    skillRequest++;
    selectionSync++;
    showGrantCopy.value = false;
    showSkillCollections.value = false;
    skillGrants.value = [];
    preselected.value = {};
    pendingSkills.value = {};
    skillSyncFailed.value = false;
    skillCatalog.value = [];
    catalogReady.value = false;
    showSkillAdd.value = false;
    grantItem.value = null;
  }, { flush: 'sync' });

  const canEnableSkills = computed(() =>
    hostOnly.value || hasPromptOption.value || hasSandboxSelected.value || namedSandboxConfigs().length === 1 || !!grantAgentId.value,
  );
  const canInstallSkills = computed(() => !props.readOnly && authStore.hasRole('admin') &&
    (!editorAgent.value?.tenant_id || editorAgent.value.tenant_id === authStore.effectiveTenantId));

  const catalogSkillRows = computed<CatalogSkillRow[]>(() => {
    const sandboxId = skillTargetId.value;
    const grants = new Map(skillGrants.value.map(row => [row.catalog_id, row]));
    return skillCatalog.value.map((item) => {
      const grant = grants.get(item.id);
      const inst = sandboxId
        ? (item.installations || []).find((row) => row.sandbox_config_id === sandboxId)
        : undefined;
      const installStatus = inst?.status || '';
      const installEnabled = Boolean(inst?.enabled);
      const installed = Boolean(inst) && installStatus !== 'removed';
      const servedNote = inst ? servedPreviousText(t, inst) : '';
      const selectable = grant?.execution === 'prompt' || (installEnabled && (installStatus === 'ready' || Boolean(servedNote))
        && (!grant || grant.bundle_sha256 === inst?.bundle_sha256));
      const upgradable = Boolean(inst && installUpgradable(item, inst));
      return {
        ...item, grant, installed, selectable, installStatus, installEnabled,
        upgradable, installVersion: inst?.version || '', servedNote,
      };
    });
  });

  const showCatalogSkillList = computed(() =>
    (skillsSelectionMode.value !== 'none' || !!grantAgentId.value || (canInstallSkills.value && hasPromptOption.value))
    && (hasSandboxSelected.value || hasPromptOption.value || !!grantAgentId.value)
    && catalogSkillRows.value.length > 0,
  );

  const skillsSelectionHint = computed(() => {
    if (grantAgentId.value || skillCatalog.value.some(item => item.execution === 'prompt')) return t('settings.skills.center.scope');
    if (hostOnly.value) {
      if (skillsSelectionMode.value === 'all') return t('agent.editor.hostSkillsAllListHint');
      if (skillsSelectionMode.value === 'selected') return t('agent.editor.hostSelectSkillsDesc');
      return t('agent.editor.hostSkillsSelectionDesc');
    }
    if (skillsSelectionMode.value === 'all') return t('agent.editor.skillsAllListHint');
    if (skillsSelectionMode.value === 'selected') return t('agent.editor.selectSkillsDesc');
    return t('agent.editor.skillsSelectionDesc');
  });

  const catalogSkillGroups = computed(() => {
    const ready = catalogSkillRows.value.filter((skill) => skill.selectable);
    const pending = catalogSkillRows.value.filter((skill) => !skill.selectable);
    const groups: { key: 'ready' | 'pending'; label: string; skills: CatalogSkillRow[] }[] = [];
    if (ready.length) {
      groups.push({
        key: 'ready',
        label: t('agent.editor.skillsGroupAvailable'),
        skills: ready,
      });
    }
    if (pending.length) {
      groups.push({
        key: 'pending',
        label: t('agent.editor.skillsGroupUnavailable'),
        skills: pending,
      });
    }
    return groups;
  });

  function skillStatusHint(skill: CatalogSkillRow): string {
    if (canPreselect(skill)) return t('settings.skills.center.prompt');
    if (!skill.grant && skill.execution === 'prompt') return t('settings.skills.center.notGranted');
    if (!hasSandboxSelected.value) return t('settings.skills.center.sandboxHint');
    if (!skill.installed) return t('agent.editor.skillNotInstalled');
    if (skill.installStatus === 'installing') return t('settings.sandbox.skillStatusInstalling');
    if (skill.installStatus === 'failed') return t('settings.sandbox.skillStatusFailed');
    if (skill.installStatus === 'removing') return t('settings.sandbox.skillStatusRemoving');
    if (skill.installStatus === 'ready' && !skill.installEnabled) {
      return hostOnly.value ? t('agent.editor.hostSkillDisabled') : t('agent.editor.skillDisabledOnSandbox');
    }
    return t('agent.editor.skillNotReady');
  }

  function skillStatusIcon(skill: CatalogSkillRow): string {
    if (!skill.installed || skill.installStatus === 'failed') return 'download';
    if (skill.installStatus === 'installing' || skill.installStatus === 'removing') return 'refresh';
    if (skill.installStatus === 'ready' && !skill.installEnabled) return 'close-circle';
    return 'time';
  }

  function isSkillBusy(skill: CatalogSkillRow): boolean {
    return skill.installStatus === 'installing' || skill.installStatus === 'removing';
  }

  function canInstallSkillRow(skill: CatalogSkillRow): boolean {
    if (skill.execution === 'prompt') return false;
    if (!canInstallSkills.value || !hasSandboxSelected.value) return false;
    return !skill.installed || skill.installStatus === 'failed';
  }

  function canUpgradeSkillRow(skill: CatalogSkillRow): boolean {
    return canInstallSkills.value && hasSandboxSelected.value && skill.upgradable;
  }

  function installsAnUpgrade(skill: CatalogSkillRow): boolean {
    return skill.upgradable || Boolean(skill.servedNote);
  }

  function skillUpgradeHint(skill: CatalogSkillRow): string {
    const versions = upgradeVersions(skill, { version: skill.installVersion });
    return versions
      ? t('settings.skills.upgradeFromTo', versions)
      : t('settings.skills.upgradeAvailable');
  }

  function namedSandboxConfigs(): SandboxConfigRecord[] {
    return chatResources.sandboxConfigs.filter((cfg) => isNamedSandboxBackend(cfg.sandbox_type));
  }

  function autoBindSoleSandbox() {
    if (!catalogReady.value || hasPromptOption.value || grantAgentId.value) return;
    if (hostOnly.value) return;
    if (skillsSelectionMode.value === 'none') return;
    if (formData.value.config.sandbox_config_id) return;
    const configs = namedSandboxConfigs();
    if (configs.length === 1) {
      formData.value.config.sandbox_config_id = configs[0].id;
    }
  }

  function openSkillSettings(requestClose: (after?: () => void) => void) {
    if (!props.visible || !canInstallSkills.value) return;
    const configId = skillTargetId.value;
    const current = skillManagementGuard(configId);
    requestClose(() => {
      if (current()) void router.push(toolboxLocation('skills', configId || undefined));
    });
  }

  const showSkillProgress = ref(false);
  const skillProgressRecord = ref<SandboxConfigRecord | null>(null);
  const skillProgressId = ref('');
  const skillProgressTitle = ref('');
  const skillProgressDesc = computed(() => {
    const record = skillProgressRecord.value;
    if (!record) return '';
    return t('settings.skills.manageDrawerDesc', { name: record.name });
  });

  function sandboxRecordById(configId: string): SandboxConfigRecord | undefined {
    if (hostOnly.value && configId === HOST_SKILL_TARGET_ID) return hostSkillTargetRecord(t('settings.skills.hostTarget'));
    return chatResources.sandboxConfigs.find((cfg) => cfg.id === configId);
  }

  function installOnCurrentSandbox(skill: CatalogSkillRow, configId: string) {
    return (skill.installations || []).find((row) => row.sandbox_config_id === configId);
  }

  let skillScope = 0;
  let progressRequest = 0;
  function resetSkillManagement() {
    ++skillScope;
    ++skillRequest;
    installingCatalogId.value = '';
    showSkillProgress.value = false;
    skillProgressRecord.value = null;
    skillProgressId.value = '';
    skillProgressTitle.value = '';
  }

  function skillManagementGuard(configId: string) {
    const visit = getEditorInitGeneration();
    const scope = skillScope;
    return () => visit === getEditorInitGeneration() && scope === skillScope &&
      props.visible && canInstallSkills.value && configId === skillTargetId.value;
  }

  async function openSkillInstallProgress(skill: CatalogSkillRow, requestClose: (after?: () => void) => void) {
    const configId = skillTargetId.value;
    const current = skillManagementGuard(configId);
    if (!current()) return;
    const request = ++progressRequest;
    if (!sandboxRecordById(configId)) return openSkillSettings(requestClose);
    let inst = installOnCurrentSandbox(skill, configId);
    if (!inst?.skill_id) {
      await getSyncInstalledSkills()(true);
      if (!current() || request !== progressRequest) return;
      const latest = catalogSkillRows.value.find(row => row.id === skill.id);
      inst = latest ? installOnCurrentSandbox(latest, configId) : undefined;
    }
    const record = sandboxRecordById(configId);
    if (!record) return;
    if (!inst?.skill_id) return openSkillSettings(requestClose);
    skillProgressRecord.value = record;
    skillProgressId.value = inst.skill_id;
    skillProgressTitle.value = skill.name;
    showSkillProgress.value = true;
  }

  function onSkillProgressUpdated() {
    if (props.visible && canInstallSkills.value && showSkillProgress.value &&
        skillProgressRecord.value?.id === skillTargetId.value) void getSyncInstalledSkills()(true);
  }

  async function installCatalogToCurrent(skill: CatalogSkillRow) {
    const configId = skillTargetId.value;
    const current = skillManagementGuard(configId);
    if (!current() || !sandboxRecordById(configId) || installingCatalogId.value ||
        (!canInstallSkillRow(skill) && !canUpgradeSkillRow(skill))) return;
    installingCatalogId.value = skill.id;
    const upgrading = installsAnUpgrade(skill);
    try {
      const res = await installSkillCatalog(skill.id, [configId]);
      if (!current()) return;
      const failed = Object.keys(res?.data?.errors || {}).length;
      if (failed > 0) {
        MessagePlugin.warning(t('settings.skills.installPartial', { failed }));
      } else {
        MessagePlugin.success(t(upgrading ? 'settings.skills.upgradeAccepted' : 'settings.skills.installAccepted'));
      }
      await getSyncInstalledSkills()(true);
    } catch (e: any) {
      if (current()) MessagePlugin.error(e?.message || t('settings.sandbox.skillUploadFailed'));
    } finally {
      if (current()) installingCatalogId.value = '';
    }
  }

  // 空间内的具名沙箱后端配置。始终包含当前已选中的那份，即使它已被删除。
  const sandboxConfigOptions = computed(() => {
    const configs = chatResources.sandboxConfigs.filter((cfg) => isNamedSandboxBackend(cfg.sandbox_type));
    const selected = formData.value.config.sandbox_config_id;
    if (!selected || configs.some((cfg) => cfg.id === selected)) return configs;
    return [
      ...configs,
      { id: selected, name: t('agent.editor.sandboxBackendMissing'), sandbox_type: '' } as SandboxConfigRecord,
    ];
  });
  const backendLabel = (type: string) =>
    type ? t(`settings.sandbox.backends.${type}`) : t('common.error');

  function sandboxTargetLine(cfg: SandboxConfigRecord): string {
    if (cfg.sandbox_type === 'docker') {
      return cfg.config?.docker?.image?.trim() || '';
    }
    const remote = cfg.config?.e2b || cfg.config?.cube;
    const raw = remote?.api_url?.trim() || '';
    if (!raw) return '';
    try {
      return new URL(raw).host;
    } catch {
      return raw;
    }
  }

  const selectedSandboxSummary = computed(() => {
    const id = formData.value.config.sandbox_config_id;
    const cfg = sandboxConfigOptions.value.find((item) => item.id === id);
    if (!cfg?.sandbox_type) return '';
    const parts = [backendLabel(cfg.sandbox_type), sandboxTargetLine(cfg)];
    const desc = cfg.description?.trim();
    if (desc) parts.push(desc);
    return parts.filter(Boolean).join(' · ');
  });

  watch([
    () => props.visible, () => props.agent?.id, () => editorAgent.value?.id, canInstallSkills,
    () => authStore.effectiveTenantId, () => authStore.user?.id, () => authStore.currentTenantRole,
    skillTargetId, () => sandboxRecordById(skillTargetId.value)?.id,
  ], resetSkillManagement, { flush: 'sync' });

  let catalogPollTimer: number | null = null;

  function stopCatalogPoll() {
    if (catalogPollTimer != null) {
      window.clearInterval(catalogPollTimer);
      catalogPollTimer = null;
    }
  }

  watch(
    [() => props.visible, catalogSkillRows],
    () => {
      const busy = catalogSkillRows.value.some((skill) =>
        skill.installStatus === 'installing' || skill.installStatus === 'removing',
      );
      if (!props.visible || !busy) {
        stopCatalogPoll();
        return;
      }
      if (catalogPollTimer != null) return;
      catalogPollTimer = window.setInterval(() => {
        void getSyncInstalledSkills()(true);
      }, 2500);
    },
    { flush: 'post' },
  );

  return {
    skillCatalog,
    catalogReady,
    installingCatalogId,
    skillsSelectionMode,
    hostOnly,
    skillTargetId,
    hasSandboxSelected,
    showSkillAdd,
    showGrantCopy,
    showSkillCollections,
    grantItem,
    skillGrants,
    grantAgentId,
    hasPromptGrant,
    hasPromptOption,
    preselected,
    pendingSkills,
    skillSyncFailed,
    canPreselect,
    togglePreselection,
    nextSkillRequest,
    getSkillRequest,
    nextSelectionSync,
    getSelectionSync,
    closeSkillAction,
    canEnableSkills,
    canInstallSkills,
    catalogSkillRows,
    showCatalogSkillList,
    skillsSelectionHint,
    catalogSkillGroups,
    skillStatusHint,
    skillStatusIcon,
    isSkillBusy,
    canInstallSkillRow,
    canUpgradeSkillRow,
    installsAnUpgrade,
    skillUpgradeHint,
    namedSandboxConfigs,
    autoBindSoleSandbox,
    openSkillSettings,
    showSkillProgress,
    skillProgressRecord,
    skillProgressId,
    skillProgressTitle,
    skillProgressDesc,
    sandboxRecordById,
    resetSkillManagement,
    openSkillInstallProgress,
    onSkillProgressUpdated,
    installCatalogToCurrent,
    sandboxConfigOptions,
    backendLabel,
    sandboxTargetLine,
    selectedSandboxSummary,
    stopCatalogPoll,
  };
}
