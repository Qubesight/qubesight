// Validation of install options (server side; the client-side check is only a convenience). Error codes are translated in the UI.

import { validDataDir } from './datadisk.mjs';
import crypto from 'node:crypto';

export const PORT_KEYS = ['ui', 'api', 'syslog', 'kafka', 'snmp', 'clickhouseHttp', 'clickhouseNative'];
export const PORT_ENV = {
  ui: 'UI_PORT',
  api: 'API_PORT',
  syslog: 'SYSLOG_PORT',
  kafka: 'KAFKA_PORT',
  snmp: 'SNMP_TRAP_PORT',
  clickhouseHttp: 'CLICKHOUSE_HTTP_PORT',
  clickhouseNative: 'CLICKHOUSE_NATIVE_PORT',
};
export const MIN_PASSWORD = 12;
// Fields that can replace the install settings in the backup on restore (changed by the user): what install.sh's QS_PROFILE_* cover.
export const RECOVER_CHANGEABLE = ['publicHost', 'bindPublic', 'timezone', 'restore', ...PORT_KEYS.map((k) => `ports.${k}`)];

const ADMIN_USER = /^[A-Za-z_][A-Za-z0-9_.-]{2,127}$/;
const HOST = /^[A-Za-z0-9._:-]{1,253}$/;
const TZ = /^[A-Za-z0-9_/+-]{1,64}$/;
const IPV4 = /^(?:\d{1,3}\.){3}\d{1,3}$/;
// .env holds plain values: whitespace, quotes, $, # and \ break compose/awk (install.sh rejects the same set).
const FORBIDDEN_IN_PASSWORD = /[\s"'`$#\\]/;

export function passwordIssues(pw) {
  const issues = [];
  if (typeof pw !== 'string' || pw.length < MIN_PASSWORD) issues.push('password_short');
  if (typeof pw === 'string' && FORBIDDEN_IN_PASSWORD.test(pw)) issues.push('password_chars');
  if (typeof pw === 'string') {
    const classes = [/[a-z]/, /[A-Z]/, /\d/, /[^A-Za-z0-9]/].filter((re) => re.test(pw)).length;
    if (classes < 3) issues.push('password_weak');
  }
  return issues;
}

/** Güçlü, .env'ye güvenle yazılabilen rastgele parola (24 karakter; her sınıftan en az iki). */
export function generatePassword() {
  const sets = ['ABCDEFGHJKLMNPQRSTUVWXYZ', 'abcdefghijkmnopqrstuvwxyz', '23456789', '!@%^&*_+-=:,.?~'];
  const pick = (alphabet) => alphabet[crypto.randomInt(alphabet.length)];
  const chars = [];
  for (const set of sets) chars.push(pick(set), pick(set));
  const all = sets.join('');
  while (chars.length < 24) chars.push(pick(all));
  for (let i = chars.length - 1; i > 0; i--) {
    const j = crypto.randomInt(i + 1);
    [chars[i], chars[j]] = [chars[j], chars[i]];
  }
  return chars.join('');
}

const bool = (v, d = false) => (typeof v === 'boolean' ? v : d);

// Hot/cold data: the rules are the same as the checks of install.sh and the control-plane (internal/coldtier).
export const COLD_MODES = ['local', 'vault', 'external', 'off'];
export const COLD_DEFAULTS = { hotDays: 365, coldYears: 5, bucket: 'qubesight-worm', hotMode: 'disk', hotDiskPercent: 85, backupLockDays: 30 };
export const HOT_MODES = ['days', 'disk'];
/** Yedek parolası: internal/backupkey ile aynı kural (en az 12 karakter, baştaki/sondaki boşluk yok); boş = kurulumda atlandı. */
export function backupPassphraseIssue(p) {
  if (p === '') return '';
  if (typeof p !== 'string' || [...p].length < 12) return 'backup_passphrase_short';
  if (p.trim() !== p) return 'backup_passphrase_space';
  return '';
}
// host:port - name/IPv4 or [IPv6]. Per the S3 address rule the name cannot contain an underscore (like the container name qubesight_minio).
const COLD_ENDPOINT = /^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\]):(\d{1,5})$/;
const COLD_BUCKET = /^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/;
const intIn = (v, min, max) => Number.isInteger(v) && v >= min && v <= max;
const coldKeyOk = (k, min) => typeof k === 'string' && k.length >= min && k.length <= 128 && !FORBIDDEN_IN_PASSWORD.test(k);

