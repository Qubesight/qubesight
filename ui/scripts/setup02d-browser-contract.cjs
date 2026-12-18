// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* SETUP-02D browser contract smoke.
 * Runs the shipped embedded UI in a real Chromium browser. The API boundary
 * is deterministic and local to the page; real backend browser acceptance is
 * provided by setup02d-browser-smoke.cjs and must be run with a loopback-capable
 * environment.
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const os = require('node:os');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const uiDir = path.resolve(__dirname, '..');
const browserPath = process.env.SETUP02D_BROWSER_WS_ENDPOINT ? null : resolveBrowserPath();
const mockScript = `
  const json = (body, status = 200) => Promise.resolve({ status, ok: status >= 200 && status < 300, json: async () => body });
  const stored = (key, fallback) => {
    try { return sessionStorage.getItem(key) || fallback; } catch (_) { return fallback; }
  };
  const put = (key, value) => { try { sessionStorage.setItem(key, value); } catch (_) {} };
  window.fetch = async (url, options = {}) => {
    const p = String(url);
    const protectedRoute = !p.includes('/api/setup/session');
    const authenticated = stored('contract-auth', '0') === '1';
    if (protectedRoute && !authenticated) return json({ error: 'unauthorized', message: 'auth required' }, 401);
    if (p.includes('/api/setup/session')) {
      put('contract-auth', '1');
      return json({ status: 'authenticated' });
    }
    if (p.endsWith('/api/preflight')) return json({ checks: [{ description: 'local host', details: 'fixture', passed: true }] });
    if (p.endsWith('/api/status')) {
      const plan = stored('contract-plan', '');
      const progress = stored('contract-progress', 'idle');
      const events = JSON.parse(stored('contract-progress-events', '[]'));
      return json({
        state: progress === 'failed' ? 'plan_validated' : 'ready',
        is_locked: false,
        has_plan: Boolean(plan),
        plan_preview: plan ? JSON.parse(plan) : undefined,
        progress: { status: progress, current_step: progress === 'failed' ? 'validate_environment' : '', progress_percent: progress === 'failed' ? 15 : 0, events },
      });
    }
    if (p.endsWith('/api/plan/probe-db')) {
      const body = JSON.parse(options.body || '{}');
      return json({ endpoint: body.endpoint, port: body.port, connected: Number(body.port) === 8123 });
    }
    if (p.endsWith('/api/plan/preview')) {
      const body = JSON.parse(options.body || '{}');
      if (String(body.admin_password || '').length < 10) {
        return json({ error: 'validation_failed', message: 'administrator password must be at least 10 characters' }, 400);
      }
      put('contract-last-preview-hosts', JSON.stringify(body.hosts || null));
      put('contract-last-preview-resources', JSON.stringify(body.resources || null));
      put('contract-last-preview-capacity', JSON.stringify(body.capacity || null));
      put('contract-plan', JSON.stringify({
        admin_user: body.admin_user,
        admin_password: '********',
        clickhouse: {
          mode: body.clickhouse && body.clickhouse.mode,
          endpoint: body.clickhouse && body.clickhouse.endpoint,
          database: body.clickhouse && body.clickhouse.database,
          username: body.clickhouse && body.clickhouse.username,
          password: body.clickhouse && body.clickhouse.password ? '********' : '',
        },
        plan_hash: 'fixture',
      }));
      return json({ valid: true, preview: JSON.parse(stored('contract-plan', '{}')) });
    }
    if (p.includes('/api/capacity/recommend')) {
      put('contract-last-capacity-query', p.split('?')[1] || '');
      return json({
        plan: {
          eps: 5000, path: 'kafka', sql_mix: 'heavy', headroom: 0.3, confidence: 'measured',
          worker: { replicas: 3, cpu_each: 2, ram_gib_each: 2, partitions: 6, capacity_eps: 9000, per_worker_eps: 3300 },
          clickhouse: { cpu_min: 4, cpu_recommended: 6, ram_min_gib: 8, ram_recommended_gib: 16, disk_per_day_bytes: 3.3e11, disk_total_bytes: 1.2e13, bytes_per_event: 765, retention_days: 365 },
          redpanda: { cpu: 2, ram_gib: 4, buffer_hours: 24, buffer_bytes: 5e11 },
          host_min: { cpu: 10, ram_gib: 24 }, host_total: { cpu: 14, ram_gib: 36 },
        },
        resources: { worker_cpu: '2', worker_memory: '2Gi', clickhouse_cpu: '6', clickhouse_memory: '16Gi', clickhouse_storage_size: '12Ti' },
        host: { cpus: 16, memory_gib: 64 },
        fit: { level: 'ok', host_cpus: 16, host_memory_gib: 64, need_cpu: 14, need_memory_gib: 36, min_cpu: 10, min_memory_gib: 24 },
        scale_out_commands: ['docker compose exec redpanda rpk topic add-partitions raw-db-logs -n 5', 'docker compose up -d --scale worker=3 worker'],
        notes: ['One worker sustains about 3300 events/s on the measured hardware.'],
      });
    }
    if (p.endsWith('/api/plan/apply')) {
      put('contract-progress', 'running');
      put('contract-progress-polls', '0');
      put('contract-progress-events', JSON.stringify([
        { step: 'initializing', status: 'running', message: 'bootstrap event', timestamp: new Date().toISOString() },
        { step: 'validate_environment', status: 'error', message: 'redacted failure', timestamp: new Date().toISOString() },
      ]));
      return json({ status: 'applying' });
    }
    if (p.endsWith('/api/plan/resume')) return json({ status: 'resumed' });
    if (p.endsWith('/api/plan/progress')) {
      await new Promise((resolve) => setTimeout(resolve, 60));
      const polls = Number(stored('contract-progress-polls', '0')) + 1;
      put('contract-progress-polls', String(polls));
      const status = polls === 1 ? 'running' : 'failed';
      if (status === 'failed') put('contract-progress', status);
      return json({ status, current_step: 'validate_environment', progress_percent: status === 'running' ? 100 : 15, events: JSON.parse(stored('contract-progress-events', '[]')) });
    }
    return json({});
  };
`;

