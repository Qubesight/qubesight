// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* 2.0.139 GUI round (owner's live edits): source contracts.
 * - Login: the first paint of the brand panel is the cube panel's own frame (no plain screen before the animation).
 * - The product tour is removed (component, start buttons, markers, texts).
 * - Activity summary is the first tab of Dashboards; "/" only redirects there; the menu has no separate home row.
 * Usage: node scripts/gui139.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
const exists = (p) => fs.existsSync(path.join(root, p));
let n = 0;
const test = (name, fn) => { fn(); n += 1; console.log('ok - ' + name); };

test('login: first paint uses the cube panel ground, not the plain surface panel', () => {
  const s = read('src/components/auth/LoginShowcase.tsx');
  assert.match(s, /hidden min-h-screen flex-1[^"]*bg-\[#0a0d12\][^"]*lg:flex/);
  assert.ok(!/bg-surface/.test(s), 'no plain surface panel before the animation');
  assert.match(read('src/app/login/loading.tsx'), /bg-\[#0a0d12\]/);
});

test('product tour is removed', () => {
  for (const f of ['src/components/shell/GuidedTour.tsx', 'src/lib/tourSteps.ts', 'src/lib/tourPlacement.ts', 'src/i18n/dictionaries/tour.tr.ts', 'src/i18n/dictionaries/tour.en.ts']) assert.ok(!exists(f), f);
  for (const f of ['src/components/AppShell.tsx', 'src/components/Sidebar.tsx', 'src/components/assistant/AIHub.tsx', 'src/i18n/tr.ts', 'src/i18n/en.ts']) {
    assert.ok(!/GuidedTour|qs:tour|data-tour=|tourFull|replayTour|dictionaries\/tour\./.test(read(f)), f);
  }
});

test('activity summary is the first Dashboards tab; "/" redirects; no home row in the menu', () => {
  const nav = read('src/lib/nav.ts');
  const dash = nav.slice(nav.indexOf('dashboards: ['), nav.indexOf('pipeline: ['));
  assert.ok(dash.indexOf("id: 'summary'") > 0 && dash.indexOf("id: 'summary'") < dash.indexOf("id: 'security'"), 'summary comes first');
  assert.ok(!/id: 'home'/.test(nav), 'no home row');
  const rootPage = read('src/app/page.tsx');
  assert.match(rootPage, /router\.replace\(`\/dashboards\$\{window\.location\.search\}`\)/);
  assert.match(rootPage, /access_manager/);
  const page = read('src/app/dashboards/page.tsx');
  assert.match(page, /hub\.active === 'summary'\) return <ActivitySummary tabs=\{hub\.tabs\}/);
  assert.match(read('src/components/dashboards/ActivitySummary.tsx'), /title=\{t\('hubs\.dashboards\.title'\)\}\s*tabs=\{tabs\}/);
});

test('brand: the real mark and wordmark in the header, the drawer and the app icon (no placeholder icon)', () => {
  const brand = read('src/components/ui/Brand.tsx');
  assert.match(brand, /export function BrandMark/);
  assert.match(brand, /export function BrandWordmark/);
  for (const f of ['src/components/shell/AppHeader.tsx', 'src/components/Sidebar.tsx', 'src/app/change-password/page.tsx']) {
    const s = read(f);
    assert.match(s, /<BrandMark /, f);
    assert.ok(!/<Box /.test(s), f + ': placeholder cube icon');
  }
  assert.match(read('src/app/icon.svg'), /qsSight/);
});

test('Decision Center: menu row between Assistant and Orchestration, shared hook feeds page, menu badge and header; hub has no start panel or inbox', () => {
  const nav = read('src/lib/nav.ts');
  const a = nav.indexOf("id: 'assistant', labelKey: 'hubs.nav.assistant'");
  const d = nav.indexOf("id: 'decisions'");
  const h = nav.indexOf("id: 'ai-hub'");
  assert.ok(a > 0 && d > a && h > d, 'assistant < decisions < ai-hub');
  assert.match(nav, /id: 'decisions', labelKey: 'decisions\.nav', href: '\/decisions', icon: DecisionIcon, capability: 'analytics', roles: READ_ROLES, testId: 'sidebar-nav-decisions'/);
  assert.match(read('src/lib/capabilities.ts'), /prefix: '\/decisions', capability: 'analytics'/);
  // One shared hook; the page, the menu badge and the header all use it; the old per-component ticket request is gone.
  const hook = read('src/lib/useDecisionCounts.ts');
  assert.ok(hook.includes('/api/v1/ai/inbox?source=') && hook.includes('/api/v1/assurance/alerts?limit=1') && hook.includes('POLL_MS = 120000'));
  assert.ok(/return \{ items, total, approx, loading, pending, error, reload \}/.test(hook));
  const page = read('src/components/decisions/DecisionCenter.tsx');
  for (const id of ['decisions-page', 'decisions-total', 'decisions-row-${r.source}', 'decisions-error', 'decisions-loading', 'decisions-list']) assert.ok(page.includes(id), id);
  assert.ok(page.includes('useDecisionCounts()') && page.includes('EmptyState') && page.includes('SkeletonRows') && page.includes('Notice'));
  assert.ok(read('src/app/decisions/page.tsx').includes('<DecisionCenter />'));
  const side = read('src/components/Sidebar.tsx');
  assert.ok(side.includes('useDecisionCounts()') && side.includes('sidebar-decisions-count') && side.includes('sidebar-decisions-dot'));
  const head = read('src/components/shell/AppHeader.tsx');
  assert.ok(head.includes('useDecisionCounts()') && head.includes('href="/decisions"') && head.includes('data-testid="header-decisions"'));
  assert.ok(!head.includes('person-tickets') && !head.includes('header-tickets'), 'header ticket chip replaced');
  assert.ok(head.includes('data-testid="header-alerts"'), 'alert chips stay');
  const hub = read('src/components/assistant/AIHub.tsx');
  assert.ok(!/StartStrip|InboxPanel|ai-hub-start|ai-hub-inbox/.test(hub), 'hub: no start panel, no inbox');
  assert.match(read('src/components/assurance/HomeAICard.tsx'), /href="\/decisions"/, 'activity summary strip goes to the Decision Center');
  for (const l of ['tr', 'en']) assert.ok(read(`src/i18n/dictionaries/decisions.${l}.ts`).includes('nav:'), l);
  assert.match(read('src/i18n/dictionaries/decisions.tr.ts'), /nav: 'Karar Merkezi'/);
});

test('Decision Center: one page without tabs; proposals are a sub-view by ?source; old links and redirects', () => {
  const nav = read('src/lib/nav.ts');
  assert.ok(!/decisions: \[/.test(nav) && !nav.includes("hub: 'decisions'"), 'no HUB_TABS.decisions');
  const page = read('src/app/decisions/page.tsx');
  assert.ok(!/useHub|tabs=/.test(page), 'no tab strip');
  assert.ok(page.includes("sp.get('source')") && page.includes('DECISION_SOURCES') && page.includes('<DecisionsPanel source={source}') && page.includes('data-testid="decisions-back"') && page.includes("t('decisions.back')"));
  assert.ok(page.includes("p.delete('tab')"), 'a carried ?tab= is dropped');
  const hub = read('src/app/assistant/hub/page.tsx');
  assert.ok(!/DecisionsPanel|id: 'decisions'/.test(hub), 'hub: no decisions tab');
  assert.ok(hub.includes("decisions: '/decisions'"), 'hub alias');
  assert.match(read('next.config.mjs'), /tab\('\/assistant\/hub', 'decisions', '\/decisions'\)/);
  const shared = read('src/components/assistant/aiHubShared.ts');
  assert.ok(shared.includes('export function decisionHref') && shared.includes('decisionHref(job.link)'));
  assert.ok(read('src/lib/useDecisionCounts.ts').includes('link: decisionHref(x.link)'));
  assert.ok(read('src/lib/useDecisionCounts.ts').includes("'visibilitychange'") && read('src/lib/useDecisionCounts.ts').includes("addEventListener('focus'"), 'refetch when the tab is back');
  const all = ['src/components', 'src/app'].flatMap((d) => require('node:child_process').execSync(`grep -rlE "tab=(decisions|proposals)" ${d} || true`, { cwd: root, encoding: 'utf8' }).split('\n').filter(Boolean));
  assert.deepEqual(all.filter((f) => !/aiHubShared\.ts$/.test(f)), [], 'no UI link to the old tab');
  const panel = read('src/components/orchestration/DecisionsPanel.tsx');
  assert.ok(!panel.includes('SegmentedFilter') && panel.includes('onChanged();'), 'sub-view: no source chips, counts refresh after a decision');
  assert.ok(read('src/components/assistant/AIHub.tsx').includes("'orch.last.col.proposals'") && !/col\.summary/.test(read('src/components/assistant/AIHub.tsx')), 'last runs: duration + proposals');
});

test('decisionHref and mergeDecisionRows (pure helpers)', () => {
  const ts = require('typescript');
  const load = (rel) => {
    const out = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
    const m = { exports: {} };
    new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
    return m.exports;
  };
  const { decisionHref } = load('src/components/assistant/aiHubShared.ts');
  assert.equal(decisionHref('/assistant/hub?tab=decisions&source=agent_proposals'), '/decisions?source=agent_proposals');
  assert.equal(decisionHref('/assistant/hub?tab=decisions'), '/decisions');
  assert.equal(decisionHref('/decisions?tab=proposals&source=masking'), '/decisions?source=masking');
  assert.equal(decisionHref('/assistant/hub?tab=automations&sub=mapping'), '/assistant/hub?tab=automations&sub=mapping');
  const { mergeDecisionRows, linkPath } = load('src/lib/decisionRows.ts');
  assert.equal(linkPath('/assurance/alerts/?tab=alerts#x'), '/assurance/alerts');
  const w = [
    { source: 'tickets', count: 3, link: '/assurance/tickets?attention=1' },
    { source: 'open_alerts', count: 2, link: '/assurance/alerts' },
    { source: 'masking', count: 0, link: '/assurance/sensitive?tab=masking' },
    { source: 'agent_proposals', count: 5, link: '/decisions?source=agent_proposals' },
  ];
  const item = (id, severity, link) => ({ id, section: 's', severity, text: { tr: `t-${id}`, en: `e-${id}` }, link, note: { tr: 'n', en: 'n' } });
  const rows = mergeDecisionRows(w, [item('a', 'critical', '/assurance/alerts?tab=alerts'), item('g', 'high', '/guardium?tab=health'), item('i', 'info', '/data?tab=backup')]);
  assert.deepEqual(rows.map((r) => r.id), ['w:open_alerts', 'b:g', 'w:agent_proposals', 'w:tickets', 'b:i']);
  assert.ok(!rows.some((r) => r.source === 'masking'), 'zero rows are not listed');
  const alerts = rows.find((r) => r.source === 'open_alerts');
  assert.equal(alerts.severity, 'critical', 'absorbed item raises the row');
  assert.equal(alerts.text.tr, 't-a', 'absorbed item is the detail line');
  assert.equal(rows.filter((r) => r.link.startsWith('/assurance/alerts')).length, 1, 'no second row for the same path');
  assert.deepEqual(mergeDecisionRows([], []), []);
});

test('Daily briefing: summary on the Decision Center page, not by the Assistant page; Assistant links to it', () => {
  const asst = read('src/components/assistant/AssistantPage.tsx');
  assert.ok(!/BriefingView|BriefingModal|BRIEFING_URL|assistant-briefing-history/.test(asst), 'Assistant: no briefing code');
  assert.ok(asst.includes('href="/decisions"') && asst.includes("asstPage.briefingMoved"), 'Assistant: one-line link');
  const dc = read('src/components/decisions/DecisionCenter.tsx');
  assert.ok(!fs.existsSync(path.join(root, 'src/components/decisions/BriefingPanel.tsx')), 'old two-column panel is gone');
  assert.ok(dc.includes('BRIEFING_URL') && dc.includes('<BriefingModal') && dc.includes('briefing-error') && dc.includes('briefing-summary'));
  assert.ok(!/BriefingView|Kpi/.test(dc), 'summary only: no severity tiles, no checklist inside the summary');
  assert.ok(dc.includes('<HighlightedSummary') && read('src/components/assistant/BriefingView.tsx').includes('<HighlightedSummary'), 'one summary renderer in the page and the dialog');
  assert.ok(!/dangerouslySetInnerHTML/.test(read('src/components/decisions/HighlightedSummary.tsx')), 'text stays text');
  // The list is a real table: severity dot | count | description | date (hidden below 640px); the whole row opens its target.
  for (const k of ["key: 'severity'", "key: 'count'", "key: 'what'", "key: 'date'", 'hidden w-[140px]', 'w-[72px]', 'line-clamp-2', 'stickyHeader', 'onRowClick={(r) => router.push(r.link)}', 'decisions-summary']) assert.ok(dc.includes(k), k);
  for (const l of ['tr', 'en']) { const d = read(`src/i18n/dictionaries/decisions.${l}.ts`); for (const k of ['severity:', 'count:', 'what:', 'date:', 'checkSummary']) assert.ok(d.includes(k), `${l} ${k}`); }
  assert.match(read('src/i18n/dictionaries/decisions.tr.ts'), /count: "Sayı", what: "Açıklama", date: "Tarih"/);
  const live = read('src/lib/useBriefingLive.ts');
  assert.ok(live.includes('BRIEFING_LIVE_URL') && live.includes('r.status === 404') && live.includes('POLL_MS = 60000') && live.includes("'visibilitychange'"), 'live checklist: 404 falls back, polls, refetches on focus');
  assert.ok(dc.includes('mergeDecisionRows(counts.items, list.items)') && dc.includes('resolveChecklist(live, b)') && dc.includes('useBriefingLive(true)') && dc.includes('useDecisionCounts()') && dc.includes('data-testid="decisions-list"') && dc.includes('decisions-snapshot'), 'one merged list; briefing rows say they are a snapshot');
  assert.ok(!/lg:col-span|tab-/.test(dc), 'no columns, no tabs');
  for (const l of ['tr', 'en']) assert.ok(read(`src/i18n/dictionaries/decisions.${l}.ts`).includes('briefingHistory') && read(`src/i18n/dictionaries/decisions.${l}.ts`).includes('check:'), l);
  const ms = read('src/lib/menuSearch.ts');
  assert.ok(/\n  decisions: \[[^\]]*'briefing'/.test(ms), 'menu search: briefing leads to the Decision Center');
  assert.ok(!/BriefingView|BriefingModal/.test(read('src/components/assistant/AiChat.tsx')));
});

test('summary highlighter: sentences and typed parts (TR and EN); 404 fallback to the stored checklist; leading counts', () => {
  const ts = require('typescript');
  const load = (rel) => {
    const out = ts.transpileModule(read(rel), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
    const m = { exports: {} };
    new Function('module', 'exports', 'require', out)(m, m.exports, () => ({}));
    return m.exports;
  };
  const h = load('src/lib/summaryHighlight.ts');
  const tr = 'Genel durum dikkat gerektiriyor: son 24 saatte 2152 olay alındı; bu, tipik güne göre %13 daha düşük. SQLSERVER kaynağı aktif, ancak Guardium sağlığı "Inactive" durumunda ve 1 S-TAP ajanı çalışmıyor (couchbase:3:db1.test:0:UC1). Açık alarm (0), 3.771 olay; son başarılı yedek 2026-12-06T23:31:00Z.';
  const sents = h.tokenizeSummary(tr, { entities: ['Guardium'], leadTone: 'danger' });
  assert.equal(sents.length, 3, 'three sentences, not split inside 3.771 or the time');
  const kinds = (i) => sents[i].filter((p) => p.kind !== 'text').map((p) => `${p.kind}:${p.text}`);
  assert.deepEqual(kinds(0), ['lead:Genel durum dikkat gerektiriyor:', 'number:24', 'number:2152', 'number:%13']);
  assert.equal(sents[0][0].tone, 'danger');
  assert.deepEqual(kinds(1), ['source:SQLSERVER', 'entity:Guardium', 'state:"Inactive"', 'number:1', 'id:couchbase:3:db1.test:0:UC1']);
  assert.equal(sents[1].find((p) => p.kind === 'state').tone, 'danger');
  assert.ok(!sents[1].some((p) => p.kind === 'source' && p.text === 'TAP'), 'S-TAP is not an ALL-CAPS name');
  assert.deepEqual(kinds(2), ['number:0', 'number:3.771', 'time:2026-12-06T23:31:00Z']);
  const en = h.tokenizeSummary('Overall status needs attention: 2,152 events, 13% lower. ORACLE is "Healthy" but "Degraded" (erp_ora).');
  assert.deepEqual(en[0].filter((p) => p.kind === 'number').map((p) => p.text), ['2,152', '13%']);
  assert.deepEqual(en[1].filter((p) => p.kind === 'state').map((p) => p.tone), ['success', 'warning']);
  assert.deepEqual(en[1].filter((p) => p.kind === 'id').map((p) => p.text), ['erp_ora']);
  assert.equal(h.stateTone('kapalı'), 'danger');
  assert.equal(h.stateTone('Sağlıklı'), 'success');
  // Stored-checklist fallback (older server answers 404) and live data.
  const r = load('src/lib/decisionRows.ts');
  const stored = { status: 'ready', generated_at: '2026-12-07T06:00:00Z', items: [{ id: 'a', link: '/x' }] };
  assert.deepEqual(r.resolveChecklist({ data: null, unavailable: true }, stored), { items: stored.items, stamp: '2026-12-07T06:00:00Z', live: false });
  const liveRes = r.resolveChecklist({ data: { generated_at: '2026-12-07T09:00:00Z', items: [], more: 0 }, unavailable: false }, stored);
  assert.deepEqual(liveRes, { items: [], stamp: '2026-12-07T09:00:00Z', live: true });
  assert.deepEqual(r.resolveChecklist({ data: null, unavailable: true }, null).items, []);
  const lc = r.splitLeadingCount({ tr: '12 açık alarm', en: '12 open alerts' });
  assert.equal(lc.count, 12);
  assert.deepEqual(lc.text, { tr: 'Açık alarm', en: 'Open alerts' });
  assert.equal(r.splitLeadingCount({ tr: 'Yedek yok', en: 'No backup' }).count, 0);
});

test('Decision Center tickets: counted with the Tickets screen\'s attention filter and opened on the same filter', () => {
  const hook = read('src/lib/useDecisionCounts.ts');
  assert.ok(hook.includes("'/api/v1/person-tickets?limit=1&attention=1'") && hook.includes("'/assurance/tickets?filter=attention'"));
  assert.ok(!hook.includes("'tickets'") || !/INBOX_SOURCES = \[[^\]]*'tickets'/.test(hook), "the inbox's own tickets figure (it also counts escalated tickets nobody flagged) is not used");
  assert.ok(hook.includes("visible.leaf('assurance-tickets')"), 'only when the Tickets leaf is visible');
  const page = read('src/components/tickets/TicketsPage.tsx');
  assert.ok(page.includes("sp.get('filter') === 'attention' ? 'attention'") && page.includes("if (f === 'attention') p.attention = 1;"), 'the link opens the attention tile, whose list uses attention=1');
});

console.log(`${n} tests passed`);