/** "https://host:port/" → { endpoint: 'host:port', secure: true|undefined } (şema verilmediyse secure belirsiz kalır). */
export function normalizeColdEndpoint(raw) {
  let endpoint = String(raw ?? '').trim();
  let secure;
  if (/^https:\/\//i.test(endpoint)) { endpoint = endpoint.slice(8); secure = true; }
  else if (/^http:\/\//i.test(endpoint)) { endpoint = endpoint.slice(7); secure = false; }
  endpoint = endpoint.split('/')[0];
  return { endpoint, secure };
}

/** Soğuk depo adresi sorunu: '' (geçerli) | cold_endpoint_underscore | cold_endpoint_invalid. */
export function coldEndpointIssue(endpoint) {
  const m = COLD_ENDPOINT.exec(endpoint);
  if (m && Number(m[3]) >= 1 && Number(m[3]) <= 65535) return '';
  const host = endpoint.replace(/:\d*$/, '');
  return host.includes('_') ? 'cold_endpoint_underscore' : 'cold_endpoint_invalid';
}

/**
 * Soğuk depo seçimi. input yoksa null (install.sh mevcut seçimi korur / yeni kurulumda varsayılanı kullanır).
 * existingMode: .env'deki kip; harici depo zaten kuruluysa gizli anahtar boş bırakılabilir (var olan korunur).
 */
function validateCold(input, existingMode, err) {
  if (input === undefined || input === null) return null;
  const mode = String(input.mode ?? '');
  if (!COLD_MODES.includes(mode)) err('cold.mode', 'cold_mode_invalid');
  const hotDays = Number(input.hotDays ?? COLD_DEFAULTS.hotDays);
  if (!intIn(hotDays, 7, 3650)) err('cold.hotDays', 'hot_days_invalid');
  const hotMode = String(input.hotMode ?? COLD_DEFAULTS.hotMode);
  if (!HOT_MODES.includes(hotMode)) err('cold.hotMode', 'hot_mode_invalid');
  const hotDiskPercent = Number(input.hotDiskPercent ?? COLD_DEFAULTS.hotDiskPercent);
  if (!intIn(hotDiskPercent, 50, 95)) err('cold.hotDiskPercent', 'hot_disk_percent_invalid');
  const out = { mode, hotDays, hotMode, hotDiskPercent };
  if (mode === 'off') return out;
  out.backupLockDays = Number(input.backupLockDays ?? COLD_DEFAULTS.backupLockDays);
  if (!intIn(out.backupLockDays, 1, 3650)) err('cold.backupLockDays', 'backup_lock_days_invalid');
  out.coldYears = Number(input.coldYears ?? COLD_DEFAULTS.coldYears);
  if (!intIn(out.coldYears, 1, 30)) err('cold.coldYears', 'cold_years_invalid');
  out.bucket = String(input.bucket ?? '').trim() || COLD_DEFAULTS.bucket;
  if (!COLD_BUCKET.test(out.bucket)) err('cold.bucket', 'cold_bucket_invalid');
  if (mode === 'vault') {
    // Vault to another server: install.sh --cold-mode vault (the password is not written to .env or the command line: it is passed through an environment variable).
    out.vaultHost = String(input.vaultHost ?? '').trim();
    if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test(out.vaultHost)) err('cold.vaultHost', 'vault_host_invalid');
    out.vaultSshUser = String(input.vaultSshUser ?? 'root').trim() || 'root';
    if (!/^[a-z_][a-z0-9_-]{0,31}$/.test(out.vaultSshUser)) err('cold.vaultSshUser', 'vault_user_invalid');
    out.vaultSshPort = Number(input.vaultSshPort ?? 22);
    if (!intIn(out.vaultSshPort, 1, 65535)) err('cold.vaultSshPort', 'vault_port_invalid');
    out.vaultHostKey = String(input.vaultHostKey ?? '').trim();
    if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test(out.vaultHostKey)) err('cold.vaultHostKey', 'vault_host_key_invalid');
    out.vaultPassword = typeof input.vaultPassword === 'string' ? input.vaultPassword : '';
    if (out.vaultPassword === '' || out.vaultPassword.length > 256) err('cold.vaultPassword', 'vault_password_required');
    return out;
  }
  if (mode !== 'external') return out;
  const { endpoint, secure } = normalizeColdEndpoint(input.endpoint);
  out.endpoint = endpoint;
  const issue = coldEndpointIssue(endpoint);
  if (issue) err('cold.endpoint', issue);
  out.secure = secure ?? bool(input.secure);
  out.accessKey = String(input.accessKey ?? '').trim();
  if (!coldKeyOk(out.accessKey, 3)) err('cold.accessKey', 'cold_access_key_invalid');
  out.secretKey = typeof input.secretKey === 'string' ? input.secretKey : '';
  if (out.secretKey === '') {
    if (existingMode !== 'external') err('cold.secretKey', 'cold_secret_key_required');
  } else if (!coldKeyOk(out.secretKey, 8)) err('cold.secretKey', 'cold_secret_key_invalid');
  return out;
}

