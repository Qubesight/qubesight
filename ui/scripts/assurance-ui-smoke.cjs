// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Assurance Center browser smoke test.
 *
 * Against a real control plane and UI, walks all Assurance Center pages and tabs with headless Chromium, plus the hub
 * pages (Dashboards, Pipeline, Flow Sources, Guardium, Source Health, Access, System and Cluster, Data and Backup, Settings)
 * and the redirects of legacy addresses.
 * The password is NOT typed into the UI: the session is set up with a token obtained from the API (cookies). Checked per page:
 *   - no error / uncaught exception in the browser console (e.g. .map called on a null array)
 *   - no 4xx/5xx on /api/ calls
 *   - no untranslated key (assurance.x.y, hubs.x.y), unfilled {placeholder}, "undefined", "NaN", "[object Object]"
 *   - the page title is visible
 * Screenshots are written to the QS_SMOKE_OUT directory.
 *
 * Usage:
 *   QS_SMOKE_USER=... QS_SMOKE_PASSWORD=... node scripts/assurance-ui-smoke.cjs [--lang=tr|en] [--only=identity,alerts]
 * Environment: QS_UI_URL (default http://localhost:3000), QS_API_URL (default https://localhost:8085), QS_SMOKE_OUT.
 */
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const UI = (process.env.QS_UI_URL || 'http://localhost:3000').replace(/\/$/, '');
const API = (process.env.QS_API_URL || 'https://localhost:8085').replace(/\/$/, '');
// The test front door uses its own self-signed certificate: verification is disabled only for this script's API calls (the browser connects to the UI over plain HTTP).
if (API.startsWith('https:') && !process.env.NODE_TLS_REJECT_UNAUTHORIZED) process.env.NODE_TLS_REJECT_UNAUTHORIZED = '0';
const OUT = process.env.QS_SMOKE_OUT || path.join(os.tmpdir(), 'qubesight-assurance-smoke');
const arg = (name, def) => (process.argv.find((a) => a.startsWith(`--${name}=`)) || '').split('=')[1] || def;
const LANG = arg('lang', 'tr');
const ONLY = arg('only', '').split(',').filter(Boolean);

const USER = process.env.QS_SMOKE_USER;
const PASS = process.env.QS_SMOKE_PASSWORD;
if (!USER || !PASS) {
  console.error('QS_SMOKE_USER ve QS_SMOKE_PASSWORD tanımlı olmalı (test ortamı hesabı).');
  process.exit(2);
}

// [path, expected title (TR), expected title (EN)]
const PAGES = [
  ['/assurance', 'Güvence Özeti', 'Assurance Overview'],
  ...['overview', 'users', 'policy', 'mfa', 'directory', 'sod'].map((t) => [`/assurance/identity?tab=${t}`, 'Kimlik ve Erişim', 'Identity & Access']),
  ...['alerts', 'rules', 'coverage', 'notify'].map((t) => [`/assurance/alerts?tab=${t}`, 'Alarmlar ve Bildirim', 'Alerts & Notifications']),
  ...['overview', 'catalog', 'discovery', 'rules'].map((t) => [`/assurance/sensitive?tab=${t}`, 'Hassas Veri', 'Sensitive Data']),
  ...['events', 'archive'].map((t) => [`/assurance/audit?tab=${t}`, 'Denetim ve Bütünlük', 'Audit & Integrity']),
  ['/sources/health', 'Kaynak Sağlığı', 'Source Health'],
  // Hub pages: the title in the top bar must be visible; if the tabs are disabled in this installation the disabled-tab state is shown (the title is still visible).
  ...['security', 'optimization', 'audit', 'mindmap'].map((t) => [`/dashboards?tab=${t}`, 'Panolar', 'Dashboards']),
  ...['rules', 'ingest', 'trace', 'noise'].map((t) => [`/pipeline?tab=${t}`, 'Boru Hattı', 'Pipeline']),
  ...['guardium', 'eventhub', 'kinesis', 'filebeat', 'access'].map((t) => [`/stream-sources?tab=${t}`, 'Akış Kaynakları', 'Stream Sources']),
  ...['health', 'live', 'archive', 'groups', 'accounts', 'backups'].map((t) => [`/guardium?tab=${t}`, 'Guardium', 'Guardium']),
  ...['status', 'cluster', 'map', 'logs', 'aijobs', 'patch', 'capacity'].map((t) => [`/system?tab=${t}`, 'Sistem ve Küme', 'System and cluster']),
  ...['backup', 'config', 'dr', 'retention'].map((t) => [`/data?tab=${t}`, 'Veri ve Yedekleme', 'Data and Backup']),
  ...['general', 'license', 'tls'].map((t) => [`/settings?tab=${t}`, 'Ayarlar', 'Settings']),
  ['/reports', 'Raporlar', 'Reports'],
  ['/', 'Aktivite Özeti', 'Activity Overview'],
  ['/change-password', 'Parolayı değiştir', 'Change password'],
].filter(([p]) => !ONLY.length || ONLY.some((o) => p.includes(`/${o}`)));

// Legacy addresses must redirect to the new hub pages (keeping the tab): [old address, expected path+query].
const REDIRECTS = [
  ['/dashboard-security', '/dashboards?tab=security'],
  ['/dashboard-optimization', '/dashboards?tab=optimization'],
  ['/dashboard-audit', '/dashboards?tab=audit'],
  ['/log-sources', '/pipeline?tab=rules&section=unparsed'],
  ['/ingest-policies', '/pipeline?tab=ingest'],
  ['/system-policies', '/pipeline?tab=rules'],
  ['/pipeline-trace', '/pipeline?tab=trace'],
  ['/command-center', '/system?tab=status'],
  // Removed/merged tabs: the old ?tab= value is moved to its new place inside the page.
  ['/pipeline?tab=stream', '/pipeline?tab=rules&section=unparsed'],
  ['/pipeline?tab=ops', '/system?tab=status'],
  ['/pipeline?tab=allowlist', '/stream-sources?tab=access'],
  ['/guardium?tab=noise', '/pipeline?tab=noise'],
  ['/sources/access', '/stream-sources?tab=access'],
  ['/guardium?tab=integrations', '/stream-sources?tab=guardium'],
  ['/eventhub', '/stream-sources?tab=eventhub'],
  ['/kinesis', '/stream-sources?tab=kinesis'],
  ['/filebeat', '/stream-sources?tab=filebeat'],
  ['/health', '/guardium?tab=health'],
  ['/integrations', '/stream-sources?tab=guardium'],
  ['/guardium-ingest', '/guardium?tab=live'],
  ['/guardium-data-restore?device=192.0.2.1', '/guardium?tab=archive&device=192.0.2.1'],
  ['/policies', '/guardium?tab=policies'],
  ['/groups', '/guardium?tab=groups'],
  ['/license', '/settings?tab=license'],
  ['/assurance/integrity', '/assurance/audit?tab=archive'],
  // Old ids of removed tabs (in-page aliases; other parameters are kept).
  ['/assurance/identity?tab=ldap', '/assurance/identity?tab=directory&src=ldap'],
  ['/assurance/identity?tab=sso&probe=x', '/assurance/identity?tab=directory&src=sso&probe=x'],
  ['/assurance/identity?tab=access', '/assurance/identity?tab=users'],
  ['/assurance/identity?tab=guardium', '/guardium?tab=accounts'],
  ['/assurance/sensitive?tab=scan', '/assurance/sensitive?tab=sources'],
  ['/assurance/sensitive?tab=log', '/assurance/sensitive?tab=discovery&sec=log'],
  ['/assurance/alerts?tab=channels', '/settings?tab=notify'],
  ['/threats?tab=rules', '/pipeline?tab=threat-rules'],
  ['/threats?tab=engine', '/settings?tab=assistant'],
  ['/threats', '/dashboards?tab=security'],
  ['/assurance/alerts?tab=outbox', '/assurance/alerts?tab=notify'],
  ['/assurance/audit?tab=chain', '/assurance/audit?tab=events'],
  ['/assurance/audit?tab=forwarding', '/assurance/audit?tab=events'],
  ['/assurance/sources', '/sources/health'],
  ['/assurance/sources?tab=sources', '/sources/health?tab=sources'],
  ['/assurance/sources?tab=guardium', '/sources/health?tab=guardium'],
  ['/assurance/sources?tab=platform', '/system?tab=status'],
  ['/assurance/continuity', '/data'],
  ['/assurance/continuity?tab=backup', '/data?tab=backup'],
  ['/assurance/continuity?tab=config', '/data?tab=config'],
  ['/assurance/continuity?tab=dr', '/data?tab=dr'],
  ['/assurance/continuity?tab=drills', '/data?tab=dr&sec=drills'],
  ['/assurance/continuity?tab=topology', '/data?tab=dr&sec=topology'],
  ['/assurance/continuity?tab=cluster', '/system?tab=cluster'],
  ['/assurance/continuity?tab=guardium', '/guardium?tab=backups'],
  ['/settings?tab=patch', '/system?tab=patch'],
  ['/settings?tab=benchmark', '/system?tab=capacity'],
  ['/settings?tab=lifecycle', '/data?tab=retention'],
].filter(([from]) => !ONLY.length || ONLY.some((o) => from.includes(`/${o}`)));

// Proxy endpoints to the remote worker: if the worker is down/unauthorized the UI silently shows empty; that is an environment state, not a page error.
const TOLERATED_API = [/\/guardium\/snmp\/raw-packets/];

const BAD_TEXT = [
  [/\b(?:assurance|hubs)\.[a-z]+\.[A-Za-z_.]+/, 'çevrilmemiş anahtar'],
  // The LDAP filter hints document the {username}/{user_dn}/{dn} placeholders: they are intentionally shown as text.
  [/\{(?!username\}|user_dn\}|dn\})[a-z_]{1,12}\}/, 'doldurulmamış yer tutucu'],
  [/\bundefined\b/, '"undefined" metni'],
  [/\bNaN\b/, '"NaN" metni'],
  [/\[object Object\]/, '[object Object]'],
  [/Invalid Date/, 'Invalid Date'],
];

