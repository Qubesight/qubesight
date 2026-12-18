// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Pure logic of the Mindmap: tree building (API data -> nodes) and layout. No React/DOM needed; .ts files are loaded directly with Node's built-in
 * type stripping (Node 22.18+/24+). On an unsupported Node the test is skipped, not failed.
 * Usage: node scripts/mindmap-tree.test.cjs */
const assert = require('node:assert/strict');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

// Node's "no type in package.json" warning for .ts files is noise in this test.
const emit = process.emitWarning;
process.emitWarning = (w, ...rest) => (String(w).includes('Module type of file') ? undefined : emit.call(process, w, ...rest));

const dir = path.resolve(__dirname, '../src/components/dashboards/mindmap');
let passed = 0;
function test(name, fn) {
  try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e && e.message}`); process.exitCode = 1; }
}

const t = (key, params) => key + (params ? '(' + Object.entries(params).map(([k, v]) => `${k}=${v}`).join(',') + ')' : '');
const fmt = { t, time: (iso) => 'T:' + iso.slice(5, 19), clock: (iso) => 'C:' + iso.slice(11, 19), duration: (s) => `${s}s`, num: (n) => String(n) };

const session = (over = {}) => ({
  id: 'sA', opened_at: '2026-10-01T10:00:00Z', closed_at: '2026-10-01T10:05:30Z', closed_approx: false, last_activity: '2026-10-01T10:02:10Z', status: 'closed',
  duration_s: 330, login_seen: true, login_failed: false, client_ip: '192.0.2.5', client_host: 'ws-ali', program: 'SSMS', database: 'crm', server_ip: '192.0.2.11',
  queries: 3, execs: 3, failed: 1, violations: 0, max_risk: 0, ops: [{ verb: 'SELECT', class: 'SELECT', n: 2 }, { verb: 'UPDATE', class: 'UPDATE', n: 1 }], ...over,
  // node identity: one life of the id (here the id itself)
  key: over.key || over.id || 'sA',
});
const data = (over) => ({
  user: 'ali', from: '2026-10-01T00:00:00Z', to: '2026-10-02T00:00:00Z', window_hours: 24,
  profile: { sessions: 4, queries: 6, execs: 6, failed: 1, violations: 1, failed_logins: 1, max_risk: 80 },
  sessions: [
    session({ id: 'sD', opened_at: '2026-10-01T13:00:10Z', closed_at: '2026-10-01T13:02:10Z', closed_approx: true, login_seen: false, ops: [{ verb: 'SELECT', class: 'SELECT', n: 1 }] }),
    session({ id: 'sC', closed_at: null, status: 'no_end', login_seen: false, ops: [] }),
    session({ id: 'sB', closed_at: null, status: 'no_end', login_failed: true, queries: 0, ops: [] }),
    session(),
  ],
  sessions_total: 4, sessions_truncated: false,
  sources: [{ ip: '192.0.2.5', host: 'ws-ali', program: 'SSMS', sessions: 2, queries: 4 }],
  databases: [{ name: 'crm', queries: 3, objects: [{ name: 'customers', n: 2 }] }],
  violations: [{ kind: 'POLICY_VIOLATION', label: 'Mass update', policy: 'p', n: 1, last_at: '2026-10-01T10:01:30Z' }, { kind: 'EXCEPTION', label: 'SQL_ERROR', policy: '', n: 3, last_at: '2026-10-01T10:02:10Z' }],
  filters: { source: '', db: '' }, ...over,
});

(async () => {
  let layoutMod, treeMod;
  try {
    layoutMod = await import(pathToFileURL(path.join(dir, 'layout.ts')).href);
    treeMod = await import(pathToFileURL(path.join(dir, 'tree.ts')).href);
  } catch (e) {
    console.log(`SKIP bu Node sürümü .ts dosyalarını doğrudan yükleyemiyor (${e.code || e.message})`);
    return;
  }
  const { layoutTree, GAP_X } = layoutMod;
  // Visible nodes in document order: the root and the children of open nodes.
  const visibleNodes = (root) => {
    const out = [];
    const walk = (n) => { out.push(n); if (n.expanded) n.children.forEach(walk); };
    walk(root);
    return out;
  };
  const { buildTree, isExpanded, nodeIds, sessionTone, mmUserLabel, QUERIES_PAGE, SESSIONS_PAGE } = treeMod;
  const build = (over = {}) => buildTree({ data: data(), expanded: {}, events: {}, sessionsShown: SESSIONS_PAGE, fmt, ...over });

  test('varsayılan görünüm: kök ve oturumlar dalı açık, diğer dallar kapalı', () => {
    const { root } = build();
    assert.equal(root.expanded, true);
    const byId = Object.fromEntries(root.children.map((n) => [n.id, n]));
    assert.deepEqual(Object.keys(byId), ['b:sessions', 'b:sources', 'b:databases', 'b:violations']);
    assert.equal(byId['b:sessions'].expanded, true);
    for (const k of ['b:sources', 'b:databases', 'b:violations']) assert.equal(byId[k].expanded, false, k);
    assert.equal(isExpanded('s:x', {}), false);
    assert.equal(isExpanded('s:x', { 's:x': true }), true);
  });

  test('oturum etiketi açılış → kapanışı, yaklaşık işaretini ve kapanış kaydı yoksa bunu söyler', () => {
    const { root } = build();
    const [sD, sC, sB, sA] = root.children[0].children;
    assert.match(sA.label, /^T:10-01T10:00:00 → C:10:05:30$/, sA.label);
    assert.match(sD.label, /^T:10-01T13:00:10 → C:13:02:10 ~$/, 'yaklaşık kapanış "~" ile işaretlenir');
    assert.match(sC.label, /mindmap\.session\.noEndShort/, sC.label);
    assert.match(sB.sub, /mindmap\.session\.loginFailedShort/, 'başarısız giriş alt satırda görünür');
    assert.match(sA.sub, /ws-ali/, 'kaynak (ana bilgisayar) alt satırda görünür');
  });

  test('oturum tonu: başarısız giriş/ihlal/yüksek risk kırmızı, kapanışsız sarı, yaklaşık mavi, kesin yeşil', () => {
    assert.equal(sessionTone(session()), 'ok');
    assert.equal(sessionTone(session({ closed_approx: true })), 'info');
    assert.equal(sessionTone(session({ closed_at: null, status: 'no_end' })), 'warn');
    assert.equal(sessionTone(session({ login_failed: true })), 'danger');
    assert.equal(sessionTone(session({ violations: 2 })), 'danger');
    assert.equal(sessionTone(session({ max_risk: 70 })), 'danger');
  });

  test('oturum açılınca işlem grupları, işlem açılınca yüklenmiş sorgular çocuk olur; yüklenmemiş işlem boş açılır', () => {
    const sid = nodeIds.session('sA');
    const oid = nodeIds.op('sA', 'SELECT');
    const ev = (id) => ({ id, time: '2026-10-01T10:00:30Z', kind: 'DB_SQL', verb: 'SELECT', class: 'SELECT', sql: 'SELECT 1', objects: '', database: 'crm', ok: true, error: '', risk: 0, rule: '', policy: '', severity: '', rows: '', response_ms: '', client_ip: '', program: '', execs: 1, session_id: 'sA' });
    const { root, index } = build({ expanded: { [sid]: true, [oid]: true }, events: { [oid]: { events: [ev('e1'), ev('e2')], total: 5, loading: false } } });
    const sA = root.children[0].children.find((n) => n.id === sid);
    assert.deepEqual(sA.children.map((n) => n.label), ['SELECT', 'UPDATE']);
    const op = sA.children[0];
    assert.equal(op.expanded, true);
    assert.deepEqual(op.children.map((n) => n.id), ['q:e1', 'q:e2', 'm:' + oid], 'kalan sayfa için "daha fazla" düğümü eklenir');
    assert.match(op.children[2].label, /mindmap\.more\(n=3\)/);
    assert.equal(index.get('q:e1').t, 'query');
    assert.equal(index.get(oid).t, 'op');
    assert.equal(sA.children[1].children.length, 0, 'yüklenmemiş işlemin çocuğu yoktur');
    assert.ok(QUERIES_PAGE >= 10);
  });

  test('oturum sayısı sayfalanır: gösterilenden fazlası "daha fazla" düğümüne dönüşür', () => {
    const many = Array.from({ length: 11 }, (_, i) => session({ id: 's' + i, ops: [] }));
    const { root } = build({ data: data({ sessions: many, sessions_total: 11 }), sessionsShown: 8 });
    const kids = root.children[0].children;
    assert.equal(kids.length, 9);
    assert.equal(kids[8].kind, 'more');
    assert.match(kids[8].label, /mindmap\.moreSessions\(n=3,rest=3\)/);
    const all = build({ data: data({ sessions: many, sessions_total: 11 }), sessionsShown: 20 });
    assert.equal(all.root.children[0].children.length, 11);
  });

  test('FB9: a reused session id gives one node per life (key), each with its own operations', () => {
    const lives = [
      session({ id: '92', key: '92|db1|2000', opened_at: '2026-10-01T10:04:00Z', ops: [{ verb: 'UPDATE', class: 'UPDATE', n: 1 }] }),
      session({ id: '92', key: '92|db1|1000', opened_at: '2026-10-01T10:00:00Z', ops: [{ verb: 'SELECT', class: 'SELECT', n: 1 }] }),
    ];
    const { root, index } = build({ data: data({ sessions: lives, sessions_total: 2 }), expanded: { [nodeIds.session('92|db1|1000')]: true } });
    const kids = root.children[0].children;
    assert.equal(kids.length, 2);
    assert.notEqual(kids[0].id, kids[1].id);
    assert.equal(index.get(nodeIds.session('92|db1|1000')).s.opened_at, '2026-10-01T10:00:00Z');
    assert.deepEqual(kids[1].children.map((c) => c.label), ['SELECT']);
    assert.equal(kids[0].expanded, false);
  });

  test('her düğümün ayrıntı paneline taşıdığı veri dizindedir', () => {
    const { root, index } = build({ expanded: { 'b:sources': true, 'b:databases': true, 'db:crm': true, 'b:violations': true } });
    const ids = [];
    const walk = (n) => { ids.push(n.id); if (n.expanded) n.children.forEach(walk); };
    walk(root);
    for (const id of ids) assert.ok(index.has(id), `${id} dizinde yok`);
    assert.equal(index.get('src:192.0.2.5').t, 'source');
    assert.equal(index.get('db:crm').t, 'database');
    assert.equal(index.get(nodeIds.object('crm', 'customers')).t, 'object');
    assert.equal(index.get(nodeIds.violation('POLICY_VIOLATION', 'Mass update')).t, 'violation');
    const viol = root.children[3];
    assert.equal(viol.badge, '4', 'ihlal dalının rozeti ihlal + hata toplamıdır');
    assert.equal(viol.tone, 'danger');
    assert.equal(viol.children[0].tone, 'danger');
    assert.equal(viol.children[1].tone, 'warn', 'SQL hatası politika ihlalinden daha hafif görünür');
  });

  test('yerleşim: ebeveyn çocuklarının ortasında, kardeşler üst üste binmez, sütunlar derinliğe göre ilerler, en üst 0', () => {
    const { root } = build({ expanded: { [nodeIds.session('sA')]: true } });
    const L = layoutTree(root);
    const by = Object.fromEntries(L.nodes.map((p) => [p.node.id, p]));
    const rootP = by.user;
    assert.equal(rootP.x, 0);
    assert.equal(Math.min(...L.nodes.map((p) => p.y)), 0);
    const sessions = by['b:sessions'];
    const kids = L.nodes.filter((p) => p.parentId === 'b:sessions');
    const mid = (kids[0].y + kids[kids.length - 1].y + kids[kids.length - 1].h) / 2;
    assert.ok(Math.abs(sessions.y + sessions.h / 2 - mid) < 0.5, 'dal çocuklarının dikey ortasında');
    // boxes in the same column do not overlap
    const cols = new Map();
    for (const p of L.nodes) cols.set(p.x, [...(cols.get(p.x) || []), p]);
    for (const [, list] of cols) {
      const sorted = [...list].sort((a, b) => a.y - b.y);
      for (let i = 1; i < sorted.length; i++) assert.ok(sorted[i].y >= sorted[i - 1].y + sorted[i - 1].h, 'çakışma: ' + sorted[i].node.id);
    }
    // a child sits to the right of its parent, GAP_X apart
    for (const p of L.nodes) if (p.parentId) assert.equal(p.x, by[p.parentId].x + by[p.parentId].w + GAP_X);
    assert.ok(L.width > 0 && L.height > 0);
  });

  test('daraltılan düğümün çocukları yerleşmez ve görünür listeden çıkar', () => {
    const { root } = build({ expanded: { 'b:sessions': false } });
    const ids = layoutTree(root).nodes.map((p) => p.node.id);
    assert.ok(!ids.some((id) => id.startsWith('s:')), 'oturumlar yerleşmemeli');
    assert.equal(visibleNodes(root).length, ids.length);
  });

  test('adı boş ya da "?" olan kişi çevrilmiş etiketle görünür (sorgu ham adla yapılır)', () => {
    assert.equal(mmUserLabel('?', t), 'mindmap.pick.unnamed');
    assert.equal(mmUserLabel('  ', t), 'mindmap.pick.unnamed');
    assert.equal(mmUserLabel('ali', t), 'ali');
    assert.equal(build({ data: data({ user: '?' }) }).root.label, 'mindmap.pick.unnamed');
    assert.equal(build().root.label, 'ali');
  });

  console.log(`\nMindmap mantık testi: PASS=${passed}${process.exitCode ? ' FAIL' : ''}`);
})();