// Backup location (install.sh --backup-location): the settings backup, the ClickHouse backup (excluding the activity table) and the copy of the activity logs outside the server.
// minio: locked store (the cold store must be on); sftp: any Linux server (the password is not written to .env, it is passed through an environment variable);
// none: later from the Backup settings. null if no input (install.sh default: the locked store if the cold store is on).
export const BACKUP_LOCATIONS = ['minio', 'sftp', 'none'];
const BACKUP_SFTP_USER = /^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/;
const BACKUP_SFTP_HOST = /^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/;
const BACKUP_SFTP_PATH = /^\/[A-Za-z0-9._/-]{0,250}$/;

function validateBackup(input, cold, err) {
  if (input === undefined || input === null) return null;
  const location = String(input.location ?? '');
  if (!BACKUP_LOCATIONS.includes(location)) err('backup.location', 'backup_location_invalid');
  const out = { location };
  if (location === 'minio') {
    if (!cold || cold.mode === 'off') err('backup.location', 'backup_location_needs_cold');
    out.lockDays = Number(input.lockDays ?? cold?.backupLockDays ?? COLD_DEFAULTS.backupLockDays);
    if (!intIn(out.lockDays, 1, 3650)) err('backup.lockDays', 'backup_lock_days_invalid');
  } else if (location === 'sftp') {
    out.sftpHost = String(input.sftpHost ?? '').trim();
    if (!BACKUP_SFTP_HOST.test(out.sftpHost)) err('backup.sftpHost', 'backup_sftp_host_invalid');
    out.sftpPort = input.sftpPort === undefined || input.sftpPort === null || input.sftpPort === '' ? 22 : Number(input.sftpPort);
    if (!intIn(out.sftpPort, 1, 65535)) err('backup.sftpPort', 'backup_sftp_port_invalid');
    out.sftpUser = String(input.sftpUser ?? '').trim();
    if (!BACKUP_SFTP_USER.test(out.sftpUser)) err('backup.sftpUser', 'backup_sftp_user_invalid');
    out.sftpPath = String(input.sftpPath ?? '').trim();
    if (!BACKUP_SFTP_PATH.test(out.sftpPath) || !sftpPathOk(out.sftpPath)) err('backup.sftpPath', 'backup_sftp_path_invalid');
    out.sftpHostKey = normalizeHostKey(input.sftpHostKey);
    if (!HOST_KEY.test(out.sftpHostKey)) err('backup.sftpHostKey', 'backup_sftp_host_key_invalid');
    out.sftpPassword = typeof input.sftpPassword === 'string' ? input.sftpPassword : '';
    if (!recoverSecretOk(out.sftpPassword, 1024)) err('backup.sftpPassword', 'backup_sftp_password_invalid');
  }
  return out;
}

/** SFTP yedek yeri bağlantı denemesi için girdi denetimi: { value, errors }. */
export function checkBackupSftpInput(input) {
  const errors = {};
  const value = validateBackup({ ...(input || {}), location: 'sftp' }, null, (field, code) => { errors[field] = code; });
  return { value, errors };
}

// Restore from backup (disaster recovery: install.sh --restore-from). The rules are the same as the checks of install.sh and the control-plane (-disaster-restore,
// backupdest.SFTPConfig.Validate). Secret values (password, store secret key, SFTP password) are not written to .env,
// they reach install.sh only through environment variables: so there is no .env character ban, only control characters are rejected.
export const INSTALL_MODES = ['new', 'recover'];
export const RECOVER_SOURCES = ['minio', 'sftp'];
export const RECOVER_DEFAULTS = { bucket: 'qubesight-worm', sftpPort: 22 };
const CONTROL_CHARS = /[\x00-\x1f\x7f]/;
const SFTP_HOST = /^[A-Za-z0-9._:-]{1,253}$/;
const SFTP_USER = /^[A-Za-z0-9._@][A-Za-z0-9._@+-]{0,127}$/;
// ssh.FingerprintSHA256 format: "SHA256:" + 43 characters of unpadded base64 (the control-plane compares exactly; the trailing "=" is dropped).
const HOST_KEY = /^SHA256:[A-Za-z0-9+/]{43}$/;
const recoverSecretOk = (s, max) => typeof s === 'string' && s.length >= 1 && s.length <= max && !CONTROL_CHARS.test(s);

