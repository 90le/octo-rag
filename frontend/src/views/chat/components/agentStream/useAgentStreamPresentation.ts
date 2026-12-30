import { computed, nextTick, onBeforeUnmount, onMounted, onUpdated, ref, type ComputedRef, type Ref } from 'vue';
import { useRoute, useRouter } from 'vue-router';
import { MessagePlugin } from 'tdesign-vue-next/es/message';
import { useUIStore } from '@/stores/ui';
import { useSettingsStore } from '@/stores/settings';
import { useAuthStore } from '@/stores/auth';
import { useChatCitationPopover } from '@/composables/useChatCitationPopover';
import { useChatReferencesDrawer } from '@/composables/useChatReferencesDrawer';
import { hydrateProtectedFileImages } from '@/utils/security';
import { artifactIndexFromEventTarget, hydrateArtifactImages } from '@/utils/sandboxArtifactRefs';
import type { ProtectedFileAccessContext } from '@/utils/protectedFileAccess';
import type { KnowledgeReferenceLike, ReferenceHighlightTarget } from '@/utils/referenceSources';
import { resolveCitationChunkId } from '@/utils/citationMarkdown';
import { citationAnchorText } from '@/utils/citationAnchor';
import { getChunkByIdOnly, getKnowledgeDetails } from '@/api/knowledge-base';
import { WEKNORA_ENTITY_LINK_CLASS, parseWeKnoraEntityURI, type WeKnoraEntityKind } from '@/utils/weknoraEntityLinks';
import { enhanceMarkdownContainer } from '@/utils/mermaidShared';
import { unwrapFinalAnswerWrappers } from '@/utils/finalAnswer';
import { buildManualMarkdown, collectManualPreferredKbIds, formatManualTitle } from '@/utils/chatMessageShared';
import { copyWithToast } from '@/utils/clipboard';
import { buildToolReferenceItems, hasExpandableResults } from './toolDisplay.ts';

export interface UseAgentStreamPresentationOptions {
  rootElement: Ref<HTMLElement | null>;
  props: {
    session: Record<string, any>;
    sessionId?: string;
    userQuery?: string;
    embeddedMode?: boolean;
    embedChannelId?: string;
    embedToken?: string;
  };
  t: (key: string, params?: Record<string, unknown>) => string;
  eventStream: ComputedRef<any[]>;
  protectedFileAccess: ComputedRef<ProtectedFileAccessContext | undefined>;
  artifactRefContext: ComputedRef<{ sessionId: string; messageId: string; channelArtifact?: boolean } | null>;
  openArtifactDrawer: (previewIndex?: number | null) => void;
  toggleEvent: (eventId: string) => void;
  openWikiDrawer: (kbId: string, slug: string) => Promise<void>;
  imagePreviewVisible: Ref<boolean>;
  imagePreviewUrl: Ref<string>;
  openImagePreview: (url: string) => void;
}

function byEvent<T>(project: (event: any) => T) {
  const entries = new WeakMap<object, ComputedRef<T>>();
  return (event: any): T => {
    if (!event || typeof event !== 'object') return project(event);
    let result = entries.get(event);
    if (!result) {
      result = computed(() => project(event));
      entries.set(event, result);
    }
    return result.value;
  };
}

