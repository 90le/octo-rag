<template>
  <div v-show="currentSection === 'prompts'" class="section section--prompts">
    <div class="prompts-panel">
      <div class="prompts-panel__header">
        <div class="section-header section-header--compact">
          <h2>{{ $t('agent.editor.promptsConfig') }}</h2>
          <p class="section-description">{{ $t('agent.editor.promptsConfigDesc') }}</p>
        </div>

        <nav v-if="promptNavItems.length > 1" class="prompts-outline"
          :aria-label="$t('agentEditor.promptNav.ariaLabel')">
          <button v-for="item in promptNavItems" :key="item.key" type="button"
            class="prompts-outline__pill"
            :class="{ 'prompts-outline__pill--active': activePromptAnchor === item.key }"
            @click="activePromptAnchor = item.key">
            <span>{{ item.label }}</span>
            <span v-if="item.customized" class="prompts-outline__dot"
              :title="$t('agentEditor.intentPrompts.customized')" />
          </button>
        </nav>
      </div>

      <div class="prompts-panel__body">
        <div class="settings-group">
          <!-- 系统提示词 -->
          <div v-show="activePromptAnchor === 'system'"
            class="setting-row setting-row-vertical prompts-panel__pane">
        <div class="setting-info">
          <label>{{ $t('agent.editor.systemPrompt') }} <span v-if="!isBuiltinAgent"
              class="required">*</span></label>
          <p class="desc">{{ $t('agentEditor.desc.systemPrompt') }}{{ isBuiltinAgent ?
            $t('agentEditor.desc.leaveEmptyDefault') : '' }}</p>
          <p class="desc">{{ $t('agentEditor.desc.promptInheritance') }}</p>
          <div v-if="!readOnly" class="placeholder-tags">
            <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
            <t-tooltip v-for="placeholder in availablePlaceholders" :key="placeholder.name"
              :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
              placement="top">
              <span class="placeholder-tag" @click="handlePlaceholderClick('system', placeholder.name)"
                v-text="'{{' + placeholder.name + '}}'"></span>
            </t-tooltip>
            <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
          </div>
        </div>
        <div class="setting-control setting-control-full" style="position: relative;">
          <!-- Agent模式：统一提示词（使用 {{web_search_status}} 占位符动态控制行为） -->
          <div v-if="isAgentMode" class="textarea-with-template">
            <t-textarea ref="promptTextareaRef" v-model="formData.config.system_prompt"
              :placeholder="systemPromptPlaceholder" :autosize="{ minRows: 10, maxRows: 25 }"
              @input="handlePromptInput" class="system-prompt-textarea" :disabled="readOnly" />
            <div class="textarea-actions">
              <AssistantActionButton v-if="canAssistEditor" class="prompt-assistant-action"
                :disabled="editorInitializing || saving"
                :label="$t(formData.config.system_prompt?.trim() ? 'assistant.actions.refinePrompt' : 'assistant.actions.writePrompt')"
                :query="$t(formData.config.system_prompt?.trim() ? 'assistant.prompts.refinePrompt' : 'assistant.prompts.writePrompt')"
                :selection="{ field: $t('agent.editor.systemPrompt'), text: formData.config.system_prompt || '' }" />
              <PromptTemplateSelector v-if="!readOnly" type="agentSystemPrompt" position="inline"
                :hasKnowledgeBase="hasKnowledgeBase" @select="handleSystemPromptTemplateSelect"
                @reset-default="handleAgentSystemPromptResetDefault" />
            </div>
          </div>
          <!-- 普通模式：单个提示词 -->
          <div v-else class="textarea-with-template">
            <t-textarea ref="promptTextareaRef" v-model="formData.config.system_prompt"
              :placeholder="systemPromptPlaceholder" :autosize="{ minRows: 10, maxRows: 25 }"
              @input="handlePromptInput" class="system-prompt-textarea" :disabled="readOnly" />
            <div class="textarea-actions">
              <AssistantActionButton v-if="canAssistEditor" class="prompt-assistant-action"
                :disabled="editorInitializing || saving"
                :label="$t(formData.config.system_prompt?.trim() ? 'assistant.actions.refinePrompt' : 'assistant.actions.writePrompt')"
                :query="$t(formData.config.system_prompt?.trim() ? 'assistant.prompts.refinePrompt' : 'assistant.prompts.writePrompt')"
                :selection="{ field: $t('agent.editor.systemPrompt'), text: formData.config.system_prompt || '' }" />
              <PromptTemplateSelector v-if="!readOnly" type="systemPrompt" position="inline"
                :hasKnowledgeBase="hasKnowledgeBase" @select="handleSystemPromptTemplateSelect"
                @reset-default="handleSystemPromptTemplateSelect" />
            </div>
          </div>
          <!-- 占位符提示下拉框 -->
          <Teleport to="body">
            <div v-if="showPlaceholderPopup && filteredPlaceholders.length > 0"
              class="placeholder-popup-wrapper" :style="popupStyle">
              <div class="placeholder-popup">
                <div v-for="(placeholder, index) in filteredPlaceholders" :key="placeholder.name"
                  class="placeholder-item" :class="{ active: selectedPlaceholderIndex === index }"
                  @mousedown.prevent="insertPlaceholder(placeholder.name, true)"
                  @mouseenter="selectedPlaceholderIndex = index">
                  <div class="placeholder-name">
                    <code v-text="'{{' + placeholder.name + '}}'"></code>
                  </div>
                  <div class="placeholder-desc">{{ placeholder.description }}</div>
                </div>
              </div>
            </div>
          </Teleport>
        </div>
      </div>

      <!-- 上下文模板（仅普通模式） -->
      <div v-if="!isAgentMode" v-show="activePromptAnchor === 'context'"
        class="setting-row setting-row-vertical prompts-panel__pane">
        <div class="setting-info">
          <label>{{ $t('agent.editor.contextTemplate') }} <span v-if="!isBuiltinAgent"
              class="required">*</span></label>
          <p class="desc">{{ $t('agentEditor.desc.contextTemplate') }}{{ isBuiltinAgent ?
            $t('agentEditor.desc.leaveEmptyDefault') : '' }}</p>
          <div v-if="!readOnly" class="placeholder-tags">
            <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
            <t-tooltip v-for="placeholder in contextTemplatePlaceholders" :key="placeholder.name"
              :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
              placement="top">
              <span class="placeholder-tag" @click="handlePlaceholderClick('context', placeholder.name)"
                v-text="'{{' + placeholder.name + '}}'"></span>
            </t-tooltip>
            <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
          </div>
        </div>
        <div class="setting-control setting-control-full" style="position: relative;">
          <div class="textarea-with-template">
            <t-textarea ref="contextTemplateTextareaRef" v-model="formData.config.context_template"
              :placeholder="contextTemplatePlaceholder" :autosize="{ minRows: 8, maxRows: 20 }"
              @input="handleContextTemplateInput" class="system-prompt-textarea" :disabled="readOnly" />
            <div class="textarea-actions textarea-actions--right">
              <PromptTemplateSelector v-if="!readOnly" type="contextTemplate" position="inline"
                :hasKnowledgeBase="hasKnowledgeBase" @select="handleContextTemplateSelect"
                @reset-default="handleContextTemplateSelect" />
            </div>
          </div>
          <!-- 上下文模板占位符提示下拉框 -->
          <Teleport to="body">
            <div v-if="showContextPlaceholderPopup && filteredContextPlaceholders.length > 0"
              class="placeholder-popup-wrapper" :style="contextPopupStyle">
              <div class="placeholder-popup">
                <div v-for="(placeholder, index) in filteredContextPlaceholders" :key="placeholder.name"
                  class="placeholder-item" :class="{ active: selectedContextPlaceholderIndex === index }"
                  @mousedown.prevent="insertContextPlaceholder(placeholder.name, true)"
                  @mouseenter="selectedContextPlaceholderIndex = index">
                  <div class="placeholder-name">
                    <code v-text="'{{' + placeholder.name + '}}'"></code>
                  </div>
                  <div class="placeholder-desc">{{ placeholder.description }}</div>
                </div>
              </div>
            </div>
          </Teleport>
        </div>
      </div>

      <!-- 意图提示词（仅普通模式） -->
      <div v-if="!isAgentMode" v-show="activePromptAnchor === 'intent'"
        class="setting-row setting-row-vertical prompts-panel__pane">
        <div class="setting-info">
          <label>{{ $t('agentEditor.intentPrompts.title') }}</label>
          <p class="desc">{{ $t('agentEditor.intentPrompts.sectionDesc') }}</p>
        </div>
        <div class="setting-control setting-control-full">
          <div class="intent-prompts-editor">
            <div v-if="intentPromptTemplates.length === 0" class="prompt-disabled-hint">
              {{ $t('agentEditor.intentPrompts.empty') }}
            </div>
            <template v-else>
              <div class="intent-toggle-group" role="tablist"
                :aria-label="$t('agentEditor.intentPrompts.intentLabel')">
                <t-button v-for="template in intentPromptTemplates" :key="template.id" theme="default"
                  variant="outline" size="small" class="intent-toggle-btn"
                  :class="{ 'intent-toggle-btn--active': selectedIntent === template.id }"
                  @click="selectedIntent = template.id">
                  <span class="intent-toggle-label">
                    {{ template.name || template.id }}
                    <t-tooltip v-if="isIntentCustomized(template.id)"
                      :content="$t('agentEditor.intentPrompts.customized')" placement="top">
                      <span class="intent-toggle-dot" />
                    </t-tooltip>
                  </span>
                </t-button>
              </div>
              <p v-if="currentIntentTemplateDesc" class="intent-active-desc">{{ currentIntentTemplateDesc
              }}</p>

              <div v-if="placeholderData.system_prompt.length > 0" class="placeholder-tags">
                <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
                <t-tooltip v-for="placeholder in placeholderData.system_prompt" :key="placeholder.name"
                  :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
                  placement="top">
                  <span class="placeholder-tag"
                    @click="handlePlaceholderClick('intent', placeholder.name)"
                    v-text="'{{' + placeholder.name + '}}'" />
                </t-tooltip>
                <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
              </div>

              <div class="textarea-with-template">
                <t-textarea ref="intentPromptTextareaRef" v-model="intentEditorValue"
                  class="system-prompt-textarea" :autosize="{ minRows: 10, maxRows: 25 }"
                  :disabled="readOnly || !selectedIntent"
                  :placeholder="currentIntentTemplate?.content || $t('agentEditor.intentPrompts.promptPlaceholder')"
                  @input="handleIntentPromptInput" />
                <div class="textarea-actions textarea-actions--right">
                  <PromptTemplateSelector v-if="!readOnly" type="intentPrompt" position="inline" :intent-id="selectedIntent"
                    :show-template-picker="false" @reset-default="resetCurrentIntentPrompt" />
                </div>
              </div>

              <Teleport to="body">
                <div v-if="intentPromptPopup.show && filteredIntentPlaceholders.length > 0"
                  class="placeholder-popup-wrapper" :style="intentPromptPopup.style">
                  <div class="placeholder-popup">
                    <div v-for="(placeholder, index) in filteredIntentPlaceholders" :key="placeholder.name"
                      class="placeholder-item"
                      :class="{ active: intentPromptPopup.selectedIndex === index }"
                      @mousedown.prevent="insertGenericPlaceholder('intent', placeholder.name, true)"
                      @mouseenter="intentPromptPopup.selectedIndex = index">
                      <div class="placeholder-name">
                        <code v-text="'{{' + placeholder.name + '}}'" />
                      </div>
                      <div class="placeholder-desc">{{ placeholder.description }}</div>
                    </div>
                  </div>
                </div>
              </Teleport>
            </template>
          </div>
        </div>
      </div>

      <!-- 改写提示词（多轮对话 + 问题改写开启时） -->
      <template
        v-if="!isAgentMode && formData.config.multi_turn_enabled && formData.config.enable_rewrite">
        <div v-show="activePromptAnchor === 'rewrite-system'"
          class="setting-row setting-row-vertical prompts-panel__pane">
          <div class="setting-info">
            <label>{{ $t('agent.editor.rewritePromptSystem') }}</label>
            <p class="desc">{{ $t('agentEditor.desc.rewriteSystemPrompt') }}</p>
            <div class="placeholder-tags" v-if="!readOnly && rewriteSystemPlaceholders.length > 0">
              <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
              <t-tooltip v-for="placeholder in rewriteSystemPlaceholders" :key="placeholder.name"
                :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
                placement="top">
                <span class="placeholder-tag"
                  @click="handlePlaceholderClick('rewriteSystem', placeholder.name)"
                  v-text="'{{' + placeholder.name + '}}'"></span>
              </t-tooltip>
              <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
            </div>
          </div>
          <div class="setting-control setting-control-full" style="position: relative;">
            <div class="textarea-with-template">
              <t-textarea ref="rewriteSystemTextareaRef" v-model="formData.config.rewrite_prompt_system"
                :placeholder="defaultRewritePromptSystem || $t('agent.editor.rewritePromptSystemPlaceholder')"
                :autosize="{ minRows: 4, maxRows: 10 }" @input="handleRewriteSystemInput" :disabled="readOnly" />
              <div class="textarea-actions textarea-actions--right">
                <PromptTemplateSelector v-if="!readOnly" type="rewrite" position="inline" @select="handleRewriteTemplateSelect"
                  @reset-default="handleRewriteTemplateSelect" />
              </div>
            </div>
            <Teleport to="body">
              <div v-if="rewriteSystemPopup.show && filteredRewriteSystemPlaceholders.length > 0"
                class="placeholder-popup-wrapper" :style="rewriteSystemPopup.style">
                <div class="placeholder-popup">
                  <div v-for="(placeholder, index) in filteredRewriteSystemPlaceholders"
                    :key="placeholder.name" class="placeholder-item"
                    :class="{ active: rewriteSystemPopup.selectedIndex === index }"
                    @mousedown.prevent="insertGenericPlaceholder('rewriteSystem', placeholder.name, true)"
                    @mouseenter="rewriteSystemPopup.selectedIndex = index">
                    <div class="placeholder-name">
                      <code v-text="'{{' + placeholder.name + '}}'"></code>
                    </div>
                    <div class="placeholder-desc">{{ placeholder.description }}</div>
                  </div>
                </div>
              </div>
            </Teleport>
          </div>
        </div>

        <div v-show="activePromptAnchor === 'rewrite-user'"
          class="setting-row setting-row-vertical prompts-panel__pane">
          <div class="setting-info">
            <label>{{ $t('agent.editor.rewritePromptUser') }}</label>
            <p class="desc">{{ $t('agentEditor.desc.rewriteUserPrompt') }}</p>
            <div class="placeholder-tags" v-if="!readOnly && rewritePlaceholders.length > 0">
              <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
              <t-tooltip v-for="placeholder in rewritePlaceholders" :key="placeholder.name"
                :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
                placement="top">
                <span class="placeholder-tag"
                  @click="handlePlaceholderClick('rewriteUser', placeholder.name)"
                  v-text="'{{' + placeholder.name + '}}'"></span>
              </t-tooltip>
              <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
            </div>
          </div>
          <div class="setting-control setting-control-full" style="position: relative;">
            <div class="textarea-with-template">
              <t-textarea ref="rewriteUserTextareaRef" v-model="formData.config.rewrite_prompt_user"
                :placeholder="defaultRewritePromptUser || $t('agent.editor.rewritePromptUserPlaceholder')"
                :autosize="{ minRows: 4, maxRows: 10 }" @input="handleRewriteUserInput" :disabled="readOnly" />
              <div class="textarea-actions textarea-actions--right">
                <PromptTemplateSelector v-if="!readOnly" type="rewrite" position="inline" @select="handleRewriteTemplateSelect"
                  @reset-default="handleRewriteTemplateSelect" />
              </div>
            </div>
            <Teleport to="body">
              <div v-if="rewriteUserPopup.show && filteredRewriteUserPlaceholders.length > 0"
                class="placeholder-popup-wrapper" :style="rewriteUserPopup.style">
                <div class="placeholder-popup">
                  <div v-for="(placeholder, index) in filteredRewriteUserPlaceholders"
                    :key="placeholder.name" class="placeholder-item"
                    :class="{ active: rewriteUserPopup.selectedIndex === index }"
                    @mousedown.prevent="insertGenericPlaceholder('rewriteUser', placeholder.name, true)"
                    @mouseenter="rewriteUserPopup.selectedIndex = index">
                    <div class="placeholder-name">
                      <code v-text="'{{' + placeholder.name + '}}'"></code>
                    </div>
                    <div class="placeholder-desc">{{ placeholder.description }}</div>
                  </div>
                </div>
              </div>
            </Teleport>
          </div>
        </div>
      </template>

      <!-- 检索兜底（普通模式 + 启用知识库） -->
      <div v-if="!isAgentMode && hasKnowledgeBase" v-show="activePromptAnchor === 'fallback'"
        class="prompts-panel__pane prompts-panel__pane--stack">
        <div class="setting-row">
          <div class="setting-info">
            <label>{{ $t('agent.editor.fallbackStrategy') }}</label>
            <p class="desc">{{ $t('agentEditor.desc.fallbackStrategy') }}</p>
          </div>
          <div class="setting-control">
            <t-radio-group v-model="formData.config.fallback_strategy" :disabled="readOnly">
              <t-radio-button value="fixed">{{ $t('agentEditor.fallback.fixed') }}</t-radio-button>
              <t-radio-button value="model">{{ $t('agentEditor.fallback.model') }}</t-radio-button>
            </t-radio-group>
          </div>
        </div>

        <div v-if="formData.config.fallback_strategy === 'fixed'"
          class="setting-row setting-row-vertical">
          <div class="setting-info">
            <label>{{ $t('agent.editor.fallbackResponse') }}</label>
            <p class="desc">{{ $t('agentEditor.desc.fallbackResponse') }}</p>
          </div>
          <div class="setting-control setting-control-full">
            <div class="textarea-with-template">
              <t-textarea v-model="formData.config.fallback_response"
                :placeholder="defaultFallbackResponse || $t('agent.editor.fallbackResponsePlaceholder')"
                :autosize="{ minRows: 2, maxRows: 6 }" :disabled="readOnly" />
              <div class="textarea-actions textarea-actions--right">
                <PromptTemplateSelector v-if="!readOnly" type="fallback" position="inline" fallbackMode="fixed"
                  @select="handleFallbackResponseTemplateSelect"
                  @reset-default="handleFallbackResponseTemplateSelect" />
              </div>
            </div>
          </div>
        </div>

        <div v-if="formData.config.fallback_strategy === 'model'"
          class="setting-row setting-row-vertical">
          <div class="setting-info">
            <label>{{ $t('agent.editor.fallbackPrompt') }}</label>
            <p class="desc">{{ $t('agentEditor.desc.fallbackPrompt') }}</p>
            <div class="placeholder-tags" v-if="!readOnly && fallbackPlaceholders.length > 0">
              <span class="placeholder-label">{{ $t('agentEditor.placeholders.available') }}</span>
              <t-tooltip v-for="placeholder in fallbackPlaceholders" :key="placeholder.name"
                :content="placeholder.description + $t('agentEditor.placeholders.clickToInsert')"
                placement="top">
                <span class="placeholder-tag"
                  @click="handlePlaceholderClick('fallback', placeholder.name)"
                  v-text="'{{' + placeholder.name + '}}'"></span>
              </t-tooltip>
              <span class="placeholder-hint">{{ $t('agentEditor.placeholders.hint') }}</span>
            </div>
          </div>
          <div class="setting-control setting-control-full" style="position: relative;">
            <div class="textarea-with-template">
              <t-textarea ref="fallbackPromptTextareaRef" v-model="formData.config.fallback_prompt"
                :placeholder="defaultFallbackPrompt || $t('agent.editor.fallbackPromptPlaceholder')"
                :autosize="{ minRows: 4, maxRows: 10 }" @input="handleFallbackPromptInput" :disabled="readOnly" />
              <div class="textarea-actions textarea-actions--right">
                <PromptTemplateSelector v-if="!readOnly" type="fallback" position="inline" fallbackMode="model"
                  @select="handleFallbackPromptTemplateSelect"
                  @reset-default="handleFallbackPromptTemplateSelect" />
              </div>
            </div>
            <Teleport to="body">
              <div v-if="fallbackPromptPopup.show && filteredFallbackPlaceholders.length > 0"
                class="placeholder-popup-wrapper" :style="fallbackPromptPopup.style">
                <div class="placeholder-popup">
                  <div v-for="(placeholder, index) in filteredFallbackPlaceholders"
                    :key="placeholder.name" class="placeholder-item"
                    :class="{ active: fallbackPromptPopup.selectedIndex === index }"
                    @mousedown.prevent="insertGenericPlaceholder('fallback', placeholder.name, true)"
                    @mouseenter="fallbackPromptPopup.selectedIndex = index">
                    <div class="placeholder-name">
                      <code v-text="'{{' + placeholder.name + '}}'"></code>
                    </div>
                    <div class="placeholder-desc">{{ placeholder.description }}</div>
                  </div>
                </div>
              </div>
            </Teleport>
          </div>
        </div>
      </div>

        </div>
      </div>
    </div>
  </div>
