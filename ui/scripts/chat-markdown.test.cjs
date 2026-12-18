#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Unit test for components/assistant/ChatMarkdown.tsx and lib/aiChat.ts: the model's Markdown answer is not interpreted as HTML (React text only),
// code inside bold, quotes, tables, lists, citation chips; the SSE parser correctly joins chunked events; the "open in report" address.
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
    compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true },
  }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.dirname(file));
  m._compile(out, file);
  return m.exports;
}
// Other imported TS modules (aiChat.ts -> apiError.ts) are loaded with the same transform.
for (const ext of ['.ts', '.tsx']) {
  require.extensions[ext] = (m, file) => {
    const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), {
      compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, jsx: ts.JsxEmit.React, esModuleInterop: true },
    }).outputText;
    m._compile(out, file);
  };
}
const React = require('react');
const { renderToStaticMarkup } = require('react-dom/server');
const ChatMarkdown = load(path.join(src, 'components/assistant/ChatMarkdown.tsx')).default;
const { parseSSE, chatReportHref } = load(path.join(src, 'lib/aiChat.ts'));
const html = (text, props = {}) => renderToStaticMarkup(React.createElement(ChatMarkdown, { text, ...props }));

let pass = 0;
const test = (name, fn) => { fn(); pass++; console.log('PASS', name); };

test('HTML in the answer is escaped, never interpreted', () => {
  const h = html('<script>alert(1)</script> <img src=x onerror=alert(1)> **<b>x</b>**');
  assert(!h.includes('<script>') && !h.includes('<img') && !h.includes('<b>x'), h);
  assert(h.includes('&lt;script&gt;'), h);
});

test('bold may contain inline code (lab: "**Among … `db01-sql` …**")', () => {
  const h = html('**Among `db01-sql`, `db01-my` sources**');
  assert(/<strong[^>]*>Among <code[^>]*>db01-sql<\/code>, <code[^>]*>db01-my<\/code> sources<\/strong>/.test(h), h);
  assert(!h.includes('**'), h);
});

test('headings, lists, numbered lists, blockquote, table, code block', () => {
  const h = html('## Başlık\n\n- a\n- b\n\n1. bir\n2. iki\n\n> alıntı satırı\n> devamı\n\n| Hesap | Adet |\n|---|---|\n| SA | 3 |\n\n```\nSELECT 1\n```');
  for (const want of ['<ul', '<ol', '<blockquote', 'alıntı satırı\ndevamı', '<table', '<th', '>SA<', '<pre', 'SELECT 1', 'Başlık']) assert(h.includes(want), `${want} missing in ${h}`);
  assert(!h.includes('&gt; alıntı'), h);
});

test('evidence refs become chips; clickable when onRef is given', () => {
  const h1 = html('Pencere [T3] ve [L] ile [E1]; [C1] çip değil');
  assert.strictEqual((h1.match(/<span[^>]*font-mono/g) || []).length, 3, h1);
  assert(h1.includes('[C1]'), h1);
  const h2 = html('bkz [T3]', { onRef: () => {}, activeRef: 'T3' });
  assert(/<button[^>]*bg-primary text-primary-foreground[^>]*>T3<\/button>/.test(h2), h2);
});

test('SSE parser joins chunks and keeps the unfinished tail', () => {
  const a = parseSSE('event: status\ndata: {"step":1}\n\nevent: tool_start\ndata: {"id":"C1"');
  assert.deepStrictEqual(a.events, [{ event: 'status', data: '{"step":1}' }]);
  const b = parseSSE(a.rest + ',"tool":"x"}\n\nevent: done\ndata: {}\n\n');
  assert.deepStrictEqual(b.events.map((e) => e.event), ['tool_start', 'done']);
  assert.strictEqual(JSON.parse(b.events[0].data).tool, 'x');
  assert.strictEqual(b.rest, '');
  assert.deepStrictEqual(parseSSE('event: a\r\ndata: 1\r\n\r\n').events, [{ event: 'a', data: '1' }]);
});

test('report link carries template, range, filters and group_by', () => {
  const u = new URL('http://x' + chatReportHref({ ref: 'R1', title: '', name: 'SQL Aktivitesi (Tümü)', params: [{ key: 'DB_USER', value: 'QS_ATA_WEB' }],
    from: '2026-11-12T12:00:00Z', to: '2026-11-12T13:00:00Z', group_by: 'user' }));
  assert.strictEqual(u.pathname, '/reports');
  assert.strictEqual(u.searchParams.get('tab'), 'catalog');
  assert.strictEqual(u.searchParams.get('open'), 'SQL Aktivitesi (Tümü)');
  assert.deepStrictEqual([u.searchParams.getAll('rp'), u.searchParams.getAll('rv')], [['DB_USER'], ['QS_ATA_WEB']]);
  assert.strictEqual(u.searchParams.get('group_by'), 'user');
});

test('markdownToPlain drops markers for one-line cells (run summary "**Triage note**")', () => {
  const { markdownToPlain } = load(path.join(src, 'components/assistant/ChatMarkdown.tsx'));
  assert.strictEqual(markdownToPlain('**Triage note** for `db01`\n\n## Findings\n- one\n2. two\n| a | b |\n|---|---|'), 'Triage note for db01 Findings one two a b');
  assert.strictEqual(markdownToPlain('<b>x</b> **y**'), '<b>x</b> y');
  assert.strictEqual(markdownToPlain(undefined), '');
});

console.log(`SUMMARY PASS=${pass} FAIL=0`);
