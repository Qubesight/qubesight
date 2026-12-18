#!/usr/bin/env node
// QubeSight installation wizard: does the install from the browser instead of the terminal.
//
//   npm run setup          (ya da ./install.sh --web)
//
// This process only serves the UI and drives install.sh (the install itself is done there); it has zero dependencies (Node >= 20).
// The security model is in lib/security.mjs: single-use token (in the URL fragment), HttpOnly/SameSite=Strict session cookie, CSRF header, Host check,
// pinning to the client address. When the install finishes the front door (gateway) takes over this port and the process exits.
//
// Transport: HTTPS (self-signed, persistent certificate: secrets/tls; lib/tls.mjs). A plain-HTTP request to the same port is redirected to https: the listener looks at the first byte
// (0x16 = TLS handshake). The front door imports the same certificate, so the browser warning does not reappear when moving from the wizard to the product.

import http from 'node:http';
import https from 'node:https';
import net from 'node:net';
import { spawn } from 'node:child_process';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { DEFAULT_PORT, FALLBACK_PORT_LAST, HELP, INSTALLER_DIR, localAddresses, localDesktopAvailable, parseArgs, readVersion } from './lib/config.mjs';
import { readDefaults } from './lib/envfile.mjs';
import { checkRecoverInput, checkBackupSftpInput } from './lib/validate.mjs';
import { readJson, sendJson, sendText, serveStatic, securityHeaders } from './lib/http.mjs';
import { MIN_NODE_MAJOR, checkPorts, engineRequirements, ownPorts, runPreflight, suggestFreePorts } from './lib/preflight.mjs';
import { InstallRunner } from './lib/runner.mjs';
import { createSecurity, hostnameOf } from './lib/security.mjs';
import { computeSizing } from './lib/sizing.mjs';
import { ensureImageFromBundle } from './lib/bundleimage.mjs';
import { defaultHosts, ensureCertificate, prepareDirs, tlsDir } from './lib/tls.mjs';
import { detectCloudPublicAddresses } from './lib/cloudaddr.mjs';
import { generatePassword, validateOptions } from './lib/validate.mjs';

const WEB_DIR = path.join(INSTALLER_DIR, 'web');
const IDLE_EXIT_MS = Number(process.env.QS_INSTALLER_IDLE_MS) || 60 * 60 * 1000; // only tests change this
const IDLE_CHECK_MS = Number(process.env.QS_INSTALLER_IDLE_CHECK_MS) || 30000;

const isLoopback = (host) => host === '127.0.0.1' || host === '::1' || host === 'localhost';

