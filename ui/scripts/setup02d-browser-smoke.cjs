// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* SETUP-02D browser acceptance.
 *
 * This starts the real embedded Go setup server with an isolated temporary
 * secrets directory, then drives the shipped HTML/JS/CSS in a real Chromium
 * browser. The PostgreSQL preflight is intentionally failed through a local
 * test listener so the refresh/resume path is deterministic and no real
 * installation is performed.
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const http = require('node:http');
const https = require('node:https');
const net = require('node:net');
const os = require('node:os');
const path = require('node:path');
const { spawn } = require('node:child_process');
const puppeteer = require('puppeteer-core');
const { resolveBrowserPath } = require('./browser-path.cjs');

const repoRoot = path.resolve(__dirname, '../..');
const controlPlaneRoot = path.join(repoRoot, 'cmd/control-plane');
const setupBinary = path.resolve(process.env.SETUP02D_SETUP_BINARY || path.join(repoRoot, 'bin', 'qubesight-setup'));
const browserPath = process.env.SETUP02D_BROWSER_WS_ENDPOINT ? null : resolveBrowserPath();
const probeEndpoint = String(process.env.SETUP02D_PROBE_ENDPOINT || '127.0.0.1').trim();
if (!probeEndpoint || /[\s/]/.test(probeEndpoint)) {
  throw new Error(`SETUP02D_PROBE_ENDPOINT must be a host name or IP address, got ${JSON.stringify(probeEndpoint)}`);
}

// SETUP02D_TLS=on: the same acceptance over HTTPS (the wizard serves a self-signed certificate; the browser is told to accept it).
const useTLS = process.env.SETUP02D_TLS === 'on';

let completedPasses = 0;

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

const tempRoot = createTempDir('qubesight-setup02d-');
const secretsDir = path.join(tempRoot, 'secrets');
const bundleDir = path.join(tempRoot, 'bundle');
fs.mkdirSync(secretsDir, { recursive: true, mode: 0o700 });
fs.mkdirSync(bundleDir, { recursive: true, mode: 0o700 });

function configuredPort(name) {
  const value = process.env[name];
  if (!value) return null;
  const port = Number(value);
  if (!Number.isInteger(port) || port <= 0 || port > 65535) {
    throw new Error(`${name} must be a valid TCP port, got ${JSON.stringify(value)}`);
  }
  return port;
}

function startTCPFixture() {
  const server = http.createServer((request, response) => {
    if (request.url !== '/ping') {
      response.writeHead(404);
      response.end();
      return;
    }
    response.writeHead(200, { 'content-type': 'text/plain', connection: 'close' });
    response.end('Ok.');
  });
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const address = server.address();
      if (!address || typeof address === 'string') {
        server.close();
        return reject(new Error('ClickHouse TCP fixture did not expose a numeric port'));
      }
      resolve({ server, port: address.port });
    });
  });
}

function reserveFailurePort() {
  const server = net.createServer((socket) => {
    // Keep the port reserved for the duration of the probe-failure assertion.
    // The listener completes the TCP handshake but deliberately sends no HTTP
    // response, so the backend's /ping contract must classify it as failure.
    socket.on('error', () => {});
    socket.destroy();
  });
  return new Promise((resolve, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', () => {
      const address = server.address();
      if (!address || typeof address === 'string') {
        server.close();
        return reject(new Error('Probe failure reservation did not expose a numeric port'));
      }
      resolve({ server, port: address.port });
    });
  });
}

function waitFor(predicate, timeoutMs = 15000) {
  const start = Date.now();
  return new Promise((resolve, reject) => {
    const tick = () => {
      let result = false;
      try { result = predicate(); } catch (_) { result = false; }
      if (result) return resolve(result);
      if (Date.now() - start > timeoutMs) return reject(new Error('Timed out waiting for setup server'));
      setTimeout(tick, 100);
    };
    tick();
  });
}