async function login() {
  const res = await fetch(`${API}/api/v1/auth/login`, { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: USER, password: PASS }) });
  if (!res.ok) throw new Error(`API girişi başarısız: HTTP ${res.status}`);
  const body = await res.json();
  const cookies = (res.headers.getSetCookie ? res.headers.getSetCookie() : []).map((c) => {
    const [pair] = c.split(';');
    const i = pair.indexOf('=');
    return { name: pair.slice(0, i), value: decodeURIComponent(pair.slice(i + 1)) };
  });
  if (!cookies.length) throw new Error('oturum çerezi alınamadı');
  return { cookies, csrf: body.csrf_token || '', mustChange: !!body.must_change_password };
}

(async () => {
  fs.mkdirSync(OUT, { recursive: true });
  const { cookies, mustChange } = await login();
  if (mustChange) console.warn('UYARI: hesap parola değişikliği bekliyor; sayfalar /change-password’a yönlenir.');
  const browser = await puppeteer.launch({ executablePath: resolveBrowserPath(), headless: 'new', args: ['--no-sandbox', '--disable-dev-shm-usage'] });
  const results = [];
  try {
    for (const [route, titleTr, titleEn] of PAGES) {
      const page = await browser.newPage();
      await page.setViewport({ width: 1440, height: 1000 });
      await page.evaluateOnNewDocument((lang) => {
        try {
          localStorage.setItem('qubesight-locale', lang);
        } catch {
          /* storage unavailable */
        }
      }, LANG);
      for (const c of cookies) await page.setCookie({ ...c, url: UI });
      const problems = [];
      page.on('pageerror', (e) => problems.push(`istisna: ${String(e.message || e).split('\n')[0]}`));
      page.on('console', (m) => {
        if (m.type() === 'error') {
          const t = m.text();
          if (/favicon|Failed to load resource: the server responded with a status of (401|404)/.test(t) && !/\/api\//.test(t)) return;
          problems.push(`konsol: ${t.slice(0, 200)}`);
        }
      });
      page.on('response', (r) => {
        const u = r.url();
        if (u.includes('/api/') && r.status() >= 400 && !u.includes('/auth/me') && !TOLERATED_API.some((re) => re.test(u))) problems.push(`HTTP ${r.status()} ${u.replace(UI, '')}`);
      });
      const started = Date.now();
      try {
        await page.goto(`${UI}${route}`, { waitUntil: 'networkidle2', timeout: 150000 });
        // Wait until the initial loading indicators (spinning icon) disappear.
        await page.waitForFunction(() => !document.querySelector('.animate-spin'), { timeout: 60000 }).catch(() => problems.push('yükleme göstergesi 60 sn içinde kapanmadı'));
        await new Promise((r) => setTimeout(r, 400));
        const text = await page.evaluate(() => document.body.innerText || '');
        const want = LANG === 'en' ? titleEn : titleTr;
        if (!text.includes(want)) problems.push(`başlık görünmüyor: "${want}" (adres: ${page.url().replace(UI, '')})`);
        for (const [re, what] of BAD_TEXT) {
          const m = text.match(re);
          if (m) problems.push(`${what}: ${m[0]}`);
        }
        // The update service is optional (profile `updater`; absent on the dev server): if the Patch Management tab shows this state with a clear message,
        // the API's 503 and the browser's console line for it do not count as errors.
        if (route.includes('tab=patch') && /güncelleme servisi yok|no update service|güncelleme servisine ulaşılamıyor|update service is not reachable/i.test(text)) {
          for (let i = problems.length - 1; i >= 0; i--) {
            if (/^HTTP 503 \/api\/v1\/admin\/patches/.test(problems[i]) || /^konsol: Failed to load resource: the server responded with a status of 503/.test(problems[i])) problems.splice(i, 1);
          }
        }
        const file = path.join(OUT, `${LANG}${route.replace(/[^\w]+/g, '_')}.png`);
        await page.screenshot({ path: file, fullPage: false });
      } catch (e) {
        problems.push(`gezinme hatası: ${String(e.message || e).split('\n')[0]}`);
      }
      results.push({ route, ms: Date.now() - started, problems: [...new Set(problems)] });
      await page.close();
      const bad = results[results.length - 1].problems;
      console.log(`${bad.length ? 'FAIL' : 'ok  '} ${route} (${results[results.length - 1].ms} ms)${bad.length ? '\n      - ' + bad.join('\n      - ') : ''}`);
    }
    // Old addresses must redirect to their new places (keeping tab and query parameters).
    for (const [from, to] of REDIRECTS) {
      const page = await browser.newPage();
      for (const c of cookies) await page.setCookie({ ...c, url: UI });
      const problems = [];
      const started = Date.now();
      try {
        await page.goto(`${UI}${from}`, { waitUntil: 'domcontentloaded', timeout: 150000 });
        // Query parameter order does not matter: path + sorted key=value pairs are compared.
        const norm = (u) => {
          const x = new URL(u, 'http://x');
          return `${x.pathname}?${[...x.searchParams].map(([k, v]) => `${k}=${v}`).sort().join('&')}`;
        };
        const here = () => `${location.pathname}${location.search}`;
        await page.waitForFunction((want) => {
          const x = new URL(`${location.pathname}${location.search}`, 'http://x');
          return `${x.pathname}?${[...x.searchParams].map(([k, v]) => `${k}=${v}`).sort().join('&')}` === want;
        }, { timeout: 30000 }, norm(to)).catch(() => undefined);
        const got = await page.evaluate(here);
        if (norm(got) !== norm(to)) problems.push(`yönlendirme: ${from} → ${got} (beklenen ${to})`);
      } catch (e) {
        problems.push(`gezinme hatası: ${String(e.message || e).split('\n')[0]}`);
      }
      await page.close();
      const route = `${from} => ${to}`;
      results.push({ route, ms: Date.now() - started, problems });
      console.log(`${problems.length ? 'FAIL' : 'ok  '} ${route} (${Date.now() - started} ms)${problems.length ? '\n      - ' + problems.join('\n      - ') : ''}`);
    }
  } finally {
    await browser.close();
  }
  const failed = results.filter((r) => r.problems.length);
  console.log(`\n${results.length - failed.length}/${results.length} sayfa temiz. Ekran görüntüleri: ${OUT}`);
  process.exit(failed.length ? 1 : 0);
})().catch((e) => {
  console.error(e);
  process.exit(2);
});