export function createInstaller(options, io = { out: (s) => process.stdout.write(s), err: (s) => process.stderr.write(s) }) {
  const { repo } = options;
  const security = createSecurity({ allowedHosts: [] });
  const tlsInfo = options.tls || null; // { certPem, keyPem, fingerprint, source, persisted, note } or null (plain HTTP)
  const runner = new InstallRunner({ repo, installScript: options.installScript, logFile: options.logFile ?? path.join(repo, 'install.log'), lang: options.lang });
  const state = { host: '127.0.0.1', port: 0, listening: false, closing: false, inflight: 0 };

  const refreshAllowedHosts = () => {
    // This machine's names/addresses, --allow-host, --public-host and the public IPv4 address read from the cloud's metadata service (NAT: not
    // visible in the interface). Every other Host gets 421 (DNS rebinding protection).
    const names = ['localhost', '127.0.0.1', '[::1]', os.hostname().toLowerCase(), ...options.allowHosts, ...(options.publicHosts || []), ...(options.cloudAddresses || []).map((a) => a.address)];
    for (const a of localAddresses()) names.push(a.address);
    security.addAllowedHosts(names);
  };
  refreshAllowedHosts();

  const hostOk = (hostHeader) => {
    if (security.hostAllowed(hostHeader)) return true;
    refreshAllowedHosts(); // network interfaces may have changed since
    return security.hostAllowed(hostHeader);
  };

  const info = () => ({
    version: readVersion(repo),
    repo,
    hostname: os.hostname(),
    installerPort: state.port,
    remote: !isLoopback(state.host),
    lang: options.lang,
    tls: tlsInfo ? { fingerprint: tlsInfo.fingerprint, source: tlsInfo.source, persisted: tlsInfo.persisted, note: tlsInfo.note || '' } : null,
  });

  async function route(req, res) {
    if (!hostOk(req.headers.host)) return sendText(res, 421, 'Misdirected Request');
    const url = new URL(req.url, 'http://installer.local');
    if (url.searchParams.has('token')) return sendText(res, 400, 'bootstrap token must not be supplied in the URL');
    const p = url.pathname;
    const method = req.method;

    // --- open endpoints
    if (method === 'GET' && p === '/healthz') return sendJson(res, 200, { status: 'ok', installer: true });
    if (method === 'GET' && (p === '/' || p === '/index.html')) return serveStatic(res, WEB_DIR, 'index.html') || sendText(res, 500, 'index.html bulunamadı');
    if (method === 'GET' && p.startsWith('/web/')) return serveStatic(res, WEB_DIR, p.slice('/web/'.length)) || sendText(res, 404, 'not found');

    if (p === '/api/session' && method === 'POST') {
      const presented = String(req.headers['x-setup-token'] || '').trim();
      const out = security.exchange(presented, req.socket.remoteAddress, Boolean(req.socket.encrypted));
      if (!out.ok) return sendJson(res, out.status, { error: out.error });
      return sendJson(res, 200, { csrf: out.csrf, expiresAt: out.expiresAt, info: info() }, { 'Set-Cookie': out.cookie });
    }

    // --- oturum gerektirenler
    if (!p.startsWith('/api/')) return sendText(res, 404, 'not found');
    const auth = security.authenticate(req);
    if (!auth.ok) return sendJson(res, auth.status, { error: auth.error, tokenState: security.hasSession() ? undefined : security.tokenState() });
    if (method === 'POST' && !security.csrfOk(req)) return sendJson(res, 403, { error: 'csrf_invalid' });

    if (p === '/api/session' && method === 'GET') return sendJson(res, 200, { csrf: auth.csrf, expiresAt: auth.expiresAt, info: info() });

    if (p === '/api/preflight' && method === 'GET') {
      const result = await runPreflight({ repo, installerPort: state.port });
      return sendJson(res, 200, result);
    }

    if (p === '/api/ports/check' && method === 'POST') {
      const body = await readJson(req);
      const ports = {};
      for (const [k, v] of Object.entries(body.ports || {})) if (Number.isInteger(Number(v))) ports[k] = Number(v);
      return sendJson(res, 200, { ports: await suggestFreePorts(await checkPorts(ports, state.port, await ownPorts(repo)), ports) });
    }

    // SSH host key fingerprints of the vault server (the user compares them on the server's console and approves).
    if (p === '/api/vault/hostkey' && method === 'POST') {
      const body = await readJson(req);
      const host = String(body.host || '').trim();
      const port = Number(body.port || 22);
      if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test(host) || !Number.isInteger(port) || port < 1 || port > 65535) return sendJson(res, 400, { error: 'invalid' });
      return sendJson(res, 200, { keys: await scanHostKeys(host, port) });
    }

    // Test the SSH password for the vault server BEFORE the install (with the control-plane image in the bundle; writes nothing). The password is passed only through an environment
    // variable: it does not show up on the command line or in the log.
    if (p === '/api/vault/check' && method === 'POST') {
      const body = await readJson(req);
      const host = String(body.host || '').trim();
      const port = Number(body.port || 22);
      const user = String(body.user || 'root').trim();
      const hostKey = String(body.hostKey || '').trim();
      const password = typeof body.password === 'string' ? body.password : '';
      if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test(host) || !Number.isInteger(port) || port < 1 || port > 65535 ||
        !/^[a-z_][a-z0-9_-]{0,31}$/.test(user) || !/^SHA256:[A-Za-z0-9+/]{43}$/.test(hostKey) || !password || password.length > 256) return sendJson(res, 400, { error: 'invalid' });
      return sendJson(res, 200, await checkVaultSSH(`qubesight/control-plane:${readVersion(repo) || '2.0.0'}`, host, port, user, hostKey, password, repo));
    }

    // Restore from backup: the backup location, the latest settings backup and the backup password are tested BEFORE the install (control-plane -disaster-restore --check;
    // nothing is written, no secret is printed). Secret values are passed only through environment variables. --describe: the backup is read end to end; the response also
    // carries this server's place in the cluster (addresses --host-addrs), the install settings in the backup, the source version and the schema (the wizard fills the Network and
    // Components steps with these or skips them on restore into the cluster; a backup with a newer schema is reported before the install).
    if (p === '/api/recover/check' && method === 'POST') {
      const { value: r, errors } = checkRecoverInput(await readJson(req));
      if (Object.keys(errors).length) return sendJson(res, 400, { error: 'invalid', fields: errors });
      const hostAddrs = localAddresses().map((a) => a.address).filter((a) => /^\d{1,3}(\.\d{1,3}){3}$/.test(a));
      const args = ['-disaster-restore', '--check', '--describe', '--host-addrs', hostAddrs.join(' '), '--source', r.source];
      if (r.source === 'minio') {
        args.push('--endpoint', r.endpoint, '--bucket', r.bucket);
        if (r.secure) args.push('--secure');
      } else args.push('--sftp-host', r.sftpHost, '--sftp-port', String(r.sftpPort), '--sftp-user', r.sftpUser, '--sftp-path', r.sftpPath, '--sftp-host-key', r.sftpHostKey);
      const env = { QUBESIGHT_BACKUP_PASSPHRASE: r.passphrase, QS_RESTORE_S3_ACCESS_KEY: r.accessKey || '', QS_RESTORE_S3_SECRET_KEY: r.secretKey || '', QS_RESTORE_SFTP_PASSWORD: r.sftpPassword || '' };
      return sendJson(res, 200, await runCPCheck(`qubesight/control-plane:${readVersion(repo) || '2.0.0'}`, args, env, 200000, repo));
    }

    // SFTP backup location: the connection and server key are tested BEFORE the install (control-plane -disaster-restore --check; nothing is written).
    // No backup in the directory (no_backup) or backups of another password (passphrase) show that the connection was established.
    if (p === '/api/backup/sftp/check' && method === 'POST') {
      const { value: b, errors } = checkBackupSftpInput(await readJson(req));
      if (Object.keys(errors).length) return sendJson(res, 400, { error: 'invalid', fields: errors });
      const args = ['-disaster-restore', '--check', '--source', 'sftp', '--sftp-host', b.sftpHost, '--sftp-port', String(b.sftpPort), '--sftp-user', b.sftpUser,
        '--sftp-path', b.sftpPath, '--sftp-host-key', b.sftpHostKey];
      const out = await runCPCheck(`qubesight/control-plane:${readVersion(repo) || '2.0.0'}`, args, { QS_RESTORE_SFTP_PASSWORD: b.sftpPassword }, 90000, repo);
      const reached = out.ok || out.code === 'no_backup' || out.code === 'passphrase';
      return sendJson(res, 200, { ok: reached, code: reached ? (out.ok || out.code === 'passphrase' ? 'has_backups' : 'empty') : out.code, message: out.message || '', fingerprint: out.fingerprint || '' });
    }

    if (p === '/api/sizing' && method === 'GET') {
      const out = await computeSizing(repo, { eps: Number(url.searchParams.get('eps')), path: url.searchParams.get('path') || 'syslog', mix: url.searchParams.get('mix') || 'simple' });
      return sendJson(res, out.error ? 400 : 200, out);
    }

    if (p === '/api/install/state' && method === 'GET') {
      const since = Number(url.searchParams.get('since')) || 0;
      return sendJson(res, 200, { ...runner.snapshot(since), installerPort: state.port });
    }

    if (p === '/api/install/start' && method === 'POST') {
      if (runner.running) return sendJson(res, 409, { error: 'already_running' });
      const body = await readJson(req);
      const defaults = readDefaults(repo);
      const checked = validateOptions(body, { existingAdmin: defaults.adminBootstrapped, existingColdMode: defaults.cold.mode });
      if (!checked.ok) return sendJson(res, 400, { error: 'invalid_options', errors: checked.errors });
      const value = checked.value;
      const ports = await checkPorts(value.ports, state.port, await ownPorts(repo));
      const busy = Object.entries(ports).filter(([, st]) => !st.free).map(([key, st]) => ({ key, port: st.port, proto: st.proto }));
      const pre = await runPreflight({ repo, installerPort: state.port, ports: value.ports });
      const wasRunning = pre.existing.running > 0;
      if (busy.length && !wasRunning) return sendJson(res, 409, { error: 'ports_busy', busy });
      // The data directory is chosen only on a first install: if a different directory is requested on an installed system (one that has data) the install does not start (install.sh stops too).
      // An empty choice means "as is" (no flag goes to install.sh, the saved directory is kept).
      if (pre.storage && pre.storage.locked && value.dataDir && value.dataDir !== (pre.storage.current || '')) {
        return sendJson(res, 400, { error: 'invalid_options', errors: [{ field: 'dataDir', code: 'data_dir_locked' }] });
      }
      const deferGateway = value.ports.ui === state.port;
      let password = '';
      // A temporary password is also generated on restore (install.sh wants a password for the first start in the new .env; if it generated one itself it would print it in the summary).
      // It is not shown and is masked in the log: the restored database brings its users and passwords.
      if (value.passwordMode === 'generate' || value.passwordMode === 'recover') password = generatePassword();
      else if (value.passwordMode === 'custom') password = value.adminPassword;
      // The name the wizard is reached with (IP or DNS name) is also added to the front-door certificate: the product will be opened with the same address. The front door always adds loopback names anyway.
      const reqHost = hostnameOf(req.headers.host).replace(/^\[|\]$/g, '');
      const tlsExtraHosts = ['localhost', '127.0.0.1', '::1', ''].includes(reqHost) ? [] : [reqHost];
      value.bundle = Boolean(pre.images && pre.images.bundle); // offline bundle: the "loading images" stage is shown
      runner.start(value, { deferGateway, password, tlsExtraHosts });
      return sendJson(res, 202, { ...runner.snapshot(0), installerPort: state.port });
    }

    // The operator's answer to the approval the install is waiting for (the product SSH key in the backup; lib/runner.mjs answer). fingerprint is the fingerprint
    // shown on screen; install.sh adds the key only if it equals the fingerprint it read itself.
    if (p === '/api/install/confirm' && method === 'POST') {
      const body = await readJson(req);
      const fingerprint = typeof body.fingerprint === 'string' ? body.fingerprint : '';
      if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test(fingerprint) || typeof body.accept !== 'boolean') return sendJson(res, 400, { error: 'invalid' });
      const out = runner.answer(fingerprint, body.accept);
      return sendJson(res, out.ok ? 200 : 409, out.ok ? { ok: true } : { error: out.error });
    }

    if (p === '/api/install/cancel' && method === 'POST') {
      return sendJson(res, runner.cancel() ? 202 : 409, { cancelled: runner.cancelRequested });
    }

    if (p === '/api/handover' && method === 'POST') {
      const s = runner.state;
      const handing = s.handover && (s.handover.phase === 'starting' || s.handover.phase === 'releasing' || s.handover.phase === 'done');
      if (s.phase !== 'succeeded' || !s.deferGateway || handing) return sendJson(res, 409, { error: 'handover_not_available' });
      runner.state.handover = { phase: 'releasing', error: null }; // to reject a second request immediately
      sendJson(res, 202, { status: 'handing_over', port: state.port });
      setTimeout(() => void handover(), 300);
      return undefined;
    }

    if (p === '/api/finish' && method === 'POST') {
      const s = runner.state;
      // If the front door was deferred the handover must be done first: otherwise the product would be left without a UI.
      if (s.phase !== 'succeeded' || (s.deferGateway && !(s.handover && s.handover.phase === 'done'))) return sendJson(res, 409, { error: 'not_finished' });
      sendJson(res, 200, { status: 'closing' });
      setTimeout(() => process.exit(0), 400);
      return undefined;
    }

    return sendJson(res, 404, { error: 'not_found' });
  }

  const handle = (req, res) => {
    // Requests in progress count as "activity" (so that idle shutdown does not cut them); when finished the session counts as "just seen" again.
    state.inflight += 1;
    res.on('close', () => {
      state.inflight -= 1;
      security.touch();
    });
    route(req, res).catch((e) => {
      const status = e && e.status ? e.status : 500;
      if (res.headersSent) return res.end();
      sendJson(res, status, { error: status === 500 ? 'internal_error' : e.message });
      if (status === 500) io.err(`[kurulum sihirbazı] ${e && e.stack ? e.stack : e}\n`);
    });
  };

  // A plain-HTTP request only gets the health probe answered; the rest is redirected to the same address over https (307: method preserved, not cached).
  const redirect = (req, res) => {
    if (!hostOk(req.headers.host)) return sendText(res, 421, 'Misdirected Request');
    if (req.method === 'GET' && req.url === '/healthz') return sendJson(res, 200, { status: 'ok', installer: true });
    const hostHeader = String(req.headers.host || '');
    if (!/^[A-Za-z0-9._:\-[\]]{1,255}$/.test(hostHeader) || !String(req.url || '').startsWith('/')) return sendText(res, 400, 'Bad Request');
    res.writeHead(307, { Location: `https://${hostHeader}${req.url}`, 'Cache-Control': 'no-store' });
    return res.end();
  };

  const front = createFront({ tls: tlsInfo, handle, redirect });
  const server = front.server;

  const listen = (port, host) =>
    new Promise((resolve, reject) => {
      const onError = (e) => reject(e);
      server.once('error', onError);
      server.listen(port, host, () => {
        server.off('error', onError);
        state.port = server.address().port;
        state.host = host;
        state.listening = true;
        resolve();
      });
    });

  const closeListener = () =>
    new Promise((resolve) => {
      state.listening = false;
      server.close(() => resolve());
      front.closeAllConnections();
    });

  async function handover() {
    await closeListener();
    const result = await runner.startGateway();
    if (result.ok) {
      io.out(`\n${options.lang === 'tr' ? 'QubeSight hazır' : 'QubeSight is ready'}: ${(runner.state.result || {}).ui_url || ''}\n`);
      setTimeout(() => process.exit(0), 800);
      return;
    }
    // The front door did not start: the wizard takes the port back; the page shows the error and can retry.
    try {
      await listen(state.port, state.host);
    } catch (e) {
      io.err(`${options.lang === 'tr' ? 'Sihirbaz portu geri alınamadı' : 'Could not re-bind the wizard port'}: ${e.message}\n${options.lang === 'tr' ? 'Ön kapıyı elle başlatın: ./install.sh --start-gateway' : 'Start the gateway manually: ./install.sh --start-gateway'}\n`);
    }
  }

  return { server, security, runner, state, listen, closeListener, handover, info, options };
}

