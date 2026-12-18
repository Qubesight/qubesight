// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* The Settings -> Assistant tab must not show Turkish text in the English UI. Checked:
 *  1) The tab's components do not store a notice as translated TEXT (it would freeze in that language on a locale switch): a key is stored and translated when shown.
 *  2) Free-text server messages (summary reason, last error, model download/sync error, connection test error) are shown in English.
 *  3) The English text of the tab's dictionary keys (assistant.*, briefing.*, orgInstr.*) contains no Turkish letters.
 * Usage: node scripts/assistant-i18n.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');

let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const src = (rel) => fs.readFileSync(path.resolve(__dirname, '..', 'src', rel), 'utf8');
const PANELS = ['components/threats/AssistantCard.tsx', 'components/threats/LLMProvidersPanel.tsx', 'components/threats/MCPAccessPanel.tsx',
  'components/assistant/BriefingSettingsPanel.tsx', 'components/assistant/BriefingModal.tsx', 'components/assistant/OrgInstructionsPanel.tsx'];

test('bildirimler çevrilmiş metin olarak durumda saklanmaz', () => {
  for (const f of PANELS) {
    const s = src(f);
    assert.doesNotMatch(s, /\{\s*ok:\s*(true|false),\s*text:\s*t\(/, `${f}: bildirim { text: t(...) } ile saklanıyor (anahtar saklanmalı: lib/notice.ts)`);
    assert.doesNotMatch(s, /okText/, `${f}: çevrilmiş başarı metni parametre olarak geçiyor`);
  }
});

test('sunucunun serbest metinleri İngilizcesiyle gösterilir', () => {
  const need = {
    'components/assistant/BriefingSettingsPanel.tsx': ['fallback_en', 'last_error_en'],
    'components/assistant/BriefingModal.tsx': ['last_error_en'],
    'components/assistant/OrgInstructionsPanel.tsx': ['fallback_en'],
    'components/threats/AssistantCard.tsx': ['error_en', 'model_sync_error_en'],
    'components/threats/LLMProvidersPanel.tsx': ['last_error_msg', 'error_en'],
  };
  for (const [f, fields] of Object.entries(need)) for (const k of fields) assert.ok(src(f).includes(k), `${f}: ${k} kullanılmıyor`);
});

test('sekmenin İngilizce sözlüğünde Türkçe harf yok', () => {
  let ts;
  try { ts = require('typescript'); } catch { console.log('SKIP typescript yok'); return; }
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ai18n-'));
  const base = path.resolve(__dirname, '..', 'src', 'i18n');
  (function walk(d) {
    for (const e of fs.readdirSync(d, { withFileTypes: true })) {
      const p = path.join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (/\.ts$/.test(e.name)) {
        const out = path.join(tmp, path.relative(base, p).replace(/\.ts$/, '.js'));
        fs.mkdirSync(path.dirname(out), { recursive: true });
        fs.writeFileSync(out, ts.transpileModule(fs.readFileSync(p, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
      }
    }
  })(base);
  const en = require(path.join(tmp, 'en.js')).default;
  const bad = [];
  (function flat(o, pre) {
    for (const [k, v] of Object.entries(o)) {
      const key = pre ? `${pre}.${k}` : k;
      if (v && typeof v === 'object') flat(v, key);
      else if (typeof v === 'string' && /^(assistant|briefing|orgInstr)\./.test(key) && /[çğıöşüÇĞİÖŞÜ]/.test(v.replace(/Türkçe/g, ''))) bad.push(`${key}: ${v.slice(0, 80)}`);
    }
  })(en, '');
  fs.rmSync(tmp, { recursive: true, force: true });
  assert.deepEqual(bad, [], `İngilizce sözlükte Türkçe metin:\n  ${bad.join('\n  ')}`);
});

console.log(`\n${passed} geçti${process.exitCode ? ', hata var' : ''}`);