</template>

<script setup lang="ts">
import PromptTemplateSelector from '@/components/PromptTemplateSelector.vue'
import AssistantActionButton from '@/components/assistant/AssistantActionButton.vue'
import { useAgentEditorContext } from '../agentEditorContext'

const {
  activePromptAnchor,
  availablePlaceholders,
  canAssistEditor,
  contextPopupStyle,
  contextTemplatePlaceholder,
  contextTemplatePlaceholders,
  contextTemplateTextareaRef,
  currentIntentTemplate,
  currentIntentTemplateDesc,
  currentSection,
  defaultFallbackPrompt,
  defaultFallbackResponse,
  defaultRewritePromptSystem,
  defaultRewritePromptUser,
  editorInitializing,
  fallbackPlaceholders,
  fallbackPromptPopup,
  fallbackPromptTextareaRef,
  filteredContextPlaceholders,
  filteredFallbackPlaceholders,
  filteredIntentPlaceholders,
  filteredPlaceholders,
  filteredRewriteSystemPlaceholders,
  filteredRewriteUserPlaceholders,
  formData,
  handleAgentSystemPromptResetDefault,
  handleContextTemplateInput,
  handleContextTemplateSelect,
  handleFallbackPromptInput,
  handleFallbackPromptTemplateSelect,
  handleFallbackResponseTemplateSelect,
  handleIntentPromptInput,
  handlePlaceholderClick,
  handlePromptInput,
  handleRewriteSystemInput,
  handleRewriteTemplateSelect,
  handleRewriteUserInput,
  handleSystemPromptTemplateSelect,
  hasKnowledgeBase,
  insertContextPlaceholder,
  insertGenericPlaceholder,
  insertPlaceholder,
  intentEditorValue,
  intentPromptPopup,
  intentPromptTemplates,
  intentPromptTextareaRef,
  isAgentMode,
  isBuiltinAgent,
  isIntentCustomized,
  placeholderData,
  popupStyle,
  promptNavItems,
  promptTextareaRef,
  readOnly,
  resetCurrentIntentPrompt,
  rewritePlaceholders,
  rewriteSystemPlaceholders,
  rewriteSystemPopup,
  rewriteSystemTextareaRef,
  rewriteUserPopup,
  rewriteUserTextareaRef,
  saving,
  selectedContextPlaceholderIndex,
  selectedIntent,
  selectedPlaceholderIndex,
  showContextPlaceholderPopup,
  showPlaceholderPopup,
  systemPromptPlaceholder,
} = useAgentEditorContext()
</script>
