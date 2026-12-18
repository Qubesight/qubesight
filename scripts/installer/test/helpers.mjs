// Test helpers: a hermetic install directory and wizard server that do not touch real Docker.

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import os from 'node:os';
import tls from 'node:tls';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
export const REPO = path.resolve(HERE, '..', '..', '..');
// Files that exist only in the private tree (marketplace images, release tooling) are not part of the public export: the tests that read them are skipped there (and run in the private tree).
export const MISSING = (...rels) => {
  const gone = rels.filter((r) => !fs.existsSync(path.join(REPO, r)));
  return gone.length ? `not in the public tree: ${gone.join(', ')}` : false;
};
export const PRESENT = (rels) => rels.filter((r) => fs.existsSync(path.join(REPO, r)));
export const FAKE_BIN = path.join(HERE, 'fixtures', 'shim');
const COPY = ['install.sh', 'uninstall.sh', '.env.example', 'docker-compose.yml', 'VERSION', 'pipeline/redpanda/kafka-auth.sh', 'scripts/loadtest/sizing.py', 'cmd/control-plane/internal/capacity/model.json'];

export async function freePort() {
  return new Promise((resolve, reject) => {
    const srv = net.createServer();
    srv.once('error', reject);
    srv.listen(0, '127.0.0.1', () => {
      const { port } = srv.address();
      srv.close(() => resolve(port));
    });
  });
}

export async function freePorts(n) {
  const out = [];
  while (out.length < n) {
    const p = await freePort();
    if (!out.includes(p)) out.push(p);
  }
  return out;
}

// The MinIO S3 port too: the local cold store (default) turns on the minio profile and install.sh checks that this port is free (no Console port since 2.0.141).
const PORT_KEYS = ['UI_PORT', 'API_PORT', 'SYSLOG_PORT', 'KAFKA_PORT', 'SNMP_TRAP_PORT', 'CLICKHOUSE_HTTP_PORT', 'CLICKHOUSE_NATIVE_PORT', 'MINIO_S3_PORT'];

/**
 * Copies only the necessary files from the repository; the fake docker is put at the front of PATH. Because the default ports (3000, 8123 ...) may be
 * taken on the machine the test runs on, the ports in the copied .env.example are replaced with free random ports (these become the wizard's "defaults").
 */
export async function makeSandbox(extraEnv = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-installer-'));
  for (const rel of COPY) {
    const dest = path.join(dir, rel);
    fs.mkdirSync(path.dirname(dest), { recursive: true });
    fs.copyFileSync(path.join(REPO, rel), dest);
  }
  fs.chmodSync(path.join(dir, 'install.sh'), 0o755);
  fs.chmodSync(path.join(dir, 'uninstall.sh'), 0o755);
  const defaultPorts = {};
  const picked = await freePorts(PORT_KEYS.length);
  let example = fs.readFileSync(path.join(dir, '.env.example'), 'utf8');
  PORT_KEYS.forEach((key, i) => {
    defaultPorts[key] = picked[i];
    example = example.replace(new RegExp(`^${key}=.*$`, 'm'), `${key}=${picked[i]}`);
  });
  fs.writeFileSync(path.join(dir, '.env.example'), example);
  const env = {
    ...process.env,
    PATH: `${FAKE_BIN}:${process.env.PATH}`,
    FAKE_DOCKER_STATE: path.join(dir, '.fake-docker'),
    FAKE_DOCKER_DELAY: '0',
    // SSH/display variables inherited from a real session must not affect the server's default address.
    SSH_CONNECTION: '',
    // Embedded model: the fake docker reports 16 GiB/8 cores (above the threshold); it is not turned on by itself on a new install, so that the old tests do not start
    // a 2.5 GB download from the network. install-assistant.test.mjs turns it on itself.
    QS_ASSISTANT_AUTO: '0',
    // Network and disks come from the test rig: install.sh does not connect to the real registry and does not scan the server's disks.
    QS_INSTALL_TESTING: '1',
    // The existing assertions prove the Turkish message path; English mode is covered by installer-language.test.mjs.
    QS_INSTALL_LANG: 'tr',
    // The systemd units and scripts written to the server (qubesight-podman-start, hairpin) stay inside the sandbox; the real /etc and /usr/local are not touched.
    QS_SYSTEMD_DIR: path.join(dir, '.fake-etc-systemd'),
    QS_SBIN_DIR: path.join(dir, '.fake-sbin'),
    QS_TEST_ONLINE: '1',
    QS_TEST_DATADISKS: '',
    // When the wizard listens on the network it must not ask the cloud's metadata service (lib/cloudaddr.mjs; tests exercise it with a fake request).
    QS_INSTALLER_CLOUD_PROBE: '0',
    ...extraEnv,
  };
  return {
    dir,
    env,
    defaultPorts,
    ran: (name) => fs.existsSync(path.join(dir, '.fake-docker', name)),
    calls: () => {
      try {
        return fs.readFileSync(path.join(dir, '.fake-docker', 'calls.log'), 'utf8');
      } catch {
        return '';
      }
    },
    readEnv: () => {
      try {
        return fs.readFileSync(path.join(dir, '.env'), 'utf8');
      } catch {
        return '';
      }
    },
    cleanup: () => fs.rmSync(dir, { recursive: true, force: true }),
  };
}

