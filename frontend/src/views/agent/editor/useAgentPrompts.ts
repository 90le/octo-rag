import { computed, nextTick, ref, watch, type ComputedRef, type Ref } from 'vue';
import type { AgentType, AgentTypePreset, PlaceholderDefinition } from '@/api/agent';
import type { PromptTemplate, PromptTemplatesConfig } from '@/api/system';
import { getRootZoom, rectToCssPx } from '../../../utils/zoom';
import type { AgentEditorDraft, GenericPlaceholderType, PlaceholderPopupState } from './agentEditorContext';

export interface UseAgentPromptsParams {
  props: { visible: boolean; readOnly?: boolean };
  formData: Ref<AgentEditorDraft>;
  isAgentMode: ComputedRef<boolean>;
  hasKnowledgeBase: ComputedRef<boolean>;
  currentSection: Ref<string>;
  agentType: Ref<AgentType>;
  agentTypePresets: Ref<AgentTypePreset[]>;
  t: (key: string) => string;
}

export function useAgentPrompts({
  props,
  formData,
  isAgentMode,
  hasKnowledgeBase,
  currentSection,
  agentType,
  agentTypePresets,
  t,
}: UseAgentPromptsParams) {
  const agentSystemPromptTemplates = ref<PromptTemplate[]>([]);
  const promptTemplates = ref<PromptTemplatesConfig | null>(null);
  const intentPromptTemplates = ref<PromptTemplate[]>([]);

  const defaultAgentSystemPrompt = ref('');
  const defaultNormalSystemPrompt = ref('');
  const defaultContextTemplate = ref('');
  const defaultRewritePromptSystem = ref('');
  const defaultRewritePromptUser = ref('');
  const defaultFallbackPrompt = ref('');
  const defaultFallbackResponse = ref('');

  const placeholderData = ref<{
    system_prompt: PlaceholderDefinition[];
    agent_system_prompt: PlaceholderDefinition[];
    context_template: PlaceholderDefinition[];
    rewrite_system_prompt: PlaceholderDefinition[];
    rewrite_prompt: PlaceholderDefinition[];
    fallback_prompt: PlaceholderDefinition[];
  }>({
    system_prompt: [],
    agent_system_prompt: [],
    context_template: [],
    rewrite_system_prompt: [],
    rewrite_prompt: [],
    fallback_prompt: [],
  });

  const availablePlaceholders = computed(() =>
    isAgentMode.value ? placeholderData.value.agent_system_prompt : placeholderData.value.system_prompt,
  );
  const contextTemplatePlaceholders = computed(() => placeholderData.value.context_template);
  const rewriteSystemPlaceholders = computed(() => placeholderData.value.rewrite_system_prompt);
  const rewritePlaceholders = computed(() => placeholderData.value.rewrite_prompt);
  const fallbackPlaceholders = computed(() => placeholderData.value.fallback_prompt);

  const promptTextareaRef = ref<{ $el: HTMLElement } | null>(null);
  const showPlaceholderPopup = ref(false);
  const selectedPlaceholderIndex = ref(0);
  const placeholderPrefix = ref('');
  const popupStyle = ref({ top: '0px', left: '0px' });
  let placeholderPopupTimer: ReturnType<typeof setTimeout> | null = null;

  const contextTemplateTextareaRef = ref<{ $el: HTMLElement } | null>(null);
  const showContextPlaceholderPopup = ref(false);
  const selectedContextPlaceholderIndex = ref(0);
  const contextPlaceholderPrefix = ref('');
  const contextPopupStyle = ref({ top: '0px', left: '0px' });
  let contextPlaceholderPopupTimer: ReturnType<typeof setTimeout> | null = null;

  const selectedIntent = ref('');
  const intentPromptTextareaRef = ref<{ $el: HTMLElement } | null>(null);

  const intentPromptPopup = ref<PlaceholderPopupState>({
    show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'intent_prompt', placeholders: [],
  });
  const rewriteSystemPopup = ref<PlaceholderPopupState>({
    show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'rewrite_prompt_system', placeholders: [],
  });
  const rewriteUserPopup = ref<PlaceholderPopupState>({
    show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'rewrite_prompt_user', placeholders: [],
  });
  const fallbackPromptPopup = ref<PlaceholderPopupState>({
    show: false, selectedIndex: 0, prefix: '', style: { top: '0px', left: '0px' }, timer: null, fieldKey: 'fallback_prompt', placeholders: [],
  });

  const rewriteSystemTextareaRef = ref<{ $el: HTMLElement } | null>(null);
  const rewriteUserTextareaRef = ref<{ $el: HTMLElement } | null>(null);
  const fallbackPromptTextareaRef = ref<{ $el: HTMLElement } | null>(null);

  const currentIntentTemplate = computed(() =>
    intentPromptTemplates.value.find((template) => template.id === selectedIntent.value),
  );
  const currentIntentTemplateDesc = computed(() =>
    currentIntentTemplate.value?.description || '',
  );

  const isIntentCustomized = (intentId: string) => {
    const overrides = formData.value.config.intent_prompts || {};
    const override = overrides[intentId];
    if (!override?.trim()) return false;
    const template = intentPromptTemplates.value.find((item) => item.id === intentId);
    return override.trim() !== (template?.content || '').trim();
  };

  const activePromptAnchor = ref('system');
  const hasAnyIntentCustomized = computed(() =>
    intentPromptTemplates.value.some((item) => isIntentCustomized(item.id)),
  );

  const conversationSectionDesc = computed(() =>
    isAgentMode.value
      ? t('agentEditor.desc.conversationSectionAgent')
      : t('agentEditor.desc.conversationSection'),
  );

  const showRewritePrompts = computed(() =>
    !isAgentMode.value
    && formData.value.config.multi_turn_enabled
    && formData.value.config.enable_rewrite,
  );

  const promptNavItems = computed(() => {
    type PromptNavItem = { key: string; label: string; customized?: boolean };
    const items: PromptNavItem[] = [
      {
        key: 'system',
        label: t('agentEditor.promptNav.system'),
        customized: !!formData.value.config.system_prompt?.trim(),
      },
    ];
    if (!isAgentMode.value) {
      items.push({
        key: 'context',
        label: t('agentEditor.promptNav.context'),
        customized: !!formData.value.config.context_template?.trim(),
      });
      items.push({
        key: 'intent',
        label: t('agentEditor.promptNav.intent'),
        customized: hasAnyIntentCustomized.value,
      });
      if (showRewritePrompts.value) {
        items.push(
          {
            key: 'rewrite-system',
            label: t('agentEditor.promptNav.rewriteSystem'),
            customized: !!formData.value.config.rewrite_prompt_system?.trim(),
          },
          {
            key: 'rewrite-user',
            label: t('agentEditor.promptNav.rewriteUser'),
            customized: !!formData.value.config.rewrite_prompt_user?.trim(),
          },
        );
      }
      if (hasKnowledgeBase.value) {
        items.push({
          key: 'fallback',
          label: t('agentEditor.promptNav.fallback'),
        });
      }
    }
    return items;
  });

  const syncActivePromptAnchor = () => {
    const items = promptNavItems.value;
    if (!items.length) return;
    if (!items.some((item) => item.key === activePromptAnchor.value)) {
      activePromptAnchor.value = items[0].key;
    }
  };

  watch(promptNavItems, syncActivePromptAnchor);
  watch(currentSection, (section) => {
    if (section === 'prompts') {
      syncActivePromptAnchor();
    }
  });

  const filteredIntentPlaceholders = computed(() => {
    if (!intentPromptPopup.value.prefix) {
      return placeholderData.value.system_prompt;
    }
    const prefix = intentPromptPopup.value.prefix.toLowerCase();
    return placeholderData.value.system_prompt.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const intentEditorValue = computed({
    get: (): string => {
      const key = selectedIntent.value;
      return key ? formData.value.config.intent_prompts?.[key] ?? currentIntentTemplate.value?.content ?? '' : '';
    },
    set: (value: string) => {
      const key = selectedIntent.value;
      if (!key || props.readOnly) return;
      formData.value.config.intent_prompts = { ...formData.value.config.intent_prompts, [key]: value };
    },
  });

  watch(selectedIntent, () => {
    intentPromptPopup.value.show = false;
    intentPromptPopup.value.prefix = '';
  });

  watch(intentPromptTemplates, templates => {
    if (!templates.some(item => item.id === selectedIntent.value)) selectedIntent.value = templates[0]?.id ?? '';
  }, { immediate: true });

  const resetCurrentIntentPrompt = () => {
    const key = selectedIntent.value;
    if (props.readOnly || !key || !formData.value.config.intent_prompts) return;
    delete formData.value.config.intent_prompts[key];
    if (!Object.keys(formData.value.config.intent_prompts).length) delete formData.value.config.intent_prompts;
  };

  const systemPromptPlaceholder = computed(() => t('agent.editor.systemPromptPlaceholder'));
  const contextTemplatePlaceholder = computed(() => t('agent.editor.contextTemplatePlaceholder'));

  const applyPromptTemplateDefaults = (cfg: PromptTemplatesConfig | null) => {
    promptTemplates.value = cfg;
    if (!cfg) return;
    if (cfg.agent_system_prompt && Array.isArray(cfg.agent_system_prompt)) {
      agentSystemPromptTemplates.value = cfg.agent_system_prompt;
      const ragDefault =
        cfg.agent_system_prompt.find(item => item.mode === 'rag' && item.default) ||
        cfg.agent_system_prompt.find(item => item.mode === 'rag');
      if (ragDefault?.content) {
        defaultAgentSystemPrompt.value = ragDefault.content;
      }
    }
    const pickDefault = (arr?: PromptTemplate[]): PromptTemplate | undefined =>
      Array.isArray(arr) ? arr.find(item => item.default) : undefined;
    const sysPrompt = pickDefault(cfg.system_prompt);
    if (sysPrompt?.content) defaultNormalSystemPrompt.value = sysPrompt.content;
    const ctxTmpl = pickDefault(cfg.context_template);
    if (ctxTmpl?.content) defaultContextTemplate.value = ctxTmpl.content;
    const rewriteTmpl = pickDefault(cfg.rewrite);
    if (rewriteTmpl?.content) defaultRewritePromptSystem.value = rewriteTmpl.content;
    if (rewriteTmpl?.user) defaultRewritePromptUser.value = rewriteTmpl.user;
    const fallbackList = Array.isArray(cfg.fallback) ? cfg.fallback : [];
    const fixedFallback = fallbackList.find(item => item.default && item.mode !== 'model');
    if (fixedFallback?.content) defaultFallbackResponse.value = fixedFallback.content;
    const modelFallback = fallbackList.find(item => item.mode === 'model' && item.default) || fallbackList.find(item => item.mode === 'model');
    if (modelFallback?.content) defaultFallbackPrompt.value = modelFallback.content;
    if (Array.isArray(cfg.intent_prompts)) {
      intentPromptTemplates.value = cfg.intent_prompts;
    }
  };

  const filteredPlaceholders = computed(() => {
    if (!placeholderPrefix.value) return availablePlaceholders.value;
    const prefix = placeholderPrefix.value.toLowerCase();
    return availablePlaceholders.value.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const filteredContextPlaceholders = computed(() => {
    if (!contextPlaceholderPrefix.value) return contextTemplatePlaceholders.value;
    const prefix = contextPlaceholderPrefix.value.toLowerCase();
    return contextTemplatePlaceholders.value.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const filteredRewriteSystemPlaceholders = computed(() => {
    if (!rewriteSystemPopup.value.prefix) return rewriteSystemPlaceholders.value;
    const prefix = rewriteSystemPopup.value.prefix.toLowerCase();
    return rewriteSystemPlaceholders.value.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const filteredRewriteUserPlaceholders = computed(() => {
    if (!rewriteUserPopup.value.prefix) return rewritePlaceholders.value;
    const prefix = rewriteUserPopup.value.prefix.toLowerCase();
    return rewritePlaceholders.value.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const filteredFallbackPlaceholders = computed(() => {
    if (!fallbackPromptPopup.value.prefix) return fallbackPlaceholders.value;
    const prefix = fallbackPromptPopup.value.prefix.toLowerCase();
    return fallbackPlaceholders.value.filter(p => p.name.toLowerCase().startsWith(prefix));
  });

  const getTextareaElement = (): HTMLTextAreaElement | null => {
    if (promptTextareaRef.value) {
      if (promptTextareaRef.value.$el) {
        return promptTextareaRef.value.$el.querySelector('textarea');
      }
      if (promptTextareaRef.value instanceof HTMLTextAreaElement) {
        return promptTextareaRef.value;
      }
    }
    return null;
  };

  const measureCaretPosition = (textarea: HTMLTextAreaElement, fieldValue: string) => {
    const cursorPos = textarea.selectionStart;
    const textBeforeCursor = fieldValue.substring(0, cursorPos);
    const style = window.getComputedStyle(textarea);
    const textareaRect = rectToCssPx(textarea.getBoundingClientRect(), getRootZoom());
    const lineHeight = parseFloat(style.lineHeight) || 20;
    const paddingTop = parseFloat(style.paddingTop) || 0;
    const paddingLeft = parseFloat(style.paddingLeft) || 0;
    const lines = textBeforeCursor.split('\n');
    const currentLine = lines.length - 1;
    const currentLineText = lines[currentLine];

    const span = document.createElement('span');
    span.style.font = style.font;
    span.style.visibility = 'hidden';
    span.style.position = 'absolute';
    span.style.whiteSpace = 'pre';
    span.textContent = currentLineText;
    document.body.appendChild(span);
    const textWidth = span.offsetWidth;
    document.body.removeChild(span);

    const scrollTop = textarea.scrollTop;
    const top = textareaRect.top + paddingTop + (currentLine * lineHeight) - scrollTop + lineHeight + 4;
    const scrollLeft = textarea.scrollLeft;
    const left = textareaRect.left + paddingLeft + textWidth - scrollLeft;
    return { top, left };
  };

  const findOpenPlaceholderPrefix = (fieldValue: string, cursorPos: number): string | null => {
    const textBeforeCursor = fieldValue.substring(0, cursorPos);
    for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
      if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
        const textAfterOpen = textBeforeCursor.substring(i + 1);
        if (!textAfterOpen.includes('}}')) {
          return textAfterOpen;
        }
        return null;
      }
    }
    return null;
  };

  const insertPlaceholderIntoText = (
    textarea: HTMLTextAreaElement,
    currentValue: string,
    placeholderName: string,
    fromPopup: boolean,
    applyValue: (nextValue: string) => void,
  ) => {
    nextTick(() => {
      const cursorPos = textarea.selectionStart;
      const textBeforeCursor = currentValue.substring(0, cursorPos);
      const textAfterCursor = currentValue.substring(cursorPos);

      if (fromPopup) {
        let lastOpenPos = -1;
        for (let i = textBeforeCursor.length - 1; i >= 1; i--) {
          if (textBeforeCursor[i] === '{' && textBeforeCursor[i - 1] === '{') {
            lastOpenPos = i - 1;
            break;
          }
        }
        if (lastOpenPos !== -1) {
          const textBeforeOpen = currentValue.substring(0, lastOpenPos);
          const newValue = textBeforeOpen + `{{${placeholderName}}}` + textAfterCursor;
          applyValue(newValue);
          nextTick(() => {
            const newCursorPos = textBeforeOpen.length + placeholderName.length + 4;
            textarea.setSelectionRange(newCursorPos, newCursorPos);
            textarea.focus();
          });
          return;
        }
      }

      const newValue = textBeforeCursor + `{{${placeholderName}}}` + textAfterCursor;
      applyValue(newValue);
      nextTick(() => {
        const newCursorPos = cursorPos + placeholderName.length + 4;
        textarea.setSelectionRange(newCursorPos, newCursorPos);
        textarea.focus();
      });
    });
  };

  const checkAndShowPlaceholderPopup = () => {
    const textarea = getTextareaElement();
    if (!textarea) return;
    const prefix = findOpenPlaceholderPrefix(formData.value.config.system_prompt, textarea.selectionStart);
    if (prefix === null) {
      showPlaceholderPopup.value = false;
      placeholderPrefix.value = '';
      return;
    }
    placeholderPrefix.value = prefix;
    if (filteredPlaceholders.value.length > 0) {
      nextTick(() => {
        const position = measureCaretPosition(textarea, formData.value.config.system_prompt);
        popupStyle.value = { top: `${position.top}px`, left: `${position.left}px` };
        showPlaceholderPopup.value = true;
        selectedPlaceholderIndex.value = 0;
      });
    } else {
      showPlaceholderPopup.value = false;
    }
  };

  const handlePromptInput = () => {
    if (props.readOnly || !props.visible) return;
    if (placeholderPopupTimer) clearTimeout(placeholderPopupTimer);
    placeholderPopupTimer = setTimeout(() => {
      checkAndShowPlaceholderPopup();
    }, 50);
  };

  const insertPlaceholder = (placeholderName: string, fromPopup: boolean = false) => {
    if (props.readOnly || !props.visible) return;
    const textarea = getTextareaElement();
    if (!textarea) return;
    showPlaceholderPopup.value = false;
    placeholderPrefix.value = '';
    selectedPlaceholderIndex.value = 0;
    insertPlaceholderIntoText(
      textarea,
      formData.value.config.system_prompt || '',
      placeholderName,
      fromPopup,
      (val) => { formData.value.config.system_prompt = val; },
    );
  };

  const getContextTemplateTextareaElement = (): HTMLTextAreaElement | null => {
    if (contextTemplateTextareaRef.value) {
      if (contextTemplateTextareaRef.value.$el) {
        return contextTemplateTextareaRef.value.$el.querySelector('textarea');
      }
      if (contextTemplateTextareaRef.value instanceof HTMLTextAreaElement) {
        return contextTemplateTextareaRef.value;
      }
    }
    return null;
  };

  const checkAndShowContextPlaceholderPopup = () => {
    const textarea = getContextTemplateTextareaElement();
    if (!textarea) return;
    const prefix = findOpenPlaceholderPrefix(formData.value.config.context_template, textarea.selectionStart);
    if (prefix === null) {
      showContextPlaceholderPopup.value = false;
      contextPlaceholderPrefix.value = '';
      return;
    }
    contextPlaceholderPrefix.value = prefix;
    if (filteredContextPlaceholders.value.length > 0) {
      nextTick(() => {
        const position = measureCaretPosition(textarea, formData.value.config.context_template);
        contextPopupStyle.value = { top: `${position.top}px`, left: `${position.left}px` };
        showContextPlaceholderPopup.value = true;
        selectedContextPlaceholderIndex.value = 0;
      });
    } else {
      showContextPlaceholderPopup.value = false;
    }
  };

  const handleContextTemplateInput = () => {
    if (props.readOnly || !props.visible) return;
    if (contextPlaceholderPopupTimer) clearTimeout(contextPlaceholderPopupTimer);
    contextPlaceholderPopupTimer = setTimeout(() => {
      checkAndShowContextPlaceholderPopup();
    }, 50);
  };

  const insertContextPlaceholder = (placeholderName: string, fromPopup: boolean = false) => {
    if (props.readOnly || !props.visible) return;
    const textarea = getContextTemplateTextareaElement();
    if (!textarea) return;
    showContextPlaceholderPopup.value = false;
    contextPlaceholderPrefix.value = '';
    selectedContextPlaceholderIndex.value = 0;
    insertPlaceholderIntoText(
      textarea,
      formData.value.config.context_template || '',
      placeholderName,
      fromPopup,
      (val) => { formData.value.config.context_template = val; },
    );
  };

  const genericPlaceholderFieldKeyMap: Record<Exclude<GenericPlaceholderType, 'intent'>, keyof typeof formData.value.config> = {
    rewriteSystem: 'rewrite_prompt_system',
    rewriteUser: 'rewrite_prompt_user',
    fallback: 'fallback_prompt',
  };

  const getGenericPlaceholderFieldValue = (type: GenericPlaceholderType): string => {
    if (type === 'intent') return intentEditorValue.value || '';
    return String(formData.value.config[genericPlaceholderFieldKeyMap[type]] || '');
  };

  const setGenericPlaceholderFieldValue = (type: GenericPlaceholderType, value: string) => {
    if (type === 'intent') {
      intentEditorValue.value = value;
      return;
    }
    (formData.value.config as any)[genericPlaceholderFieldKeyMap[type]] = value;
  };

  const getGenericTextareaElement = (type: GenericPlaceholderType): HTMLTextAreaElement | null => {
    const refMap = {
      rewriteSystem: rewriteSystemTextareaRef,
      rewriteUser: rewriteUserTextareaRef,
      fallback: fallbackPromptTextareaRef,
      intent: intentPromptTextareaRef,
    };
    const targetRef = refMap[type];
    if (targetRef.value) {
      if (targetRef.value.$el) {
        return targetRef.value.$el.querySelector('textarea');
      }
      if (targetRef.value instanceof HTMLTextAreaElement) {
        return targetRef.value;
      }
    }
    return null;
  };

  const checkAndShowGenericPlaceholderPopup = (
    type: GenericPlaceholderType,
    popup: typeof rewriteSystemPopup,
    filtered: PlaceholderDefinition[],
  ) => {
    const textarea = getGenericTextareaElement(type);
    if (!textarea) return;
    const fieldValue = getGenericPlaceholderFieldValue(type);
    const prefix = findOpenPlaceholderPrefix(fieldValue, textarea.selectionStart);
    if (prefix === null) {
      popup.value.show = false;
      popup.value.prefix = '';
      return;
    }
    popup.value.prefix = prefix;
    if (filtered.length > 0) {
      nextTick(() => {
        const position = measureCaretPosition(textarea, fieldValue);
        popup.value.style = { top: `${position.top}px`, left: `${position.left}px` };
        popup.value.show = true;
        popup.value.selectedIndex = 0;
      });
    } else {
      popup.value.show = false;
    }
  };

  const handleRewriteSystemInput = () => {
    if (props.readOnly || !props.visible) return;
    if (rewriteSystemPopup.value.timer) clearTimeout(rewriteSystemPopup.value.timer);
    rewriteSystemPopup.value.timer = setTimeout(() => {
      checkAndShowGenericPlaceholderPopup('rewriteSystem', rewriteSystemPopup, filteredRewriteSystemPlaceholders.value);
    }, 50);
  };

  const handleRewriteUserInput = () => {
    if (props.readOnly || !props.visible) return;
    if (rewriteUserPopup.value.timer) clearTimeout(rewriteUserPopup.value.timer);
    rewriteUserPopup.value.timer = setTimeout(() => {
      checkAndShowGenericPlaceholderPopup('rewriteUser', rewriteUserPopup, filteredRewriteUserPlaceholders.value);
    }, 50);
  };

  const handleFallbackPromptInput = () => {
    if (props.readOnly || !props.visible) return;
    if (fallbackPromptPopup.value.timer) clearTimeout(fallbackPromptPopup.value.timer);
    fallbackPromptPopup.value.timer = setTimeout(() => {
      checkAndShowGenericPlaceholderPopup('fallback', fallbackPromptPopup, filteredFallbackPlaceholders.value);
    }, 50);
  };

  const handleIntentPromptInput = () => {
    if (props.readOnly || !props.visible) return;
    if (intentPromptPopup.value.timer) clearTimeout(intentPromptPopup.value.timer);
    intentPromptPopup.value.timer = setTimeout(() => {
      checkAndShowGenericPlaceholderPopup('intent', intentPromptPopup, filteredIntentPlaceholders.value);
    }, 50);
  };

  const insertGenericPlaceholder = (type: GenericPlaceholderType, placeholderName: string, fromPopup: boolean = false) => {
    if (props.readOnly || !props.visible) return;
    const textarea = getGenericTextareaElement(type);
    if (!textarea) return;
    const popupMap = {
      rewriteSystem: rewriteSystemPopup,
      rewriteUser: rewriteUserPopup,
      fallback: fallbackPromptPopup,
      intent: intentPromptPopup,
    };
    const popup = popupMap[type];
    popup.value.show = false;
    popup.value.prefix = '';
    popup.value.selectedIndex = 0;
    insertPlaceholderIntoText(
      textarea,
      getGenericPlaceholderFieldValue(type),
      placeholderName,
      fromPopup,
      (val) => setGenericPlaceholderFieldValue(type, val),
    );
  };

  function clearPromptPopups() {
    if (placeholderPopupTimer) clearTimeout(placeholderPopupTimer);
    if (contextPlaceholderPopupTimer) clearTimeout(contextPlaceholderPopupTimer);
    placeholderPopupTimer = contextPlaceholderPopupTimer = null;
    showPlaceholderPopup.value = showContextPlaceholderPopup.value = false;
    placeholderPrefix.value = contextPlaceholderPrefix.value = '';
    for (const popup of [intentPromptPopup, rewriteSystemPopup, rewriteUserPopup, fallbackPromptPopup]) {
      if (popup.value.timer != null) clearTimeout(popup.value.timer);
      popup.value.timer = null;
      popup.value.show = false;
      popup.value.prefix = '';
    }
  }

  function onPromptKeydown(event: KeyboardEvent) {
    if (props.readOnly || !props.visible || event.isComposing || !event.target) return;
    if (!['ArrowDown', 'ArrowUp', 'Enter', 'Tab', 'Escape'].includes(event.key)) return;
    const handle = (
      items: PlaceholderDefinition[],
      index: number,
      select: (index: number) => void,
      insert: (name: string) => void,
      close: () => void,
    ) => {
      if (!items.length) return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === 'Escape') close();
      else if (event.key === 'ArrowDown') select((index + 1) % items.length);
      else if (event.key === 'ArrowUp') select((index + items.length - 1) % items.length);
      else if (items[index]) insert(items[index].name);
    };
    if (showPlaceholderPopup.value && event.target === getTextareaElement()) {
      return handle(filteredPlaceholders.value, selectedPlaceholderIndex.value,
        index => { selectedPlaceholderIndex.value = index; }, name => insertPlaceholder(name, true), clearPromptPopups);
    }
    if (showContextPlaceholderPopup.value && event.target === getContextTemplateTextareaElement()) {
      return handle(filteredContextPlaceholders.value, selectedContextPlaceholderIndex.value,
        index => { selectedContextPlaceholderIndex.value = index; }, name => insertContextPlaceholder(name, true), clearPromptPopups);
    }
    for (const [type, popup, items] of [
      ['intent', intentPromptPopup, filteredIntentPlaceholders],
      ['rewriteSystem', rewriteSystemPopup, filteredRewriteSystemPlaceholders],
      ['rewriteUser', rewriteUserPopup, filteredRewriteUserPlaceholders],
      ['fallback', fallbackPromptPopup, filteredFallbackPlaceholders],
    ] as const) {
      if (!popup.value.show || event.target !== getGenericTextareaElement(type)) continue;
      return handle(items.value, popup.value.selectedIndex, index => { popup.value.selectedIndex = index; },
        name => insertGenericPlaceholder(type, name, true), clearPromptPopups);
    }
  }

  watch([() => props.visible, () => props.readOnly, currentSection, activePromptAnchor], clearPromptPopups);

  const handlePlaceholderClick = (type: 'system' | 'context' | 'rewriteSystem' | 'rewriteUser' | 'fallback' | 'intent', placeholderName: string) => {
    if (props.readOnly || !props.visible) return;
    if (type === 'system') insertPlaceholder(placeholderName);
    else if (type === 'context') insertContextPlaceholder(placeholderName);
    else insertGenericPlaceholder(type, placeholderName);
  };

  const handleSystemPromptTemplateSelect = (template: PromptTemplate) => {
    formData.value.config.system_prompt = template.content;
    formData.value.config.system_prompt_id = template.id;
  };

  const handleAgentSystemPromptResetDefault = (fallback: PromptTemplate) => {
    const typeId = agentType.value;
    if (typeId && typeId !== 'custom') {
      const preset = agentTypePresets.value.find(p => p.id === typeId);
      const presetPromptId = preset?.config?.system_prompt_id;
      if (presetPromptId) {
        const tmpl = agentSystemPromptTemplates.value.find(item => item.id === presetPromptId);
        if (tmpl && typeof tmpl.content === 'string') {
          formData.value.config.system_prompt = tmpl.content;
          formData.value.config.system_prompt_id = tmpl.id;
          return;
        }
      }
    }
    formData.value.config.system_prompt = fallback.content;
    formData.value.config.system_prompt_id = fallback.id;
  };

  const handleContextTemplateSelect = (template: PromptTemplate) => {
    formData.value.config.context_template = template.content;
    formData.value.config.context_template_id = template.id;
  };

  const handleRewriteTemplateSelect = (template: PromptTemplate) => {
    formData.value.config.rewrite_prompt_system = template.content;
    if (template.user) {
      formData.value.config.rewrite_prompt_user = template.user;
    }
  };

  const handleFallbackResponseTemplateSelect = (template: PromptTemplate) => {
    formData.value.config.fallback_response = template.content;
  };

  const handleFallbackPromptTemplateSelect = (template: PromptTemplate) => {
    formData.value.config.fallback_prompt = template.content;
  };

  const hasPlaceholder = (text: string | undefined, placeholder: string): boolean => {
    if (!text) return false;
    return text.includes(`{{${placeholder}}}`);
  };

  return {
    agentSystemPromptTemplates,
    promptTemplates,
    intentPromptTemplates,
    defaultAgentSystemPrompt,
    defaultNormalSystemPrompt,
    defaultContextTemplate,
    defaultRewritePromptSystem,
    defaultRewritePromptUser,
    defaultFallbackPrompt,
    defaultFallbackResponse,
    placeholderData,
    availablePlaceholders,
    contextTemplatePlaceholders,
    rewriteSystemPlaceholders,
    rewritePlaceholders,
    fallbackPlaceholders,
    promptTextareaRef,
    showPlaceholderPopup,
    selectedPlaceholderIndex,
    placeholderPrefix,
    popupStyle,
    contextTemplateTextareaRef,
    showContextPlaceholderPopup,
    selectedContextPlaceholderIndex,
    contextPlaceholderPrefix,
    contextPopupStyle,
    selectedIntent,
    intentPromptTextareaRef,
    intentPromptPopup,
    rewriteSystemPopup,
    rewriteUserPopup,
    fallbackPromptPopup,
    rewriteSystemTextareaRef,
    rewriteUserTextareaRef,
    fallbackPromptTextareaRef,
    currentIntentTemplate,
    currentIntentTemplateDesc,
    isIntentCustomized,
    activePromptAnchor,
    conversationSectionDesc,
    promptNavItems,
    filteredIntentPlaceholders,
    intentEditorValue,
    resetCurrentIntentPrompt,
    systemPromptPlaceholder,
    contextTemplatePlaceholder,
    applyPromptTemplateDefaults,
    filteredPlaceholders,
    filteredContextPlaceholders,
    filteredRewriteSystemPlaceholders,
    filteredRewriteUserPlaceholders,
    filteredFallbackPlaceholders,
    handlePromptInput,
    insertPlaceholder,
    handleContextTemplateInput,
    insertContextPlaceholder,
    handleRewriteSystemInput,
    handleRewriteUserInput,
    handleFallbackPromptInput,
    handleIntentPromptInput,
    insertGenericPlaceholder,
    clearPromptPopups,
    onPromptKeydown,
    handlePlaceholderClick,
    handleSystemPromptTemplateSelect,
    handleAgentSystemPromptResetDefault,
    handleContextTemplateSelect,
    handleRewriteTemplateSelect,
    handleFallbackResponseTemplateSelect,
    handleFallbackPromptTemplateSelect,
    hasPlaceholder,
  };
}
