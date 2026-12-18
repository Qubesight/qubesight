// System check: before the install starts, Docker, memory/disk, ports and the existing install.
// The output is independent of the UI (check ids + parameters); the UI writes the texts in its own language.

import { execFile } from 'node:child_process';
import dgram from 'node:dgram';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';
import { readDefaults, readEnvFile } from './envfile.mjs';
import { localAddresses } from './config.mjs';
import { detectDataDisks } from './datadisk.mjs';

const GIB = 1024 ** 3;
export const MIN_MEMORY_GIB = 6;
// Should the embedded language model (profile: assistant) be on by default on a new install: same threshold as install.sh (QS_ASSISTANT_MIN_MEM = 11 GiB,
// QS_ASSISTANT_MIN_CPUS = 4). Base stack >= 6 GiB + assistant service (limit 6G, ~4 GB with the model loaded); the memory Docker sees falls a little short of the named
// value (a 12 GB VM shows ~11.6 GiB).
export const ASSISTANT_MIN_MEMORY_GIB = 11;
export const ASSISTANT_MIN_CPUS = 4;
export function assistantFits(memBytes, ncpu) {
  return memBytes >= ASSISTANT_MIN_MEMORY_GIB * GIB && ncpu >= ASSISTANT_MIN_CPUS;
}
export const MIN_DISK_GIB = 10;
export const HARD_MIN_DISK_GIB = 2;

/** Dışarıdaki bir komutu zaman aşımıyla çalıştırır; hiçbir zaman reddetmez. */
export function run(cmd, args, { cwd, timeout = 15000, env = process.env } = {}) {
  return new Promise((resolve) => {
    execFile(cmd, args, { cwd, timeout, env, maxBuffer: 4 * 1024 * 1024 }, (error, stdout, stderr) => {
      resolve({
        code: error ? (typeof error.code === 'number' ? error.code : -1) : 0,
        missing: Boolean(error && error.code === 'ENOENT'),
        timedOut: Boolean(error && error.killed),
        stdout: String(stdout || ''),
        stderr: String(stderr || ''),
      });
    });
  });
}

/**
 * bash sürümü: $BASH_VERSION ("4.4.20(1)-release") ya da `bash --version`'ın ilk satırı (dile göre "version"/"sürüm"/"Version" …); yerelden bağımsız
 * olarak ilk sürüm numarası alınır. Bulunamazsa boş.
 */
export function parseBashVersion(text) {
  const first = String(text || '').split('\n').find((l) => l.trim()) || '';
  const m = /(\d+\.\d+(?:\.\d+)?)/.exec(first);
  return m ? m[1] : '';
}

/** Bir TCP/UDP portu boş mu? ("owner": portu tutan biz isek true.) EACCES (ayrıcalıklı port) "bilinmiyor" sayılır ve boş kabul edilir. */
export function checkPort(port, proto = 'tcp') {
  return new Promise((resolve) => {
    if (proto === 'udp') {
      const sock = dgram.createSocket('udp4');
      sock.once('error', (e) => {
        try { sock.close(); } catch { /* kapalı */ }
        resolve(e.code === 'EADDRINUSE' ? { free: false } : { free: true, unknown: e.code === 'EACCES' });
      });
      sock.bind(port, () => sock.close(() => resolve({ free: true })));
      return;
    }
    const srv = net.createServer();
    srv.once('error', (e) => resolve(e.code === 'EADDRINUSE' ? { free: false } : { free: true, unknown: e.code === 'EACCES' }));
    srv.listen(port, '0.0.0.0', () => srv.close(() => resolve({ free: true })));
  });
}

export const PORT_DEFS = [
  { key: 'ui', env: 'UI_PORT', proto: 'tcp' },
  { key: 'api', env: 'API_PORT', proto: 'tcp' },
  { key: 'syslog', env: 'SYSLOG_PORT', proto: 'tcp' },
  { key: 'kafka', env: 'KAFKA_PORT', proto: 'tcp' },
  { key: 'snmp', env: 'SNMP_TRAP_PORT', proto: 'udp' },
  { key: 'clickhouseHttp', env: 'CLICKHOUSE_HTTP_PORT', proto: 'tcp' },
  { key: 'clickhouseNative', env: 'CLICKHOUSE_NATIVE_PORT', proto: 'tcp' },
];