const html = fs.readFileSync(path.join(uiDir, '..', 'cmd/control-plane/internal/setup/web/index.html'), 'utf8')
  .replace('<link rel="stylesheet" href="/web/style.css">', `<style>${fs.readFileSync(path.join(uiDir, '..', 'cmd/control-plane/internal/setup/web/style.css'), 'utf8')}</style>`)
  .replace('<script src="/web/setup.js"></script>', `<script>${mockScript}</script><script>${fs.readFileSync(path.join(uiDir, '..', 'cmd/control-plane/internal/setup/web/setup.js'), 'utf8')}</script>`);
function createTempDir(prefix) {
  const roots = [process.env.SETUP02D_TMP_DIR, process.env.TMPDIR, os.tmpdir()]
    .filter(Boolean)
    .map((root) => path.resolve(root));
  let lastError;
  for (const root of [...new Set(roots)]) {
    try {
      fs.mkdirSync(root, { recursive: true });
      return fs.mkdtempSync(path.join(root, prefix));
    } catch (error) {
      lastError = error;
    }
  }
  throw new Error(`no writable temporary directory; tried ${roots.join(', ')}: ${lastError && lastError.message}`);
}

let completedPasses = 0;

function browserLaunchOptions() {
  const profileDir = process.env.SETUP02D_BROWSER_PROFILE_DIR
    ? path.resolve(process.env.SETUP02D_BROWSER_PROFILE_DIR)
    : createTempDir('qubesight-setup02d-browser-profile-');
  const crashDir = path.join(profileDir, 'crashes');
  fs.mkdirSync(crashDir, { recursive: true });
  const transport = process.env.SETUP02D_BROWSER_TRANSPORT || 'pipe';
  if (transport !== 'pipe' && transport !== 'port') {
    throw new Error(`SETUP02D_BROWSER_TRANSPORT must be "pipe" or "port", got ${JSON.stringify(transport)}`);
  }
  const options = {
    executablePath: browserPath,
    headless: process.env.SETUP02D_BROWSER_HEADLESS === 'false' ? false : true,
    // Puppeteer otherwise asks Chromium to open a localhost DevTools port.
    // The acceptance runner may deliberately deny loopback binds while still
    // allowing an actual Chromium/Brave child process.  The pipe transport
    // keeps this browser contract real without requiring that extra socket.
    userDataDir: profileDir,
    args: [
      '--no-sandbox',
      '--disable-setuid-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-crash-reporter',
      `--crash-dumps-dir=${crashDir}`,
      '--allow-file-access-from-files',
    ],
  };
  if (transport === 'pipe') options.pipe = true;
  fs.mkdirSync(options.userDataDir, { recursive: true });
  return options;
}

