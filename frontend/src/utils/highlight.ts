import hljs from 'highlight.js/lib/core'
import bash from 'highlight.js/lib/languages/bash'
import c from 'highlight.js/lib/languages/c'
import cmake from 'highlight.js/lib/languages/cmake'
import cpp from 'highlight.js/lib/languages/cpp'
import csharp from 'highlight.js/lib/languages/csharp'
import css from 'highlight.js/lib/languages/css'
import dart from 'highlight.js/lib/languages/dart'
import diff from 'highlight.js/lib/languages/diff'
import dockerfile from 'highlight.js/lib/languages/dockerfile'
import dos from 'highlight.js/lib/languages/dos'
import go from 'highlight.js/lib/languages/go'
import graphql from 'highlight.js/lib/languages/graphql'
import http from 'highlight.js/lib/languages/http'
import ini from 'highlight.js/lib/languages/ini'
import java from 'highlight.js/lib/languages/java'
import javascript from 'highlight.js/lib/languages/javascript'
import json from 'highlight.js/lib/languages/json'
import kotlin from 'highlight.js/lib/languages/kotlin'
import latex from 'highlight.js/lib/languages/latex'
import less from 'highlight.js/lib/languages/less'
import lua from 'highlight.js/lib/languages/lua'
import makefile from 'highlight.js/lib/languages/makefile'
import markdown from 'highlight.js/lib/languages/markdown'
import nginx from 'highlight.js/lib/languages/nginx'
import perl from 'highlight.js/lib/languages/perl'
import php from 'highlight.js/lib/languages/php'
import plaintext from 'highlight.js/lib/languages/plaintext'
import powershell from 'highlight.js/lib/languages/powershell'
import protobuf from 'highlight.js/lib/languages/protobuf'
import python from 'highlight.js/lib/languages/python'
import r from 'highlight.js/lib/languages/r'
import ruby from 'highlight.js/lib/languages/ruby'
import rust from 'highlight.js/lib/languages/rust'
import scala from 'highlight.js/lib/languages/scala'
import scss from 'highlight.js/lib/languages/scss'
import shell from 'highlight.js/lib/languages/shell'
import sql from 'highlight.js/lib/languages/sql'
import swift from 'highlight.js/lib/languages/swift'
import typescript from 'highlight.js/lib/languages/typescript'
import xml from 'highlight.js/lib/languages/xml'
import yaml from 'highlight.js/lib/languages/yaml'

const LANGUAGES = {
  bash,
  c,
  cmake,
  cpp,
  csharp,
  css,
  dart,
  diff,
  dockerfile,
  dos,
  go,
  graphql,
  http,
  ini,
  java,
  javascript,
  json,
  kotlin,
  latex,
  less,
  lua,
  makefile,
  markdown,
  nginx,
  perl,
  php,
  plaintext,
  powershell,
  protobuf,
  python,
  r,
  ruby,
  rust,
  scala,
  scss,
  shell,
  sql,
  swift,
  typescript,
  xml,
  yaml,
} as const

for (const [name, definition] of Object.entries(LANGUAGES)) {
  hljs.registerLanguage(name, definition)
}

hljs.registerAliases(['mermaid', 'mmd', 'log'], { languageName: 'plaintext' })
hljs.registerAliases(['toml', 'conf', 'cfg', 'env', 'properties', 'editorconfig'], { languageName: 'ini' })
hljs.registerAliases(['vue', 'svelte', 'astro'], { languageName: 'xml' })
hljs.registerAliases(['jsonc', 'json5', 'jsonl', 'ndjson', 'geojson', 'ipynb', 'har'], { languageName: 'json' })
hljs.registerAliases(['mdx'], { languageName: 'markdown' })
hljs.registerAliases(['sass'], { languageName: 'scss' })

function escapeCodeHtml(text: string): string {
  return text
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

/** Extract and normalize the primary language token from a fence info string or extension. */
export function normalizeHighlightLang(lang?: string | null): string {
  const trimmed = (lang || '').trim()
  if (!trimmed) return ''
  return trimmed.split(/\s+/, 1)[0].toLowerCase()
}

export interface HighlightCodeResult {
  html: string
  language: string
}

export interface HighlightCodeOptions {
  /** Skip highlightAuto when unlabeled code exceeds this character count. */
  maxAutoChars?: number
}

// Keep a bounded LRU of identical source/language pairs. Large generated
// files and pathological highlighter output must not displace all small blocks.
const highlights = new Map<string, HighlightCodeResult>()
const maxHighlightEntries = 96
const maxHighlightChars = 512 * 1024
let highlightChars = 0

/**
 * Highlight code using the curated highlight.js core registry.
 * Unknown/unregistered explicit languages degrade safely to escaped plaintext
 * without throwing or mis-highlighting as an unrelated grammar.
 */
export function highlightCode(
  source: string,
  lang?: string | null,
  options?: HighlightCodeOptions,
): HighlightCodeResult {
  const code = typeof source === 'string' ? source : ''
  const normalized = normalizeHighlightLang(lang)

  if (!normalized && options?.maxAutoChars !== undefined && code.length > options.maxAutoChars) {
    return { html: escapeCodeHtml(code), language: 'plaintext' }
  }
  if (code.length > 32 * 1024 || normalized.length > 80) return computeHighlight(code, normalized)
  const key = normalized + '\n' + code
  const cached = highlights.get(key)
  if (cached) {
    highlights.delete(key)
    highlights.set(key, cached)
    return { ...cached }
  }
  const result = computeHighlight(code, normalized)
  const size = key.length + result.html.length
  if (size > maxHighlightChars / 4) return result
  while (highlights.size >= maxHighlightEntries || highlightChars + size > maxHighlightChars) {
    const oldest = highlights.entries().next().value
    if (!oldest) break
    highlightChars -= oldest[0].length + oldest[1].html.length
    highlights.delete(oldest[0])
  }
  highlights.set(key, { ...result })
  highlightChars += size
  return result
}

function computeHighlight(code: string, normalized: string): HighlightCodeResult {
  if (normalized) {
    if (hljs.getLanguage(normalized)) {
      try {
        const result = hljs.highlight(code, { language: normalized, ignoreIllegals: true })
        return {
          html: result.value,
          language: result.language || normalized,
        }
      } catch {
        // Fall through to safe escaped output.
      }
    }
    return {
      html: escapeCodeHtml(code),
      language: normalized,
    }
  }

  try {
    const auto = hljs.highlightAuto(code)
    return {
      html: auto.value,
      language: auto.language || 'plaintext',
    }
  } catch {
    return {
      html: escapeCodeHtml(code),
      language: 'plaintext',
    }
  }
}

/** Highlight an unhighlighted DOM `<code>` element in-place with safe unknown-language fallback. */
export function highlightCodeElement(codeEl: HTMLElement): void {
  const language = [...codeEl.classList]
    .find((cls) => cls.startsWith('language-'))
    ?.slice('language-'.length)
  const { html } = highlightCode(codeEl.textContent || '', language)
  codeEl.innerHTML = html
  codeEl.classList.add('hljs')
}

export { hljs }
export default hljs