const SNIFF_MS = Number(process.env.QS_INSTALLER_SNIFF_MS) || 10000; // only tests change this

/**
 * Dinleyici: tls verilmişse ilk bayta bakarak TLS el sıkışmasını (0x16) https sunucusuna, geri kalanı düz HTTP yönlendiricisine verir; verilmemişse düz HTTP.
 * Dönen server, net.Server (listen/close/address) gibi kullanılır; closeAllConnections iç sunucuları ve ilk baytı bekleyen soketleri kapatır.
 */
export function createFront({ tls, handle, redirect }) {
  const configure = (srv) => {
    srv.headersTimeout = 20000;
    srv.requestTimeout = 60000;
    return srv;
  };
  if (!tls) {
    const plain = configure(http.createServer(handle));
    return { server: plain, closeAllConnections: () => { if (typeof plain.closeAllConnections === 'function') plain.closeAllConnections(); } };
  }
  const secure = configure(https.createServer({ key: tls.keyPem, cert: tls.certPem, minVersion: 'TLSv1.2', ALPNProtocols: ['http/1.1'] }, handle));
  const plain = configure(http.createServer(redirect));
  secure.on('tlsClientError', () => {}); // if the user gives up at the browser's certificate warning the handshake stays half-done: not an error
  // The inner servers never call listen() (we hand them sockets); Node sets up connection tracking and the headersTimeout/requestTimeout check on the 'listening' event.
  for (const srv of [secure, plain]) srv.emit('listening');
  const sockets = new Set(); // all sockets accepted by the front listener: on close all are ended (server.close waits until all finish)
  const server = net.createServer({ pauseOnConnect: true }, (socket) => {
    sockets.add(socket);
    socket.once('close', () => sockets.delete(socket));
    socket.on('error', () => {}); // when the inner server takes over it adds its own listener
    socket.setTimeout(SNIFF_MS, () => socket.destroy());
    socket.once('data', (buf) => {
      socket.pause();
      socket.setTimeout(0);
      socket.unshift(buf);
      (buf[0] === 0x16 ? secure : plain).emit('connection', socket);
      process.nextTick(() => socket.resume());
    });
    socket.resume();
  });
  return {
    server,
    closeAllConnections: () => {
      for (const srv of [secure, plain]) if (typeof srv.closeAllConnections === 'function') srv.closeAllConnections();
      for (const sock of sockets) sock.destroy();
      sockets.clear();
    },
  };
}

