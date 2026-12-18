// Command-line options and environment. Used like `npm run setup -- --port 3100 --no-open`.

import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));
export const INSTALLER_DIR = path.resolve(HERE, '..');
export const DEFAULT_REPO = path.resolve(INSTALLER_DIR, '..', '..');
export const DEFAULT_PORT = 3000;
/** Varsayılan port doluysa denenecek en son port (kullanıcı --port vermediyse). */
export const FALLBACK_PORT_LAST = 3010;

export const HELP = {
  tr: `QubeSight kurulum sihirbazı (tarayıcıdan kurulum)

Kullanım: npm run setup -- [seçenekler]      (ya da ./install.sh --web)

  --port N          Dinlenecek port (varsayılan 3000; doluysa 3001-3010 denenir)
  --host ADRES      Dinlenecek adres. Varsayılan: bu makinede tarayıcı varsa 127.0.0.1, SSH/başsız sunucuda 0.0.0.0 (ağdan erişim)
  --local-only      Her durumda yalnızca 127.0.0.1 (uzak sunucuda SSH tüneli kullanın)
  --allow-host AD   Ek olarak kabul edilecek Host adı (ters vekil/tünel adı; tekrarlanabilir)
  --public-host AD  Sunucuya dışarıdan ulaşılan adres (NAT/bulut genel IP'si ya da DNS adı; tekrarlanabilir): kabul edilir, bağlantısı yazılır ve
                    sertifikaya eklenir. AWS/Azure/Google Cloud'da genel IPv4 adresi kendiliğinden bulunur
  --no-open         Tarayıcıyı otomatik açma
  --http            HTTPS yerine düz HTTP (yalnızca 127.0.0.1 ile; otomasyon ve testler için). Varsayılan HTTPS'tir: kendinden imzalı sertifika
                    secrets/tls içinde saklanır ve kurulum bitince ürünün ön kapısı aynı sertifikayı kullanır
  --lang tr|en      Terminal iletileri ve sihirbazın başlangıç dili
  --repo DIZIN      Kurulacak depo dizini (varsayılan: bu depo)
  --skip-engine-check  Açılıştaki ön koşul kontrolünü (Docker Engine + Compose v2) atla; sihirbazın sistem kontrolü yine çalışır
  -h, --help        Bu yardım
`,
  en: `QubeSight setup wizard (install from the browser)

Usage: npm run setup -- [options]      (or ./install.sh --web)

  --port N          Port to listen on (default 3000; 3001-3010 are tried if it is busy)
  --host ADDRESS    Address to listen on. Default: 127.0.0.1 when this machine has a browser, 0.0.0.0 on an SSH / headless server (reachable over the network)
  --local-only      Always 127.0.0.1 only (use an SSH tunnel on a remote server)
  --allow-host NAME Additional Host name to accept (reverse proxy / tunnel name; repeatable)
  --public-host ADDR Address this server is reached at from outside (NAT / cloud public IP or DNS name; repeatable): accepted, printed as a link
                    and added to the certificate. On AWS/Azure/Google Cloud the public IPv4 address is detected automatically
  --no-open         Do not open the browser automatically
  --http            Plain HTTP instead of HTTPS (only with 127.0.0.1; for automation and tests). The default is HTTPS: the self-signed certificate is
                    kept in secrets/tls and the product's gateway uses the same certificate once the installation is done
  --lang tr|en      Terminal messages and initial language of the wizard
  --repo DIR        Repository directory to install (default: this repository)
  --skip-engine-check  Skip the start-up prerequisite check (Docker Engine + Compose v2); the wizard's system check still runs
  -h, --help        This help
`,
};