function waitForHealth(url, child, stderr, timeoutMs = 20000) {
  const start = Date.now();
  return new Promise((resolve, reject) => {
    const tick = () => {
      const request = (url.startsWith('https:') ? https : http).get(url, { rejectUnauthorized: false }, (response) => {
        response.resume();
        if (response.statusCode === 200) return resolve();
        retry();
      });
      request.once('error', retry);
      function retry() {
        if (child.exitCode !== null || child.signalCode !== null) {
          return reject(new Error(`setup server exited before health check (code=${child.exitCode}, signal=${child.signalCode}); stderr: ${stderr()}`));
        }
        if (Date.now() - start > timeoutMs) return reject(new Error(`Timed out waiting for ${url}`));
        setTimeout(tick, 100);
      }
    };
    tick();
  });
}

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
    // Use Puppeteer's stdio pipe transport so the browser child does not need
    // a separate localhost DevTools listener. The setup server and ClickHouse
    // fixtures below still use real loopback sockets and remain mandatory.
    userDataDir: profileDir,
    acceptInsecureCerts: useTLS,
    args: [
      '--no-sandbox',
      '--disable-setuid-sandbox',
      '--disable-gpu',
      '--disable-dev-shm-usage',
      '--no-first-run',
      '--no-default-browser-check',
      '--disable-crash-reporter',
      `--crash-dumps-dir=${crashDir}`,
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

async function startSetupServer() {
  assert.ok(fs.existsSync(setupBinary), `production setup binary not found: ${setupBinary}; run make build-setup first`);
  const preflightListener = net.createServer();
  await new Promise((resolve, reject) => {
    preflightListener.once('error', reject);
    preflightListener.listen(0, '127.0.0.1', resolve);
  });
  const preflightAddress = preflightListener.address();
  assert.ok(preflightAddress && typeof preflightAddress !== 'string', 'preflight fixture did not expose a numeric port');
  const blockedPort = preflightAddress.port;
  const child = spawn(setupBinary, [
    'serve',
    '--host', '127.0.0.1',
    ...(useTLS ? ['--tls', 'on'] : []),
    // Let the OS allocate the setup port too. Choosing a free port and closing
    // it before spawning the child introduces a TOCTOU race with other local
    // processes, which is especially visible when two smoke profiles run near
    // each other.
    '--port', '0',
    '--bundle-dir', bundleDir,
    '--secrets-dir', secretsDir,
    // This smoke test exercises the wizard UI/API boundary; it does not perform a real Docker service installation.
    '--no-deploy',
  ], {
    cwd: controlPlaneRoot,
    env: {
      ...process.env,
      ALLOW_TEST_OS: '1',
      POSTGRES_PREFLIGHT_ADDR: `127.0.0.1:${blockedPort}`,
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stdout = '';
  let stderr = '';
  child.stdout.on('data', (chunk) => { stdout += chunk.toString(); });
  child.stderr.on('data', (chunk) => { stderr += chunk.toString(); });
  const setupURL = await new Promise((resolve, reject) => {
    const start = Date.now();
    const check = () => {
      const match = stdout.match(/URL:\s+(https?:\/\/[^\s]+\/)/);
      if (match) return resolve(match[1]);
      if (child.exitCode !== null || child.signalCode !== null) {
        return reject(new Error(`setup server exited before announcing its URL (code=${child.exitCode}, signal=${child.signalCode}); stderr: ${stderr}`));
      }
      if (Date.now() - start > 20000) return reject(new Error(`Timed out waiting for setup server URL; stderr: ${stderr}`));
      setTimeout(check, 50);
    };
    check();
  });
  try {
    await waitFor(() => fs.existsSync(path.join(secretsDir, 'setup_bootstrap_token')) && fs.existsSync(path.join(secretsDir, '.setup_bootstrap_state.json')));
    await waitForHealth(`${setupURL}healthz`, child, () => stderr);
  } catch (error) {
    child.kill('SIGTERM');
    preflightListener.close();
    throw new Error(`${error.message}; setup stderr: ${stderr}`);
  }
  return { child, preflightListener, setupURL, blockedPort };
}

async function main() {
  if (!process.env.SETUP02D_BROWSER_WS_ENDPOINT) {
    assert.ok(fs.existsSync(browserPath), `browser not found: ${browserPath}`);
  }
  const externalURL = process.env.SETUP02D_BASE_URL;
  const externalTokenFile = process.env.SETUP02D_TOKEN_FILE;
  const externalFailurePort = configuredPort('SETUP02D_PROBE_FAILURE_PORT');
  const externalSuccessPort = configuredPort('SETUP02D_PROBE_SUCCESS_PORT');
  const externalProbeFixtures = externalFailurePort !== null || externalSuccessPort !== null;
  if (externalProbeFixtures && (externalFailurePort === null || externalSuccessPort === null)) {
    throw new Error('SETUP02D_PROBE_FAILURE_PORT and SETUP02D_PROBE_SUCCESS_PORT must be provided together');
  }
  if (externalProbeFixtures && !externalURL) {
    throw new Error('external probe fixture ports require SETUP02D_BASE_URL and SETUP02D_TOKEN_FILE');
  }
  if (externalProbeFixtures) assert.notEqual(externalFailurePort, externalSuccessPort, 'probe fixture ports must be distinct');
  let probeFailure = null;
  let clickhouseFixture = null;
  let setup = null;
  try {
    probeFailure = externalProbeFixtures
      ? { server: null, port: externalFailurePort }
      : await reserveFailurePort();
    clickhouseFixture = externalProbeFixtures
      ? { server: null, port: externalSuccessPort }
      : await startTCPFixture();
    // The setup CLI binds port 0 itself and announces the actual port, so no
    // free-port/then-bind race remains here.
    setup = externalURL ? null : await startSetupServer();
  } catch (error) {
    if (setup) {
      setup.child.kill('SIGTERM');
      setup.preflightListener.close();
    }
    if (probeFailure && probeFailure.server) probeFailure.server.close();
    if (clickhouseFixture && clickhouseFixture.server) clickhouseFixture.server.close();
    throw error;
  }
  const child = setup && setup.child;
  let token;
  try {
    token = fs.readFileSync(externalTokenFile || path.join(secretsDir, 'setup_bootstrap_token'), 'utf8').trim();
  } catch (error) {
    if (setup) {
      setup.child.kill('SIGTERM');
      setup.preflightListener.close();
    }
    if (probeFailure && probeFailure.server) probeFailure.server.close();
    if (clickhouseFixture && clickhouseFixture.server) clickhouseFixture.server.close();
    throw error;
  }
  const baseURL = externalURL ? externalURL.replace(/\/$/, '') + '/' : setup.setupURL;
  // Keep the ClickHouse probe independent from the setup HTTP server. The
  // endpoint is a TCP dial, so using setupPort would make the test pass for
  // the wrong service and would not prove ClickHouse reachability.
  const probePort = clickhouseFixture.port;
  const pass = [];
  let browser;
  let ownsBrowser = false;
  let page;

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
    const connected = await connectBrowser();
    browser = connected.browser;
    ownsBrowser = connected.owned;
    page = await browser.newPage();
    await page.goto(baseURL, { waitUntil: 'load' });
    await page.waitForFunction(() => {
      const modal = document.getElementById('auth-modal');
      return modal && getComputedStyle(modal).display !== 'none';
    });

    await check('first entry authentication', async () => {
      assert.equal(await visible('#auth-modal'), true);
      await fill('#input-token', token);
      await page.click('#token-form button[type="submit"]');
      await page.waitForFunction(() => document.getElementById('auth-modal').style.display === 'none');
      assert.match(await page.$eval('#preflight-results', (element) => element.textContent), /PostgreSQL/);
      assert.match(await page.$eval('#preflight-results', (element) => element.textContent), /FAIL/);
    });

    await check('weak password', async () => {
      await fill('#admin-user', 'setup-admin');
      await fill('#admin-pass', 'weak');
      await fill('#admin-pass-confirm', 'weak');
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      await page.waitForFunction(() => document.getElementById('plan-error').style.display !== 'none');
      assert.equal(await page.$eval('#admin-pass', (element) => element.value), '');
      assert.equal(await page.$eval('#admin-pass-confirm', (element) => element.value), '');
      assert.equal(await page.$eval('#admin-user', (element) => element.value), 'setup-admin');
    });

    await check('single host', async () => {
      await page.select('#deploy-mode', 'single_host');
      assert.equal(await visible('#distributed-hosts-section'), false);
    });

    await check('separate database', async () => {
      await page.select('#clickhouse-mode', 'existing');
      assert.equal(await visible('#existing-ch-fields'), true);
      assert.match(await page.$eval('#btn-probe-db', (element) => element.textContent), /HTTP \/ping/);
      await fill('#ch-endpoint', probeEndpoint);
      await fill('#ch-database', 'audit');
      await fill('#ch-user', 'qubesight');
      await fill('#ch-pass', 'ClickHouse!9');
    });

    await check('probe failure and success', async () => {
      await fill('#ch-http-port', probeFailure.port);
      await page.click('#btn-probe-db');
      await page.waitForFunction(() => /UNREACHABLE/.test(document.getElementById('probe-db-result').textContent));
      await fill('#ch-http-port', probePort);
      await page.click('#btn-probe-db');
      await page.waitForFunction(() => /CONNECTED/.test(document.getElementById('probe-db-result').textContent));
      await fill('#ch-pass', 'ClickHouse!9');
    });

    await check('expected load recommendation against the real endpoint', async () => {
      await fill('#expected-tps', '5000');
      await page.select('#ingest-path', 'kafka');
      await page.select('#sql-profile', 'heavy');
      const recommended = page.waitForResponse((response) => response.url().includes('/api/capacity/recommend'));
      await page.click('#btn-capacity-calc');
      const response = await recommended;
      assert.equal(response.status(), 200);
      const query = new URL(response.url()).searchParams;
      assert.equal(query.get('eps'), '5000');
      assert.equal(query.get('path'), 'kafka');
      assert.equal(query.get('sql_mix'), 'heavy');
      await page.waitForSelector('[data-testid="capacity-table"]');
      const table = await page.$eval('[data-testid="capacity-table"]', (element) => element.textContent);
      for (const row of ['Worker', 'ClickHouse', 'Redpanda', 'Total']) assert.match(table, new RegExp(row));
      assert.equal(/Vector/.test(table), false, 'the Kafka path has no Vector instances');
      await page.click('#btn-capacity-apply');
      const values = {};
      for (const id of ['worker-cpu', 'worker-memory', 'ch-cpu', 'ch-memory', 'vector-cpu', 'storage-size']) values[id] = await page.$eval(`#${id}`, (element) => element.value);
      assert.match(values['worker-cpu'], /^[1-9][0-9]*m?$/);
      assert.match(values['worker-memory'], /^[1-9][0-9]*(Mi|Gi)$/);
      assert.match(values['ch-cpu'], /^[1-9][0-9]*m?$/);
      assert.match(values['ch-memory'], /^[1-9][0-9]*(Mi|Gi)$/);
      assert.equal(values['vector-cpu'], '');
      assert.match(values['storage-size'], /^[1-9][0-9]*(Gi|Ti)$/);
      // The server must accept its own recommendation and carry the expected load into the plan it validates.
      await fill('#admin-pass', 'StrongSetup!9X');
      await fill('#admin-pass-confirm', 'StrongSetup!9X');
      const previewResponse = page.waitForResponse((response) => response.url().endsWith('/api/plan/preview'));
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      const preview = await previewResponse;
      assert.equal(preview.status(), 200, `the server rejected its own recommendation: ${await preview.text()}`);
      const body = JSON.parse(preview.request().postData() || '{}');
      assert.deepEqual(body.capacity, { expected_tps: 5000, ingest_path: 'kafka', sql_profile: 'heavy' });
      assert.equal(body.resources.clickhouse_cpu, values['ch-cpu']);
      assert.equal('vector_cpu' in body.resources, false);
      await page.waitForFunction(() => document.getElementById('card-plan-preview').style.display !== 'none');
      const shown = await page.$eval('#preview-json', (element) => element.textContent);
      assert.match(shown, /"expected_tps": 5000/);
      assert.match(shown, /"sql_profile": "heavy"/);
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
      const previewResponse = page.waitForResponse((response) => response.url().endsWith('/api/plan/preview'));
      await page.$eval('#plan-form', (form) => form.requestSubmit());
      const request = (await previewResponse).request();
      const requestBody = JSON.parse(request.postData() || '{}');
      assert.equal(requestBody.clickhouse.mode, 'existing');
      assert.equal(requestBody.clickhouse.password, 'ClickHouse!9');
      assert.equal(requestBody.clickhouse.endpoint, probeEndpoint);
      assert.deepEqual(requestBody.resources, {
        control_plane_cpu: '500m',
        control_plane_memory: '3Gi',
        worker_cpu: '4',
        worker_memory: '8Gi',
        worker_scratch_size: '50Gi',
        clickhouse_storage_size: '500Gi',
        clickhouse_retention_days: 365,
        metadata_db_storage_size: '50Gi',
      });
      await page.waitForFunction(() => document.getElementById('card-plan-preview').style.display !== 'none');
      const preview = await page.$eval('#preview-json', (element) => element.textContent);
      assert.match(preview, /"mode": "existing"/);
      assert.match(preview, /\*\*\*\*\*\*\*\*/);
      assert.doesNotMatch(preview, /StrongSetup!9X|ClickHouse!9/);
      assert.equal(await page.$eval('#admin-pass', (element) => element.value), '');
    });

    await check('apply progress', async () => {
      await page.click('#btn-apply-plan');
      await page.waitForFunction(() => getComputedStyle(document.getElementById('card-progress')).display !== 'none');
      assert.match(await page.$eval('#progress-step-label', (element) => element.textContent), /INITIALIZING|VALIDATE_ENVIRONMENT|GENERATE_SECRETS/);
      assert.equal(await page.$eval('#progress-bar-fill', (element) => element.parentElement.getAttribute('aria-valuenow') !== null), true);
    });

    await check('refresh and resume', async () => {
      await page.waitForFunction(() => document.getElementById('progress-events').textContent.trim().length > 0, { timeout: 15000 });
      const eventTextBeforeRefresh = await page.$eval('#progress-events', (element) => element.textContent);
      await page.reload({ waitUntil: 'load' });
      await page.waitForFunction(() => getComputedStyle(document.getElementById('card-progress')).display !== 'none');
      const eventTextAfterRefresh = await page.$eval('#progress-events', (element) => element.textContent);
      assert.ok(eventTextAfterRefresh.trim().length > 0);
      assert.ok(eventTextAfterRefresh.includes(eventTextBeforeRefresh.split('\n')[0].trim()), 'refresh dropped the first progress event');
      assert.equal(await page.$eval('#admin-user', (element) => element.value), 'setup-admin');
      assert.equal(await page.$eval('#admin-pass', (element) => element.value), '');
      await page.waitForFunction(() => getComputedStyle(document.getElementById('resume-box')).display !== 'none');
      await page.click('#btn-resume-plan');
      await page.waitForFunction(() => /running|paused|error|Resume requested/i.test(document.getElementById('setup-status').textContent));
    });
  } finally {
    if (browser) {
      if (ownsBrowser) await browser.close();
      else browser.disconnect();
    }
    if (child) child.kill('SIGTERM');
    if (setup) setup.preflightListener.close();
    if (probeFailure.server) probeFailure.server.close();
    if (clickhouseFixture.server) clickhouseFixture.server.close();
  }

  assert.ok(pass.length >= 8, `SETUP-02D requires at least 8 passing scenarios, got ${pass.length}`);
  console.log(`SETUP-02D browser smoke: PASS=${pass.length} FAIL=0 SKIP=0`);
}

main().catch((error) => {
  console.error(`SETUP-02D browser smoke: PASS=${completedPasses} FAIL=1 SKIP=0`);
  console.error(`SETUP-02D browser smoke: FAIL - ${error.message}`);
  process.exitCode = 1;
});
