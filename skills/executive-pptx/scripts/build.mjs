#!/usr/bin/env node
import { spawnSync } from 'node:child_process';
import { existsSync } from 'node:fs';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { parseArgs } from 'node:util';

function shared(name) {
  const local = new URL('../shared/scripts/' + name, import.meta.url);
  const url = existsSync(local) ? local : new URL('../../_shared/minglue-kit/scripts/' + name, import.meta.url);
  if (name === 'logic-lint.mjs' && !existsSync(url)) return Promise.resolve({});
  return import(url);
}

async function main() {
  const { positionals, values } = parseArgs({ allowPositionals: true, options: {
    out: { type: 'string' }, qa: { type: 'string' },
  } });
  if (positionals.length !== 1) throw new Error('Usage: build.mjs <spec.json> [--out file.pptx] [--qa dir]');
  const output = path.resolve(values.out ?? '/workspace/output/presentation.pptx');
  const qa = path.resolve(values.qa ?? '/workspace/qa');
  const input = path.resolve(positionals[0]);
  const compiled = path.join(existsSync('/workspace') ? '/workspace' : path.dirname(input), 'deck_compiled.html');
  if (input === compiled || output === compiled || input === output) throw new Error('Use distinct input and output paths.');

  const { normalizeSpec } = await shared('schema.mjs');
  const { spec, warnings, errors } = normalizeSpec(JSON.parse(await readFile(input, 'utf8')));
  if (errors.length) throw new Error(errors.join('\n'));
  const { lintDeckLogic } = await shared('logic-lint.mjs');
  const logicAudit = lintDeckLogic?.(spec) ?? null;
  if (logicAudit?.issues.length) {
    const codes = [...new Set(logicAudit.issues.map(issue => issue.code))];
    console.warn(`[logic-lint] ${logicAudit.score}/100 · ${logicAudit.issues.length} 条提示 · ${codes.join(', ')}`);
  }
  const { renderSlidesDocument } = await shared('layouts.mjs');
  const { css, slidesHtml, warnings: layoutWarnings } = renderSlidesDocument(spec, { mode: 'pptx' });
  for (const warning of new Set([...warnings, ...(layoutWarnings ?? [])])) console.warn(warning);
  const pages = Array.isArray(slidesHtml) ? slidesHtml.join('\n') : slidesHtml;
  const notes = JSON.stringify(spec.slides.map(s => s.notes ?? '')).replaceAll('<', '\\u003c');
  await mkdir(path.dirname(compiled), { recursive: true });
  await writeFile(compiled, `<!doctype html><html><head><meta charset="utf-8"><style>
${css}
html,body,#deck { display:block; margin:0; padding:0; height:auto; overflow:visible }
#deck > .slide { position:relative; display:flex; transform:none; opacity:1; visibility:visible }
</style></head><body><main id="deck">${pages}</main>
<script type="application/json" id="deck-speaker-notes">${notes}</script>
<script type="application/json" id="deck-logic-audit">${JSON.stringify(logicAudit).replaceAll('<', '\\u003c')}</script></body></html>`);

  const exporter = fileURLToPath(new URL('./html2pptx_pro.mjs', import.meta.url));
  const result = spawnSync(process.execPath, [exporter, compiled, output, '--qa', qa], { stdio: 'inherit' });
  if (result.error) throw result.error;
  process.exitCode = result.status ?? 1;
}

main().catch(error => {
  console.error('[executive-pptx]', error.message);
  process.exitCode = 1;
});