/** SFTP yedek klasörü: mutlak ve sade (Go path.Clean ile aynı kalır), kök değil. */
export function sftpPathOk(p) {
  if (typeof p !== 'string' || !p.startsWith('/') || p.length > 1024 || CONTROL_CHARS.test(p)) return false;
  const segs = p.slice(1).split('/');
  return segs.every((s) => s !== '' && s !== '.' && s !== '..');
}

/** "SHA256:abc…=" → "SHA256:abc…" (boşluk ve dolgu atılır; önek büyük/küçük harf duyarsız yazılabilir). */
export function normalizeHostKey(raw) {
  const s = String(raw ?? '').trim().replace(/=+$/, '');
  return /^sha256:/i.test(s) ? `SHA256:${s.slice(7)}` : s;
}

/**
 * Yedek parolası (var olan yedeğin parolası; yeni parola değildir). install.sh boş olmayan parolayı internal/backupkey kuralıyla denetler
 * (en az 12 karakter, baştaki/sondaki boşluk yok): bu kurala uymayan bir parola hiçbir yedeğe ait olamaz, kurulum başlamadan söylenir.
 */
export function recoverPassphraseIssue(p) {
  if (typeof p !== 'string') return 'recover_passphrase_required';
  // Empty: the default password (qubesight) is tried; backups taken before a password was set are encrypted with it.
  if (p === '') return '';
  return backupPassphraseIssue(p) ? 'recover_passphrase_format' : '';
}

/** Yedek yeri + parola denetimi (sihirbazın "Yedeği sına"sı için): { value, errors }. */
export function checkRecoverInput(input) {
  const errors = {};
  const value = validateRecover(input, (field, code) => { errors[field] = code; });
  return { value, errors };
}

function validateRecover(input, err) {
  const r = input || {};
  const source = String(r.source ?? '');
  if (!RECOVER_SOURCES.includes(source)) err('recover.source', 'recover_source_invalid');
  const out = { source };
  if (source === 'minio') {
    const { endpoint, secure } = normalizeColdEndpoint(r.endpoint);
    out.endpoint = endpoint;
    const issue = coldEndpointIssue(endpoint);
    if (issue) err('recover.endpoint', issue === 'cold_endpoint_underscore' ? 'recover_endpoint_underscore' : 'recover_endpoint_invalid');
    out.secure = secure ?? bool(r.secure);
    out.bucket = String(r.bucket ?? '').trim() || RECOVER_DEFAULTS.bucket;
    if (!COLD_BUCKET.test(out.bucket)) err('recover.bucket', 'recover_bucket_invalid');
    out.accessKey = String(r.accessKey ?? '').trim();
    if (!recoverSecretOk(out.accessKey, 256)) err('recover.accessKey', 'recover_access_key_invalid');
    out.secretKey = typeof r.secretKey === 'string' ? r.secretKey : '';
    if (!recoverSecretOk(out.secretKey, 256)) err('recover.secretKey', 'recover_secret_key_invalid');
  } else if (source === 'sftp') {
    out.sftpHost = String(r.sftpHost ?? '').trim().replace(/^\[(.*)\]$/, '$1');
    if (!SFTP_HOST.test(out.sftpHost)) err('recover.sftpHost', 'recover_sftp_host_invalid');
    out.sftpPort = r.sftpPort === undefined || r.sftpPort === null || r.sftpPort === '' ? RECOVER_DEFAULTS.sftpPort : Number(r.sftpPort);
    if (!intIn(out.sftpPort, 1, 65535)) err('recover.sftpPort', 'recover_sftp_port_invalid');
    out.sftpUser = String(r.sftpUser ?? '').trim();
    if (!SFTP_USER.test(out.sftpUser)) err('recover.sftpUser', 'recover_sftp_user_invalid');
    out.sftpPath = String(r.sftpPath ?? '').trim();
    if (!sftpPathOk(out.sftpPath)) err('recover.sftpPath', 'recover_sftp_path_invalid');
    out.sftpHostKey = normalizeHostKey(r.sftpHostKey);
    if (!HOST_KEY.test(out.sftpHostKey)) err('recover.sftpHostKey', 'recover_host_key_invalid');
    out.sftpPassword = typeof r.sftpPassword === 'string' ? r.sftpPassword : '';
    if (!recoverSecretOk(out.sftpPassword, 1024)) err('recover.sftpPassword', 'recover_sftp_password_invalid');
  }
  // SEC-02 #12: on restore into the cluster the product SSH key in the backup is added to the root account only if approved. This is the value the operator approved as the fingerprint shown
  // in "Test the backup" (install.sh --trust-backup-ssh-key); install.sh adds the key only if the fingerprint is the same.
  // Empty: no approval, the key is not added.
  out.trustProductKey = r.trustProductKey === undefined || r.trustProductKey === null || r.trustProductKey === '' ? '' : normalizeHostKey(r.trustProductKey);
  if (out.trustProductKey && !HOST_KEY.test(out.trustProductKey)) err('recover.trustProductKey', 'recover_trust_key_invalid');
  out.passphrase = typeof r.passphrase === 'string' ? r.passphrase : '';
  const pIssue = recoverPassphraseIssue(out.passphrase);
  if (pIssue) err('recover.passphrase', pIssue);
  // Empty = the hot-day count in the restored settings. Same range as install.sh --restore-hot-days (7-3650).
  const hot = r.hotDays;
  if (hot === undefined || hot === null || hot === '') out.hotDays = null;
  else {
    out.hotDays = Number(hot);
    if (!intIn(out.hotDays, 7, 3650)) err('recover.hotDays', 'recover_hot_days_invalid');
  }
  return out;
}