export function parseArgs(argv, env = process.env) {
  const opts = {
    port: null, // null: 3000, the next free port if taken
    host: null,
    localOnly: false,
    skipEngineCheck: false,
    allowHosts: [],
    publicHosts: [], // --public-host: addresses reachable from outside (NAT/cloud)
    open: true,
    http: false, // plain HTTP (loopback only)
    json: false, // machine mode: writes a single JSON line when ready (tests)
    lang: /^tr/i.test(env.LC_ALL || env.LC_MESSAGES || env.LANG || '') ? 'tr' : 'en',
    repo: DEFAULT_REPO,
    installScript: null,
    help: false,
    unknown: [],
  };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    const next = () => {
      if (i + 1 >= argv.length) throw new Error(`${a} bir değer ister / requires a value`);
      return argv[++i];
    };
    switch (a) {
      case '--port': {
        const n = Number(next());
        if (!Number.isInteger(n) || n < 0 || n > 65535) throw new Error('--port 0-65535 arasında olmalı / must be between 0 and 65535 (0: sistem seçer)');
        opts.port = n;
        break;
      }
      case '--host': opts.host = next(); break;
      case '--local-only': opts.localOnly = true; break;
      case '--allow-host': opts.allowHosts.push(next().toLowerCase()); break;
      case '--public-host': {
        const v = next().trim().toLowerCase().replace(/^\[|\]$/g, '');
        if (!/^[a-z0-9]([a-z0-9.:-]{0,251}[a-z0-9])?$/.test(v)) throw new Error('--public-host bir ad ya da IP adresi olmalı / must be a host name or IP address');
        opts.publicHosts.push(v);
        break;
      }
      case '--no-open': opts.open = false; break;
      case '--skip-engine-check': opts.skipEngineCheck = true; break;
      case '--http': opts.http = true; break;
      case '--json': opts.json = true; break;
      case '--lang': { const v = next(); if (v !== 'tr' && v !== 'en') throw new Error('--lang tr ya da en olmalı / must be tr or en'); opts.lang = v; break; }
      case '--repo': opts.repo = path.resolve(next()); break;
      case '--install-script': opts.installScript = path.resolve(next()); break; // tests only
      case '-h': case '--help': opts.help = true; break;
      default: opts.unknown.push(a);
    }
  }
  if (!opts.installScript) opts.installScript = path.join(opts.repo, 'install.sh');
  return opts;
}

/** Ortam: bu makinede grafik tarayıcı açılabilir mi? SSH oturumu ya da ekransız Linux = hayır. */
export function localDesktopAvailable(env = process.env, platform = process.platform) {
  if (env.SSH_CONNECTION || env.SSH_CLIENT || env.SSH_TTY) return false;
  if (platform === 'darwin') return true;
  if (platform === 'linux') return Boolean(env.DISPLAY || env.WAYLAND_DISPLAY);
  return false;
}

/** Bu makinenin dış (loopback olmayan) IPv4 adresleri; varsayılan rotanın arayüzü önce gelir. */
// Container and virtual machine bridges (podman/CNI, Docker, libvirt, Kubernetes network plugins): their addresses are reachable only from inside this server;
// showing them as links would mislead the user (e.g. the podman networks cni-podman1..3 of an earlier install attempt).
const BRIDGE_IFACE = /^(cni-podman\d*|podman\d*|cni\d*|docker\d*|br-[0-9a-f]+|veth|virbr\d*|lxcbr\d*|lxdbr\d*|flannel|cali|vxlan|weave|kube-)/;

export function isBridgeInterface(name) {
  return BRIDGE_IFACE.test(String(name || ''));
}

export function localAddresses(interfaces = os.networkInterfaces()) {
  const out = [];
  for (const [name, list] of Object.entries(interfaces)) {
    if (isBridgeInterface(name)) continue;
    for (const a of list || []) {
      if (a.family === 'IPv4' && !a.internal) out.push({ name, address: a.address });
    }
  }
  const preferred = ['en0', 'eth0', 'ens3', 'ens160', 'enp0s3'];
  out.sort((x, y) => {
    const px = preferred.indexOf(x.name);
    const py = preferred.indexOf(y.name);
    return (px < 0 ? 99 : px) - (py < 0 ? 99 : py);
  });
  return out;
}

export function readVersion(repo) {
  try {
    return fs.readFileSync(path.join(repo, 'VERSION'), 'utf8').trim();
  } catch {
    return '';
  }
}