/** Başlangıçta dinlenecek adres: açıkça verilmediyse bu makinede tarayıcı varsa yalnızca loopback, SSH/başsız sunucuda ağ. */
export function chooseHost(options, env = process.env, platform = process.platform) {
  if (options.host) return options.host;
  if (options.localOnly) return '127.0.0.1';
  return localDesktopAvailable(env, platform) ? '127.0.0.1' : '0.0.0.0';
}

async function listenWithFallback(app, options, host) {
  if (options.port !== null) {
    await app.listen(options.port, host);
    return false;
  }
  for (let port = DEFAULT_PORT; port <= FALLBACK_PORT_LAST; port++) {
    try {
      await app.listen(port, host);
      return port !== DEFAULT_PORT;
    } catch (e) {
      if (e.code !== 'EADDRINUSE') throw e;
    }
  }
  throw Object.assign(new Error('EADDRINUSE'), { code: 'EADDRINUSE' });
}

function openBrowser(url) {
  const cmd = process.platform === 'darwin' ? 'open' : process.platform === 'linux' ? 'xdg-open' : null;
  if (!cmd) return false;
  try {
    const child = spawn(cmd, [url], { detached: true, stdio: 'ignore' });
    child.on('error', () => {});
    child.unref();
    return true;
  } catch {
    return false;
  }
}

