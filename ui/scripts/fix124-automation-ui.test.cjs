// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Automations: UI contracts (browserless).
 * - Every /api/v1/automations... path the UI calls is documented in the OpenAPI fragment.
 * - Every decision and reason code of the server has a TR and EN label.
 * - The Automations tab, the ticket origin link and the "map this account" redirect are wired on the hub page.
 * Usage: node scripts/fix124-automation-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const monorepo = require('./lib/monorepo.cjs');
if (monorepo.skipFileIfCommunity(__filename)) process.exit(0);
const root = path.resolve(__dirname, '..');
const repo = path.resolve(root, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const readRepo = (p) => (monorepo.available ? fs.readFileSync(path.join(repo, p), 'utf8') : '');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }
const serverTest = monorepo.gate(test); // server-source contract checks run only inside the monorepo

const comps = ['FlowsScreen', 'FlowSettings', 'FlowRuns'].map((n) => read(`src/components/orchestration/flows/${n}.tsx`)).concat([read('src/components/tickets/MappingView.tsx')]).concat([read('src/components/orchestration/RuleItemsModal.tsx')]).join('\n');
const yaml = readRepo('cmd/control-plane/internal/apidocs/openapi/50-automations.yaml');
const types = readRepo('cmd/control-plane/ee/automation/types.go');
const dictEN = read('src/i18n/dictionaries/automation.en.ts');
const dictTR = read('src/i18n/dictionaries/automation.tr.ts');

serverTest('her arayüz çağrısı belgeli bir yola gider', () => {
  const urls = new Set();
  for (const m of comps.matchAll(/['`](\/api\/v1\/automations(?:[^'`?$]|\$\{[^}]*\})*)/g)) urls.add(m[1]);
  // Suggestion calls live in the Decisions tab and pausing is a single "Pause all" (/api/v1/agents/pause); threshold 7.
  assert.ok(urls.size >= 5, `çok az çağrı bulundu: ${urls.size}`);
  const documented = [...yaml.matchAll(/^  (\/api\/v1\/automations[^:]*):/gm)].map((m) => m[1]);
  for (const u of urls) {
    // the placeholders ${base} / ${rule.id} / ${ruleId} become {id}
    const norm = u.replace(/\/\$\{[^}]+\}/g, '/{id}').replace(/\$\{.*$/, '');
    const ok = documented.some((d) => d === norm || d.replace('{id}', '{id}') === norm);
    assert.ok(ok || norm === '{id}' || /^\{id\}/.test(norm), `belgesiz yol: ${u} (${norm})`);
  }
});

serverTest('karar ve neden kodları TR + EN etiketli', () => {
  const dec = [...types.matchAll(/Dec\w+\s*=\s*"([a-z_]+)"/g)].map((m) => m[1]);
  const reasons = [...types.matchAll(/Reason\w+\s*=\s*"([a-z_]+)"/g)].map((m) => m[1]);
  assert.ok(dec.length >= 12 && reasons.length >= 9, `${dec.length}/${reasons.length}`);
  for (const [name, d] of [['EN', dictEN], ['TR', dictTR]]) {
    for (const c of dec) assert.ok(new RegExp(`\\b${c}: `).test(d), `${name}: karar ${c}`);
    for (const c of reasons) assert.ok(new RegExp(`\\b${c}: `).test(d), `${name}: neden ${c}`);
    // unresolvable reasons of the plan
    for (const c of ['unmapped', 'no_mail', 'shared_needs_ip', 'ldap_not_found', 'ldap_no_mail', 'ldap_ambiguous', 'ldap_unreachable', 'no_user']) assert.ok(new RegExp(`\\b${c}: `).test(d), `${name}: ${c}`);
  }
});

test('hub sayfası Akışlar ekranını bağlar; eski sekmeler yönlendirilir; öneriler Karar Merkezi bağlantısıyla (2.0.139)', () => {
  const page = read('src/app/assistant/hub/page.tsx');
  assert.ok(page.includes("id: 'flows'") && page.includes('<FlowsScreen'));
  assert.ok(!page.includes('AutomationsPanel'), 'eski paneller hub sayfasında yok');
  assert.ok(read('src/components/assistant/AIHub.tsx').includes("hubTab('automations')"), 'Genel bakış otomasyonlara bağlanmalı');
  const p = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(p.includes('/decisions?source=automation_proposals') && p.includes('autoApi.data?.proposals'), 'Kararlar bağlantısı ve sayısı');
});

serverTest('ticket ayrıntısı otomasyon kökenini kural bağlantısıyla gösterir; kimliği otomasyon kökenli ticket TR/EN etiketli', () => {
  const td = read('src/components/tickets/TicketDetail.tsx');
  assert.ok(td.includes("tk.origin === 'automation'") && td.includes('/assistant/hub?tab=flows&rule='));
  assert.ok(read('src/components/tickets/types.ts').includes("| 'automation'"));
  assert.ok(/automation: "Automation"/.test(read('src/i18n/dictionaries/personTickets.en.ts')));
  assert.ok(/automation: "Otomasyon"/.test(read('src/i18n/dictionaries/personTickets.tr.ts')));
});

test('"bu hesabı eşle" bağlantısı hesap dizinini hesapla dolu açar', () => {
  assert.ok(comps.includes('/assurance/identity?tab=accounts&map='));
  const dir = read('src/components/assurance/identity/AccountDirectoryTab.tsx');
  assert.ok(dir.includes("p.get('map')") && dir.includes('openAdd({ db_user: acc'));
});

test('güvenlik: otomatik kip açık onay ister; SELECT uyarısı görünür kalır', () => {
  const d = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.ok(d.includes('confirm_automatic: true') && d.includes('requires_confirm') && d.includes('requires_preview'));
  const s = read('src/components/orchestration/flows/CfgEditors.tsx');
  assert.ok(/role="alert"[^>]*data-testid="cfg-select-warn"/.test(s), 'SELECT hacim uyarısı role=alert değil');
});

test('tek birincil düğme: liste "Yeni otomasyon"; ayrıntıda ana eylem tek', () => {
  const p = read('src/components/orchestration/flows/FlowsScreen.tsx');
  assert.equal((p.match(/testId="flows-new"/g) || []).length, 1);
  assert.ok(/variant="primary"[^>]*testId="flows-new"/.test(p));
});

console.log(`${passed} geçti`);