/**
 * input: istemciden gelen seçenekler. ctx: { existingAdmin: bool (yönetici zaten tanımlı: parola/kullanıcı yok sayılır),
 *   existingColdMode: .env'deki soğuk depo kipi (harici depo kuruluysa gizli anahtar boş bırakılabilir) }.
 * input.installMode: 'new' (varsayılan) | 'recover' (yedekten dön: yönetici, sıcak/soğuk veri ve yeni yedek parolası sorulmaz; yedekten gelir).
 * Çıktı: { ok, errors:[{field, code}], value } — value yalnızca ok ise anlamlıdır.
 */
export function validateOptions(input, ctx = {}) {
  const errors = [];
  const err = (field, code) => errors.push({ field, code });
  const value = {};

  const mode = input.installMode === undefined || input.installMode === null || input.installMode === '' ? 'new' : String(input.installMode);
  if (!INSTALL_MODES.includes(mode)) err('installMode', 'install_mode_invalid');
  value.mode = mode === 'recover' ? 'recover' : 'new';

  if (value.mode === 'recover') {
    // Users and their passwords come from the restored database; the server only generates a temporary password for the first start that is not shown.
    value.adminUser = '';
    value.passwordMode = 'recover';
    value.adminPassword = '';
  } else if (ctx.existingAdmin) {
    value.adminUser = '';
    value.passwordMode = 'existing';
    value.adminPassword = '';
  } else {
    const user = String(input.adminUser ?? '').trim();
    if (!ADMIN_USER.test(user)) err('adminUser', 'admin_user_invalid');
    value.adminUser = user;
    value.passwordMode = input.passwordMode === 'custom' ? 'custom' : 'generate';
    if (value.passwordMode === 'custom') {
      for (const code of passwordIssues(input.adminPassword)) err('adminPassword', code);
      value.adminPassword = String(input.adminPassword ?? '');
    } else {
      value.adminPassword = '';
    }
  }

  const host = String(input.publicHost ?? '').trim();
  if (!HOST.test(host)) err('publicHost', 'host_invalid');
  value.publicHost = host;

  const bind = String(input.bindPublic ?? '0.0.0.0').trim();
  if (!IPV4.test(bind) || bind.split('.').some((n) => Number(n) > 255)) err('bindPublic', 'bind_invalid');
  value.bindPublic = bind;

  // Log entry virtual IP (optional): IPv4[/8-30]. Traffic to the virtual IP only reaches ports bound to all addresses.
  const vip = String(input.vip ?? '').trim();
  if (vip) {
    const [addr, prefix] = vip.split('/');
    const okAddr = IPV4.test(addr) && addr.split('.').every((n) => Number(n) <= 255);
    const okPrefix = prefix === undefined || (/^\d{1,2}$/.test(prefix) && Number(prefix) >= 8 && Number(prefix) <= 30);
    if (!okAddr || !okPrefix) err('vip', 'vip_invalid');
    else if (addr === host) err('vip', 'vip_self');
    else if (bind !== '0.0.0.0') err('vip', 'vip_bind');
  }
  value.vip = vip;
  value.vipClear = !vip && input.vipClear === true;

  const tz = String(input.timezone ?? '').trim();
  if (tz && !TZ.test(tz)) err('timezone', 'tz_invalid');
  value.timezone = tz;

  // The product's default language (install.sh --language): empty = install.sh decides.
  const language = String(input.language ?? '').trim();
  if (language && language !== 'tr' && language !== 'en') err('language', 'language_invalid');
  value.language = language === 'tr' || language === 'en' ? language : '';

  value.ports = {};
  const seen = new Map();
  for (const key of PORT_KEYS) {
    const n = Number(input.ports?.[key]);
    if (!Number.isInteger(n) || n < 1 || n > 65535) {
      err(`ports.${key}`, 'port_invalid');
      continue;
    }
    value.ports[key] = n;
    const proto = key === 'snmp' ? 'udp' : 'tcp';
    const id = `${proto}:${n}`;
    if (seen.has(id)) {
      err(`ports.${key}`, 'port_duplicate');
      err(`ports.${seen.get(id)}`, 'port_duplicate');
    } else {
      seen.set(id, key);
    }
  }

  const p = input.profiles || {};
  // The update service exists in every install (Patch Management does not work without it): it is not an option.
  // Embedded language model: if there is no choice (an old saved form) null -> no flag goes to install.sh, the existing install's choice does not change.
  value.profiles = { restore: bool(p.restore), updater: true, minio: bool(p.minio), assistant: p.assistant === undefined || p.assistant === null ? null : bool(p.assistant) };

  const s = input.sizing || {};
  const tps = s.tps === null || s.tps === undefined || s.tps === '' ? null : Number(s.tps);
  if (tps !== null && (!Number.isInteger(tps) || tps < 1 || tps > 1_000_000)) err('sizing.tps', 'tps_invalid');
  value.sizing = {
    tps,
    ingestPath: s.ingestPath === 'kafka' ? 'kafka' : 'syslog',
    sqlProfile: s.sqlProfile === 'heavy' ? 'heavy' : 'simple',
    apply: bool(s.apply, true),
  };
  value.build = bool(input.build, true);
  // Data directory: empty = install directory; filled = install.sh --data-dir (first install only; server.mjs rejects the change on an installed system).
  const dd = typeof input.dataDir === 'string' ? input.dataDir.trim().replace(/\/+$/, '') : '';
  if (dd && !validDataDir(dd)) err('dataDir', 'data_dir_invalid');
  value.dataDir = dd;
  if (value.mode === 'recover') {
    // Hot/cold data, backup settings and the backup password come from the restored settings: not asked here, ignored even if sent.
    value.cold = null;
    value.backupPassphrase = '';
    value.recover = validateRecover(input.recover, err);
    // If "Test the backup" could not read the backup (no image): Network/Components were filled with defaults. Only the fields the user changed are given to install.sh;
    // for the rest install.sh applies the install settings in the backup (lib/runner.mjs buildInstallArgs).
    const rin = input.recover || {};
    value.recover.profileFallback = rin.profileFallback === true;
    value.recover.changed = Array.isArray(rin.changed) ? [...new Set(rin.changed.filter((k) => RECOVER_CHANGEABLE.includes(k)))] : [];
    return { ok: errors.length === 0, errors, value };
  }
  value.recover = null;
  value.cold = validateCold(input.cold, ctx.existingColdMode || '', err);
  value.backup = validateBackup(input.backup, value.cold, err);
  // Backup password: given to install.sh through an environment variable, not written to .env; if empty it is asked in the UI after the install.
  value.backupPassphrase = typeof input.backupPassphrase === 'string' ? input.backupPassphrase : '';
  const bpIssue = backupPassphraseIssue(value.backupPassphrase);
  if (bpIssue) err('backupPassphrase', bpIssue);

  return { ok: errors.length === 0, errors, value };
}
