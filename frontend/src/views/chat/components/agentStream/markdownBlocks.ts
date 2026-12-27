import type { Renderer } from 'marked';
import {
  renderChatMarkdown,
  type RenderChatMarkdownOptions,
} from '../../../../utils/chatMarkdownRenderer.ts';
import {
  extractMermaidCodes,
  type CachedMermaidSvgHtml,
} from '../../../../utils/mermaidStreaming.ts';
import type { CitationKnowledgeRef } from '../../../../utils/citationMarkdown.ts';
import type { WeKnoraEntityLinkLabels } from '../../../../utils/weknoraEntityLinks.ts';

export interface MarkdownBlockSplit {
  completedBlocks: string[];
  tail: string;
}

export interface RenderedMarkdownBlock {
  id: string;
  source: string;
  html: string;
}

export interface BlockMemoizedMarkdownResult {
  blocks: RenderedMarkdownBlock[];
  tailHtml: string;
  closedProse: string;
  closedProseHtml: string;
  fullHtml: string;
}

const FENCE_OPEN_RE = /^ {0,3}(`{3,}|~{3,})/;
const REF_DEF_RE = /^\s*\[[^\]]+\]:\s/m;
const CONTINUATION_NEXT_RE = /^(?: {2,}|\t|(?:[-*+]|\d+[.)])\s|>|\||={2,}\s*$|-{2,}\s*$|<\s*\/)/;
const LIST_OR_QUOTE_OR_TABLE_START_RE = /^ {0,3}(?:(?:[-*+]|\d+[.)])\s|>|\|)/;
const HARD_TOP_LEVEL_NEXT_RE = /^ {0,3}(?:#{1,6}\s|`{3,}|~{3,})/;

/**
 * Splits streaming Markdown into immutable completed top-level blocks and a
 * mutable trailing block. Never splits inside fenced code blocks, display
 * math (`$$`), legacy `<image>` blocks, lists, tables, blockquotes, or when
 * link reference definitions are present.
 */