/**
 * ports: { ui: 3000, api: 8085, ... }. installerPort: sihirbazın kendi portu — UI portu buysa çakışma sayılmaz
 * (kurulum bitince sihirbaz portu bırakır ve ön kapı onu alır).
 */
export async function checkPorts(ports, installerPort, own = new Set()) {
  const out = {};
  await Promise.all(
    PORT_DEFS.map(async (def) => {
      const port = ports[def.key];
      if (!Number.isInteger(port)) return;
      if (def.key === 'ui' && port === installerPort) {
        out[def.key] = { port, proto: def.proto, free: true, handover: true };
        return;
      }
      // The port of this install's own running container: not a conflict (on re-run the same service reuses it).
      if (own.has(`${port}/${def.proto}`)) {
        out[def.key] = { port, proto: def.proto, free: true, own: true };
        return;
      }
      out[def.key] = { port, proto: def.proto, ...(await checkPort(port, def.proto)) };
    }),
  );
  return out;
}

/** Dolu portlar için yakındaki boş bir port önerir (statuses[k].suggest). */
export async function suggestFreePorts(statuses, requested) {
  const taken = new Set(Object.values(requested).map(Number));
  for (const st of Object.values(statuses)) {
    if (st.free) continue;
    for (let p = st.port + 1; p <= Math.min(65535, st.port + 200); p++) {
      if (taken.has(p)) continue;
      // eslint-disable-next-line no-await-in-loop
      if ((await checkPort(p, st.proto)).free) {
        st.suggest = p;
        taken.add(p);
        break;
      }
    }
  }
  return statuses;
}

/** Bu depodaki kurulumun (compose projesi) çalışan konteynerlerinin yayınladığı portlar: "port/proto" kümesi. */
export async function ownPorts(repo) {
  const own = new Set();
  if (!fs.existsSync(path.join(repo, '.env'))) return own;
  const r = await run('docker', ['compose', 'ps', '--format', 'json'], { cwd: repo });
  if (r.code !== 0) return own;
  for (const c of parseComposePs(r.stdout)) {
    for (const p of c.Publishers || []) {
      if (p && Number(p.PublishedPort) > 0) own.add(`${Number(p.PublishedPort)}/${String(p.Protocol || 'tcp').toLowerCase()}`);
    }
  }
  return own;
}

function parseComposePs(text) {
  const t = text.trim();
  if (!t) return [];
  try {
    if (t.startsWith('[')) return JSON.parse(t);
    return t.split(/\r?\n/).filter(Boolean).map((l) => JSON.parse(l));
  } catch {
    return [];
  }
}

function dirNotEmpty(dir) {
  try {
    return fs.readdirSync(dir).filter((n) => n !== '.gitkeep').length > 0;
  } catch {
    return false;
  }
}

