import { computed, nextTick, onBeforeUnmount, ref, watch, type ComputedRef, type Ref } from 'vue';
import { marked } from 'marked';
import { useTypewriter } from '@/composables/useTypewriter';
import { useProtectedImageRecovery } from '@/composables/useProtectedImageRecovery';
import { unwrapFinalAnswerWrappers } from '@/utils/finalAnswer';
import { sanitizeMarkdownHTML } from '@/utils/security';
import type { ProtectedFileAccessContext } from '@/utils/protectedFileAccess';
import {
  extractMermaidCodes,
  injectCachedMermaidSvg,
  prepareStreamingMermaidMarkdown,
  replaceIncompleteMermaidWithPlaceholder,
  type CachedMermaidSvgHtml,
} from '@/utils/chatMessageShared';
import {
  configureMarkedForChatMarkdown,
  renderChatMarkdown,
} from '@/utils/chatMarkdownRenderer';
import {
  installArtifactLinkRenderer,
  renderArtifactReference,
} from '@/utils/sandboxArtifactRefs';
import { appendMermaidSvgCache, createMermaidCodeRenderer, enhanceMarkdownContainer } from '@/utils/mermaidShared';
import { refreshMarkdownEnhancements } from '@/utils/markdownEnhancements';
import type { KnowledgeReferenceLike } from '@/utils/referenceSources';
import type { WeKnoraEntityLinkLabels } from '@/utils/weknoraEntityLinks';
import { createBlockMemoizedMarkdownEngine } from './markdownBlocks.ts';
import { sanitizeForDisplay } from './toolDisplay.ts';
import i18n from '@/i18n';

export interface UseStreamMarkdownOptions {
  rootElement: Ref<HTMLElement | null>;
  eventStream: ComputedRef<any[]>;
  session: () => Record<string, any> | undefined;
  isSegmentDone: ComputedRef<boolean>;
  artifactList: ComputedRef<any[]>;
  liveArtifacts: ComputedRef<any[]>;
  artifactRefLabels: ComputedRef<{ previewHint: string; missingHint: string; deletedHint: string }>;
  artifactRefContext: ComputedRef<{ sessionId: string; messageId: string; channelArtifact?: boolean } | null>;
  protectedFileAccess: ComputedRef<ProtectedFileAccessContext | undefined>;
  getReferencesForDrawer: () => KnowledgeReferenceLike[];
  entityLinkLabels: ComputedRef<WeKnoraEntityLinkLabels | undefined>;
  onRenderCompleteChange: (ready: boolean) => void;
}

const MERMAID_THROTTLE_MS = 120;

