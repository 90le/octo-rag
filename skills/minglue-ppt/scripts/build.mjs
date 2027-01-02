#!/usr/bin/env node
import { existsSync } from 'node:fs';
import { mkdir, readFile, writeFile } from 'node:fs/promises';
import path from 'node:path';
import { pathToFileURL } from 'node:url';
import { parseArgs } from 'node:util';
import { wrapInteractiveHtml } from './player.mjs';

export function shared(name) {
  const local = new URL('../shared/scripts/' + name, import.meta.url);
  const url = existsSync(local) ? local : new URL('../../_shared/minglue-kit/scripts/' + name, import.meta.url);
  if (name === 'logic-lint.mjs' && !existsSync(url)) return Promise.resolve({});
  return import(url);
}

export const { lintDeckLogic = () => null } = await shared('logic-lint.mjs');

export async function buildHtmlDeck(rawSpec, opts = {}) {
  const start = performance.now();
  const htmlPath = path.resolve(opts.out ?? '/workspace/output/presentation.html');
  const qaDir = path.resolve(opts.qa ?? '/workspace/qa');
  const { normalizeSpec } = await shared('schema.mjs');
  const { spec, warnings, errors } = normalizeSpec(rawSpec);
  if (errors.length) throw new Error(errors.join('\n'));
  const logicAudit = lintDeckLogic(spec);

  const { renderSlidesDocument } = await shared('layouts.mjs');
  const rendered = renderSlidesDocument(spec, { mode: 'html' });
  const html = wrapInteractiveHtml(spec, rendered);
  await mkdir(path.dirname(htmlPath), { recursive: true });
  await writeFile(htmlPath, html);

  let report = {};
  let qaReport = null;
  if (!opts.staticOnly) {
    const { runHtmlQA } = await shared('qa-core.mjs');
    await mkdir(qaDir, { recursive: true });
    report = await runHtmlQA(htmlPath, qaDir, rendered.slideIds, { im: Boolean(opts.im), spec, logicAudit });
    qaReport = path.join(qaDir, 'qa_report.json');
  }
  const qaErrors = [...(report.hard_errors ?? report.errors ?? [])];
  if (report.overall_pass === false && !qaErrors.length) qaErrors.push('Layout QA failed. See qa_report.json.');
  return {
    htmlPath, slides: rendered.slideIds.length, qaReport, sheets: report.qa_sheets ?? [],
    logicAudit: logicAudit && {
      score: logicAudit.score, issues: logicAudit.issues, recommendations: logicAudit.recommendations,
    },
    elapsedMs: Math.round(performance.now() - start),
    warnings: [...new Set([...warnings, ...(rendered.warnings ?? []), ...(report.warnings ?? [])])],
    errors: qaErrors,
  };
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    const { positionals, values } = parseArgs({ allowPositionals: true, options: {
      out: { type: 'string' }, qa: { type: 'string' }, 'static-only': { type: 'boolean' }, im: { type: 'boolean' },
    } });
    if (positionals.length !== 1) throw new Error('Usage: build.mjs <spec.json> [--out file.html] [--qa dir] [--static-only] [--im]');
    const spec = JSON.parse(await readFile(positionals[0], 'utf8'));
    const result = await buildHtmlDeck(spec, { ...values, staticOnly: values['static-only'] });
    console.log(JSON.stringify(result));
    if (result.errors.length) process.exitCode = 1;
  } catch (error) {
    console.error(JSON.stringify({ errors: [error.message] }));
    process.exitCode = 1;
  }
}