export async function runPreflight({ repo, installerPort, ports } = {}) {
  const checks = [];
  const add = (id, status, params = {}) => checks.push({ id, status, params });
  const defaults = readDefaults(repo);
  const wantPorts = ports || defaults.ports;

  // 1. Repository files
  const required = ['install.sh', 'docker-compose.yml', '.env.example'];
  const missing = required.filter((f) => !fs.existsSync(path.join(repo, f)));
  if (missing.length) add('files', 'fail', { missing });
  else add('files', 'ok', { dir: repo });

  // 1b. bash (install.sh, which runs the install, is a bash script; on Windows WSL or Git Bash is needed). The version is read from $BASH_VERSION: `bash --version`
  // is localised (in a Turkish locale "GNU bash, sürüm 4.4.20(1)-release": on Oracle Linux 8 the version showed empty).
  const bash = await run('bash', ['-c', 'printf %s "$BASH_VERSION"'], { env: { ...process.env, LC_ALL: 'C', LANG: 'C' } });
  if (bash.missing || bash.code !== 0) add('bash', 'fail', {});
  else add('bash', 'ok', { version: parseBashVersion(bash.stdout) });

  // 2. Docker
  // The server version is read with `docker version`: the same field on Docker Engine and in podman's docker compatibility layer ({{.ServerVersion}}
  // is not in podman). Memory and cores are under {{.Host.*}} in podman.
  let [dockerVersion, dockerMem, dockerCpu, composeVersion] = await Promise.all([
    run('docker', ['version', '--format', '{{.Server.Version}}'], { cwd: repo }),
    run('docker', ['info', '--format', '{{.MemTotal}}'], { cwd: repo }),
    run('docker', ['info', '--format', '{{.NCPU}}'], { cwd: repo }),
    run('docker', ['compose', 'version', '--short'], { cwd: repo }),
  ]);
  if (dockerMem.code !== 0 || dockerCpu.code !== 0) {
    [dockerMem, dockerCpu] = await Promise.all([
      run('docker', ['info', '--format', '{{.Host.MemTotal}}'], { cwd: repo }),
      run('docker', ['info', '--format', '{{.Host.CPUs}}'], { cwd: repo }),
    ]);
  }
  const docker = { version: '', memBytes: 0, ncpu: 0, composeVersion: '' };
  if (dockerVersion.missing) {
    add('docker', 'fail', { reason: 'missing' });
  } else if (dockerVersion.code !== 0) {
    const msg = `${dockerVersion.stderr} ${dockerVersion.stdout}`;
    add('docker', 'fail', { reason: /permission denied/i.test(msg) ? 'permission' : dockerVersion.timedOut ? 'timeout' : 'unreachable', detail: msg.trim().split('\n')[0].slice(0, 240) });
  } else {
    docker.version = dockerVersion.stdout.trim();
    docker.memBytes = Number(dockerMem.stdout.trim()) || 0;
    docker.ncpu = Number(dockerCpu.stdout.trim()) || 0;
    add('docker', 'ok', { version: docker.version });
    if (composeVersion.code !== 0 || !/^v?[2-9]\./.test(composeVersion.stdout.trim())) {
      add('compose', 'fail', {});
    } else {
      docker.composeVersion = composeVersion.stdout.trim();
      add('compose', 'ok', { version: docker.composeVersion });
    }
    if (docker.memBytes > 0) {
      const gib = docker.memBytes / GIB;
      add('memory', gib < MIN_MEMORY_GIB ? 'warn' : 'ok', { gib: Math.round(gib * 10) / 10, min: MIN_MEMORY_GIB });
    }
    if (docker.ncpu > 0) add('cpu', 'ok', { ncpu: docker.ncpu });
  }

  // 2b. Embedded language model: if the server is sufficient, on by default on a new install (QS_ASSISTANT_AUTO=0 -> off; same rule as install.sh).
  const assistant = {
    fits: assistantFits(docker.memBytes, docker.ncpu),
    gib: Math.round((docker.memBytes / GIB) * 10) / 10,
    ncpu: docker.ncpu,
    minGib: ASSISTANT_MIN_MEMORY_GIB,
    minCpu: ASSISTANT_MIN_CPUS,
  };
  if (defaults.profiles.assistant === null) defaults.profiles.assistant = assistant.fits && process.env.QS_ASSISTANT_AUTO !== '0';

  // 3. Disk
  try {
    const st = fs.statfsSync(repo);
    const gib = (st.bavail * st.bsize) / GIB;
    add('disk', gib < HARD_MIN_DISK_GIB ? 'fail' : gib < MIN_DISK_GIB ? 'warn' : 'ok', { gib: Math.round(gib * 10) / 10, min: MIN_DISK_GIB });
  } catch {
    /* statfs yok: atla */
  }

  // 4. Python (for the sizing recommendation)
  const python = await run('python3', ['--version']);
  add('python', python.code === 0 ? 'ok' : 'warn', { version: python.stdout.trim() || python.stderr.trim() });

  // 5. Existing install
  const existing = { envExists: defaults.envExists, running: 0, total: 0, services: [], project: defaults.project, adminBootstrapped: defaults.adminBootstrapped, version: '' };
  if (defaults.envExists && docker.version) {
    const ps = await run('docker', ['compose', 'ps', '--all', '--format', 'json'], { cwd: repo });
    if (ps.code === 0) {
      const entries = parseComposePs(ps.stdout);
      existing.total = entries.length;
      existing.running = entries.filter((e) => String(e.State).toLowerCase() === 'running').length;
      existing.services = entries.map((e) => ({ service: e.Service, state: String(e.State).toLowerCase(), health: e.Health || '' }));
    }
  }
  existing.version = readEnvFile(path.join(repo, '.env')).values.QUBESIGHT_VERSION || '';
  if (existing.running > 0) add('existing', 'info', { running: existing.running, total: existing.total });
  else if (defaults.envExists) add('previous_env', 'info', {});
  else {
    // No .env: new secret values will be generated. Docker volumes left from a previous install (PostgreSQL/MySQL passwords live in the volume) do not match them and the services
    // will not start; the data directories continue with the old data (old schema). Both are told to the user in advance.
    if (docker.version) {
      const vols = await run('docker', ['volume', 'ls', '--filter', `label=com.docker.compose.project=${defaults.project}`, '--format', '{{.Name}}'], { cwd: repo });
      const names = vols.code === 0 ? vols.stdout.split('\n').map((n) => n.trim()).filter(Boolean) : [];
      if (names.length) add('leftover_volumes', 'warn', { project: defaults.project, count: names.length, names: names.slice(0, 4).join(', ') });
    }
    if (dirNotEmpty(path.join(repo, 'clickhouse_data')) || dirNotEmpty(path.join(repo, 'redpanda_data'))) add('leftover_data', 'warn', {});
  }

  // 5b. Data disk and images (offline bundle)
  const envNow = readEnvFile(path.join(repo, '.env')).values;
  const hasData = existing.total > 0 || dirNotEmpty(path.join(repo, 'clickhouse_data')) || dirNotEmpty(path.join(repo, 'redpanda_data'));
  const storage = await detectDataDisks(repo, { current: envNow.QUBESIGHT_DATA_DIR || '', locked: hasData });
  const images = await detectImages(repo, { dockerOk: Boolean(docker.version) });
  if (images.bundle) add('bundle', images.bundleMissing ? 'info' : 'ok', { images: images.bundleImages, missing: images.bundleMissing, model: images.model });
  if (storage.candidates.length && !storage.locked) add('datadisk', 'info', { mount: storage.candidates[0].mount, gib: storage.candidates[0].availGib, installGib: storage.install.availGib });

  // 6. Portlar
  const portStatus = await checkPorts(wantPorts, installerPort, await ownPorts(repo));
  const busy = Object.entries(portStatus).filter(([, p]) => !p.free).map(([key, p]) => ({ key, port: p.port, proto: p.proto }));
  // The ports of an already running install look "in use"; this is not a problem.
  if (busy.length && existing.running === 0) add('ports', 'warn', { busy });
  else add('ports', 'ok', {});

  const host = {
    platform: process.platform,
    arch: process.arch,
    hostname: os.hostname(),
    // The server's time zone (2.0.108): the wizard suggests this (it used to suggest the browser's; Istanbul for a UTC server in us-east-1).
    timezone: hostTimeZone(),
    addresses: localAddresses(),
    user: (() => { try { return os.userInfo().username; } catch { return ''; } })(),
    node: process.version,
  };
  return {
    ok: !checks.some((c) => c.status === 'fail'),
    checks,
    docker,
    host,
    existing,
    defaults,
    ports: portStatus,
    pythonOk: python.code === 0,
    assistant,
    installerPort,
    storage,
    images,
  };
}

