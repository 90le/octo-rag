import { computed, nextTick, ref, watch, type ComputedRef } from 'vue';
import { marked } from 'marked';
import { useRouter } from 'vue-router';
import { MessagePlugin } from 'tdesign-vue-next/es/message';
import { getWikiPage, type WikiPage } from '@/api/wiki';
import { wrapChatMarkdownTables } from '@/utils/chatMarkdownRenderer';
import { hydrateProtectedFileImages, sanitizeMarkdownHTML } from '@/utils/security';
import type { ProtectedFileAccessContext } from '@/utils/protectedFileAccess';
import { escapeHtml } from './toolDisplay.ts';

export interface UseAgentWikiDrawerOptions {
  protectedFileAccess: ComputedRef<ProtectedFileAccessContext | undefined>;
  t: (key: string) => string;
  onOpenImagePreview: (url: string) => void;
}

export function useAgentWikiDrawer(options: UseAgentWikiDrawerOptions) {
  const router = useRouter();
  const wikiDrawerVisible = ref(false);
  const wikiDrawerPage = ref<WikiPage | null>(null);
  const wikiDrawerBodyRef = ref<HTMLElement | null>(null);
  const currentWikiKbId = ref<string>('');
  let wikiDrawerRequestId = 0;

  function getTypeTheme(type: string): string {
    const map: Record<string, string> = {
      summary: 'primary', entity: 'success', concept: 'warning',
      synthesis: 'primary', comparison: 'danger', index: 'default',
    };
    return map[type] || 'default';
  }

  function getTypeLabel(type: string): string {
    const map: Record<string, string> = {
      summary: options.t('knowledgeEditor.wikiBrowser.filterSummary'),
      entity: options.t('knowledgeEditor.wikiBrowser.filterEntity'),
      concept: options.t('knowledgeEditor.wikiBrowser.filterConcept'),
      synthesis: options.t('knowledgeEditor.wikiBrowser.filterSynthesis'),
      comparison: options.t('knowledgeEditor.wikiBrowser.filterComparison'),
      index: 'Index',
    };
    return map[type] || type;
  }

  const wikiDrawerContent = computed(() => {
    if (!wikiDrawerPage.value) return '';
    const content = wikiDrawerPage.value.content || '';

    const preprocessed = content.replace(/\[\[([^\]]+)\]\]/g, (_, inner: string) => {
      const pipeIdx = inner.indexOf('|');
      const slug = pipeIdx > 0 ? inner.substring(0, pipeIdx).trim() : inner.trim();
      let display = slug;
      if (pipeIdx > 0) {
        display = inner.substring(pipeIdx + 1).trim();
      } else {
        const parts = slug.split('/');
        display = parts.length > 1 ? parts.slice(1).join('/') : slug;
      }
      return `<a href="#" class="wiki-content-link citation-wiki" data-slug="${escapeHtml(slug)}">${escapeHtml(display)}</a>`;
    });

    const html = marked.parse(preprocessed, { breaks: true, async: false }) as string;
    return sanitizeMarkdownHTML(wrapChatMarkdownTables(html));
  });

  const resolveWikiDrawerFileAccess = (): ProtectedFileAccessContext | undefined => {
    const kbId = currentWikiKbId.value.trim();
    if (kbId) return { mode: 'knowledgeBase', kbId };
    return options.protectedFileAccess.value;
  };

  watch(
    [wikiDrawerVisible, wikiDrawerContent, wikiDrawerBodyRef, currentWikiKbId],
    async ([visible]) => {
      if (!visible) return;
      await nextTick();
      if (wikiDrawerBodyRef.value) {
        await hydrateProtectedFileImages(wikiDrawerBodyRef.value, resolveWikiDrawerFileAccess());
      }
    },
    { flush: 'post' },
  );

  const openWikiDrawer = async (kbId: string, slug: string) => {
    if (!kbId || !slug) return;
    const requestId = ++wikiDrawerRequestId;
    try {
      const res = await getWikiPage(kbId, slug);
      if (requestId !== wikiDrawerRequestId) return;
      const page = (res as any).data || (res as any);
      currentWikiKbId.value = String(page?.knowledge_base_id || kbId).trim();
      wikiDrawerPage.value = page;
      wikiDrawerVisible.value = true;
    } catch (e) {
      if (requestId !== wikiDrawerRequestId) return;
      console.error(`Failed to load page ${slug}:`, e);
      MessagePlugin.warning(options.t('agentStream.citation.loadFailed'));
    }
  };

  const wikiGraphHref = computed(() => {
    if (!currentWikiKbId.value || !wikiDrawerPage.value?.slug) return '';
    return router.resolve({
      path: `/platform/knowledge-bases/${currentWikiKbId.value}`,
      query: { tab: 'graph', slug: wikiDrawerPage.value.slug },
    }).href;
  });

  const handleWikiDrawerClick = (e: MouseEvent) => {
    const target = e.target as HTMLElement;
    if (target.closest('.citation-wiki')) {
      e.preventDefault();
      e.stopPropagation();
      const slug = target.closest('.citation-wiki')?.getAttribute('data-slug');
      if (slug) void openWikiDrawer(currentWikiKbId.value, slug);
    } else if (target.tagName.toLowerCase() === 'img') {
      e.preventDefault();
      const src = target.getAttribute('src');
      if (src) options.onOpenImagePreview(src);
    }
  };

  return {
    wikiDrawerVisible,
    wikiDrawerPage,
    wikiDrawerBodyRef,
    currentWikiKbId,
    getTypeTheme,
    getTypeLabel,
    wikiDrawerContent,
    resolveWikiDrawerFileAccess,
    openWikiDrawer,
    wikiGraphHref,
    handleWikiDrawerClick,
  };
}