export function banner(lang, { urls, remote, fellBack, port, tls, ssh = false, scheme = 'https', token = '', publicCount = 0 }) {
  const tr = lang === 'tr';
  const lines = [''];
  lines.push(tr ? '  QubeSight Kurulum Sihirbazı' : '  QubeSight Setup Wizard');
  lines.push('');
  lines.push(tr ? '  Kurulumu tarayıcıdan yapın:' : '  Continue the installation in your browser:');
  for (const u of urls) lines.push(`    ${u.label ? `${u.label.padEnd(14)}` : ''}${u.url}`);
  lines.push('');
  if (fellBack) lines.push(tr ? `  Not: ${DEFAULT_PORT} portu dolu olduğundan ${port} kullanıldı.` : `  Note: port ${DEFAULT_PORT} is busy, so ${port} is used.`);
  if (tls) {
    lines.push(tr ? '  Bağlantı HTTPS ile açılır (kendinden imzalı sertifika). Tarayıcı uyarı gösterirse sertifikanın SHA-256 parmak izinin aşağıdakiyle aynı olduğunu' : '  The link is HTTPS (self-signed certificate). If the browser shows a warning, check that the certificate\'s SHA-256 fingerprint is the one below');
    lines.push(tr ? '  doğrulayıp devam edin; kurulum bitince ürün aynı sertifikayı kullanır, uyarı yeniden çıkmaz.' : '  and continue; the product uses the same certificate once the installation is done, so the warning does not come back.');
    lines.push(`  SHA-256  ${tls.fingerprint}`);
    if (!tls.persisted) lines.push(tr ? '  Not: sertifika dizini yazılabilir değil ya da dosyalar bu araca ait değil; geçici bir sertifika kullanılıyor (ürün kendi sertifikasını üretecek).' : '  Note: the certificate directory is not writable or its files are not ours; a temporary certificate is used (the product will generate its own).');
    lines.push('');
  }
  if (remote) {
    if (tls) {
      lines.push(tr ? '  Bu sunucuda tarayıcı yok: sihirbaz AĞDAN erişilebilir (HTTPS). Yalnızca güvendiğiniz bir ağda kullanın.' : '  This server has no browser: the wizard is reachable over the NETWORK (HTTPS). Use it on a network you trust only.');
    } else {
      lines.push(tr ? '  Bu sunucuda tarayıcı yok: sihirbaz AĞDAN erişilebilir. Bağlantı HTTP ile açılır; yalnızca güvenilir bir ağda kullanın.' : '  This server has no browser: the wizard is reachable over the NETWORK. The link is plain HTTP; use it on a trusted network only.');
    }
    // NAT/cloud: if no public address was found the printed links may not open from outside; what to do is said explicitly (2.0.138 EC2 P4).
    if (!publicCount) {
      lines.push(tr ? '  Sunucuya yukarıdakilerden başka bir adresle (NAT, bulutun genel IP\'si, DNS adı) ulaşıyorsanız sihirbazı --public-host ADRES ile başlatın;'
        : '  If you reach this server at another address (NAT, cloud public IP, DNS name), start the wizard with --public-host ADDRESS;');
      lines.push(tr ? '  o adrese gelen istek kabul edilir. Bilinmeyen adlara gelen istekler güvenlik için reddedilir (421 Misdirected Request).'
        : '  requests to that address are then accepted. Requests to unknown names are refused for security (421 Misdirected Request).');
    }
  } else if (ssh) {
    // Listening only locally and connected over SSH: the link opens on the user's computer only through a tunnel.
    lines.push(tr ? `  Bu sunucuya SSH ile bağlısınız: kendi bilgisayarınızda ssh -L ${port}:localhost:${port} <kullanıcı>@<sunucu> çalıştırın, sonra yukarıdaki`
      : `  You are connected over SSH: on your own computer run ssh -L ${port}:localhost:${port} <user>@<server>, then open the link above`);
    lines.push(tr ? '  bağlantıyı kendi tarayıcınızda açın.' : '  in your own browser.');
  }
  if (remote) {
    // SSH tunnel option: the wizard always accepts the localhost name; if you do not want network access start with --local-only.
    lines.push(tr ? `  SSH tüneliyle: ssh -L ${port}:localhost:${port} <kullanıcı>@<sunucu> ve kendi bilgisayarınızda ${scheme}://localhost:${port}/#t=${token}`
      : `  Over an SSH tunnel: ssh -L ${port}:localhost:${port} <user>@<server>, then on your own computer ${scheme}://localhost:${port}/#t=${token}`);
  }
  lines.push(tr ? '  Bağlantı 15 dakika geçerlidir ve yalnızca bir kez kullanılabilir. Kurulum bitince bu pencere kendiliğinden kapanır; Ctrl+C ile çıkabilirsiniz.' : '  The link is valid for 15 minutes and can be used once. This window closes by itself when the installation finishes; press Ctrl+C to quit.');
  lines.push('');
  return lines.join('\n');
}

