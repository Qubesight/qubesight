// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Orchestration section A: UI contracts (browserless).
 * - Every /api/v1/agents..., /api/v1/ai/overview, /api/v1/automations..., /api/v1/analysis/mcp/proposals... path called by new/changed components is documented in OpenAPI.
 * - Every orch.* key used (and source/result/trigger/step names) exists in orch.en.ts and orch.tr.ts.
 * - The hub page wires four tabs; Overview rows are not stretched (no flex-1, 36 px); Automations has no Proposals sub-tab, it links to Decisions.
 * Usage: node scripts/orch139-ui.test.cjs */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const ts = require('typescript');
const monorepo = require('./lib/monorepo.cjs');
const root = path.resolve(__dirname, '..');
const repo = path.resolve(root, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; } }

const FILES = [
  'src/app/assistant/hub/page.tsx',
  'src/components/assistant/AIHub.tsx',
  'src/components/assistant/aiHubShared.ts',
  'src/components/orchestration/flows/FlowsScreen.tsx',
  'src/components/orchestration/flows/FlowSettings.tsx',
  'src/components/orchestration/flows/FlowRuns.tsx',
  'src/components/orchestration/flows/AgentsScreen.tsx',
  'src/components/orchestration/flows/AgentEditors.tsx',
  'src/components/tickets/MappingView.tsx',
  'src/components/tickets/TicketsPage.tsx',
  'src/components/orchestration/RuleItemsModal.tsx',
  'src/components/orchestration/DecisionsPanel.tsx',
  'src/app/decisions/page.tsx',
  'src/components/orchestration/types.ts',
  'src/components/agents/AgentRunModal.tsx',
  'src/components/agents/AgentNote.tsx',
  'src/components/agents/types.ts',
  'src/components/orchestration/PauseAll.tsx',
];
const src = Object.fromEntries(FILES.map((f) => [f, read(f)]));
const all = Object.values(src).join('\n');

// ---- OpenAPI ----
const apiDir = path.join(repo, 'cmd/control-plane/internal/apidocs/openapi');
const documented = new Set();
for (const f of (monorepo.available ? fs.readdirSync(apiDir) : []).filter((x) => /\.ya?ml$/.test(x))) {
  for (const m of fs.readFileSync(path.join(apiDir, f), 'utf8').matchAll(/^  (\/api\/v1\/[^:\s]*):\s*$/gm)) documented.add(m[1].replace(/\{[^}]+\}/g, '{param}'));
}
/** `${x}` path segments become {param}; a `${...}` that follows a segment (building a query) and everything after it is dropped. */
function norm(u) {
  return u.replace(/\/\$\{[^}]*\}/g, '/{param}').replace(/\$\{.*$/, '').replace(/\/$/, '');
}