export function useStreamMarkdown(options: UseStreamMarkdownOptions) {
  configureMarkedForChatMarkdown();

  const streamingMermaidSvgCache = ref<string[]>([]);
  let streamingMermaidRenderTask: Promise<void> | null = null;
  let lastMermaidScanAt = 0;
  let mermaidTimer: ReturnType<typeof setTimeout> | undefined;

  const activeAnswerEventRef = computed(() => {
    const stream = options.eventStream.value;
    if (!stream?.length) return null;
    const answers = stream.filter((e: any) => e.type === 'answer' && !e.superseded);
    return answers.find((e: any) => !e.done) ?? answers[answers.length - 1] ?? null;
  });

  const activeAnswerMarkdown = computed(() => {
    const content = activeAnswerEventRef.value?.content;
    return typeof content === 'string' ? content : '';
  });

  const { displayed: typedAnswer } = useTypewriter(
    () => activeAnswerMarkdown.value,
    () => options.isSegmentDone.value,
  );

  const cacheStreamingMermaidSvg = async () => {
    const markdown = activeAnswerMarkdown.value;
    if (!markdown.includes('```mermaid') && !markdown.includes('~~~mermaid')) return;

    const now = Date.now();
    const elapsed = now - lastMermaidScanAt;
    if (!options.isSegmentDone.value && elapsed < MERMAID_THROTTLE_MS) {
      if (mermaidTimer === undefined) {
        mermaidTimer = setTimeout(() => {
          mermaidTimer = undefined;
          void cacheStreamingMermaidSvg();
        }, MERMAID_THROTTLE_MS - elapsed);
      }
      return;
    }
    lastMermaidScanAt = now;

    const codes = extractMermaidCodes(markdown);
    if (codes.length <= streamingMermaidSvgCache.value.length) return;

    if (!streamingMermaidRenderTask) {
      streamingMermaidRenderTask = (async () => {
        streamingMermaidSvgCache.value = await appendMermaidSvgCache(
          extractMermaidCodes(activeAnswerMarkdown.value),
          streamingMermaidSvgCache.value,
          'mermaid-agent-stream',
        );
      })().finally(() => {
        streamingMermaidRenderTask = null;
      });
    }

    await streamingMermaidRenderTask;

    if (extractMermaidCodes(activeAnswerMarkdown.value).length > streamingMermaidSvgCache.value.length) {
      await cacheStreamingMermaidSvg();
    }
  };

  watch(options.isSegmentDone, (done) => {
    if (!done) {
      streamingMermaidSvgCache.value = [];
      streamingMermaidRenderTask = null;
      lastMermaidScanAt = 0;
    } else if (mermaidTimer !== undefined) {
      clearTimeout(mermaidTimer);
      mermaidTimer = undefined;
      void cacheStreamingMermaidSvg();
    }
  });

  watch(streamingMermaidSvgCache, () => {
    nextTick(() => refreshMarkdownEnhancements(options.rootElement.value));
  });

  watch(activeAnswerMarkdown, () => {
    void cacheStreamingMermaidSvg();
  });

  onBeforeUnmount(() => {
    if (mermaidTimer !== undefined) {
      clearTimeout(mermaidTimer);
      mermaidTimer = undefined;
    }
  });

  const answerFullyRendered = computed(
    () =>
      !options.session()?.steerForked &&
      options.isSegmentDone.value &&
      typedAnswer.value.length >= activeAnswerMarkdown.value.length,
  );

  useProtectedImageRecovery(
    () => options.rootElement.value,
    () => options.protectedFileAccess.value,
    () => !options.session()?.persistence_error && answerFullyRendered.value,
  );

  watch(answerFullyRendered, (ready) => {
    options.onRenderCompleteChange(ready);
    if (!ready) return;
    nextTick(async () => {
      await enhanceMarkdownContainer(options.rootElement.value);
    });
  }, { immediate: true });

  const agentRenderer = new marked.Renderer();
  agentRenderer.code = createMermaidCodeRenderer('mermaid-agent', () => !options.isSegmentDone.value);

  const defaultImageRenderer = new marked.Renderer().image;
  agentRenderer.image = function agentImageRenderer(token) {
    const artifactHtml = renderArtifactReference({
      href: token.href || '',
      alt: token.text || '',
      artifacts: options.artifactList.value,
      labels: options.artifactRefLabels.value,
      context: options.artifactRefContext.value,
      streaming: !options.isSegmentDone.value,
    });
    if (artifactHtml !== null) return artifactHtml;
    return defaultImageRenderer.call(this, token);
  };

  installArtifactLinkRenderer(agentRenderer, () => ({
    artifacts: options.artifactList.value,
    labels: options.artifactRefLabels.value,
    context: options.artifactRefContext.value,
    streaming: !options.isSegmentDone.value,
  }));

  const hasCachedMermaidSvg = (cached: CachedMermaidSvgHtml): boolean => {
    if (!cached) return false;
    if (typeof cached === 'string') return cached.length > 0;
    return cached.some((svg) => Boolean(svg));
  };

  const prepareAgentMarkdown = (markdown: string, cachedSvgHtml?: CachedMermaidSvgHtml): string => {
    const cache = cachedSvgHtml ?? streamingMermaidSvgCache.value;
    const mermaidSafe = !options.isSegmentDone.value || hasCachedMermaidSvg(cache)
      ? prepareStreamingMermaidMarkdown(markdown, cache)
      : replaceIncompleteMermaidWithPlaceholder(markdown);
    return mermaidSafe.replace(/<(?:kb|web)\b[^>]*$/i, '');
  };

  const translateSanitize = (key: string) => i18n.global.t(key);
  const escapeDisplayMarkdown = (markdown: string) => sanitizeForDisplay(markdown, translateSanitize);

  const renderAgentMarkdown = (
    content: unknown,
    escapeMarkdown: (markdown: string) => string,
    streaming = !options.isSegmentDone.value,
  ): string => {
    const contentStr = typeof content === 'string' ? content : String(content || '');
    if (!contentStr.trim()) return '';

    return renderChatMarkdown(contentStr, {
      renderer: agentRenderer,
      escapeMarkdown,
      sanitizeHtml: sanitizeMarkdownHTML,
      streaming,
      knowledgeReferences: options.getReferencesForDrawer(),
      cachedMermaidSvgHtml: streamingMermaidSvgCache.value,
      prepareMarkdown: prepareAgentMarkdown,
      injectCachedMermaidSvg,
      entityLinkLabels: options.entityLinkLabels.value,
    });
  };

  const detailMarkdown = new Map<string, ComputedRef<string>>();
  const renderMarkdownContent = (content: unknown): string => {
    if (typeof content !== 'string' || content.length > 32_768) {
      return renderAgentMarkdown(content, escapeDisplayMarkdown);
    }
    let html = detailMarkdown.get(content);
    if (!html) {
      if (detailMarkdown.size >= 48) detailMarkdown.delete(detailMarkdown.keys().next().value!);
      html = computed(() => renderAgentMarkdown(content, escapeDisplayMarkdown));
      detailMarkdown.set(content, html);
    }
    return html.value;
  };

  const renderAnswerContent = (content: unknown): string => {
    const contentStr = typeof content === 'string' ? content : String(content || '');
    return renderMarkdownContent(unwrapFinalAnswerWrappers(contentStr));
  };

  const blockEngine = createBlockMemoizedMarkdownEngine({
    renderer: agentRenderer,
    escapeMarkdown: escapeDisplayMarkdown,
    sanitizeHtml: sanitizeMarkdownHTML,
    prepareMarkdown: prepareAgentMarkdown,
    injectCachedMermaidSvg,
  });

  const activeSource = computed(() => unwrapFinalAnswerWrappers(typedAnswer.value));
  const contextKey = computed(() => {
    const refs = options.getReferencesForDrawer();
    const artCount = options.liveArtifacts.value.length;
    const entity = options.entityLinkLabels.value ? '1' : '0';
    return `${refs?.length || 0}:${artCount}:${entity}:${options.isSegmentDone.value ? '1' : '0'}`;
  });

  const incrementalAnswer = computed(() =>
    blockEngine.renderIncremental({
      source: activeSource.value,
      streaming: !options.isSegmentDone.value,
      knowledgeReferences: options.getReferencesForDrawer(),
      cachedMermaidSvgHtml: streamingMermaidSvgCache.value,
      entityLinkLabels: options.entityLinkLabels.value,
      contextKey: contextKey.value,
    }),
  );

  const answerBlocks = computed(() => incrementalAnswer.value.blocks);
  const answerTailHtml = computed(() => incrementalAnswer.value.tailHtml);
  const closedProse = computed(() => incrementalAnswer.value.closedProse);
  const closedProseHtml = computed(() => incrementalAnswer.value.closedProseHtml);
  const activeAnswerHtml = computed(() => incrementalAnswer.value.fullHtml);

  const renderMarkdown = (content: unknown): string => {
    const contentStr = typeof content === 'string' ? content : String(content || '');
    if (!contentStr.trim()) return '';
    try {
      return renderAgentMarkdown(content, (text) => text);
    } catch (e) {
      console.error('Markdown rendering error:', e, 'Content:', contentStr.substring(0, 100));
      return contentStr.replace(/</g, '&lt;').replace(/>/g, '&gt;');
    }
  };

  const renderMermaidDiagrams = async () => {
    await enhanceMarkdownContainer(options.rootElement.value);
  };

  return {
    streamingMermaidSvgCache,
    activeAnswerEventRef,
    activeAnswerMarkdown,
    typedAnswer,
    answerFullyRendered,
    renderAgentMarkdown,
    renderMarkdownContent,
    renderAnswerContent,
    activeSource,
    answerBlocks,
    answerTailHtml,
    closedProse,
    closedProseHtml,
    activeAnswerHtml,
    renderMarkdown,
    renderMermaidDiagrams,
  };
}