export async function main(argv = process.argv.slice(2)) {
  let options;
  try {
    options = parseArgs(argv);
  } catch (e) {
    process.stderr.write(`${e.message}\n`);
    return 2;
  }
  if (options.help) {
    process.stdout.write(HELP[options.lang]);
    return 0;
  }
  if (options.unknown.length) {
    process.stderr.write(`${options.lang === 'tr' ? 'Bilinmeyen seçenek' : 'Unknown option'}: ${options.unknown.join(' ')}\n\n${HELP[options.lang]}`);
    return 2;
  }
  const major = Number(process.versions.node.split('.')[0]);
  if (major < MIN_NODE_MAJOR) {
    process.stderr.write(options.lang === 'tr' ? `Node.js ${MIN_NODE_MAJOR} ya da üstü gerekir (bulunan: ${process.version}). Node.js'i güncelleyin (https://nodejs.org) ya da terminalden ./install.sh çalıştırın.\n` : `Node.js ${MIN_NODE_MAJOR} or newer is required (found ${process.version}). Update Node.js (https://nodejs.org) or run ./install.sh from the terminal instead.\n`);
    return 1;
  }
  // Prerequisites: Docker Engine + Compose v2. If missing the wizard does not open at all; what to install and how is printed.
  if (!options.skipEngineCheck) {
    const problems = await engineRequirements({ cwd: options.repo });
    if (problems.length) {
      const head = options.lang === 'tr' ? 'Kurulum sihirbazı başlatılamadı, ön koşullar eksik:' : 'The setup wizard cannot start, prerequisites are missing:';
      const hint = options.lang === 'tr' ? 'Ubuntu/Debian\'da ./setup.sh bunları denetleyip onayınızla düzeltir.' : 'On Ubuntu/Debian ./setup.sh checks and fixes these with your confirmation.';
      process.stderr.write(`${head}\n${problems.map((p) => `  - ${p[options.lang]}`).join('\n')}\n${hint}\n`);
      return 1;
    }
  }

  const host = chooseHost(options);
  if (options.http && !isLoopback(host)) {
    process.stderr.write(options.lang === 'tr' ? '--http yalnızca yerel kullanım içindir: --local-only ile birlikte verin (parola ve jeton ağda açık metin gitmesin).\n' : '--http is for local use only: add --local-only (the password and the token must not travel in clear text over the network).\n');
    return 2;
  }
  // Wizard reached over the network: the cloud server's public IPv4 address is read from the metadata service (IP literal only; empty outside the cloud, ~1 s).
  options.cloudAddresses = isLoopback(host) ? [] : await detectCloudPublicAddresses();
  const extraNames = [...options.allowHosts, ...options.publicHosts, ...options.cloudAddresses.map((a) => a.address)];
  // HTTPS: persistent, self-signed certificate (secrets/tls). If the directory is not writable a temporary in-memory certificate is used.
  let tls = null;
  if (!options.http) {
    try {
      prepareDirs(options.repo);
      tls = ensureCertificate({ dir: tlsDir(options.repo), hosts: defaultHosts({ allowHosts: extraNames }) });
    } catch (e) {
      process.stderr.write(`${options.lang === 'tr' ? 'HTTPS sertifikası hazırlanamadı' : 'Could not prepare the HTTPS certificate'}: ${e.message}\n`);
      return 1;
    }
  }
  const scheme = tls ? 'https' : 'http';
  const app = createInstaller({ ...options, tls });
  let fellBack;
  try {
    fellBack = await listenWithFallback(app, options, host);
  } catch (e) {
    process.stderr.write(e.code === 'EADDRINUSE' ? (options.lang === 'tr' ? `Port kullanımda (${options.port ?? `${DEFAULT_PORT}-${FALLBACK_PORT_LAST}`}). Başka bir port için: npm run setup -- --port 3100\n` : `Port is in use (${options.port ?? `${DEFAULT_PORT}-${FALLBACK_PORT_LAST}`}). Pick another one: npm run setup -- --port 3100\n`) : `${e.message}\n`);
    return 1;
  }

  const port = app.state.port;
  const token = app.security.token;
  const remote = !isLoopback(host);
  const urls = [{ label: remote ? '' : '', url: `${scheme}://localhost:${port}/#t=${token}` }];
  const publicUrls = [];
  if (remote || host === '0.0.0.0') {
    urls.length = 0;
    // Addresses reachable from outside first (cloud public IP / --public-host), then the server's own (private) addresses.
    const seen = new Set();
    for (const a of [...options.publicHosts.map((h) => ({ label: 'public', address: h })), ...options.cloudAddresses.map((c) => ({ label: `public (${c.provider})`, address: c.address }))]) {
      if (seen.has(a.address)) continue;
      seen.add(a.address);
      const hostPart = a.address.includes(':') ? `[${a.address}]` : a.address;
      publicUrls.push({ label: a.label, url: `${scheme}://${hostPart}:${port}/#t=${token}` });
    }
    for (const a of localAddresses()) urls.push({ label: a.name, url: `${scheme}://${a.address}:${port}/#t=${token}` });
    if (urls.length === 0) urls.push({ label: '', url: `${scheme}://localhost:${port}/#t=${token}` });
    urls.unshift(...publicUrls);
  }
  if (options.json) {
    process.stdout.write(`${JSON.stringify({ event: 'ready', port, host, scheme, url: `${scheme}://127.0.0.1:${port}/#t=${token}`, urls: urls.map((u) => u.url), token, repo: options.repo, fingerprint: tls ? tls.fingerprint : '', tlsSource: tls ? tls.source : '', tlsPersisted: tls ? tls.persisted : false })}\n`);
  } else {
    const ssh = Boolean(process.env.SSH_CONNECTION || process.env.SSH_CLIENT || process.env.SSH_TTY);
    process.stdout.write(banner(options.lang, { urls, remote, fellBack, port, tls, ssh, scheme, token, publicCount: publicUrls.length }));
    if (options.open && localDesktopAvailable()) openBrowser(`${scheme}://localhost:${port}/#t=${token}`);
  }

  let shuttingDown = false;
  const shutdown = async (signal) => {
    if (shuttingDown) return;
    shuttingDown = true;
    const tr = options.lang === 'tr';
    if (app.runner.running) {
      process.stdout.write(tr ? '\nKurulum durduruluyor (docker compose işlemi sonlandırılıyor)...\n' : '\nStopping the installation (terminating the docker compose process)...\n');
      app.runner.cancel();
      for (let i = 0; i < 40 && app.runner.running; i++) await new Promise((r) => setTimeout(r, 500));
    } else if (app.runner.state.phase === 'succeeded' && app.runner.state.deferGateway && !(app.runner.state.handover && app.runner.state.handover.phase === 'done')) {
      // The install finished but the UI (front door) was not handed over: if the user left we do not leave the product down.
      process.stdout.write(tr ? '\nKurulum tamamlandı; web arayüzü başlatılıyor...\n' : '\nInstallation is complete; starting the web interface...\n');
      await app.closeListener();
      const out = await app.runner.startGateway();
      if (out.ok) process.stdout.write(`${tr ? 'QubeSight hazır' : 'QubeSight is ready'}: ${(app.runner.state.result || {}).ui_url || ''}\n`);
      else process.stderr.write(`${tr ? 'Ön kapı başlatılamadı; elle: ./install.sh --start-gateway' : 'The gateway could not be started; run manually: ./install.sh --start-gateway'}\n`);
    }
    process.exit(signal === 'SIGINT' ? 130 : 0);
  };

  // An idle wizard shuts down: immediately if the token expired unused; with a session open, if the page is not seen for a long time (an open page is kept alive by a heartbeat),
  // it closes according to the install state (if running it is stopped, if finished but not handed over the front door is started).
  const idle = setInterval(() => {
    const now = Date.now();
    const noSession = !app.security.hasSession();
    const expired = noSession && app.security.tokenState() !== 'valid' && now > app.security.tokenExpiresAt + 60000;
    const quiet = app.security.hasSession() && !app.runner.running && app.state.inflight === 0 && now - app.security.lastSeen() > IDLE_EXIT_MS;
    if (expired) {
      process.stdout.write(options.lang === 'tr' ? '\nBağlantı kullanılmadığı için sihirbaz kapatıldı. Yeniden başlatmak için: npm run setup\n' : '\nThe wizard was closed because the link was not used. Start it again with: npm run setup\n');
      process.exit(0);
    }
    if (quiet) {
      process.stdout.write(options.lang === 'tr' ? '\nSihirbaz uzun süre kullanılmadığı için kapatılıyor. Yeniden başlatmak için: npm run setup\n' : '\nThe wizard is closing because it was idle. Start it again with: npm run setup\n');
      void shutdown('IDLE');
    }
  }, IDLE_CHECK_MS);
  idle.unref();

  process.on('SIGINT', () => void shutdown('SIGINT'));
  process.on('SIGTERM', () => void shutdown('SIGTERM'));
  return null; // the server keeps running
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  main().then((code) => {
    if (code !== null && code !== undefined) process.exit(code);
  });
}
// The securityHeaders / hostnameOf exports are for tests.
export { securityHeaders, hostnameOf };
// the directory of this file (for tests)
export const HERE = path.dirname(fileURLToPath(import.meta.url));

/** ssh-keyscan + ssh-keygen -lf: sunucunun host anahtarlarının SHA256 parmak izleri ([{type, fingerprint}]); okunamazsa boş. */
function scanHostKeys(host, port) {
  return new Promise((resolve) => {
    const scan = spawn('ssh-keyscan', ['-T', '8', '-p', String(port), host], { stdio: ['ignore', 'pipe', 'ignore'] });
    const fp = spawn('ssh-keygen', ['-lf', '-'], { stdio: ['pipe', 'pipe', 'ignore'] });
    scan.stdout.pipe(fp.stdin);
    let out = '';
    fp.stdout.on('data', (d) => { out += d; });
    const done = () => resolve(out.split('\n').map((l) => l.trim().split(/\s+/)).filter((f) => /^SHA256:/.test(f[1] || ''))
      .map((f) => ({ fingerprint: f[1], type: (f[f.length - 1] || '').replace(/[()]/g, '') })));
    fp.on('close', done);
    fp.on('error', () => resolve([]));
    scan.on('error', () => { fp.stdin.end(); });
  });
}

/** Komutu çalıştırır; { code, out } (zaman aşımında code = -1). */
function runCmd(cmd, args, env, timeoutMs) {
  return new Promise((resolve) => {
    const ch = spawn(cmd, args, { env: { ...process.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'] });
    let out = '';
    ch.stdout.on('data', (d) => { out += d; });
    const timer = setTimeout(() => ch.kill('SIGKILL'), timeoutMs);
    ch.on('close', (code) => { clearTimeout(timer); resolve({ code: code ?? -1, out }); });
    ch.on('error', () => { clearTimeout(timer); resolve({ code: -1, out: '' }); });
  });
}

/**
 * Sınama imajı hazır mı: yoksa çevrimdışı paketten yalnız bu imaj (doğrulanıp) yüklenir (2.0.108; önce yepyeni sunucuda SFTP/kasa/yedek sınaması
 * "paket henüz yüklenmedi" diyordu). Paket yoksa ya da yüklenemezse false (çağıran no_image döner; kurulumun sonunda sınanır).
 */
async function checkImageReady(image, repo) {
  const present = async (img) => (await runCmd('docker', ['image', 'inspect', img], {}, 15000)).code === 0;
  const r = await ensureImageFromBundle(image, { repo, present });
  if (r.loaded) console.log(`[installer] ${image} sınama için çevrimdışı paketten yüklendi`);
  else if (!r.ok && r.code !== 'no_bundle') console.log(`[installer] ${image} paketten yüklenemedi: ${r.code}${r.message ? ` (${r.message})` : ''}`);
  return r.ok;
}

/** Kasa sunucusunun host anahtarını ve SSH parolasını control-plane imajıyla sınar: { ok, code?, message? }. İmaj yoksa code = no_image. */
async function checkVaultSSH(image, host, port, user, hostKey, password, repo) {
  if (!(await checkImageReady(image, repo))) return { ok: false, code: 'no_image' };
  const r = await runCmd('docker', ['run', '--rm', '-e', 'QS_VAULT_SSH_PASSWORD', '-e', 'QS_VAULT_HOST_KEY', image, './control-plane', '-vault-ssh-check', host, String(port), user],
    { QS_VAULT_SSH_PASSWORD: password, QS_VAULT_HOST_KEY: hostKey }, 45000);
  const line = r.out.trim().split('\n').pop() || '';
  try {
    const v = JSON.parse(line);
    return { ok: Boolean(v.ok), code: v.code || '', message: v.message || '' };
  } catch {
    return { ok: false, code: 'check_failed', message: line.slice(0, 300) };
  }
}

/** control-plane imajında tek satır JSON yazan bir sınama komutu çalıştırır (yalnız verilen ortam değişkenleri konteynere geçer). İmaj yoksa no_image. */
async function runCPCheck(image, args, env, timeoutMs, repo) {
  if (!(await checkImageReady(image, repo))) return { ok: false, code: 'no_image' };
  const pass = Object.keys(env).flatMap((k) => ['-e', k]);
  const r = await runCmd('docker', ['run', '--rm', ...pass, image, './control-plane', ...args], env, timeoutMs);
  const line = r.out.trim().split('\n').pop() || '';
  try {
    const v = JSON.parse(line);
    return { ...v, ok: Boolean(v.ok), code: v.code || '', message: v.message || '' };
  } catch {
    return { ok: false, code: 'check_failed', message: line.slice(0, 300) };
  }
}