/** Bu sunucunun IANA saat dilimi (Node: TZ ya da /etc/localtime); bulunamazsa UTC. */
export function hostTimeZone() {
  try {
    const z = Intl.DateTimeFormat().resolvedOptions().timeZone;
    return z && /^[A-Za-z0-9_/+-]{1,64}$/.test(z) ? z : 'UTC';
  } catch { return 'UTC'; }
}

const PRODUCT_IMAGES = ['control-plane', 'worker', 'ui', 'gateway', 'updater'];

/**
 * Çevrimdışı paket ve hazır imajlar (install.sh ile aynı arama: kurulum dizini, sonra üst dizin; QUBESIGHT_BUNDLE_DIR). Derleme anahtarının
 * varsayılanı buna göre: paket varsa ya da bu sürümün ürün imajları sunucuda hazırsa kapalı (install.sh de hazır imajla derlemez).
 */
export async function detectImages(repo, { dockerOk = true, env = process.env } = {}) {
  const dirs = [env.QUBESIGHT_BUNDLE_DIR, repo, path.dirname(repo)].filter(Boolean);
  let bundleDir = '';
  for (const d of dirs) {
    if (fs.existsSync(path.join(d, 'images', 'IMAGES.txt')) || fs.existsSync(path.join(d, 'models'))) { bundleDir = d; break; }
  }
  const out = { bundle: false, bundleImages: 0, bundleMissing: 0, model: false, version: '', productReady: false, buildDefault: true };
  const envValues = readEnvFile(path.join(repo, '.env')).values;
  try { out.version = (envValues.QUBESIGHT_VERSION || fs.readFileSync(path.join(repo, 'VERSION'), 'utf8')).trim(); } catch { /* VERSION yok */ }
  const present = async (img) => dockerOk && (await run('docker', ['image', 'inspect', img], { cwd: repo, timeout: 10000 })).code === 0;
  if (bundleDir) {
    // install.sh uses a single models/*.gguf (an older bundle, or a file the customer put there) as if --assistant-model was given.
    try { out.model = fs.readdirSync(path.join(bundleDir, 'models')).filter((f) => /\.gguf$/i.test(f)).length === 1; } catch { out.model = false; }
    const list = path.join(bundleDir, 'images', 'IMAGES.txt');
    if (fs.existsSync(list)) {
      out.bundle = true;
      const refs = fs.readFileSync(list, 'utf8').split('\n').map((l) => l.trim().split(/\s+/)[0]).filter((r) => r && !r.startsWith('#'));
      out.bundleImages = refs.length;
      const have = await Promise.all(refs.map(present));
      out.bundleMissing = have.filter((h) => !h).length;
    }
  }
  if (out.version && /^[A-Za-z0-9._-]+$/.test(out.version)) {
    const have = await Promise.all(PRODUCT_IMAGES.map((n) => present(`qubesight/${n}:${out.version}`)));
    out.productReady = have.every(Boolean);
  }
  out.buildDefault = !(out.bundle || out.productReady);
  return out;
}