test('her API çağrısı OpenAPI\'de belgeli', () => {
  const urls = new Set();
  for (const m of all.matchAll(/['`](\/api\/v1\/(?:agents|ai\/overview|automations|analysis\/mcp\/proposals)[^'`?]*)/g)) urls.add(norm(m[1]));
  assert.ok(urls.size >= 7, `çok az çağrı bulundu: ${[...urls].join(', ')}`);
  for (const u of ['/api/v1/ai/overview', '/api/v1/agents/decisions', '/api/v1/agents/runs', '/api/v1/automations/proposals/decide', '/api/v1/analysis/mcp/proposals/{param}/decision', '/api/v1/automations/{param}/items']) {
    assert.ok(urls.has(u), `beklenen çağrı yok: ${u}`);
  }
  for (const u of ['/api/v1/agents', '/api/v1/agents/{param}', '/api/v1/agents/runs/{param}', '/api/v1/agents/runs/{param}/cancel', '/api/v1/agents/pause',
    '/api/v1/agents/proposals/{param}/decision', '/api/v1/agents/alert-notes']) {
    assert.ok(urls.has(u), `beklenen ajan çağrısı yok: ${u}`);
  }
  if (monorepo.available) for (const u of urls) assert.ok(documented.has(u), `belgesiz yol: ${u}`);
  else monorepo.skip('every API call is documented in OpenAPI');
});

// ---- dictionaries ----
function loadDict(rel) {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-orch-'));
  const out = path.join(tmp, 'd.js');
  fs.writeFileSync(out, ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText);
  const flat = (o, pre = '', acc = {}) => { for (const [k, v] of Object.entries(o)) { const key = pre ? `${pre}.${k}` : k; if (v && typeof v === 'object') flat(v, key, acc); else acc[key] = String(v); } return acc; };
  return flat(require(out).default);
}
const en = loadDict('src/i18n/dictionaries/orch.en.ts');
const tr = loadDict('src/i18n/dictionaries/orch.tr.ts');

test('orch sözlüğü kayıtlı ve TR/EN anahtar kümeleri eşit', () => {
  for (const l of ['en', 'tr']) {
    const s = read(`src/i18n/${l}.ts`);
    assert.ok(s.includes(`import orch from './dictionaries/orch.${l}'`) && /\n  \.\.\.orch,\n/.test(s), `${l}.ts kaydı`);
  }
  assert.deepEqual(Object.keys(en).sort(), Object.keys(tr).sort());
  for (const [k, v] of Object.entries({ ...en, ...tr })) assert.ok(!/[\u{1F300}-\u{1FAFF}☀-➿]/u.test(v), `emoji: ${k}`);
});

test('kullanılan her orch.* anahtarı iki sözlükte de var (sabit ve kod listelerinden türeyen)', () => {
  const used = new Set([...all.matchAll(/['`](orch\.[A-Za-z0-9_.]+)['`]/g)].map((m) => m[1]));
  assert.ok(used.size > 40, `az anahtar: ${used.size}`);
  const list = (name) => {
    const m = new RegExp(`export const ${name} = \\[([^\\]]+)\\]`).exec(src['src/components/orchestration/types.ts']);
    assert.ok(m, name);
    return [...m[1].matchAll(/'([a-z_]+)'/g)].map((x) => x[1]);
  };
  for (const s of list('DECISION_SOURCES')) used.add(`orch.source.${s}`);
  for (const s of list('RUN_RESULTS')) used.add(`orch.runs.result.${s}`);
  for (const s of list('RUN_TRIGGERS')) used.add(`orch.runs.trigger.${s}`);
  for (const s of list('STEP_KINDS')) used.add(`orch.run.step.${s}`);
  const alist = (name) => {
    const m = new RegExp(`export const ${name} = \\[([^\\]]+)\\]`).exec(src['src/components/agents/types.ts']);
    assert.ok(m, name);
    return [...m[1].matchAll(/'([a-z_]+)'/g)].map((x) => x[1]);
  };
  for (const s of alist('TRIGGER_TYPES')) used.add(`orch.agents.trig.${s}`);
  for (const s of alist('SCHEDULE_KINDS')) used.add(`orch.agents.sched.${s}`);
  for (const s of alist('AVAIL_REASONS')) used.add(`orch.agents.avail.${s}`);
  for (const s of alist('ADAPTER_STATES')) used.add(`orch.agents.adapterState.${s}`);
  for (const s of alist('RUN_STATUSES')) used.add(`orch.runs.result.${s}`);
  for (const s of ['goal', 'trigger', 'tools', 'limits']) used.add(`orch.agents.wiz.step.${s}`);
  for (const s of ['runs_per_hour', 'steps_per_run', 'tool_calls_per_run', 'daily_token_budget']) used.add(`orch.agents.limit.${s}`);
  for (let d = 1; d <= 7; d++) used.add(`orch.agents.day.d${d}`);
  for (const s of ['on', 'off']) used.add(`orch.pause.${s}`);
  for (const s of ['overview', 'agents', 'automations', 'runs']) used.add(`orch.tab.${s}`);
  for (const s of ['on', 'off', 'all']) used.add(`orch.show.${s}`);
  for (const s of ['agent', 'rule']) used.add(`orch.work.kind.${s}`);
  for (const s of ['not_licensed', 'no_llm', 'no_smtp']) used.add(`orch.reason.${s}`);
  for (const s of ['chat', 'mcp', 'review', 'false_positive', 'awaiting_reply', 'needs_attention']) used.add(`orch.detail.${s}`);
  for (const k of used) {
    assert.ok(k in en, `EN eksik: ${k}`);
    assert.ok(k in tr, `TR eksik: ${k}`);
  }
});

test('hub sayfası iki sekmeyi bağlar (Akışlar | Genel bakış); eski sekmeler takma adla yönlenir; Kararlar Karar Merkezi\'ne gider', () => {
  const p = src['src/app/assistant/hub/page.tsx'];
  const ids = [...p.matchAll(/\{ id: '([a-z]+)', label: t\('orch\.tab\.\1'\) \}/g)].map((m) => m[1]);
  assert.deepEqual(ids, ['flows', 'overview']);
  assert.ok(!p.includes('NODE_ENV'), 'no environment guard');
  assert.ok(p.includes('<FlowsScreen />') && p.includes('<AIHub />'));
  for (const c of ['AgentsPanel', 'AutomationsPanel', 'RunsPanel', 'DecisionsPanel']) assert.ok(!p.includes(c), `${c} is not wired`);
  assert.ok(p.includes("decisions: '/decisions'") && p.includes("agents: 'flows?view=agents'") && p.includes("runs: 'flows?runs=1'") && p.includes("useTab(tabs, 'flows', ALIASES)"), 'old tab aliases');
  assert.match(read('src/app/assistant/hub/loading.tsx'), /tabs=\{2\}/);
});

test('Genel bakış: yalnız ajanlar/otomasyonlar ve son çalışmalar; Başlat şeridi ve Karar bekleyenler paneli yok (Karar Merkezi\'nde)', () => {
  const s = src['src/components/assistant/AIHub.tsx'];
  // ui-85: rows are no longer counted to fit the box; each panel scrolls inside itself (fit:max-h-full + overflow-auto).
  assert.ok(!/useBox|fitRows/.test(s), 'no row counting');
  assert.ok((s.match(/fit:max-h-full/g) || []).length >= 2 && s.includes('overflow-auto'), 'panels scroll inside');
  for (const id of ['ai-hub', 'ai-hub-status', 'ai-hub-error', 'ai-hub-status-setup', 'ai-hub-atwork', 'ai-hub-lastruns', 'ai-hub-lastruns-row']) assert.ok(s.includes(`"${id}"`), id);
  assert.ok(!/data-tour=|qs:tour:start|replay-tour/.test(s), 'the product tour is removed');
  assert.ok(s.includes('lg:grid-cols-2'), 'iki panel 1024 px altında alt alta');
  for (const h of ['agents', 'automations', 'runs']) assert.ok(s.includes(`hubTab('${h}'`), h); // every old tab link points at the Flows screen
  assert.ok(!s.includes('tab=agents') && !s.includes('tab=automations') && !s.includes('tab=runs'), 'no link to a removed tab');
  // The Start strip and the inbox panel are gone: no code, no test ids, no texts.
  assert.ok(!/StartStrip|InboxPanel|ai-hub-start|ai-hub-inbox|orch\.start|orch\.inbox\.(title|info|clear|empty)|orch\.kpi\.waiting/.test(s), 'start strip / inbox removed from the hub');
  assert.ok(s.includes('/api/v1/agents/runs?limit='), 'last runs come from the existing runs endpoint');
  for (const l of ['en', 'tr']) {
    const d = read(`src/i18n/dictionaries/orch.${l}.ts`);
    assert.ok(!/\n    start: \{/.test(d) && !/kpi: \{[^}]*waiting:/.test(d), `${l}: start/waiting texts removed`);
  }
  assert.ok(!/variant="primary"|bg-primary\b/.test(s), 'Genel bakışta dolu birincil düğme yok');
});

test('Akışlar: Kararlar\'a sayılı bağlantı; görünüm ve derin bağlantılar adreste; Eşleme bekleyenler görünümü', () => {
  const s = src['src/components/orchestration/flows/FlowsScreen.tsx'];
  assert.ok(s.includes('/decisions?source=automation_proposals') && s.includes('autoApi.data?.proposals'));
  assert.ok(s.includes("sp.get('view')") && s.includes("sp.get('rule')") && s.includes("sp.get('agent')") && s.includes("sp.get('runs')"), '?view= ?rule= ?agent= ?runs= adreste');
  assert.ok(!s.includes('MappingView') && !s.includes("id: 'mapping'"), 'needs-mapping is no longer an Orchestration view');
  assert.ok(s.includes("'/assurance/tickets?view=mapping'"), 'an old ?view=mapping / ?sub=mapping link lands on Tickets');
  const m = src['src/components/tickets/MappingView.tsx'];
  assert.ok(read('src/components/tickets/TicketsPage.tsx').includes("'/api/v1/automations/needs-mapping'") && m.includes('tickets-mapping-row') && m.includes('tickets-map-link') && m.includes('ServiceMarkButton'));
  const tp = src['src/components/tickets/TicketsPage.tsx'];
  assert.ok(tp.includes("sp.get('view') === 'mapping'") && tp.includes('/assurance/tickets?view=mapping') && tp.includes('count: n || undefined') && tp.includes('<MappingView api={need} />'), 'Tickets page: mapping view in the URL with the count badge');
  assert.ok(s.includes('data-testid="flows-list"') && !s.includes("sp.get('show')"), 'no ?show= filter');
});

test('Kararlar: kaynak süzgeci adreste, toplu karar tek kaynaklı alt görünümde, kaynağın kendi ucu, okunamayan kaynak görünür', () => {
  const s = src['src/components/orchestration/DecisionsPanel.tsx'];
  assert.ok(s.includes('{ source, onChanged }') && !s.includes('SegmentedFilter') && !s.includes('dec-source-all'), 'tek kaynak: süzgeç çipi yok');
  assert.ok(s.includes('onChanged();'), 'karardan sonra sayılar yenilenir');
  assert.match(s, /const bulkOn = canAct && rows\.length > 0 && rows\.every\(\(r\) => r\.bulk/);
  assert.ok(s.includes("action === 'approve' ? 'apply' : 'cancel'") && s.includes('payload_hash: x.payload_hash'));
  assert.ok(s.includes('ticket_ids: rows.map((x) => x.id)'));
  assert.match(s, /role="status"[^>]*data-testid="dec-failed"/);
  // ui-85: row actions stay secondary/ghost; the only primary is Approve inside the decision dialog.
  assert.equal((s.match(/variant="primary"/g) || []).length, 1, 'satır eylemleri ikincil/ghost');
  assert.ok(/variant="primary"[^\n]*testId="dec-detail-approve"/.test(s), 'tek birincil pencere içinde');
  assert.ok(/variant="secondary"[^\n]*testId="dec-approve"/.test(s), 'satır onayı ikincil');
});

test('Çalışmalar: kural çalışması kalemleri (uyarı ve bilet bağlantılı), ajan çalışması adım penceresi, iptal', () => {
  const s = src['src/components/orchestration/flows/FlowRuns.tsx'];
  assert.ok(s.includes('<RuleItemsModal run={open}') && s.includes('<AgentRunModal runId={open.run_id}'));
  assert.ok(s.includes('/api/v1/agents/runs/${r.run_id}/cancel') && s.includes('RunResultBadge'));
  const it = src['src/components/orchestration/RuleItemsModal.tsx'];
  assert.ok(it.includes('/items${qs({ run: run.run_id') && it.includes('/assurance/alerts?tab=alerts&alert=') && it.includes('/assurance/tickets?id='));
  const m = src['src/components/agents/AgentRunModal.tsx'];
  assert.match(m, /export default function AgentRunModal\(\{ runId, onClose \}: \{ runId: number; onClose: \(\) => void \}\)/);
  assert.ok(m.includes('/decisions?source=agent_proposals'));
  assert.ok(/max-h-48 overflow-auto/.test(m), 'adım çıktısı yükseklik sınırlı');
});

// ---- Part B: agents ----
test('Ajanlar görünümü: model/lisans eksiği görünür, tek birincil "Yeni ajan", yerleşik özellik satırları ayarlarına bağlanır', () => {
  const s = src['src/components/orchestration/flows/AgentsScreen.tsx'];
  const f = src['src/components/orchestration/flows/FlowsScreen.tsx'];
  assert.ok(f.includes('<AgentsScreen') && f.includes('AGENTS_URL'));
  assert.ok(f.includes("data-testid=\"flows-unavailable\"") && /role="status"[^>]*data-testid="flows-unavailable"/.test(f));
  assert.ok(src['src/components/agents/types.ts'].includes("export const AGENTS_URL = '/api/v1/agents'"));
  assert.ok(/!creating && <Btn variant="primary"[^\n]*testId="agent-new"/.test(s), 'Yeni ajan is the one primary action of the list');
  assert.ok(/variant="primary"[^\n]*testId="agent-new-save"/.test(s), 'the form saves through its own primary');
  assert.ok(s.includes("'/api/v1/agents'") && /canAdmin/.test(s), 'create goes through the agents endpoint, admin only');
});

test('Ajan paneli: model seçimi, kip, otomatik onay penceresi (araç kimliği yok, not markdown), Şimdi çalıştır, Önizle, Vazgeç, Sil', () => {
  const ed = src['src/components/orchestration/flows/AgentEditors.tsx'];
  for (const id of ['agent-model', 'agent-read-role', 'agent-goal']) assert.ok(ed.includes(id), id);
  assert.ok(ed.includes("'/api/v1/analysis/assistant/providers'") === false, 'provider list comes from the screen');
  const f = src['src/components/orchestration/flows/FlowsScreen.tsx'];
  assert.ok(/canAdmin \? '\/api\/v1\/analysis\/assistant\/providers' : null/.test(f), 'provider list only for admin');
  assert.ok(f.includes('confirm_automatic: true') && f.includes('requires_preview') && f.includes('requires_confirm'));
  const confirm = f.slice(f.indexOf("title={modeAsk"));
  assert.ok(!confirm.includes('automatic_allow_list.join') && !confirm.includes('markdownToPlain') && f.includes('<ChatMarkdown'), 'no raw tool ids, note rendered as markdown');
  assert.ok(f.includes('flow-confirm-note') && f.includes('useConfirm()'));
  assert.ok(f.includes('/api/v1/agents/${flow.src.id}/preview') && f.includes('/api/v1/agents/${f.src.id}/preview'));
  const set = src['src/components/orchestration/flows/FlowSettings.tsx'];
  assert.ok(set.includes('onRun') && set.includes('onCancel') && set.includes('onDelete'));
  const af = read('src/components/agents/agentFlow.ts');
  for (const k of ['automaticTools', 'isLocalProvider', 'modeSentence', 'previewOutcome', 'triggerSentence']) assert.ok(af.includes(`export function ${k}`), k);
  for (const l of ['tr', 'en']) {
    const o = read(`src/i18n/dictionaries/orch.${l}.ts`);
    for (const id of ['list_alerts', 'investigate_activity', 'security_events', 'threat_signals', 'ask_activity', 'sensitive_data', 'open_person_tickets', 'propose_masking_rules', 'create_saved_report']) assert.ok(o.includes(`${id}:`), `${l} ${id}`);
  }
});

test('Kural paneli: kip seçimi aynı onay akışından geçer; bilet kaynağı kuralın adını gösterir', () => {
  const f = src['src/components/orchestration/flows/FlowsScreen.tsx'];
  assert.ok(f.includes('numbers: f.src?.kind') || f.includes("numbers: f.src?.kind === 'rule'"), 'rule confirm shows numbers');
  const tk = read('src/components/tickets/TicketDetail.tsx');
  assert.ok(tk.includes('function AutomationOrigin') && tk.includes("'/api/v1/automations'") && tk.includes('automation.originNamed') && tk.includes('ticket-automation-off') && tk.includes('ticket-automation-gone'));
  assert.ok(tk.includes('/assistant/hub?tab=flows&rule='), 'link keeps the rule deep link');
});

test('Tek "Tümünü duraklat": sayfa başlığında yönetici için; Akışlar\'da ikinci duraklatma yok (duraklatıldı rozeti kalır)', () => {
  const p = src['src/components/orchestration/PauseAll.tsx'];
  assert.ok(p.includes("'/api/v1/agents/pause'") && p.includes('testId="orch-pause-all"') && p.includes('testId="orch-resume-all"'));
  assert.ok(p.includes("canonicalRole(user?.role) !== 'admin'") && p.includes("hasCapability('orchestration')"));
  assert.ok(src['src/app/assistant/hub/page.tsx'].includes('actions={open ? <PauseAll /> : undefined}'));
  assert.ok(src['src/components/orchestration/flows/FlowsScreen.tsx'].includes("t('orch.status.paused')"), 'paused badge stays');
  let n = 0;
  for (const f of FILES) n += (src[f].match(/\/api\/v1\/(agents|automations)\/pause/g) || []).length;
  assert.equal(n, 1, 'tek duraklatma çağrısı');
});

test('Alarm ayrıntısı ajan notunu okur ve yoksa hiçbir şey çizmez', () => {
  const n = src['src/components/agents/AgentNote.tsx'];
  assert.ok(n.includes('/api/v1/agents/alert-notes?alert=${alertId}'));
  // Language choice is made in agentNoteView (text in the UI language, else the other one; never translated).
  assert.ok(/if \(!note\) return null;/.test(n) && /if \(!v\.text\) return null;/.test(n) && n.includes('agentNoteView(note, locale)'));
  const tab = read('src/components/assurance/alerts/AlertsTab.tsx');
  assert.ok(tab.includes("import AgentNote from '@/components/agents/AgentNote'") && tab.includes('<AgentNote alertId={a.id} />'));
});

test('D1/D2: araçlar başarısız uyarısı, okuma rolüne uymayan araç devre dışı ve rol düşünce seçimden çıkar, At work satırı 36 px', () => {
  const runs = src['src/components/orchestration/flows/FlowRuns.tsx'];
  const badge = read('src/components/orchestration/RunResultBadge.tsx');
  assert.ok(runs.includes('<RunResultBadge') && runs.includes('failedTools={r.failed_tools}'));
  assert.ok(badge.includes("orch.runs.result.tools_failed") && badge.includes('orch.runs.toolsFailed.title'), 'tools-failed badge with reason');
  assert.ok(badge.includes('toolsFailed({ result, failed_tools: failedTools })'));
  const ed = src['src/components/orchestration/flows/AgentEditors.tsx'];
  assert.ok(ed.includes('toolUsableWith(') && ed.includes('reads: ag.reads.filter((n) => toolUsableWith(byName.get(n), v))'), 'role change drops unusable tools');
  assert.ok(src['src/components/orchestration/flows/FlowSettings.tsx'].includes('!toolUsableWith(x, flow.av!.read_role)'), 'unusable chosen tool is flagged');
  const hub = src['src/components/assistant/AIHub.tsx'];
  assert.ok(hub.includes('rowTestId="ai-hub-atwork-row"') && hub.includes('`${w.kind}-${w.id}`'));
  for (const l of ['en', 'tr']) {
    const d = read(`src/i18n/dictionaries/orch.${l}.ts`);
    assert.ok(d.includes('needsRole:') && d.includes('tools_failed:') && d.includes('toolsFailed:'), l);
  }
});

console.log(`${passed} geçti`);