async function connectBrowser() {
  if (process.env.SETUP02D_BROWSER_WS_ENDPOINT) {
    return { browser: await puppeteer.connect({ browserWSEndpoint: process.env.SETUP02D_BROWSER_WS_ENDPOINT }), owned: false };
  }
  try {
    return { browser: await puppeteer.launch(browserLaunchOptions()), owned: true };
  } catch (error) {
    throw new Error(
      `real browser launch failed for ${browserPath}: ${error.message}. `
      + 'Use an authorized Chromium/Brave session via SETUP02D_BROWSER_WS_ENDPOINT or run the local executable outside the sandbox.',
    );
  }
}

async function main() {
  if (!process.env.SETUP02D_BROWSER_WS_ENDPOINT) {
    assert.ok(fs.existsSync(browserPath), `browser not found: ${browserPath}`);
  }
  const fixtureDir = createTempDir('qubesight-setup02d-contract-');
  const fixturePath = path.join(fixtureDir, 'index.html');
  fs.writeFileSync(fixturePath, html);

  const { browser, owned: ownsBrowser } = await connectBrowser();
  let page;
  const pass = [];
  async function check(name, fn) {
    await fn();
    pass.push(name);
    completedPasses = pass.length;
    console.log(`PASS ${name}`);
  }
  async function fill(selector, value) {
    await page.$eval(selector, (element, nextValue) => {
      element.value = nextValue;
      element.dispatchEvent(new Event('input', { bubbles: true }));
      element.dispatchEvent(new Event('change', { bubbles: true }));
    }, value);
  }
  async function visible(selector) {
    return page.$eval(selector, (element) => getComputedStyle(element).display !== 'none');
  }

  try {
    page = await browser.newPage();
    await page.goto(`file://${fixturePath}`, { waitUntil: 'load' });
    await page.waitForFunction(() => getComputedStyle(document.getElementById('auth-modal')).display !== 'none');
    await check('first entry authentication', async () => {
      assert.equal(await visible('#auth-modal'), true);
      await fill('#input-token', 'ephemeral-test-token');
      await page.click('#token-form button[type="submit"]');
      await page.waitForFunction(() => document.getElementById('auth-modal').style.display === 'none');
    });
    await check('weak password', async () => {
      await fill('#admin-user', 'setup-admin');
      await fill('#admin-pass', 'weak');
      await fill('#admin-pass-confirm', 'weak');
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      await page.waitForFunction(() => document.getElementById('plan-error').style.display !== 'none');
      assert.equal(await page.$eval('#admin-pass', (element) => element.value), '');
      assert.equal(await page.$eval('#admin-user', (element) => element.value), 'setup-admin');
    });
    await check('single host', async () => {
      await page.select('#deploy-mode', 'distributed');
      await page.waitForFunction(() => document.querySelectorAll('#hosts-container .host-entry-row').length === 2);
      assert.deepEqual(
        await page.$$eval('#hosts-container .host-ip', (inputs) => inputs.map((input) => input.value)),
        ['', ''],
        'distributed host IPs must be entered by the operator; lab addresses must not be prefilled',
      );
      await page.select('#deploy-mode', 'single_host');
      assert.equal(await visible('#distributed-hosts-section'), false);
    });
    await check('separate database', async () => {
      await page.select('#clickhouse-mode', 'existing');
      assert.equal(await visible('#existing-ch-fields'), true);
      assert.match(await page.$eval('#btn-probe-db', (element) => element.textContent), /HTTP \/ping/);
      await fill('#ch-endpoint', '127.0.0.1');
      await fill('#ch-database', 'audit');
      await fill('#ch-user', 'qubesight');
      await fill('#ch-pass', 'ClickHouse!9');
    });
    await check('probe failure and success', async () => {
      await fill('#ch-http-port', '65534');
      await page.click('#btn-probe-db');
      await page.waitForFunction(() => /UNREACHABLE/.test(document.getElementById('probe-db-result').textContent));
      await fill('#ch-http-port', '8123');
      await page.click('#btn-probe-db');
      await page.waitForFunction(() => /CONNECTED/.test(document.getElementById('probe-db-result').textContent));
      await fill('#ch-pass', 'ClickHouse!9');
    });
    await check('expected load recommendation reaches the plan', async () => {
      await fill('#expected-tps', '5000');
      await page.select('#ingest-path', 'kafka');
      await page.select('#sql-profile', 'heavy');
      await page.click('#btn-capacity-calc');
      await page.waitForSelector('[data-testid="capacity-table"]');
      const table = await page.$eval('[data-testid="capacity-table"]', (element) => element.textContent);
      assert.match(table, /Worker/);
      assert.match(table, /3 copy/);
      assert.match(table, /ClickHouse/);
      assert.match(await page.$eval('[data-testid="capacity-fit"]', (element) => element.textContent), /fits the recommended total/);
      assert.match(await page.$eval('[data-testid="capacity-commands"]', (element) => element.textContent), /--scale worker=3/);
      assert.equal(
        await page.evaluate(() => sessionStorage.getItem('contract-last-capacity-query')),
        'eps=5000&path=kafka&sql_mix=heavy&retention_days=365&deployment=single_host',
      );
      await page.click('#btn-capacity-apply');
      for (const [selector, expected] of [['#worker-cpu', '2'], ['#worker-memory', '2Gi'], ['#ch-cpu', '6'], ['#ch-memory', '16Gi'], ['#storage-size', '12Ti'], ['#vector-cpu', '']]) {
        assert.equal(await page.$eval(selector, (element) => element.value), expected, selector);
      }
      // The recommendation travels with the plan, and the draft keeps it across a refresh (never any credential).
      await fill('#admin-pass', 'StrongSetup!9X');
      await fill('#admin-pass-confirm', 'StrongSetup!9X');
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      await page.waitForFunction(() => document.getElementById('card-plan-preview').style.display !== 'none');
      assert.deepEqual(await page.evaluate(() => JSON.parse(sessionStorage.getItem('contract-last-preview-capacity'))), { expected_tps: 5000, ingest_path: 'kafka', sql_profile: 'heavy' });
      const resources = await page.evaluate(() => JSON.parse(sessionStorage.getItem('contract-last-preview-resources')));
      assert.equal(resources.clickhouse_cpu, '6');
      assert.equal(resources.clickhouse_memory, '16Gi');
      assert.equal(resources.clickhouse_storage_size, '12Ti');
      assert.equal('vector_cpu' in resources, false, 'empty optional limits must not be sent');
      const draft = await page.evaluate(() => sessionStorage.getItem('qs_setup_draft_v1'));
      assert.match(draft, /"expected_tps":5000/);
      assert.doesNotMatch(draft, /StrongSetup!9X/);
      // Back to the form with defaults restored for the scenarios that follow.
      await page.click('#btn-edit-plan');
      await page.waitForFunction(() => getComputedStyle(document.getElementById('card-plan-config')).display !== 'none');
      for (const selector of ['#expected-tps', '#ch-cpu', '#ch-memory', '#vector-cpu', '#vector-memory']) await fill(selector, '');
      await fill('#storage-size', '500Gi');
      await page.select('#ingest-path', 'syslog');
      await page.select('#sql-profile', 'simple');
      // Submitting wiped the secret fields (by design): enter the database credential again for the next scenario.
      await fill('#ch-pass', 'ClickHouse!9');
    });
    await check('preview redaction', async () => {
      await fill('#control-plane-cpu', '500m');
      await fill('#control-plane-memory', '3Gi');
      await fill('#worker-cpu', '4');
      await fill('#worker-memory', '8Gi');
      await fill('#metadata-db-storage-size', '50Gi');
      await fill('#admin-pass', 'StrongSetup!9X');
      await fill('#admin-pass-confirm', 'StrongSetup!9X');
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      await page.waitForFunction(() => document.getElementById('card-plan-preview').style.display !== 'none');
      const preview = await page.$eval('#preview-json', (element) => element.textContent);
      assert.match(preview, /\*\*\*\*\*\*\*\*/);
      assert.doesNotMatch(preview, /StrongSetup!9X|ClickHouse!9/);
      assert.deepEqual(await page.evaluate(() => JSON.parse(sessionStorage.getItem('contract-last-preview-hosts'))), []);
      assert.deepEqual(await page.evaluate(() => JSON.parse(sessionStorage.getItem('contract-last-preview-capacity'))), { expected_tps: 0, ingest_path: 'syslog', sql_profile: 'simple' }, 'no expected load means TPS 0');
      assert.deepEqual(await page.evaluate(() => JSON.parse(sessionStorage.getItem('contract-last-preview-resources'))), {
        control_plane_cpu: '500m',
        control_plane_memory: '3Gi',
        worker_cpu: '4',
        worker_memory: '8Gi',
        worker_scratch_size: '50Gi',
        clickhouse_storage_size: '500Gi',
        clickhouse_retention_days: 365,
        metadata_db_storage_size: '50Gi',
      });
    });
    await check('apply progress', async () => {
      await page.click('#btn-apply-plan');
      await page.waitForFunction(() => getComputedStyle(document.getElementById('card-progress')).display !== 'none');
      assert.equal(await page.$eval('#progress-bar-fill', (element) => element.parentElement.getAttribute('aria-valuenow')), '0');
      await page.waitForFunction(() => Number(sessionStorage.getItem('contract-progress-polls')) >= 1);
      assert.equal(await visible('#setup-complete-box'), false, 'running at 100% must not be treated as complete');
      await page.evaluate(() => {
        Object.defineProperty(document, 'hidden', { configurable: true, value: true });
        document.dispatchEvent(new Event('visibilitychange'));
      });
      const hiddenPolls = await page.evaluate(() => Number(sessionStorage.getItem('contract-progress-polls')));
      await new Promise((resolve) => setTimeout(resolve, 1100));
      assert.equal(await page.evaluate(() => Number(sessionStorage.getItem('contract-progress-polls'))), hiddenPolls);
      await page.evaluate(() => {
        Object.defineProperty(document, 'hidden', { configurable: true, value: false });
        document.dispatchEvent(new Event('visibilitychange'));
      });
      await page.waitForFunction((previous) => Number(sessionStorage.getItem('contract-progress-polls')) > previous, {}, hiddenPolls);
    });
    await check('refresh and resume', async () => {
      await page.reload({ waitUntil: 'load' });
      await page.waitForFunction(() => getComputedStyle(document.getElementById('card-progress')).display !== 'none');
      assert.equal(await page.$eval('#admin-user', (element) => element.value), 'setup-admin');
      assert.equal(await page.$eval('#admin-pass', (element) => element.value), '');
      await page.waitForFunction(() => getComputedStyle(document.getElementById('resume-box')).display !== 'none');
      const events = await page.$eval('#progress-events', (element) => element.textContent);
      assert.match(events, /bootstrap event/);
      assert.match(events, /redacted failure/);
      assert.ok(events.indexOf('bootstrap event') < events.indexOf('redacted failure'));
      await page.click('#btn-resume-plan');
      await page.waitForFunction(() => /Resume requested|paused/i.test(document.getElementById('setup-status').textContent));
    });
  } finally {
    if (browser) {
      if (ownsBrowser) await browser.close();
      else browser.disconnect();
    }
    try { fs.rmSync(fixtureDir, { recursive: true, force: true }); } catch (_) {}
  }
  assert.ok(pass.length >= 8, `SETUP-02D requires at least 8 passing scenarios, got ${pass.length}`);
  console.log(`SETUP-02D browser contract: PASS=${pass.length} FAIL=0 SKIP=0`);
}

main().catch((error) => {
  console.error(`SETUP-02D browser contract: PASS=${completedPasses} FAIL=1 SKIP=0`);
  console.error(`SETUP-02D browser contract: FAIL - ${error.message}`);
  process.exitCode = 1;
});