/** Node.js'in desteklenen en eski ana sürümü (daha eskisi güvenlik güncellemesi almıyor). */
export const MIN_NODE_MAJOR = 20;

/**
 * Sihirbaz açılmadan önce zorunlu ön koşullar: Docker Engine kurulu ve erişilebilir, Docker Compose v2 eklentisi var. Eksik her koşul için
 * { id, tr, en } döner (boş dizi = tamam). Ayrıntılı sistem kontrolü (bellek, disk, port) sihirbazın kendi adımında yapılır.
 */
export async function engineRequirements({ cwd, env = process.env } = {}) {
  const problems = [];
  const install = 'https://docs.docker.com/engine/install/';
  // Plain `docker info` (same as install.sh): works on Docker Engine and in podman's docker compatibility layer.
  const info = await run('docker', ['info'], { cwd, env, timeout: 20000 });
  if (info.missing) {
    problems.push({
      id: 'docker-missing',
      tr: `Docker Engine kurulu değil. Kurulum: ${install} (Ubuntu: sudo apt-get install docker-ce docker-ce-cli containerd.io docker-compose-plugin)`,
      en: `Docker Engine is not installed. Install it: ${install} (Ubuntu: sudo apt-get install docker-ce docker-ce-cli containerd.io docker-compose-plugin)`,
    });
    return problems;
  }
  if (info.code !== 0) {
    const msg = `${info.stderr} ${info.stdout}`;
    if (/permission denied/i.test(msg)) {
      problems.push({
        id: 'docker-permission',
        tr: 'Bu kullanıcının Docker\'a erişim yetkisi yok. Kullanıcıyı docker grubuna ekleyip oturumu yeniden açın: sudo usermod -aG docker $USER (ya da sudo npm run setup)',
        en: 'This user may not use Docker. Add it to the docker group and log in again: sudo usermod -aG docker $USER (or run sudo npm run setup)',
      });
    } else {
      problems.push({
        id: 'docker-unreachable',
        tr: `Docker Engine çalışmıyor ya da yanıt vermiyor (sudo systemctl start docker). Ayrıntı: ${msg.trim().split('\n')[0].slice(0, 200)}`,
        en: `Docker Engine is not running or does not answer (sudo systemctl start docker). Detail: ${msg.trim().split('\n')[0].slice(0, 200)}`,
      });
    }
  }
  const compose = await run('docker', ['compose', 'version', '--short'], { cwd, env, timeout: 20000 });
  if (compose.code !== 0 || !/^v?[2-9]\./.test(compose.stdout.trim())) {
    problems.push({
      id: 'compose-missing',
      tr: 'Docker Compose v2 eklentisi yok (\'docker compose version\' çalışmalı). Ubuntu: sudo apt-get install docker-compose-plugin',
      en: 'The Docker Compose v2 plugin is missing (\'docker compose version\' must work). Ubuntu: sudo apt-get install docker-compose-plugin',
    });
  }
  return problems;
}
