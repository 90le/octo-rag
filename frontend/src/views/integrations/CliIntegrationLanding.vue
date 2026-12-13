<template>
  <IntegrationLandingLayout
    :title="$t('integrations.cli.title')"
    :subtitle="$t('integrations.cli.subtitle')"
    variant="cli"
  >
    <template #actions>
      <IntegrationExternalCta
        :label="$t('integrations.cli.docs')"
        :hint="$t('integrations.cli.docsHint')"
        @click="openDocs"
      >
        <template #icon><t-icon name="code" /></template>
      </IntegrationExternalCta>
    </template>

    <template #tags>
      <t-radio-group v-model="selectedCommand" :aria-label="$t('integrations.cli.commandName')">
        <t-radio-button v-for="name in CLI_COMMANDS" :key="name" :value="name">{{ name }}</t-radio-button>
      </t-radio-group>
    </template>

    <template #main>
      <div class="landing-group">
        <section class="setting-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t('integrations.cli.quickstart') }}</h4>
          <ol class="landing-steps">
            <li v-for="(step, index) in quickStart.steps" :key="step.key" class="landing-step">
              <span class="landing-step-num">{{ index + 1 }}</span>
              <div class="landing-step-body">
                <div class="landing-step-title">{{ $t(`integrations.cli.${step.key}Title`) }}</div>
                <p class="landing-step-desc">{{ $t(`integrations.cli.${step.key}Desc`, { command: selectedCommand }) }}</p>
                <div class="landing-step-embed code-toolbar">
                  <pre class="code-toolbar__code">{{ step.command }}</pre>
                  <t-button
                    class="code-toolbar__copy"
                    size="small"
                    variant="text"
                    shape="square"
                    :title="$t('integrations.cli.copy')"
                    :aria-label="$t('integrations.cli.copy')"
                    @click="copy(step.command)"
                  >
                    <t-icon name="file-copy" size="16px" />
                  </t-button>
                </div>
              </div>
            </li>
          </ol>
        </section>
      </div>
    </template>

    <template #aside>
      <div class="landing-group">
        <section v-for="example in quickStart.examples" :key="example.key" class="setting-drawer__section">
          <h4 class="setting-drawer__section-title">{{ $t(`integrations.cli.${example.key}Title`) }}</h4>
          <p class="field-desc">{{ $t(`integrations.cli.${example.key}Desc`, { command: selectedCommand }) }}</p>
          <div class="code-toolbar">
            <pre class="code-toolbar__code">{{ example.command }}</pre>
            <t-button
              class="code-toolbar__copy"
              size="small"
              variant="text"
              shape="square"
              :title="$t('integrations.cli.copy')"
              :aria-label="$t('integrations.cli.copy')"
              @click="copy(example.command)"
            >
              <t-icon name="file-copy" size="16px" />
            </t-button>
          </div>
        </section>
      </div>
    </template>
  </IntegrationLandingLayout>
</template>

<script setup lang="ts">
import { computed, ref } from 'vue'
import { docsUrl } from '@/utils/docsUrl'
import { useApiBaseUrlDisplay } from '@/composables/useApiBaseUrlDisplay'
import { copyWithToast } from '@/utils/clipboard'
import IntegrationLandingLayout from './IntegrationLandingLayout.vue'
import IntegrationExternalCta from './IntegrationExternalCta.vue'
import { buildCLIQuickStart, CLI_COMMANDS, type CLICommand } from './cliIntegration'

const { apiBaseUrlDisplay } = useApiBaseUrlDisplay()
const selectedCommand = ref<CLICommand>(CLI_COMMANDS[0])
const quickStart = computed(() =>
  buildCLIQuickStart(apiBaseUrlDisplay.value, window.location.origin, selectedCommand.value),
)

const copy = (command: string) => copyWithToast(command, 'integrations.cli.copied')
const openDocs = () => {
  window.open(docsUrl('cli'), '_blank', 'noopener,noreferrer')
}
</script>