export function useAgentStreamPresentation(options: UseAgentStreamPresentationOptions) {
  const router = useRouter();
  const route = useRoute();
  const uiStore = useUIStore();
  const settingsStore = useSettingsStore();
  const authStore = useAuthStore();

  const {
    float: citationFloat,
    rebind: rebindCitations,
    cancelClose: cancelCitationClose,
    scheduleClose: scheduleCitationClose,
  } = useChatCitationPopover(options.rootElement, {
    getKnowledgeReferences: () => options.props.session?.knowledge_references,
    embedChannelId: () => (options.props.embeddedMode ? options.props.embedChannelId : undefined),
    embedToken: () => (options.props.embeddedMode ? options.props.embedToken : undefined),
    sessionId: () => options.props.sessionId,
  });

  const referencesDrawer = useChatReferencesDrawer();
  const getToolReferenceItems = byEvent((event: any) => buildToolReferenceItems(options.t, event));

  const fallbackReferences = computed(() =>
    (options.props.session?.agentEventStream || []).flatMap((event: any) =>
      event?.type === 'tool_call' ? getToolReferenceItems(event) : [],
    ),
  );

  const getReferencesForDrawer = (
    refsOverride?: KnowledgeReferenceLike[] | null,
  ): KnowledgeReferenceLike[] => {
    const messageReferences = refsOverride?.length
      ? refsOverride
      : options.props.session?.knowledge_references;
    if (messageReferences?.length) return messageReferences;
    return fallbackReferences.value;
  };

  const openReferencesDrawer = (
    highlight?: ReferenceHighlightTarget,
    refsOverride?: KnowledgeReferenceLike[] | null,
  ) => {
    const refs = getReferencesForDrawer(refsOverride);
    if (!referencesDrawer || !refs?.length) return false;
    referencesDrawer.open({
      references: refs,
      highlight: highlight || null,
      messageId: options.props.session?.id,
    });
    return true;
  };

  const canOpenToolReferences = (event: any): boolean => getToolReferenceItems(event).length > 0;

  const openToolReferences = (event: any): boolean => {
    const refs = getToolReferenceItems(event);
    if (!referencesDrawer || !refs.length) return false;
    referencesDrawer.toggle({
      references: refs,
      highlight: null,
      messageId: options.props.session?.id,
      sourceKey: `tool:${options.props.session?.id || 'session'}:${event.tool_call_id || event.event_id || event.tool_name || 'references'}`,
    });
    return true;
  };

  const handleActionHeaderClick = (event: any) => {
    if (canOpenToolReferences(event)) {
      openToolReferences(event);
      return;
    }
    if (hasExpandableResults(event) && event.tool_call_id) {
      options.toggleEvent(event.tool_call_id);
    }
  };

  const handleActionCardClick = (event: any) => {
    if (!canOpenToolReferences(event)) return;
    openToolReferences(event);
  };

  const openRouteInNewTab = (path: string) => {
    const href = router.resolve(path).href;
    window.open(href, '_blank', 'noopener,noreferrer');
  };

  const resolveEntityRoute = async (kind: WeKnoraEntityKind, id: string) => {
    if (kind === 'kb') return { path: `/platform/knowledge-bases/${encodeURIComponent(id)}` };
    const res: any = kind === 'doc' ? await getKnowledgeDetails(id) : await getChunkByIdOnly(id);
    const data = res?.data;
    const kbId = data?.knowledge_base_id;
    const knowledgeId = kind === 'doc' ? id : data?.knowledge_id;
    if (!kbId) return null;
    return {
      path: `/platform/knowledge-bases/${encodeURIComponent(kbId)}`,
      query: knowledgeId ? { knowledge_id: knowledgeId } : {},
    };
  };

  const openWeKnoraEntity = async (el: HTMLElement) => {
    if (options.props.embedToken || options.props.embeddedMode) return;
    const refParsed = parseWeKnoraEntityURI(`weknora://${el.dataset.entityKind}/${el.dataset.entityId || ''}`);
    if (!refParsed) return;
    const { kind, id } = refParsed;
    const win = kind === 'kb' ? null : window.open('about:blank', '_blank');
    if (win) win.opener = null;
    try {
      const targetRoute = await resolveEntityRoute(kind, id);
      if (!targetRoute) throw new Error('entity has no knowledge base');
      const href = router.resolve(targetRoute).href;
      if (win) {
        win.location.href = href;
      } else {
        window.open(href, '_blank', 'noopener,noreferrer');
      }
    } catch (error) {
      win?.close();
      console.error('Failed to open entity link:', error);
      MessagePlugin.warning(options.t('agentStream.citation.loadFailed'));
    }
  };

  const entityLinkLabels = computed(() =>
    options.props.embeddedMode || options.props.embedToken
      ? undefined
      : {
          kb: options.t('agentStream.entityLink.kb'),
          doc: options.t('agentStream.entityLink.doc'),
          chunk: options.t('agentStream.entityLink.chunk'),
        },
  );

  const handleCitationActivate = (el: HTMLElement) => {
    const url = el.getAttribute('data-url');
    if (url && openReferencesDrawer({ url })) return;
    if (!url) return;
    try {
      const newWindow = window.open(url, '_blank', 'noopener,noreferrer');
      if (!newWindow) window.location.assign(url);
    } catch {
      window.location.assign(url);
    }
  };

  const getKbIdForWiki = (slug: string): string => {
    if (route.params.kbId) return route.params.kbId as string;
    const pickKbId = (v: unknown): string => {
      if (!v) return '';
      if (typeof v === 'string') return v;
      if (Array.isArray(v)) {
        for (const item of v) {
          if (typeof item === 'string' && item) return item;
        }
      }
      return '';
    };
    if (options.props.session?.agentEventStream) {
      for (let i = options.props.session.agentEventStream.length - 1; i >= 0; i--) {
        const event = options.props.session.agentEventStream[i];
        const foundKbs = event?.tool_data?.found_kbs;
        if (event.type === 'tool_call' && foundKbs) {
          const hit = pickKbId(foundKbs[slug]);
          if (hit) return hit;
        }
      }
    }
    const selectedKbs = settingsStore.getSelectedKnowledgeBases();
    if (selectedKbs && selectedKbs.length > 0) return selectedKbs[0];
    if (authStore.knowledgeBases && authStore.knowledgeBases.length > 0) {
      return authStore.knowledgeBases[0].id;
    }
    return '';
  };

  const onRootClick = (e: Event) => {
    const target = e.target as HTMLElement;
    if (!target) return;

    const artifactIndex = artifactIndexFromEventTarget(target);
    if (artifactIndex !== null) {
      e.preventDefault();
      e.stopPropagation();
      options.openArtifactDrawer(artifactIndex);
      return;
    }

    if (target.tagName === 'IMG') {
      const imgEl = target as HTMLImageElement;
      if (imgEl.closest('.markdown-content') || imgEl.closest('.answer-content')) {
        const src = imgEl.getAttribute('src');
        if (src) {
          e.preventDefault();
          e.stopPropagation();
          options.openImagePreview(src);
          return;
        }
      }
    }

    const webEl = target.closest?.('.citation-web') as HTMLElement | null;
    if (webEl && webEl.getAttribute('data-url')) {
      e.preventDefault();
      handleCitationActivate(webEl);
      return;
    }

    const kbEl = target.closest?.('.citation-kb') as HTMLElement | null;
    if (kbEl && kbEl.getAttribute('data-chunk-id')) {
      e.preventDefault();
      e.stopPropagation();
      const rawChunkId = kbEl.getAttribute('data-chunk-id') || '';
      const title = kbEl.getAttribute('data-doc') || '';
      const kbId = kbEl.getAttribute('data-kb-id') || '';
      const chunkId =
        resolveCitationChunkId(
          rawChunkId,
          { doc: title, kbId },
          getReferencesForDrawer(),
        ) || rawChunkId;
      if (openReferencesDrawer({
        chunkId,
        documentTitle: title,
        knowledgeBaseId: kbId,
        anchorText: citationAnchorText(kbEl),
        openSource: !options.props.embeddedMode,
      })) {
        return;
      }
      if (kbId) {
        try {
          openRouteInNewTab(`/platform/knowledge-bases/${kbId}`);
        } catch (error) {
          console.error('Failed to navigate to knowledge base:', error);
        }
      }
      return;
    }

    const entityEl = target.closest?.(`.${WEKNORA_ENTITY_LINK_CLASS}`) as HTMLElement | null;
    if (entityEl) {
      e.preventDefault();
      e.stopPropagation();
      void openWeKnoraEntity(entityEl);
      return;
    }

    const wikiEl = target.closest?.('.citation-wiki') as HTMLElement | null;
    if (wikiEl && wikiEl.getAttribute('data-slug')) {
      e.preventDefault();
      e.stopPropagation();
      const slug = wikiEl.getAttribute('data-slug');
      const kbId = getKbIdForWiki(slug || '');
      if (kbId && slug) {
        void options.openWikiDrawer(kbId, slug);
      } else {
        MessagePlugin.warning(options.t('agentStream.citation.noKbForWiki'));
      }
    }
  };

  const onRootKeydown = (e: KeyboardEvent) => {
    const target = e.target as HTMLElement;
    if (!target) return;

    const artifactIndex = artifactIndexFromEventTarget(target);
    if (artifactIndex !== null) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        options.openArtifactDrawer(artifactIndex);
      }
      return;
    }

    const webEl = target.closest?.('.citation-web') as HTMLElement | null;
    if (webEl) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        handleCitationActivate(webEl);
      }
      return;
    }

    const kbEl = target.closest?.('.citation-kb') as HTMLElement | null;
    if (kbEl) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        const rawChunkId = kbEl.getAttribute('data-chunk-id') || '';
        const title = kbEl.getAttribute('data-doc') || '';
        const kbId = kbEl.getAttribute('data-kb-id') || '';
        const chunkId =
          resolveCitationChunkId(
            rawChunkId,
            { doc: title, kbId },
            getReferencesForDrawer(),
          ) || rawChunkId;
        if (openReferencesDrawer({
          chunkId,
          documentTitle: title,
          knowledgeBaseId: kbId,
          anchorText: citationAnchorText(kbEl),
          openSource: !options.props.embeddedMode,
        })) {
          return;
        }
        if (kbId) {
          try {
            openRouteInNewTab(`/platform/knowledge-bases/${kbId}`);
          } catch (error) {
            console.error('Failed to navigate to knowledge base:', error);
          }
        }
      }
      return;
    }

    const entityEl = target.closest?.(`.${WEKNORA_ENTITY_LINK_CLASS}`) as HTMLElement | null;
    if (entityEl) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        void openWeKnoraEntity(entityEl);
      }
      return;
    }

    const wikiEl = target.closest?.('.citation-wiki') as HTMLElement | null;
    if (wikiEl) {
      if (e.key === 'Enter' || e.key === ' ') {
        e.preventDefault();
        const slug = wikiEl.getAttribute('data-slug');
        const kbId = getKbIdForWiki(slug || '');
        if (kbId && slug) {
          void options.openWikiDrawer(kbId, slug);
        } else {
          MessagePlugin.warning(options.t('agentStream.citation.noKbForWiki'));
        }
      }
    }
  };

  let thinkingObserver: ResizeObserver | undefined;
  let observedWindows = new Set<Element>();
  function observeThinkingWindows(root: HTMLElement) {
    if (typeof ResizeObserver === 'undefined') return;
    thinkingObserver ??= new ResizeObserver(entries => {
      const states = new Map<HTMLElement, boolean>();
      for (const { target } of entries) {
        const winEl = target.closest<HTMLElement>('.thinking-live-window');
        if (winEl && !states.has(winEl)) states.set(winEl, winEl.scrollHeight > winEl.clientHeight + 1);
      }
      for (const [winEl, overflowing] of states) winEl.classList.toggle('is-overflowing', overflowing);
    });
    const current = new Set(root.querySelectorAll('.thinking-live-window, .thinking-live-window > *'));
    for (const el of observedWindows) if (!current.has(el)) thinkingObserver.unobserve(el);
    for (const el of current) if (!observedWindows.has(el)) thinkingObserver.observe(el);
    observedWindows = current;
  }

  let enhanceTimer: ReturnType<typeof setTimeout> | undefined;
  let enhanceRaf: number | null = null;
  function runEnhancements() {
    const root = options.rootElement.value;
    if (!root) return;
    observeThinkingWindows(root);
    rebindCitations();
    void hydrateProtectedFileImages(root, options.protectedFileAccess.value);
    void hydrateArtifactImages(root, options.artifactRefContext.value);
    if (root.querySelector('pre.mermaid, pre code:not(.hljs)')) void enhanceMarkdownContainer(root);
  }

  function scheduleEnhancements() {
    if (enhanceTimer !== undefined || enhanceRaf !== null) return;
    enhanceTimer = setTimeout(() => {
      enhanceTimer = undefined;
      if (typeof requestAnimationFrame === 'function') {
        enhanceRaf = requestAnimationFrame(() => {
          enhanceRaf = null;
          runEnhancements();
        });
      } else {
        runEnhancements();
      }
    }, 96);
  }

  onMounted(() => {
    nextTick(async () => {
      const root = options.rootElement.value;
      if (!root) return;
      root.addEventListener('click', onRootClick, true);
      const keydownListener: EventListener = (evt: Event) => onRootKeydown(evt as KeyboardEvent);
      (root as any).__citationKeydown__ = keydownListener;
      root.addEventListener('keydown', keydownListener, true);
      observeThinkingWindows(root);
      rebindCitations();
      await enhanceMarkdownContainer(root);
      await hydrateProtectedFileImages(options.rootElement.value, options.protectedFileAccess.value);
      await hydrateArtifactImages(options.rootElement.value, options.artifactRefContext.value);
    });
  });

  onBeforeUnmount(() => {
    clearTimeout(enhanceTimer);
    if (enhanceRaf !== null && typeof cancelAnimationFrame === 'function') {
      cancelAnimationFrame(enhanceRaf);
      enhanceRaf = null;
    }
    thinkingObserver?.disconnect();
    observedWindows.clear();
    const root = options.rootElement.value;
    if (!root) return;
    root.removeEventListener('click', onRootClick, true);
    const keydownListener: EventListener | undefined = (root as any).__citationKeydown__;
    if (keydownListener) {
      root.removeEventListener('keydown', keydownListener, true);
      delete (root as any).__citationKeydown__;
    }
  });

  onUpdated(scheduleEnhancements);

  const getActualContent = (answerEvent: any): string => {
    const answerContent = (answerEvent?.content || '').trim();
    if (answerContent) {
      return unwrapFinalAnswerWrappers(answerContent).trim();
    }
    const stream = options.eventStream.value;
    if (stream && Array.isArray(stream)) {
      const thinkingEvents = stream.filter((e: any) => e.type === 'thinking' && e.content && e.content.trim());
      if (thinkingEvents.length > 0) {
        const lastThinking = thinkingEvents[thinkingEvents.length - 1];
        return unwrapFinalAnswerWrappers((lastThinking.content || '').trim()).trim();
      }
    }
    return '';
  };

  const handleCopyAnswer = async (answerEvent: any) => {
    const content = getActualContent(answerEvent);
    if (!content) {
      MessagePlugin.warning(options.t('agentStream.copy.emptyContent'));
      return;
    }
    await copyWithToast(content, 'agentStream.copy.success', 'agentStream.copy.failed');
  };

  const handleAddToKnowledge = (answerEvent: any) => {
    const content = getActualContent(answerEvent);
    if (!content) {
      MessagePlugin.warning(options.t('agentStream.saveToKb.emptyContent'));
      return;
    }
    const question = (options.props.userQuery || '').trim();
    uiStore.openManualEditor({
      mode: 'create',
      preferredKbIds: collectManualPreferredKbIds(options.props.session?.knowledge_references),
      title: formatManualTitle(question),
      content: buildManualMarkdown(question, content),
      status: 'draft',
    });
    MessagePlugin.info(options.t('agentStream.saveToKb.editorOpened'));
  };

  return {
    scheduleEnhancements,
    citationFloat,
    cancelCitationClose,
    scheduleCitationClose,
    getToolReferenceItems,
    getReferencesForDrawer,
    openReferencesDrawer,
    canOpenToolReferences,
    openToolReferences,
    handleActionHeaderClick,
    handleActionCardClick,
    entityLinkLabels,
    handleCopyAnswer,
    handleAddToKnowledge,
  };
}
