// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Session timeline: the API path is in the docs, the component gates export with reports:export, entry buttons on four surfaces, stl.* keys equal in TR/EN.
 * Browserless contract test. Usage: node scripts/session-timeline-139.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.resolve(root, p), 'utf8');
const panel = read('src/components/sessionTimeline/SessionTimelinePanel.tsx');
let passed = 0;
function test(name, fn) { fn(); passed++; console.log('ok -', name); }
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

serverTest('panel belgelenmiş API yolunu kullanır; yol OpenAPI belgesinde ve dışa aktarma yetki kuralında', () => {
  assert.match(panel, /const API = '\/api\/v1\/analysis\/session-timeline';/);
  const doc = read('../cmd/control-plane/internal/apidocs/openapi/39g-session-timeline.yaml');
  assert.match(doc, /\/api\/v1\/analysis\/session-timeline:/);
  assert.match(doc, /\/api\/v1\/analysis\/session-timeline\/export:/);
  assert.match(read('../cmd/control-plane/internal/auth/decision.go'), /"\/api\/v1\/analysis\/session-timeline\/export"/);
});

test('CSV düğmesi yalnız reports:export yetkisiyle görünür', () => {
  assert.match(panel, /const canExport = useConfigAccess\(\)\.can\('reports:export'\);/);
  assert.match(panel, /canExport[\s\S]{0,400}testId="stl-export"/);
});

test('oturum kimliği ya da kullanıcı+istemci yoksa giriş düğmesi çizilmez', () => {
  assert.match(panel, /if \(!canOpenSessionTimeline\(subject\)\) return null;/);
});

test('giriş noktaları: İncele (satır + alt), alarm açıklaması, Güvenlik olayları, mindmap ayrıntı + olay listesi', () => {
  const entries = [
    ['src/components/dashboards/InvestigatePanel.tsx', ['investigate-row-timeline', 'investigate-timeline']],
    ['src/components/assurance/alerts/AlertExplainBox.tsx', ['alert-explain-timeline']],
    ['src/components/dashboards/mindmap/DetailPanel.tsx', ['mindmap-session-timeline']],
    ['src/components/dashboards/mindmap/EventList.tsx', ['mindmap-event-timeline']],
  ];
  for (const [f, ids] of entries) {
    const s = read(f);
    assert.match(s, /SessionTimelineButton/, f);
    for (const id of ids) assert.ok(s.includes(`"${id}"`), `${f}: ${id}`);
  }
  const sec = require('node:child_process').execSync('grep -rl "sec-timeline" src', { cwd: root, encoding: 'utf8' }).trim();
  assert.ok(sec.length > 0, 'Güvenlik olaylarında sec-timeline');
});

test('stl sözlüğü TR/EN aynı anahtarlara sahip ve iki dilde kayıtlı', () => {
  const keys = (src) => {
    const out = [];
    const stack = [];
    for (const line of src.split('\n')) {
      const m = line.match(/^\s*([a-zA-Z_]+): (\{|')/);
      if (m) { if (m[2] === '{') stack.push(m[1]); else out.push([...stack, m[1]].join('.')); }
      const inline = line.match(/^\s*([a-zA-Z_]+): \{ (.*) \},?$/);
      if (inline) { stack.pop(); for (const k of inline[2].matchAll(/([a-zA-Z_]+): '/g)) out.push([...stack, inline[1], k[1]].join('.')); continue; }
      if (/^\s*\},?$/.test(line)) stack.pop();
    }
    return out.sort();
  };
  const en = keys(read('src/i18n/dictionaries/sessionTimeline.en.ts'));
  const tr = keys(read('src/i18n/dictionaries/sessionTimeline.tr.ts'));
  assert.ok(en.length > 60, `anahtar sayısı ${en.length}`);
  assert.deepEqual(tr, en);
  assert.match(read('src/i18n/en.ts'), /\.\.\.sessionTimeline,/);
  assert.match(read('src/i18n/tr.ts'), /\.\.\.sessionTimeline,/);
});

test('MCP okuma aracı arayüzde salt okunur listede', () => {
  assert.match(read('src/components/threats/MCPAccessPanel.tsx'), /'session_timeline'/);
});

console.log(`${passed} tests passed`);
