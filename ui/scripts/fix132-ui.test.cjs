// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* UI fixes. Browserless contract tests:
 *  - English error texts of the update service in the Turkish UI: a known message is translated, an unknown technical detail is quoted after a translated prefix
 *  - "License" is only a screen/tab name; in running text it is "licence" (English dictionaries), same as the tab label
 *  - Assistant review queue is one line per column: the row applies to all keys, numbers are columns
 * Usage: node scripts/fix132-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-fix132-'));
function load(rel) {
  const out = path.join(tmp, rel.replace(/[\\/]/g, '_').replace(/\.tsx?$/, '.js'));
  if (!fs.existsSync(out)) {
    const js = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
    fs.writeFileSync(out, js);
  }
  return require(out);
}
const dict = (name, lang) => load(`src/i18n/dictionaries/${name}.${lang}.ts`).default;
const upd = load('src/lib/updaterText.ts');
const t = (key, vars) => (key === 'patch.err.detailQuoted' ? `Teknik ayrıntı (İngilizce): “${vars.text}”` : key);

test('3. Known updater messages are translated in Turkish and untouched in English', () => {
  const raw = 'control-plane is not healthy; fix it before updating';
  assert.equal(upd.updaterDetail(t, 'en', raw), raw);
  const tr = upd.updaterDetail(t, 'tr', raw);
  assert.match(tr, /sağlıklı değil/);
  assert.ok(!/healthy|update/.test(tr.replace(/control-plane/, '')), tr);
  assert.match(upd.updaterDetail(t, 'tr', 'an internal error occurred; see the update service log'), /iç hata/);
  assert.match(upd.updaterDetail(t, 'tr', 'docker daemon is not reachable: Cannot connect'), /Docker hizmetine ulaşılamıyor: “Cannot connect”/);
  assert.match(upd.updaterDetail(t, 'tr', 'only 120 MiB are free in the updater state directory; at least 512 MiB are required'), /120 MiB/);
});

test('3. Unknown updater text is quoted behind a translated lead-in, never bare inside a Turkish sentence', () => {
  const out = upd.updaterDetail(t, 'tr', 'something totally new went wrong');
  assert.equal(out, 'Teknik ayrıntı (İngilizce): “something totally new went wrong”');
  assert.equal(upd.updaterDetail(t, 'tr', ''), '');
});

test('3. Every Go updater message pattern family is covered (spot check of 12 real messages)', () => {
  const msgs = [
    'the gateway is required for a zero-downtime UI/API update but is not configured',
    'the metadata dump is empty',
    'image control-plane:2.0.1 is built for arm64 but this host runs amd64',
    'schema is at version 86 after migrating but the patch promises 87',
    'the new worker replica reports version 2.0.1, the patch declares 2.0.2',
    'the updater hand-over did not happen within 3 minutes',
    'aborted by the operator',
    'another update is already running',
    'there is no earlier release to return to',
    'timed out after 5m0s waiting for control-plane to become healthy (starting)',
    'pg_dump: exit status 1',
    'stopping qs-worker-1: no such container',
  ];
  for (const m of msgs) {
    const tr = upd.updaterTextTR(m);
    assert.ok(tr, `no Turkish text for: ${m}`);
  }
});

test('3. Patch screen routes every updater error text through updaterDetail', () => {
  const s = read('src/components/settings/PatchManagementView.tsx');
  for (const needle of ['updaterDetail(t, locale, h.error)', 'updaterDetail(t, locale, run.error)', 'updaterDetail(t, locale, rec.compat_error)', 'updaterDetail(t, locale, st.docker_error)', 'updaterDetail(t, locale, e.message)']) assert.ok(s.includes(needle), needle);
  for (const l of ['en', 'tr']) assert.ok(dict('patch', l).patch.err.detailQuoted.includes('{text}'), l);
});

test('4. English dictionaries: prose says licence; "License" survives only as a screen/tab name', () => {
  const dir = path.join(root, 'src/i18n/dictionaries');
  const bad = [];
  for (const f of fs.readdirSync(dir).filter((x) => x.endsWith('.en.ts'))) {
    const lines = fs.readFileSync(path.join(dir, f), 'utf8').split('\n');
    lines.forEach((line, i) => {
      if (/^\s*(\/\/|\*)/.test(line)) return;
      for (const m of line.match(/'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"/g) || []) {
        const body = m.slice(1, -1);
        if (body === 'License') continue; // tab / category label
        const stripped = body.replace(/Settings > License|License tab|AWS License Manager|License Manager|Business Source License|Apache License/g, ''); // licence names are proper nouns
        if (/(?<![\w./=_-])[Ll]icenses?(?![\w./=_(-])/.test(stripped)) bad.push(`${f}:${i + 1}: ${body.slice(0, 90)}`);
      }
    });
  }
  assert.deepEqual(bad, []);
});

test('4. The tab is called "License" everywhere the UI names it', () => {
  const hubs = JSON.stringify(dict('hubs', 'en'));
  assert.ok(hubs.includes('"License"'));
  assert.match(hubs, /listed on the License tab/);
  assert.match(hubs, /Settings > License/);
  assert.ok(!/Licence tab|Settings > Licence/.test(JSON.stringify(Object.fromEntries(fs.readdirSync(path.join(root, 'src/i18n/dictionaries')).filter((x) => x.endsWith('.en.ts')).map((f) => [f, fs.readFileSync(path.join(root, 'src/i18n/dictionaries', f), 'utf8')])))));
});

test('2. Review queue: one row per column, actions use every key of the row, counts are columns', () => {
  const s = read('src/components/assurance/sensitive/AIReviewQueue.tsx');
  assert.match(s, /rowAddKeys\(row\) : rowKeys\(row\)/);
  assert.match(s, /pending_suggestion_columns \?\? data\.pending_suggestions/);
  assert.match(s, /candidate_columns \?\? data\.candidates/);
  assert.match(s, /data-testid="ai-queue-rules"/);
  assert.match(s, /data-testid="ai-queue-category"/);
  for (const l of ['en', 'tr']) {
    const q = dict('sensReview', l).sensReview.q;
    for (const k of ['moreClasses', 'rulesMatched', 'addToMany']) assert.ok(q[k], `${l}.${k}`);
  }
});

test('API texts written in English carry a Turkish pair (message_tr) that the Turkish UI selects', () => {
  const ae = load('src/lib/apiError.ts');
  const body = JSON.stringify({ message: 'Auditor/Viewer role cannot perform mutations', message_tr: 'Denetçi/izleyici rolü değişiklik yapamaz', message_en: 'Auditor/Viewer role cannot perform mutations' });
  assert.equal(ae.apiErrorText(body, 'tr'), 'Denetçi/izleyici rolü değişiklik yapamaz');
  assert.equal(ae.apiErrorText(body, 'en'), 'Auditor/Viewer role cannot perform mutations');
  assert.equal(ae.localizeApiBody({ message: 'x', message_tr: 'y' }, 'tr').message, 'y');
});

console.log(`${passed} tests passed`);