export function splitMarkdownBlocks(
  source: string,
  options: { minTailChars?: number; minSplitLength?: number } = {},
): MarkdownBlockSplit {
  const minTailChars = options.minTailChars ?? 64;
  const minSplitLength = options.minSplitLength ?? 256;

  if (!source || source.length < minSplitLength || REF_DEF_RE.test(source)) {
    return { completedBlocks: [], tail: source || '' };
  }

  const lines = source.split('\n');
  const lineOffsets: number[] = new Array(lines.length);
  let pos = 0;
  for (let i = 0; i < lines.length; i++) {
    lineOffsets[i] = pos;
    pos += lines[i].length + 1;
  }

  let inFence: { char: string; len: number } | null = null;
  let inDisplayMath = false;
  let inLegacyImage = false;
  let currentBlockStartLine = 0;
  let currentBlockTypeLine = '';
  const splitOffsets: number[] = [];

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();

    if (!currentBlockTypeLine && trimmed) {
      currentBlockTypeLine = line;
    }

    if (inFence) {
      const closeMatch = line.match(/^ {0,3}(`{3,}|~{3,})\s*$/);
      if (closeMatch && closeMatch[1][0] === inFence.char && closeMatch[1].length >= inFence.len) {
        inFence = null;
      }
      continue;
    }

    const fenceMatch = line.match(FENCE_OPEN_RE);
    if (fenceMatch && !inDisplayMath && !inLegacyImage) {
      inFence = { char: fenceMatch[1][0], len: fenceMatch[1].length };
      continue;
    }

    if (/^ {0,3}\$\$/.test(line)) {
      const occurrences = line.match(/\$\$/g)?.length ?? 0;
      if (occurrences % 2 === 1) {
        inDisplayMath = !inDisplayMath;
      }
      continue;
    }

    if (/<image\b/i.test(line) && !/<\/images?>/i.test(line)) {
      inLegacyImage = true;
      continue;
    }
    if (inLegacyImage) {
      if (/<\/images?>/i.test(line)) {
        inLegacyImage = false;
      }
      continue;
    }

    if (inDisplayMath) continue;

    // A blank line ends the current candidate block if the preceding line was non-blank.
    if (trimmed === '' && i > currentBlockStartLine) {
      let nextNonBlank = i + 1;
      while (nextNonBlank < lines.length && lines[nextNonBlank].trim() === '') {
        nextNonBlank++;
      }
      if (nextNonBlank >= lines.length) break;

      const splitOffset = lineOffsets[nextNonBlank];
      if (source.length - splitOffset < minTailChars) break;

      const nextLine = lines[nextNonBlank];
      const blockMayContinue = LIST_OR_QUOTE_OR_TABLE_START_RE.test(currentBlockTypeLine);
      const canSplit = blockMayContinue
        ? HARD_TOP_LEVEL_NEXT_RE.test(nextLine)
        : !CONTINUATION_NEXT_RE.test(nextLine);

      if (canSplit && splitOffset > (splitOffsets.at(-1) ?? 0)) {
        splitOffsets.push(splitOffset);
        currentBlockStartLine = nextNonBlank;
        currentBlockTypeLine = '';
        i = nextNonBlank - 1;
      }
    }
  }

  if (splitOffsets.length === 0) {
    return { completedBlocks: [], tail: source };
  }

  const completedBlocks: string[] = [];
  let prev = 0;
  for (const offset of splitOffsets) {
    const chunk = source.slice(prev, offset);
    if (chunk.trim()) completedBlocks.push(chunk);
    prev = offset;
  }

  return {
    completedBlocks,
    tail: source.slice(prev),
  };
}

export interface BlockMemoizedMarkdownEngineOptions {
  renderer: Renderer;
  escapeMarkdown: (markdown: string) => string;
  sanitizeHtml: (html: string) => string;
  prepareMarkdown?: (markdown: string, cachedSvgHtml?: CachedMermaidSvgHtml) => string;
  injectCachedMermaidSvg?: (html: string, cachedSvgHtml?: CachedMermaidSvgHtml) => string;
  maxCacheEntries?: number;
}

export interface BlockRenderInput {
  source: string;
  streaming: boolean;
  knowledgeReferences?: CitationKnowledgeRef[] | null;
  cachedMermaidSvgHtml?: string[];
  entityLinkLabels?: WeKnoraEntityLinkLabels;
  contextKey?: string;
}

/**
 * Memoizes HTML rendering for completed Markdown blocks so streaming appends
 * only parse the active trailing block in O(tail) time instead of O(N^2).
 */
export function createBlockMemoizedMarkdownEngine(options: BlockMemoizedMarkdownEngineOptions) {
  const maxEntries = options.maxCacheEntries ?? 256;
  const blockCache = new Map<string, string>();
  const mermaidCache = new Map<string, number>();

  const getCached = (key: string): string | undefined => {
    const hit = blockCache.get(key);
    if (hit !== undefined) {
      blockCache.delete(key);
      blockCache.set(key, hit);
    }
    return hit;
  };

  const setCached = (key: string, value: string): void => {
    if (blockCache.size >= maxEntries) {
      const oldest = blockCache.keys().next().value;
      if (oldest !== undefined) blockCache.delete(oldest);
    }
    blockCache.set(key, value);
  };

  const countMermaidBlocks = (text: string): number => {
    if (!text.includes('mermaid')) return 0;
    const cached = mermaidCache.get(text);
    if (cached !== undefined) return cached;
    const count = extractMermaidCodes(text).length;
    if (mermaidCache.size >= maxEntries) {
      const oldest = mermaidCache.keys().next().value;
      if (oldest !== undefined) mermaidCache.delete(oldest);
    }
    mermaidCache.set(text, count);
    return count;
  };

  const renderSingle = (
    markdown: string,
    streaming: boolean,
    input: BlockRenderInput,
    mermaidSlice?: string[],
  ): string => {
    if (!markdown || !markdown.trim()) return '';
    const renderOptions: RenderChatMarkdownOptions = {
      renderer: options.renderer,
      escapeMarkdown: options.escapeMarkdown,
      sanitizeHtml: options.sanitizeHtml,
      streaming,
      knowledgeReferences: input.knowledgeReferences,
      cachedMermaidSvgHtml: mermaidSlice,
      prepareMarkdown: options.prepareMarkdown,
      injectCachedMermaidSvg: options.injectCachedMermaidSvg,
      entityLinkLabels: input.entityLinkLabels,
    };
    return renderChatMarkdown(markdown, renderOptions);
  };

  const renderIncremental = (input: BlockRenderInput): BlockMemoizedMarkdownResult => {
    const source = input.source || '';
    if (!source.trim()) {
      return {
        blocks: [],
        tailHtml: '',
        closedProse: '',
        closedProseHtml: '',
        fullHtml: '',
      };
    }

    const { completedBlocks, tail } = input.streaming
      ? splitMarkdownBlocks(source)
      : splitMarkdownBlocks(source, { minTailChars: 0 });

    const baseKey = input.contextKey || '';
    const allMermaid = input.cachedMermaidSvgHtml || [];
    let mermaidOffset = 0;

    const blocks: RenderedMarkdownBlock[] = [];
    const htmlParts: string[] = [];

    for (let i = 0; i < completedBlocks.length; i++) {
      const blockText = completedBlocks[i];
      const blockMermaidCount = countMermaidBlocks(blockText);
      const mermaidSlice = blockMermaidCount > 0
        ? allMermaid.slice(mermaidOffset, mermaidOffset + blockMermaidCount)
        : undefined;
      mermaidOffset += blockMermaidCount;

      const mermaidKey = mermaidSlice ? mermaidSlice.map((s) => s.length).join(',') : '';
      const cacheKey = `${i}|${baseKey}|${mermaidKey}|${blockText}`;

      let html = getCached(cacheKey);
      if (html === undefined) {
        html = renderSingle(blockText, false, input, mermaidSlice);
        setCached(cacheKey, html);
      }
      blocks.push({ id: `b-${i}`, source: blockText, html });
      htmlParts.push(html);
    }

    const tailMermaidSlice = mermaidOffset > 0 ? allMermaid.slice(mermaidOffset) : allMermaid;
    const tailHtml = renderSingle(tail, input.streaming, input, tailMermaidSlice);
    const closedProse = completedBlocks.join('');
    const closedProseHtml = htmlParts.join('');

    return {
      blocks,
      tailHtml,
      closedProse,
      closedProseHtml,
      fullHtml: closedProseHtml + tailHtml,
    };
  };

  const clear = () => {
    blockCache.clear();
    mermaidCache.clear();
  };

  return {
    renderIncremental,
    renderSingle,
    clear,
  };
}