/** Runs install.sh in the sandbox → { code, stdout, stderr }. */
export function runInstall(sandbox, args, extraEnv = {}, { cwd = sandbox.dir } = {}) {
  return new Promise((resolve) => {
    const child = spawn('bash', [path.join(sandbox.dir, 'install.sh'), ...args], { cwd, env: { ...sandbox.env, ...extraEnv }, stdio: ['ignore', 'pipe', 'pipe'] });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (c) => (stdout += c));
    child.stderr.on('data', (c) => (stderr += c));
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });
}

/** Starts the wizard server as a separate process (--json: the ready line). */
export async function startWizard(sandbox, args = [], extraEnv = {}) {
  const child = spawn(process.execPath, [path.join(HERE, '..', 'server.mjs'), '--json', '--no-open', '--port', '0', '--repo', sandbox.dir, ...args], {
    env: { ...sandbox.env, ...extraEnv },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  let stderr = '';
  let exited = null;
  child.stderr.on('data', (c) => (stderr += c));
  child.on('close', (code, signal) => {
    exited = { code, signal };
  });
  const ready = await new Promise((resolve, reject) => {
    let buf = '';
    const timer = setTimeout(() => reject(new Error(`the wizard did not start: ${stderr}`)), 15000);
    child.stdout.on('data', (c) => {
      buf += c;
      const line = buf.split('\n').find((l) => l.startsWith('{'));
      if (line) {
        clearTimeout(timer);
        resolve(JSON.parse(line));
      }
    });
    child.on('close', () => {
      clearTimeout(timer);
      reject(new Error(`the wizard exited immediately: ${stderr}`));
    });
  });
  const base = `${ready.scheme || 'http'}://127.0.0.1:${ready.port}`;
  // HTTPS: the client is pinned to the wizard's OWN certificate in secrets/tls (it trusts no other certificate); if the file is missing the fingerprint is compared.
  let certPem = '';
  try {
    certPem = fs.readFileSync(path.join(sandbox.dir, 'secrets', 'tls', 'server.crt'), 'utf8');
  } catch {
    /* not persistent */
  }
  const client = new Client(base, { ca: certPem || undefined, fingerprint: ready.fingerprint || '' });
  return {
    child,
    base,
    scheme: ready.scheme || 'http',
    fingerprint: ready.fingerprint || '',
    certPem,
    ready,
    port: ready.port,
    token: ready.token,
    client,
    exited: () => exited,
    waitExit: (ms = 15000) =>
      new Promise((resolve, reject) => {
        if (exited) return resolve(exited);
        const timer = setTimeout(() => reject(new Error('the wizard did not stop')), ms);
        child.on('close', (code, signal) => {
          clearTimeout(timer);
          resolve({ code, signal });
        });
        return undefined;
      }),
    stderr: () => stderr,
    stop: () => {
      if (!exited) child.kill('SIGKILL');
    },
  };
}

/**
 * Makes a single request over http or https. With HTTPS the trust anchor is the given certificate (ca); if none is given verification is off, but the server's
 * fingerprint must equal the expected one at the handshake.
 */
export function httpRequest(urlString, { method = 'GET', headers = {}, body, ca, fingerprint = '', timeout = 30000 } = {}) {
  const u = new URL(urlString);
  const secure = u.protocol === 'https:';
  return new Promise((resolve, reject) => {
    const opts = { method, hostname: u.hostname, port: u.port, path: `${u.pathname}${u.search}`, headers, timeout };
    if (secure) {
      // Authentication is checked against the address connected to, not the Host header in the request (tests may deliberately send a foreign Host header).
      if (ca) Object.assign(opts, { ca, rejectUnauthorized: true, checkServerIdentity: (_host, cert) => tls.checkServerIdentity(u.hostname, cert) });
      else Object.assign(opts, { rejectUnauthorized: false });
      opts.agent = false;
    }
    const req = (secure ? https : http).request(opts, (res) => {
      const chunks = [];
      res.on('data', (c) => chunks.push(c));
      res.on('end', () => {
        const text = Buffer.concat(chunks).toString('utf8');
        resolve({ status: res.statusCode, headers: res.headers, text, tls: secure ? { fingerprint: res.socket.getPeerCertificate().fingerprint256, protocol: res.socket.getProtocol(), alpn: res.socket.alpnProtocol } : null });
      });
    });
    req.on('error', reject);
    req.on('timeout', () => req.destroy(new Error('timeout')));
    if (secure) {
      req.on('socket', (sock) => {
        sock.once('secureConnect', () => {
          const fp = sock.getPeerCertificate().fingerprint256;
          if (fingerprint && fp !== fingerprint) req.destroy(new Error(`the certificate fingerprint differs from the expected one: ${fp}`));
        });
      });
    }
    if (body !== undefined) req.write(body);
    req.end();
  });
}

/** A simple client that carries the cookie + CSRF token. */
export class Client {
  constructor(base, { ca, fingerprint = '' } = {}) {
    this.base = base;
    this.cookie = '';
    this.csrf = '';
    this.ca = ca;
    this.fingerprint = fingerprint;
  }

  async raw(method, p, { body, headers = {}, auth = true } = {}) {
    const h = { ...headers };
    if (auth && this.cookie) h.cookie = this.cookie;
    if (auth && this.csrf && method !== 'GET') h['x-qs-csrf'] = this.csrf;
    if (body !== undefined) h['content-type'] = 'application/json';
    else if (method !== 'GET' && !h['content-type']) h['content-type'] = 'application/json';
    const payload = body === undefined ? (method === 'GET' ? undefined : '{}') : JSON.stringify(body);
    if (payload !== undefined) h['content-length'] = Buffer.byteLength(payload);
    const res = await httpRequest(`${this.base}${p}`, { method, headers: h, body: payload, ca: this.ca, fingerprint: this.fingerprint });
    let json = null;
    try {
      json = JSON.parse(res.text);
    } catch {
      /* not JSON */
    }
    const lower = res.headers;
    return { status: res.status, headers: { get: (k) => { const v = lower[String(k).toLowerCase()]; return Array.isArray(v) ? v.join(', ') : v ?? null; } }, text: res.text, json, tls: res.tls };
  }

  async login(token) {
    const res = await this.raw('POST', '/api/session', { headers: { 'x-setup-token': token }, auth: false });
    if (res.status === 200) {
      const set = res.headers.get('set-cookie') || '';
      this.cookie = set.split(';')[0];
      this.csrf = res.json.csrf;
    }
    return res;
  }

  get(p) {
    return this.raw('GET', p);
  }

  post(p, body) {
    return this.raw('POST', p, { body: body ?? {} });
  }

  async waitPhase(phases, { timeout = 30000, since = 0 } = {}) {
    const want = Array.isArray(phases) ? phases : [phases];
    const deadline = Date.now() + timeout;
    let last;
    while (Date.now() < deadline) {
      last = (await this.get(`/api/install/state?since=${since}`)).json;
      if (last && want.includes(last.phase)) return last;
      await new Promise((r) => setTimeout(r, 100));
    }
    throw new Error(`timed out waiting for phase ${want.join('/')}; last: ${last && last.phase}`);
  }
}

/** A valid option set (all ports are free ports). */
export async function validOptions(overrides = {}) {
  const [ui, api, syslog, kafka, snmp, chHttp, chNative] = await freePorts(7);
  const base = {
    adminUser: 'opsadmin',
    passwordMode: 'generate',
    adminPassword: '',
    publicHost: '10.1.2.3',
    bindPublic: '0.0.0.0',
    timezone: 'Europe/Istanbul',
    ports: { ui, api, syslog, kafka, snmp, clickhouseHttp: chHttp, clickhouseNative: chNative },
    profiles: { restore: false, updater: false, minio: false },
    sizing: { tps: null, ingestPath: 'syslog', sqlProfile: 'simple', apply: true },
    build: true,
  };
  return { ...base, ...overrides, ports: { ...base.ports, ...(overrides.ports || {}) }, profiles: { ...base.profiles, ...(overrides.profiles || {}) }, sizing: { ...base.sizing, ...(overrides.sizing || {}) } };
}
