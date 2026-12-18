// Install runner: translates the options into install.sh flags, runs the process, and follows the machine-readable progress lines (##QS ...) and the log.
// The install itself is install.sh's job (secrets, .env, build, compose, health verification): the wizard rewrites none of it.

import { spawn } from 'node:child_process';
import fs from 'node:fs';
import { PORT_ENV } from './validate.mjs';

const LOG_LIMIT = 4000;
const ANSI = /\x1b\[[0-9;?]*[A-Za-z]/g;
// restore_keys / restore_data: only on restore from backup (install.sh --restore-from). The backup's keys are restored before the services start, the settings and latest days
// when the services are healthy.
export const STAGE_ORDER = ['checks', 'config', 'datadir', 'sizing', 'ports', 'images', 'build', 'restore_keys', 'restore_plan', 'cluster_rejoin', 'start', 'health', 'restore_data', 'backup_key', 'backup_dest', 'vault', 'assistant_model', 'vip', 'verify', 'gateway'];
export const RESTORE_STAGES = ['restore_keys', 'restore_plan', 'cluster_rejoin', 'restore_data'];
// Secret values given to install.sh only through environment variables: a value inherited from the parent process is never passed.
const SECRET_ENV = ['QUBESIGHT_ADMIN_PASSWORD', 'QUBESIGHT_COLD_S3_SECRET_KEY', 'QUBESIGHT_BACKUP_PASSPHRASE', 'QS_RESTORE_S3_ACCESS_KEY', 'QS_RESTORE_S3_SECRET_KEY', 'QS_RESTORE_SFTP_PASSWORD'];
const scrubbedEnv = (base, lang = '') => {
  const env = { ...base, QS_PROGRESS: '1' };
  // The wizard's language (--lang tr|en) is also the language of install.sh's own lines (QS_INSTALL_LANG); an unset language leaves the inherited value.
  if (lang === 'tr' || lang === 'en') env.QS_INSTALL_LANG = lang;
  for (const k of SECRET_ENV) delete env[k];
  delete env.QS_CONFIRM_FD; // the reply channel is given only if the wizard opened it (start)
  return env;
};
const FINGERPRINT = /^SHA256:[A-Za-z0-9+/]{43}$/;

/**
 * Kurulum sırasında operatöre sorulacak onay (SEC-02 inceleme): yedekten dönüşte yedekteki ürün SSH anahtarı. "Yedeği sına" yedeği okuyamadıysa
 * (çevrimiçi kurulumda control-plane imajı henüz derlenmedi) parmak izi özet ekranında gösterilemedi; install.sh soruyu ilerleme ekranına bırakır
 * ("##QS confirm product_key <first|rejoin> <parmak izi> [yorum]") ve yanıtı 3 numaralı dosya tanıtıcısından okur. Operatör özet ekranında
 * parmak izini zaten onayladıysa (--trust-backup-ssh-key) ya da gördüğü anahtarı onaylamadıysa kanal açılmaz.
 */
export const wantsLiveConfirm = (value) => {
  const r = value && value.recover;
  return Boolean(r && !r.trustProductKey && r.profileFallback);
};

/** Seçeneklere göre çalışacak aşamalar (sıralı). */
export function stagePlan(value, deferGateway) {
  const recover = value.mode === 'recover';
  return STAGE_ORDER.filter((id) => {
    if (RESTORE_STAGES.includes(id)) return recover;
    if (id === 'sizing') return Boolean(value.sizing.tps);
    if (id === 'build') return value.build;
    if (id === 'datadir') return Boolean(value.dataDir);
    if (id === 'images') return Boolean(value.bundle);
    if (id === 'vip') return Boolean(value.vip);
    if (id === 'gateway') return deferGateway;
    if (id === 'backup_key') return Boolean(value.backupPassphrase);
    if (id === 'backup_dest') return Boolean(value.backup && value.backup.location === 'sftp');
    if (id === 'vault') return Boolean(value.cold && value.cold.mode === 'vault');
    if (id === 'assistant_model') return Boolean(value.profiles.assistant);
    return true;
  });
}

/** Doğrulanmış seçenekler → install.sh bayrakları (parola burada YOKTUR: ortam değişkeniyle verilir). tlsExtraHosts: ön kapı sertifikasının kapsayacağı ek adlar. */
export function buildInstallArgs(value, { deferGateway = false, tlsExtraHosts = [] } = {}) {
  // On restore, if "Test the backup" could not read the backup (no image yet) Network/Components were filled with defaults: only the fields the user changed
  // are given, for the rest install.sh applies the install settings in the backup (QS_PROFILE_*). The UI port is always given: the deferral of the front door
  // (taking over the wizard's port) was decided on it.
  const r0 = value.recover;
  const fromBackup = r0 && r0.profileFallback ? new Set(r0.changed || []) : null;
  const given = (k) => !fromBackup || fromBackup.has(k);
  const args = ['--yes', '--progress'];
  if (given('publicHost')) args.push('--public-host', value.publicHost);
  if (value.passwordMode !== 'existing' && value.passwordMode !== 'recover') args.push('--admin-user', value.adminUser);
  for (const [key, env] of Object.entries(PORT_ENV)) if (key === 'ui' || given(`ports.${key}`)) args.push('--set', `${env}=${value.ports[key]}`);
  if (given('bindPublic')) args.push('--set', `BIND_PUBLIC=${value.bindPublic}`);
  if (value.timezone && given('timezone')) args.push('--set', `TZ=${value.timezone}`);
  if (value.language) args.push('--language', value.language);
  if (value.vip) args.push('--vip', value.vip);
  else if (value.vipClear) args.push('--no-vip');
  if (given('restore')) args.push(value.profiles.restore ? '--with-restore' : '--no-restore');
  args.push('--with-updater'); // update service in every install
  args.push(value.profiles.minio ? '--with-minio' : '--no-minio');
  // Embedded language model: if on, the model is downloaded and verified during the install (if it cannot be downloaded the install ends with a warning, it can be downloaded from the UI).
  if (given('assistant') && typeof value.profiles.assistant === 'boolean') args.push(value.profiles.assistant ? '--with-assistant' : '--no-assistant');
  if (value.sizing.tps) {
    args.push('--expected-tps', String(value.sizing.tps), '--ingest-path', value.sizing.ingestPath, '--sql-profile', value.sizing.sqlProfile);
    if (!value.sizing.apply) args.push('--no-apply-sizing');
  }
  // Hot/cold data: the secret key is NOT here (given through the QUBESIGHT_COLD_S3_SECRET_KEY environment variable).
  const c = value.cold;
  if (c) {
    args.push('--cold-mode', c.mode, '--hot-days', String(c.hotDays), '--hot-mode', c.hotMode || 'disk', '--hot-disk-percent', String(c.hotDiskPercent || 85));
    if (c.mode !== 'off') args.push('--cold-years', String(c.coldYears), '--cold-bucket', c.bucket);
    if (c.mode !== 'off' && !value.backup) args.push('--backup-lock-days', String(c.backupLockDays || 30));
    if (c.mode === 'external') args.push('--cold-endpoint', c.endpoint, '--cold-secure', c.secure ? 'true' : 'false', '--cold-access-key', c.accessKey);
    // Vault: the SSH password is NOT here (given through the QUBESIGHT_VAULT_SSH_PASSWORD environment variable).
    if (c.mode === 'vault') args.push('--vault-host', c.vaultHost, '--vault-ssh-user', c.vaultSshUser, '--vault-ssh-port', String(c.vaultSshPort), '--vault-host-key', c.vaultHostKey);
  }
  // Backup location: the SFTP password is NOT here (given through the QUBESIGHT_BACKUP_SFTP_PASSWORD environment variable).
  const b = value.backup;
  if (b) {
    args.push('--backup-location', b.location);
    if (b.location === 'minio') args.push('--backup-lock-days', String(b.lockDays));
    if (b.location === 'sftp') args.push('--backup-sftp-host', b.sftpHost, '--backup-sftp-port', String(b.sftpPort), '--backup-sftp-user', b.sftpUser, '--backup-sftp-path', b.sftpPath, '--backup-sftp-host-key', b.sftpHostKey);
  }
  // Restore from backup: only the flags that describe the location. The backup password (QUBESIGHT_BACKUP_PASSPHRASE), store keys (QS_RESTORE_S3_ACCESS_KEY /
  // QS_RESTORE_S3_SECRET_KEY) and SFTP password (QS_RESTORE_SFTP_PASSWORD) are NOT here: they are given through environment variables.
  const r = value.recover;
  if (r) {
    args.push('--restore-from', r.source);
    if (r.source === 'minio') {
      args.push('--restore-endpoint', r.endpoint, '--restore-bucket', r.bucket);
      if (r.secure) args.push('--restore-secure');
    } else {
      args.push('--restore-sftp-host', r.sftpHost, '--restore-sftp-port', String(r.sftpPort), '--restore-sftp-user', r.sftpUser, '--restore-sftp-path', r.sftpPath, '--restore-sftp-host-key', r.sftpHostKey);
    }
    if (r.hotDays) args.push('--restore-hot-days', String(r.hotDays));
    // Restore into the cluster: the product SSH key fingerprint approved by the operator (SEC-02 #12). If not given install.sh does not add the key.
    if (r.trustProductKey) args.push('--trust-backup-ssh-key', r.trustProductKey);
  } else if (!value.backupPassphrase) {
    // The backup password is NOT here (given through the QUBESIGHT_BACKUP_PASSPHRASE environment variable); if not given install.sh does not ask.
    args.push('--skip-backup-passphrase');
  }
  // Build is stated explicitly: when install.sh runs without a flag it does not build the ready images (offline bundle); the switch in the wizard decides.
  args.push(value.build ? '--build' : '--no-build');
  // Data directory (first install only; empty = install directory / saved choice).
  if (value.dataDir) args.push('--data-dir', value.dataDir);
  if (deferGateway) args.push('--defer-gateway');
  const extra = tlsExtraHosts.filter((h) => /^[A-Za-z0-9.:_*-]{1,253}$/.test(h));
  if (extra.length) args.push('--set', `GATEWAY_TLS_EXTRA_HOSTS=${extra.join(',')}`);
  return args;
}

/**
 * Yedekten dönüş aşamalarının (restore_keys / restore_data) ipucu: control-plane -disaster-restore'un günlük satırlarından. install.sh'ın
 * genel "Yedek açılamadı: parola yanlış, …" cümlesi bütün olasılıkları saydığından ayıklanır; yalnız gerçek neden aranır.
 */
function restoreHint(text, stage) {
  const t = text.replace(/(Yedek açılamadı|Could not open the backup):[^\n]*/g, '');
  // The backup was taken with a newer version than this bundle (schema): stops before the services start; the required version is in the message.
  if (/kurulum paketi gerekir|installation package of .* is needed/i.test(t)) return 'restore_schema_newer';
  if (/SFTP sunucusunun anahtarı|The SFTP server's key was not approved|--sftp-host-key SHA256/i.test(t)) return 'restore_host_key';
  if (/yedek parolası yanlış|sunucu anahtarları açılamadı/i.test(t)) return 'restore_passphrase';
  if (/anahtar tanımı \(.*\) yedek yerinde yok|ayar yedeği yok|yedek bulunamadı|yedek biçimi tanınmadı|NoSuchBucket|bucket does not exist/i.test(t)) return 'restore_no_backup';
  if (/yedek yerine bağlanılamadı|could not connect to the backup location|SFTP sunucusuna bağlanılamadı|SSH oturumu açılamadı|SFTP oturumu açılamadı|kilitli depo ayarı eksik|dial tcp|connection refused|no such host|i\/o timeout|Access Denied|InvalidAccessKeyId|SignatureDoesNotMatch|unable to authenticate/i.test(t)) return 'restore_unreachable';
  return stage === 'restore_keys' ? 'restore_open' : 'restore_failed';
}

/** Hata iletisinden kullanıcıya gösterilecek ipucu kodu (metni arayüz çevirir). stage: başarısız aşama (yedekten dönüş aşamalarına özel ipuçları). */
export function hintFor(text, stage = '') {
  const t = String(text || '');
  if (RESTORE_STAGES.includes(stage)) return restoreHint(t, stage);
  if (stage === 'vault') {
    if (/unable to authenticate|parola ile yetkilendirilemedi/i.test(t)) return 'vault_auth';
    if (/host anahtarı onaylanan parmak iziyle eşleşmiyor/i.test(t)) return 'vault_host_key';
    if (/dial tcp|i\/o timeout|connection refused|no route to host/i.test(t)) return 'vault_unreachable';
    return 'vault_failed';
  }
  if (/images\/\S+ bozuk|images\/\S+ is corrupt|SHA-256 uyuşmuyor: beklenen|SHA-256 does not match: expected|Çevrimdışı paket eksik|offline bundle is incomplete|SHA256SUMS içinde|is not in images\/SHA256SUMS/i.test(t)) return 'bundle_corrupt';
  if (/internete \(Docker Hub\) çıkamıyor|cannot reach the internet \(Docker Hub\)/i.test(t)) return 'offline_images';
  if (/port is already allocated|address already in use|Şu portlar başka bir süreç|ports are in use by another process/i.test(t)) return 'port_in_use';
  if (/no space left on device/i.test(t)) return 'disk_full';
  if (/permission denied.*docker\.sock|got permission denied while trying to connect/i.test(t)) return 'docker_permission';
  if (/pull access denied|toomanyrequests|rate limit|unauthorized: incorrect username/i.test(t)) return 'pull_denied';
  if (/lookup \S+ on \S+:53|no such host|temporary failure in name resolution|could not resolve host/i.test(t)) return 'dns';
  if (/TLS handshake timeout|dial tcp|no such host|temporary failure in name resolution|i\/o timeout|connection refused.*registry|failed to fetch anonymous token/i.test(t)) return 'network';
  if (/out of memory|oom|signal: killed|exit code: 137|exit code 137/i.test(t)) return 'out_of_memory';
  if (/is already in use by container|The container name .* is already in use/i.test(t)) return 'container_name';
  if (/Süre doldu|hazır olmayan servisler|Timed out; services that are not ready|did not become healthy|sağlıklı olmadı/i.test(t)) return 'unhealthy';
  if (/docker compose build başarısız|docker compose build failed|failed to solve|exit code: 1\b/i.test(t)) return 'build_failed';
  return 'generic';
}

function parseMarker(line) {
  // ##QS stage <id> <state> [metin] · ##QS detail <id> <metin> · ##QS result k=v k=v … · ##QS confirm product_key <kip> <parmak izi> [yorum]
  const m = /^##QS (stage|detail|result|confirm)\s*(.*)$/.exec(line);
  if (!m) return null;
  const [, kind, rest] = m;
  if (kind === 'result') {
    const out = {};
    for (const tok of rest.split(/\s+/)) {
      const i = tok.indexOf('=');
      if (i > 0) out[tok.slice(0, i)] = tok.slice(i + 1);
    }
    return { kind, values: out };
  }
  const parts = rest.split(/\s+/);
  if (kind === 'confirm') return { kind, id: parts[0], mode: parts[1] || '', fingerprint: parts[2] || '', comment: parts.slice(3).join(' ').slice(0, 200) };
  if (kind === 'stage') return { kind, id: parts[0], state: parts[1], text: parts.slice(2).join(' ') };
  return { kind, id: parts[0], text: parts.slice(1).join(' ') };
}

export class InstallRunner {
  constructor({ repo, installScript, env = process.env, now = Date.now, spawnFn = spawn, logFile = '', lang = '' } = {}) {
    this.repo = repo;
    this.lang = lang;
    // So that the log stays even if the browser closes it is also appended (in its filtered form) to this file on the server; if empty it is kept in memory only.
    this.logFile = logFile;
    this.installScript = installScript;
    this.env = env;
    this.now = now;
    this.spawnFn = spawnFn;
    this.child = null;
    this.logs = [];
    this.seq = 0;
    this.secrets = [];
    this.cancelRequested = false;
    this.reset();
  }

  reset() {
    this.state = {
      phase: 'idle',
      startedAt: null,
      finishedAt: null,
      stages: [],
      deferGateway: false,
      result: null,
      error: null,
      handover: null,
      confirm: null, // the approval install.sh is waiting for: { kind, mode, fingerprint, comment } (only if the channel is open)
    };
    this.partial = '';
    this.lastFail = '';
    this.currentStage = '';
  }

  get running() {
    return this.state.phase === 'running';
  }

  log(src, text) {
    this.seq += 1;
    this.logs.push({ seq: this.seq, ts: this.now(), src, text });
    if (this.logs.length > LOG_LIMIT) this.logs.splice(0, this.logs.length - LOG_LIMIT);
    if (this.logFile) {
      try {
        fs.appendFileSync(this.logFile, `${new Date(this.now()).toISOString()} ${src} ${text}\n`, { mode: 0o600 });
      } catch {
        this.logFile = ''; // if it cannot be written (read-only directory) the install is not affected
      }
    }
  }

  redact(text) {
    let out = text;
    for (const s of this.secrets) if (s) out = out.split(s).join('••••••••');
    return out;
  }

  stage(id) {
    return this.state.stages.find((s) => s.id === id);
  }

  onLine(raw, src) {
    const line = this.redact(raw.replace(ANSI, '')).replace(/\s+$/g, '');
    if (!line.trim()) return;
    const marker = parseMarker(line);
    if (!marker) {
      this.log(src, line);
      return;
    }
    if (marker.kind === 'result') {
      this.state.result = { ...(this.state.result || {}), ...marker.values };
      return;
    }
    if (marker.kind === 'confirm') {
      // Shown only if a known question and the reply channel are open; otherwise install.sh does not ask anyway (QS_CONFIRM_FD was not given).
      const ok = marker.id === 'product_key' && ['first', 'rejoin'].includes(marker.mode) && FINGERPRINT.test(marker.fingerprint) && this.confirmChannel();
      this.state.confirm = ok ? { kind: marker.id, mode: marker.mode, fingerprint: marker.fingerprint, comment: marker.comment } : null;
      this.log('sys', ok ? `onay bekleniyor: ${marker.id} ${marker.fingerprint}` : `tanınmayan onay isteği yok sayıldı: ${marker.id}`);
      return;
    }
    const st = this.stage(marker.id);
    if (marker.kind === 'detail') {
      if (st) st.detail = marker.text;
      return;
    }
    this.currentStage = marker.id;
    this.state.confirm = null; // install.sh moved to the next stage: no pending question (timeout) is left
    if (!st) {
      this.log('sys', `${marker.id}: ${marker.state}${marker.text ? ` ${marker.text}` : ''}`);
      return;
    }
    const t = this.now();
    if (marker.state === 'start') Object.assign(st, { state: 'running', startedAt: t, detail: '' });
    else if (marker.state === 'ok') Object.assign(st, { state: 'ok', endedAt: t, detail: '' });
    else if (marker.state === 'skip') Object.assign(st, { state: 'skip', endedAt: t });
    else if (marker.state === 'fail') {
      Object.assign(st, { state: 'fail', endedAt: t, detail: marker.text });
      this.lastFail = marker.text;
    }
  }

  feed(chunk, src) {
    const text = this.partial + chunk.toString('utf8');
    const lines = text.split(/\r\n|\n|\r/);
    this.partial = lines.pop() ?? '';
    for (const l of lines) this.onLine(l, src);
  }

  tail(n = 12) {
    return this.logs.slice(-n).map((l) => l.text).join('\n');
  }

  /** install.sh'ın yanıt kanalı (3 numaralı dosya tanıtıcısı) açık mı. */
  confirmChannel() {
    const ch = this.child && this.child.stdio && this.child.stdio[3];
    return Boolean(ch && !ch.destroyed && ch.writable);
  }

  /**
   * Bekleyen onaya operatörün yanıtı: kanala onaylanan parmak izi (accept) ya da "no" yazılır. fingerprint operatörün ekranda gördüğü değerdir;
   * bekleyen sorununkiyle aynı olmalıdır (eski bir ekrandan gelen yanıt başka bir anahtarı onaylamaz). { ok, error? } döner.
   */
  answer(fingerprint, accept) {
    const c = this.state.confirm;
    if (!this.running || !c || !this.confirmChannel()) return { ok: false, error: 'no_pending_confirm' };
    if (fingerprint !== c.fingerprint) return { ok: false, error: 'fingerprint_mismatch' };
    this.child.stdio[3].write(`${accept ? c.fingerprint : 'no'}\n`);
    this.state.confirm = null;
    this.log('sys', `${accept ? 'onaylandı' : 'onaylanmadı'}: ${c.kind} ${c.fingerprint}`);
    return { ok: true };
  }

  /** Kurulumu başlatır. value: validateOptions çıktısı; extra: { deferGateway, password, plan }. */
  start(value, { deferGateway = false, password = '', tlsExtraHosts = [] } = {}) {
    if (this.running) {
      const e = new Error('already_running');
      e.status = 409;
      throw e;
    }
    this.reset();
    this.cancelRequested = false;
    const coldSecret = value.cold && value.cold.mode === 'external' ? value.cold.secretKey || '' : '';
    const vaultPassword = value.cold && value.cold.mode === 'vault' ? value.cold.vaultPassword || '' : '';
    const r = value.recover || null;
    // On restore QUBESIGHT_BACKUP_PASSPHRASE is the existing backup's password (to open it); no new password is set.
    const backupPass = r ? r.passphrase || '' : value.backupPassphrase || '';
    const backupSftpPassword = value.backup && value.backup.location === 'sftp' ? value.backup.sftpPassword || '' : '';
    const restoreEnv = r ? { QS_RESTORE_S3_ACCESS_KEY: r.source === 'minio' ? r.accessKey : '', QS_RESTORE_S3_SECRET_KEY: r.source === 'minio' ? r.secretKey : '', QS_RESTORE_SFTP_PASSWORD: r.source === 'sftp' ? r.sftpPassword : '' } : {};
    // The access key is not considered secret (it can be short; masking would corrupt the log), but it is still passed only through an environment variable.
    this.secrets = [password, coldSecret, vaultPassword, backupPass, backupSftpPassword, restoreEnv.QS_RESTORE_S3_SECRET_KEY, restoreEnv.QS_RESTORE_SFTP_PASSWORD].filter(Boolean);
    const ids = stagePlan(value, deferGateway);
    this.state = {
      ...this.state,
      phase: 'running',
      mode: value.mode === 'recover' ? 'recover' : 'new',
      startedAt: this.now(),
      deferGateway,
      stages: ids.map((id) => ({ id, state: 'pending', detail: '', startedAt: null, endedAt: null })),
    };
    const args = buildInstallArgs(value, { deferGateway, tlsExtraHosts });
    this.log('sys', `install.sh ${args.join(' ')}`);
    const env = scrubbedEnv(this.env, this.lang);
    if (password) env.QUBESIGHT_ADMIN_PASSWORD = password;
    if (coldSecret) env.QUBESIGHT_COLD_S3_SECRET_KEY = coldSecret;
    if (vaultPassword) env.QUBESIGHT_VAULT_SSH_PASSWORD = vaultPassword;
    if (backupPass) env.QUBESIGHT_BACKUP_PASSPHRASE = backupPass;
    if (backupSftpPassword) env.QUBESIGHT_BACKUP_SFTP_PASSWORD = backupSftpPassword;
    for (const [k, v] of Object.entries(restoreEnv)) if (v) env[k] = v;
    const liveConfirm = wantsLiveConfirm(value);
    if (liveConfirm) env.QS_CONFIRM_FD = '3';
    // Secret values are only in the child process's environment (never written to the parent's process.env); install.sh also unsets them after use.
    this.spawnScript(args, env, (code, signal) => this.finish(code, signal, value, password), { confirmChannel: liveConfirm });
    return this.state;
  }

  spawnScript(args, env, onClose, { confirmChannel = false } = {}) {
    let child;
    // confirmChannel: the channel install.sh reads the approval answers from is file descriptor 3 (not stdin: docker compose run reads that).
    const stdio = confirmChannel ? ['ignore', 'pipe', 'pipe', 'pipe'] : ['ignore', 'pipe', 'pipe'];
    try {
      child = this.spawnFn('bash', [this.installScript, ...args], { cwd: this.repo, env, detached: true, stdio });
    } catch (e) {
      queueMicrotask(() => {
        this.log('sys', String(e.message || e));
        onClose(-1, null);
      });
      return;
    }
    this.child = child;
    child.stdout.on('data', (c) => this.feed(c, 'out'));
    child.stderr.on('data', (c) => this.feed(c, 'err'));
    child.on('error', (e) => this.log('sys', String(e.message || e)));
    if (child.stdio && child.stdio[3]) {
      const ch = child.stdio[3];
      ch.on('error', () => { /* install.sh kanalı kapattı (bitti): yanıt yazılamaz */ });
      // When the process ends the channel is closed: even if a child of install.sh inherited the descriptor and keeps it open, "close" is not awaited.
      child.on('exit', () => ch.destroy());
    }
    child.on('close', (code, signal) => {
      if (this.partial) {
        this.onLine(this.partial, 'out');
        this.partial = '';
      }
      this.child = null;
      onClose(code, signal);
    });
  }

  finish(code, signal, value, password) {
    this.state.finishedAt = this.now();
    this.state.confirm = null;
    // The secret values of restore from backup are not kept in memory when the process ends (a retry resubmits them from the form).
    if (value.recover) Object.assign(value.recover, { passphrase: '', secretKey: '', sftpPassword: '' });
    if (this.cancelRequested) {
      this.state.phase = 'cancelled';
      for (const s of this.state.stages) if (s.state === 'running') Object.assign(s, { state: 'fail', detail: '' });
      return;
    }
    if (code === 0 && this.state.result) {
      for (const s of this.state.stages) if (s.state === 'running') s.state = 'ok';
      this.state.phase = 'succeeded';
      const r = this.state.result;
      // The temporary password generated on restore is not shown: users and their passwords come from the backup.
      const showPassword = value.passwordMode === 'generate' || value.passwordMode === 'custom';
      this.state.result = {
        ...r,
        adminPassword: password && showPassword ? password : '',
        adminPasswordGenerated: Boolean(password) && value.passwordMode === 'generate',
      };
      return;
    }
    const failedStage = this.state.stages.find((s) => s.state === 'fail') || this.state.stages.find((s) => s.state === 'running');
    if (failedStage && failedStage.state !== 'fail') Object.assign(failedStage, { state: 'fail', endedAt: this.now() });
    const message = this.lastFail || this.tail(6);
    this.state.error = {
      stage: failedStage ? failedStage.id : this.currentStage || '',
      message: message.slice(0, 600),
      hint: hintFor(`${message}\n${this.tail(40)}`, failedStage ? failedStage.id : this.currentStage || ''),
      exitCode: typeof code === 'number' ? code : -1,
      signal: signal || '',
    };
    this.state.phase = 'failed';
  }

  cancel() {
    if (!this.child || !this.running) return false;
    this.cancelRequested = true;
    const pid = this.child.pid;
    const kill = (sig) => {
      try {
        process.kill(-pid, sig);
      } catch {
        try { process.kill(pid, sig); } catch { /* süreç bitmiş */ }
      }
    };
    kill('SIGTERM');
    setTimeout(() => { if (this.child) kill('SIGKILL'); }, 15000).unref();
    return true;
  }

  /** Ön kapıyı başlatır (--defer-gateway kurulumunun son adımı). { ok, error? } döner. */
  startGateway() {
    return new Promise((resolve) => {
      this.state.handover = { phase: 'starting', error: null };
      const stage = this.stage('gateway');
      if (stage) Object.assign(stage, { state: 'running', startedAt: this.now(), detail: '' });
      this.lastFail = '';
      this.currentStage = 'gateway';
      const env = scrubbedEnv(this.env, this.lang);
      this.spawnScript(['--yes', '--progress', '--start-gateway'], env, (code) => {
        if (code === 0) {
          if (stage) Object.assign(stage, { state: 'ok', endedAt: this.now(), detail: '' });
          this.state.handover = { phase: 'done', error: null };
          resolve({ ok: true });
          return;
        }
        const message = this.lastFail || this.tail(6);
        const error = { message: message.slice(0, 600), hint: hintFor(`${message}\n${this.tail(40)}`), exitCode: typeof code === 'number' ? code : -1 };
        if (stage) Object.assign(stage, { state: 'fail', endedAt: this.now(), detail: error.message });
        this.state.handover = { phase: 'failed', error };
        resolve({ ok: false, error });
      });
    });
  }

  snapshot(since = 0) {
    const lines = this.logs.filter((l) => l.seq > since);
    return { ...this.state, lines, next: this.seq };
  }
}
