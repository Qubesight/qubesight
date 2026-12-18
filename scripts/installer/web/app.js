// QubeSight installation wizard UI (dependency-free). All texts are written with textContent (no HTML injection).
import { getLang, initialLang, LANGS, setLang, t } from './i18n.js';

const root = document.getElementById('app');
const STORE_KEY = 'qs-installer-form';
const MODE_KEY = 'qs-installer-mode';
const INSTALL_MODES = ['new', 'recover'];
const RECOVER_SECRETS = ['passphrase', 'secretKey', 'sftpPassword']; // secret fields of restore-from-backup: not kept in the browser
const PORT_ORDER = ['ui', 'api', 'syslog', 'kafka', 'snmp', 'clickhouseHttp', 'clickhouseNative'];
const BASIC_PORTS = ['ui'];
const GIB = 1024 ** 3;

// ---------------------------------------------------------------- helpers
function h(tag, props, ...kids) {
  const el = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') el.className = v;
    else if (k === 'style') Object.assign(el.style, v); // CSSOM: not blocked by the CSP
    else if (k.startsWith('on')) el.addEventListener(k.slice(2), v);
    else if (k === 'value') el.value = v;
    else if (k === 'checked' || k === 'disabled' || k === 'selected' || k === 'open' || k === 'hidden') el[k] = Boolean(v);
    else el.setAttribute(k, v === true ? '' : String(v));
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    el.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return el;
}
const clear = (el) => { while (el.firstChild) el.removeChild(el.firstChild); };
const fmtDur = (ms) => {
  const s = Math.max(0, Math.round(ms / 1000));
  return s >= 3600 ? `${Math.floor(s / 3600)}:${String(Math.floor((s % 3600) / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}` : `${Math.floor(s / 60)}:${String(s % 60).padStart(2, '0')}`;
};
const isLoopbackHost = () => ['localhost', '127.0.0.1', '[::1]'].includes(location.hostname);

async function copyText(text) {
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch { /* yedek yola geç */ }
  const ta = h('textarea', { style: { position: 'fixed', opacity: '0' } });
  ta.value = text;
  document.body.append(ta);
  ta.select();
  let ok = false;
  try { ok = document.execCommand('copy'); } catch { /* izin yok */ }
  ta.remove();
  return ok;
}

// ---------------------------------------------------------------- (i) bilgi simgesi
// Field and section explanations sit behind a small, accessible button: on hover (150 ms), on click (stays open), on keyboard focus;
// they close on Esc, outside click and focus loss; only one explanation is open at a time. The body is always in the DOM (screen readers read it) and is drawn
// on body (not clipped). Warnings, security notes, validation errors and irreversible-result texts are NOT moved HERE: they stay visible.
const INFO_IN_MS = 150;
const INFO_OUT_MS = 250;
let infoOpen = null;
let infoTimer = 0;
let infoSeq = 0;
function closeInfo() {
  clearTimeout(infoTimer);
  if (!infoOpen) return;
  infoOpen.pop.hidden = true;
  infoOpen.btn.setAttribute('aria-expanded', 'false');
  infoOpen = null;
}
function placeInfo(btn, pop) {
  pop.style.left = '0px';
  pop.style.top = '0px';
  pop.hidden = false;
  const r = btn.getBoundingClientRect();
  const margin = 8;
  const gap = 6;
  let top = r.top - pop.offsetHeight - gap;
  if (top < margin) top = r.bottom + gap;
  const left = Math.max(margin, Math.min(r.left + r.width / 2 - pop.offsetWidth / 2, window.innerWidth - pop.offsetWidth - margin));
  pop.style.left = `${left}px`;
  pop.style.top = `${top}px`;
}
function openInfo(entry) {
  clearTimeout(infoTimer);
  if (infoOpen && infoOpen !== entry) closeInfo();
  infoOpen = entry;
  entry.btn.setAttribute('aria-expanded', 'true');
  placeInfo(entry.btn, entry.pop);
}
function infoBtn(text, name) {
  infoSeq += 1;
  const popId = `info-pop-${infoSeq}`;
  const btn = h('button', { type: 'button', class: 'info-btn', 'data-testid': 'info-btn', 'aria-label': name ? t('info.labelFor', { name }) : t('info.label'), 'aria-expanded': 'false', 'aria-controls': popId, 'aria-describedby': popId }, 'i');
  const pop = h('div', { id: popId, class: 'info-pop', role: 'tooltip', 'data-info-content': '', hidden: true }, text);
  document.body.append(pop);
  const entry = { btn, pop, pinned: false };
  const later = (fn, ms) => { clearTimeout(infoTimer); infoTimer = setTimeout(fn, ms); };
  const hoverIn = () => later(() => openInfo(entry), INFO_IN_MS);
  const hoverOut = () => { if (!entry.pinned) later(closeInfo, INFO_OUT_MS); };
  for (const el of [btn, pop]) {
    el.addEventListener('mouseenter', hoverIn);
    el.addEventListener('mouseleave', hoverOut);
  }
  btn.addEventListener('click', () => {
    if (infoOpen === entry && entry.pinned) { entry.pinned = false; closeInfo(); } else { entry.pinned = true; openInfo(entry); }
  });
  btn.addEventListener('focus', () => { if (btn.matches(':focus-visible')) openInfo(entry); });
  btn.addEventListener('blur', (e) => { if (!pop.contains(e.relatedTarget)) { entry.pinned = false; closeInfo(); } });
  return btn;
}
document.addEventListener('keydown', (e) => {
  if (e.key === 'Escape' && infoOpen) {
    const btn = infoOpen.btn;
    infoOpen.pinned = false;
    closeInfo();
    btn.focus({ preventScroll: true });
    e.stopPropagation();
  }
}, true);
document.addEventListener('pointerdown', (e) => {
  if (infoOpen && !infoOpen.btn.contains(e.target) && !infoOpen.pop.contains(e.target)) { infoOpen.pinned = false; closeInfo(); }
});
window.addEventListener('resize', closeInfo);
// Required-field marker (visible *; aria-required/required on the field itself for screen readers).
const req = (text) => [text, h('span', { class: 'req', 'aria-hidden': 'true' }, ' *')];
// Explanation under the label: after drawing the step, foldHints() moves it to the (i) icon next to the label (explanation only; not warning/security text).
const foldHint = (key, vars) => h('p', { class: 'hint', 'data-fold': '' }, t(key, vars));
function foldHints(scope) {
  for (const p of scope.querySelectorAll('p[data-fold]')) {
    const field = p.closest('.field');
    const label = field && (field.querySelector(':scope > label') || field.querySelector(':scope > .label'));
    if (!label) { p.removeAttribute('data-fold'); continue; }
    const name = label.textContent.replace(/\s*\*\s*$/, '').trim();
    const btn = infoBtn(p.textContent, name);
    if (label.tagName === 'LABEL') {
      const row = h('div', { class: 'label-row' });
      label.before(row);
      row.append(label, btn);
    } else {
      label.append(' ', btn);
    }
    p.remove();
  }
}

// ---------------------------------------------------------------- durum
const S = {
  fatal: null,
  csrf: '',
  info: null,
  step: 'mode',
  reached: 0,
  mode: loadMode(), // 'new' | 'recover' (restore from backup)
  pre: null,
  preLoading: false,
  preError: null,
  form: null,
  confirm: '',
  portStatus: {},
  portTimer: null,
  sizing: { state: 'idle', key: '', result: null, error: '' },
  sizingTimer: null,
  inst: null,
  since: 0,
  lines: [],
  pollTimer: null,
  handover: { phase: 'idle', error: null, startedAt: 0 },
  startError: null,
  finished: false,
  refresh: null,
  recoverCheckMsg: null, // the last result of "Test the backup" ({ text, cls }): visible again when the step is redrawn
};

function defaultForm(pre) {
  const d = pre.defaults;
  const addr = pre.host.addresses[0];
  return {
    adminUser: d.adminUser || 'admin',
    passwordMode: 'generate',
    adminPassword: '',
    publicHost: d.publicHost && d.publicHost !== 'localhost' ? d.publicHost : addr ? addr.address : pre.host.hostname || 'localhost',
    bindPublic: d.bindPublic || '0.0.0.0',
    vip: d.ingestVip || '',
    vipWas: d.ingestVip || '',
    // Time zone of the existing installation; for a new installation the SERVER's time zone (not the browser's: product times follow the server; 2.0.108).
    timezone: d.timezone || (pre.host && pre.host.timezone) || 'UTC',
    ports: { ...d.ports },
    profiles: { ...d.profiles },
    sizing: { tps: d.expected.tps || '', ingestPath: d.expected.ingestPath || 'syslog', sqlProfile: d.expected.sqlProfile || 'simple', apply: true },
    // Build: off if an offline bundle exists or this version's images are ready (install.sh does not build with a ready image either).
    build: pre.images ? pre.images.buildDefault : true,
    // Data directory: on a first install the largest suitable disk is suggested; a saved choice (QUBESIGHT_DATA_DIR) or an installation that has data does not change ('' = as is).
    dataDir: pre.storage && !pre.storage.locked ? pre.storage.recommended || '' : '',
    cold: coldDefaults(d.cold),
    recover: recoverDefaults(),
  };
}

// Restore from backup: backup location and backup password. Rules are the same as on the server (lib/validate.mjs).
function recoverDefaults() {
  return { source: 'minio', endpoint: '', bucket: 'qubesight-worm', secure: false, accessKey: '', secretKey: '',
    sftpHost: '', sftpPort: 22, sftpUser: '', sftpPath: '', sftpHostKey: '', sftpPassword: '', passphrase: '', hotDays: '' };
}

// Hot/cold data form: the choice in .env (if none, local MinIO on a new install, off for an install that predates the cold store). The secret key never comes back.
function coldDefaults(c) {
  const d = c || { defaultMode: 'local', hotDays: 365, coldYears: 5, bucket: 'qubesight-worm', endpoint: '', secure: false, accessKey: '', hasSecret: false };
  return { mode: d.defaultMode, hotDays: d.hotDays, hotMode: d.hotMode || 'disk', hotDiskPercent: d.hotDiskPercent || 85, backupLockDays: d.backupLockDays || 30,
    coldYears: d.coldYears, bucket: d.bucket, endpoint: d.endpoint, secure: d.secure, accessKey: d.accessKey, secretKey: '', hasSecret: d.hasSecret,
    vaultHost: d.vaultHost || '', vaultSshUser: d.vaultSshUser || 'root', vaultSshPort: d.vaultSshPort || 22, vaultHostKey: d.vaultHostKey || '', vaultPassword: '',
    backupPass: '', backupPass2: '',
    // Backup location: '' = follow the cold store (locked store if on, otherwise later).
    backupLocation: '', bkSftpHost: '', bkSftpPort: 22, bkSftpUser: '', bkSftpPath: '/srv/qubesight-yedek', bkSftpHostKey: '', bkSftpPassword: '', bkSftpChecked: '' };
}

function saveForm() {
  if (!S.form) return;
  try {
    const { adminPassword, ...rest } = S.form; // password and cold store secret key are never stored
    if (rest.cold) rest.cold = { ...rest.cold, secretKey: '', vaultPassword: '', vaultChecked: '', backupPass: '', backupPass2: '', bkSftpPassword: '', bkSftpChecked: '' }; // backup, vault and SFTP passwords are not stored either
    if (rest.recover) rest.recover = { ...rest.recover, ...Object.fromEntries(RECOVER_SECRETS.map((k) => [k, ''])), checked: '' };
    sessionStorage.setItem(STORE_KEY, JSON.stringify(rest));
  } catch { /* depolama yok */ }
}
function loadMode() {
  try {
    const m = sessionStorage.getItem(MODE_KEY);
    return INSTALL_MODES.includes(m) ? m : 'new';
  } catch { return 'new'; }
}
function saveMode() {
  try { sessionStorage.setItem(MODE_KEY, S.mode); } catch { /* depolama yok */ }
}
function loadSavedForm() {
  try {
    const raw = sessionStorage.getItem(STORE_KEY);
    return raw ? JSON.parse(raw) : null;
  } catch { return null; }
}

// ---------------------------------------------------------------- API
class ApiError extends Error {
  constructor(status, body) {
    super((body && body.error) || `http_${status}`);
    this.status = status;
    this.body = body || {};
  }
}

async function api(method, path, body) {
  const headers = {};
  if (method !== 'GET') {
    headers['content-type'] = 'application/json';
    headers['x-qs-csrf'] = S.csrf;
  }
  let res;
  try {
    res = await fetch(path, { method, headers, body: method === 'GET' ? undefined : JSON.stringify(body ?? {}), credentials: 'same-origin' });
  } catch (e) {
    throw new ApiError(0, { error: 'unreachable' });
  }
  let json = null;
  try { json = await res.json(); } catch { /* gövde yok */ }
  if (res.status === 401 || res.status === 403) {
    if (!json || json.error !== 'csrf_invalid') {
      S.fatal = (json && json.error) || 'no_session';
      stopPolling();
      renderAll();
    }
  }
  if (!res.ok) throw new ApiError(res.status, json);
  return json;
}

// ---------------------------------------------------------------- iskelet
const LOGO = () => {
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', '0 0 24 24');
  const path = document.createElementNS('http://www.w3.org/2000/svg', 'path');
  path.setAttribute('d', 'M12 3.5l7 4v9l-7 4-7-4v-9zM12 12l7-4M12 12v8.5M12 12L5 8');
  svg.append(path);
  return svg;
};

// This server's place in the cluster on restore ("Test the backup" response): standalone | first | rejoin.
const recoverPlace = () => (S.mode === 'recover' && S.form && S.form.recover && S.form.recover.place) || null;
const isRejoin = () => { const p = recoverPlace(); return Boolean(p && p.mode === 'rejoin'); };
// Product SSH key fingerprint to approve on cluster rejoin (first returning / rejoin) (if "Test the backup" read it), otherwise ''.
const productKeyToConfirm = () => { const p = recoverPlace(); return p && (p.mode === 'first' || p.mode === 'rejoin') ? S.form.recover.productKeyFp || '' : ''; };
// On restore into the cluster, whether network and component values really came from the backup/cluster: the wizard placed the node (ports are the cluster node template's)
// or the backup has install settings (install_profile). In an old backup (no install settings) the values are defaults: the steps are asked.
const rejoinFromBackup = () => { const p = recoverPlace(); return Boolean(p && p.mode === 'rejoin' && p.fromBackup); };
// Fields the user changed themselves in the Network and Components steps (on restore only these go to install.sh as "given";
// if "Test the backup" could not read the backup: for the rest install.sh uses the install settings in the backup).
const markTouched = (k) => { S.form.touched = { ...(S.form.touched || {}), [k]: true }; };

function visibleSteps() {
  // Restore from backup: no administrator and data retention steps (users, retention and backup settings come from the backup); the backup location is asked instead.
  // On restore into the cluster Network and Components are not asked either: values come from its place in the cluster and the install settings in the backup (shown in the summary).
  if (S.mode === 'recover') return ['mode', 'check', 'backup', ...(rejoinFromBackup() ? [] : ['network', 'components']), 'capacity', 'review', 'install', 'done'];
  const adminExists = S.pre && S.pre.defaults.adminBootstrapped;
  return ['mode', 'check', ...(adminExists ? [] : ['admin']), 'network', 'components', 'storage', 'capacity', 'review', 'install', 'done'];
}

function renderAll() {
  S.refresh = null; // so that the previous step's paint function does not touch the new DOM
  clear(root);
  document.title = t('app.title');
  const langBtn = h('button', { class: 'lang', type: 'button', 'data-testid': 'lang-toggle', onclick: () => { setLang(getLang() === 'tr' ? 'en' : 'tr'); renderAll(); } }, t('lang.switch'));
  const top = h('div', { class: 'topbar' },
    h('div', { class: 'brand' }, h('div', { class: 'logo' }, LOGO()), h('div', null, h('h1', null, t('app.title')), h('p', null, t('app.subtitle')))),
    h('div', { class: 'top-actions' }, S.info && S.info.version ? h('span', { class: 'chip' }, t('app.version', { v: S.info.version })) : null, langBtn));
  const wrap = h('div', { class: 'wrap' }, top);
  root.append(wrap);

  if (S.fatal) {
    wrap.append(fatalCard());
    return;
  }
  if (!S.info) {
    wrap.append(h('div', { class: 'card' }, h('p', { class: 'lead' }, t('check.running'))));
    return;
  }
  const steps = visibleSteps();
  const idx = Math.max(0, steps.indexOf(S.step));
  wrap.append(h('p', { class: 'step-compact', 'data-testid': 'step-compact' }, `${t('nav.step', { n: idx + 1, total: steps.length })} — ${t(`step.${S.step}`)}`));
  wrap.append(
    h('ol', { class: 'stepper', 'data-testid': 'stepper' },
      steps.map((id, i) => {
        const done = i < idx;
        const current = id === S.step;
        const clickable = i <= S.reached && !['install', 'done'].includes(S.step) && !['install', 'done'].includes(id);
        const inner = [h('span', { class: 'num' }, done ? '✓' : String(i + 1)), h('span', { class: 'label' }, t(`step.${id}`))];
        return h('li', { class: `${done ? 'done' : ''} ${current ? 'current' : ''}`, 'data-step': id, 'aria-current': current ? 'step' : undefined },
          clickable ? h('button', { type: 'button', onclick: () => go(id) }, inner) : inner);
      })));

  if (S.info.remote && location.protocol === 'http:' && !isLoopbackHost()) {
    wrap.append(h('div', { class: 'callout warn', 'data-testid': 'http-warning' }, h('span', { class: 'icon' }, '!'), h('div', null, h('strong', null, t('warn.http.title')), h('p', null, t('warn.http.body')))));
  }
  const stage = h('div', { id: 'stage', 'data-testid': 'stage' });
  wrap.append(stage);
  wrap.append(h('p', { class: 'footer' }, `${S.info.hostname} · ${S.info.repo}`));
  if (S.info.tls) {
    // Certificate fingerprint: compared with the value in the browser's warning (the only basis for trusting a self-signed certificate).
    wrap.append(h('p', { class: 'footer', 'data-testid': 'tls-chip' }, `\u{1F512} ${t('tls.chip', { fp: S.info.tls.fingerprint })} `, infoBtn(t('tls.help'), t('tls.chipName'))));
    if (S.info.tls.persisted === false) wrap.append(h('p', { class: 'footer', 'data-testid': 'tls-temporary' }, t('tls.temporary')));
  }
  mountStep(stage);
  foldHints(stage);
}

function fatalCard() {
  const key = `fatal.${S.fatal}`;
  const cmd = 'npm run setup';
  return h('div', { class: 'card fatal', 'data-testid': 'fatal' },
    h('h2', null, t('fatal.title')),
    h('p', { class: 'lead' }, t(key) === key ? t('fatal.no_session') : t(key)),
    h('p', null, t('fatal.howto')),
    h('pre', { class: 'mono' }, cmd),
    h('div', null, h('button', { class: 'btn primary', type: 'button', onclick: () => location.reload() }, t('fatal.retry'))));
}

function card(title, lead, info) {
  const h2 = h('h2', { tabindex: '-1', 'data-testid': 'step-title' }, title, info ? [' ', infoBtn(info, title)] : null);
  const el = h('div', { class: 'card', 'data-testid': 'step-card' }, h2, lead ? h('p', { class: 'lead' }, lead) : null);
  return { el, h2 };
}

function actionsRow({ back, next, nextLabel, nextDisabled, extra, testid }) {
  const right = h('div', { class: 'right' }, extra || null);
  const nextBtn = next ? h('button', { class: 'btn primary', type: 'button', disabled: nextDisabled, onclick: next, 'data-testid': testid || 'next' }, nextLabel || t('nav.next')) : null;
  if (nextBtn) right.append(nextBtn);
  return { el: h('div', { class: 'actions' }, back ? h('button', { class: 'btn', type: 'button', onclick: back, 'data-testid': 'back' }, t('nav.back')) : h('span'), right), nextBtn };
}

function go(id) {
  const steps = visibleSteps();
  if (!steps.includes(id)) return;
  S.step = id;
  S.reached = Math.max(S.reached, steps.indexOf(id));
  S.refresh = null;
  renderAll();
  const title = root.querySelector('[data-testid="step-title"]');
  if (title) title.focus({ preventScroll: true });
  window.scrollTo({ top: 0 });
}
const nextOf = (id) => { const s = visibleSteps(); return s[s.indexOf(id) + 1]; };
const prevOf = (id) => { const s = visibleSteps(); return s[s.indexOf(id) - 1]; };

function mountStep(container) {
  const mounts = { mode: mountMode, check: mountCheck, admin: mountAdmin, backup: mountBackup, network: mountNetwork, components: mountComponents, storage: mountStorage, capacity: mountCapacity, review: mountReview, install: mountInstall, done: mountDone };
  (mounts[S.step] || mountMode)(container);
}

// ---------------------------------------------------------------- 0. install type
function mountMode(container) {
  const { el } = card(t('mode.title'), t('mode.intro'));
  const nav = actionsRow({ next: () => go(nextOf('mode')) });
  const choice = (value) => h('label', { class: `choice ${S.mode === value ? 'selected' : ''}`, 'data-install-mode': value },
    h('input', { type: 'radio', name: 'install-mode', value, checked: S.mode === value, 'data-testid': `install-mode-${value}`, onchange: () => setMode(value) }),
    h('div', null, h('div', { class: 't' }, t(`mode.${value}`)), h('div', { class: 'd' }, t(`mode.${value}.hint`))));
  const choices = h('div', { class: 'field', role: 'radiogroup', 'aria-label': t('mode.title') }, INSTALL_MODES.map(choice));
  const note = h('div', { class: 'callout info', hidden: S.mode !== 'recover', 'data-testid': 'recover-needs' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('mode.recover.needs')));
  function setMode(value) {
    if (S.mode === value) return;
    S.mode = value;
    S.reached = 0; // steps changed: go through the following steps in order again
    saveMode();
    renderAll(); // so that the step indicator shows the new steps
    const radio = root.querySelector(`[data-testid="install-mode-${value}"]`);
    if (radio) radio.focus();
  }
  el.append(choices, note, nav.el);
  container.append(el);
  if (!S.pre && !S.preLoading) void loadPreflight(); // start the system check in the background
}

// ---------------------------------------------------------------- 1. system check
function checkText(c) {
  const p = c.params || {};
  switch (c.id) {
    case 'docker': return c.status === 'ok' ? t('check.docker.ok', p) : t(`check.docker.fail.${p.reason || 'unreachable'}`);
    case 'files': return c.status === 'ok' ? t('check.files.ok', p) : t('check.files.fail', { missing: (p.missing || []).join(', ') });
    case 'ports': return c.status === 'ok' ? t('check.ports.ok') : t('check.ports.warn', { busy: (p.busy || []).map((b) => `${b.port}/${b.proto}`).join(', ') });
    case 'bundle': return t(`check.bundle.${c.status === 'ok' ? 'ok' : 'info'}`, { ...p, model: p.model ? t('check.bundle.model') : '' });
    case 'compose': return c.status === 'ok' ? t('check.compose.ok', p) : t('check.compose.fail');
    case 'bash': return c.status === 'ok' ? (p.version ? t('check.bash.ok', p) : t('check.bash.ok.noversion')) : t('check.bash.fail');
    default: return t(`check.${c.id}.${c.status}`, p);
  }
}

const MARKS = { ok: '✓', warn: '!', fail: '✕', info: 'i' };

async function loadPreflight() {
  S.preLoading = true;
  S.preError = null;
  if (S.refresh) S.refresh();
  try {
    S.pre = await api('GET', '/api/preflight');
    if (!S.form) S.form = Object.assign(defaultForm(S.pre), loadSavedForm() || {}, { adminPassword: '' });
    const coldFromEnv = coldDefaults(S.pre.defaults.cold);
    S.form.cold = { ...coldFromEnv, ...(S.form.cold || {}), secretKey: '', hasSecret: coldFromEnv.hasSecret, backupPass: '', backupPass2: '' };
    S.form.recover = { ...recoverDefaults(), ...(S.form.recover || {}) }; // secret fields written in this session are kept (they are not in a saved form anyway)
    if (S.form.ports) S.form.ports = { ...S.pre.defaults.ports, ...S.form.ports };
  } catch (e) {
    S.preError = e.message;
  } finally {
    S.preLoading = false;
    if (S.refresh) S.refresh();
  }
}

function mountCheck(container) {
  const { el } = card(t('check.title'), t('check.intro'));
  const list = h('ul', { class: 'checks', 'data-testid': 'check-list' });
  const extra = h('div');
  const nav = actionsRow({ back: () => go(prevOf('check')), next: () => go(nextOf('check')), nextDisabled: true, extra: h('button', { class: 'btn', type: 'button', onclick: () => void loadPreflight(), 'data-testid': 'recheck' }, t('nav.recheck')) });
  el.append(list, extra, nav.el);
  container.append(el);

  const paint = () => {
    clear(list);
    clear(extra);
    if (S.preLoading && !S.pre) {
      list.append(h('li', { class: 'info' }, h('span', { class: 'mark' }, '…'), h('div', { class: 'body' }, t('check.running'))));
      nav.nextBtn.disabled = true;
      return;
    }
    if (S.preError) {
      list.append(h('li', { class: 'fail' }, h('span', { class: 'mark' }, '✕'), h('div', { class: 'body' }, t('fatal.unreachable'))));
      nav.nextBtn.disabled = true;
      return;
    }
    const pre = S.pre;
    for (const c of pre.checks) {
      const fix = c.id === 'docker' && c.status === 'fail' ? t(`check.docker.fix.${(c.params || {}).reason || 'unreachable'}`) : '';
      list.append(h('li', { class: c.status, 'data-check': c.id, 'data-status': c.status },
        h('span', { class: 'mark' }, MARKS[c.status] || 'i'),
        h('div', { class: 'body' }, h('div', null, checkText(c)), fix ? h('p', { class: 'fix' }, fix) : null, c.id === 'docker' && c.params && c.params.detail ? h('p', { class: 'fix mono' }, c.params.detail) : null)));
    }
    extra.append(h('p', { class: 'machine' }, `${t('check.machine')}: ${t('check.machine.line', { platform: pre.host.platform, arch: pre.host.arch, node: pre.host.node })}`));
    if (pre.existing.running > 0) {
      const url = `${location.protocol}//${location.hostname}:${pre.defaults.ports.ui}`;
      extra.append(h('div', { class: 'callout info', 'data-testid': 'existing-install' }, h('span', { class: 'icon' }, 'i'), h('div', null, h('strong', null, t('check.existing.title')), h('p', null, t('check.existing.body')),
        pre.defaults.ports.ui === Number(location.port) ? null : h('a', { class: 'btn small', href: url, target: '_blank', rel: 'noopener' }, t('check.existing.open')))));
    }
    if (!pre.ok) extra.append(h('div', { class: 'callout error' }, h('span', { class: 'icon' }, '✕'), h('p', null, t('check.blocked'))));
    nav.nextBtn.disabled = !pre.ok || S.preLoading;
  };
  S.refresh = paint;
  if (!S.pre && !S.preLoading) void loadPreflight();
  else paint();
}

// ---------------------------------------------------------------- 2. administrator
const USER_RE = /^[A-Za-z_][A-Za-z0-9_.-]{2,127}$/;
const BAD_PW_CHARS = /[\s"'`$#\\]/;
function passwordRules(pw, confirm) {
  const classes = [/[a-z]/, /[A-Z]/, /\d/, /[^A-Za-z0-9]/].filter((re) => re.test(pw)).length;
  return { length: pw.length >= 12, classes: classes >= 3, chars: pw.length > 0 && !BAD_PW_CHARS.test(pw), match: pw.length > 0 && pw === confirm };
}
function adminValid() {
  const f = S.form;
  if (!USER_RE.test(f.adminUser.trim())) return false;
  if (f.passwordMode === 'custom') return Object.values(passwordRules(f.adminPassword, S.confirm)).every(Boolean);
  return true;
}

function mountAdmin(container) {
  const f = S.form;
  const { el } = card(t('admin.title'), t('admin.intro'), t('admin.intro.info'));
  const nav = actionsRow({ back: () => go(prevOf('admin')), next: () => go(nextOf('admin')), nextDisabled: !adminValid(), testid: 'next' });
  const userErr = h('p', { class: 'err', hidden: true }, t('admin.user.hint'));
  const user = h('input', { class: 'input', id: 'admin-user', 'data-testid': 'admin-user', type: 'text', autocomplete: 'username', spellcheck: 'false', value: f.adminUser, oninput: (e) => { f.adminUser = e.target.value; update(); } });
  const customBox = h('div', { hidden: f.passwordMode !== 'custom', 'data-testid': 'custom-password-box' });
  const pw = h('input', { class: 'input', id: 'admin-password', 'data-testid': 'admin-password', type: 'password', autocomplete: 'new-password', value: f.adminPassword, oninput: (e) => { f.adminPassword = e.target.value; update(); } });
  const cf = h('input', { class: 'input', id: 'admin-confirm', 'data-testid': 'admin-confirm', type: 'password', autocomplete: 'new-password', value: S.confirm, oninput: (e) => { S.confirm = e.target.value; update(); } });
  const toggle = h('button', { class: 'btn small', type: 'button', onclick: () => { const show = pw.type === 'password'; pw.type = cf.type = show ? 'text' : 'password'; toggle.textContent = show ? t('nav.hide') : t('nav.show'); } }, t('nav.show'));
  const rule = (key, label) => h('li', { 'data-rule': key }, label);
  const rules = h('ul', { class: 'rules', 'data-testid': 'password-rules' }, rule('length', t('admin.rule.length')), rule('classes', t('admin.rule.classes')), rule('chars', t('admin.rule.chars')), rule('match', t('admin.rule.match')));
  customBox.append(
    h('div', { class: 'field' }, h('label', { for: 'admin-password' }, req(t('admin.password'))), h('div', { class: 'inline' }, pw, toggle)),
    h('div', { class: 'field' }, h('label', { for: 'admin-confirm' }, req(t('admin.confirm'))), cf, rules));

  const mode = (value, titleKey, hintKey) => {
    const input = h('input', { type: 'radio', name: 'pwmode', value, checked: f.passwordMode === value, 'data-testid': `mode-${value}`, onchange: () => { f.passwordMode = value; customBox.hidden = value !== 'custom'; syncChoice(); update(); } });
    return h('label', { class: `choice ${f.passwordMode === value ? 'selected' : ''}`, 'data-mode': value }, input, h('div', null, h('div', { class: 't' }, t(titleKey)), hintKey ? h('div', { class: 'd' }, t(hintKey)) : null));
  };
  const choices = h('div', { class: 'field' }, mode('generate', 'admin.mode.generate', 'admin.mode.generate.hint'), mode('custom', 'admin.mode.custom'));
  const syncChoice = () => choices.querySelectorAll('.choice').forEach((c) => c.classList.toggle('selected', c.dataset.mode === f.passwordMode));

  function update() {
    const ok = USER_RE.test(f.adminUser.trim());
    user.classList.toggle('invalid', !ok);
    userErr.hidden = ok;
    const r = passwordRules(f.adminPassword, S.confirm);
    rules.querySelectorAll('li').forEach((li) => li.classList.toggle('met', Boolean(r[li.dataset.rule])));
    nav.nextBtn.disabled = !adminValid();
    saveForm();
  }
  el.append(h('div', { class: 'field' }, h('label', { for: 'admin-user' }, req(t('admin.user'))), user, foldHint('admin.user.hint'), userErr), choices, customBox, nav.el);
  container.append(el);
  update();
}

// ---------------------------------------------------------------- 2b. backup location (restore from backup)
// Rules are the same as on the server (lib/validate.mjs: validateRecover); the server still checks.
const CTRL_RE = /[\x00-\x1f\x7f]/;
const normHostKey = (v) => { const x = String(v || '').trim().replace(/=+$/, ''); return /^sha256:/i.test(x) ? `SHA256:${x.slice(7)}` : x; };
function recoverIssues() {
  const r = S.form.recover;
  const out = {};
  const secretOk = (v, max) => typeof v === 'string' && v.length >= 1 && v.length <= max && !CTRL_RE.test(v);
  if (r.source === 'minio') {
    const ep = String(r.endpoint || '').trim().replace(/^https?:\/\//i, '').split('/')[0];
    const m = /^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\]):(\d{1,5})$/.exec(ep);
    if (!m || Number(m[3]) < 1 || Number(m[3]) > 65535) out.endpoint = ep.replace(/:\d*$/, '').includes('_') ? 'recover.err.endpoint_underscore' : 'recover.err.endpoint';
    if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test(String(r.bucket || '').trim() || 'qubesight-worm')) out.bucket = 'recover.err.bucket';
    if (!secretOk(String(r.accessKey || '').trim(), 256)) out.accessKey = 'recover.err.access_key';
    if (!secretOk(r.secretKey, 256)) out.secretKey = 'recover.err.secret_key';
  } else {
    if (!/^[A-Za-z0-9._:-]{1,253}$/.test(String(r.sftpHost || '').trim().replace(/^\[(.*)\]$/, '$1'))) out.sftpHost = 'recover.err.sftp_host';
    const port = r.sftpPort === '' ? 22 : Number(r.sftpPort);
    if (!Number.isInteger(port) || port < 1 || port > 65535) out.sftpPort = 'recover.err.sftp_port';
    if (!/^[A-Za-z0-9._@][A-Za-z0-9._@+-]{0,127}$/.test(String(r.sftpUser || '').trim())) out.sftpUser = 'recover.err.sftp_user';
    const p = String(r.sftpPath || '').trim();
    if (!p.startsWith('/') || p.length > 1024 || CTRL_RE.test(p) || !p.slice(1).split('/').every((x) => x !== '' && x !== '.' && x !== '..')) out.sftpPath = 'recover.err.sftp_path';
    if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test(normHostKey(r.sftpHostKey))) out.sftpHostKey = 'recover.err.host_key';
    if (!secretOk(r.sftpPassword, 1024)) out.sftpPassword = 'recover.err.sftp_password';
  }
  const pp = r.passphrase || '';
  // Empty: the default password (qubesight) is tried.
  if (pp !== '' && ([...pp].length < 12 || pp.trim() !== pp)) out.passphrase = 'recover.err.passphrase_format';
  if (r.hotDays !== '' && r.hotDays !== null && r.hotDays !== undefined && !(Number.isInteger(Number(r.hotDays)) && Number(r.hotDays) >= 7 && Number(r.hotDays) <= 3650)) out.hotDays = 'recover.err.hot_days';
  return out;
}
const recoverValid = () => Boolean(S.form && S.form.recover) && Object.keys(recoverIssues()).length === 0;

function mountBackup(container) {
  const r = S.form.recover;
  const { el } = card(t('recover.title'), t('recover.intro'), t('recover.intro.info'));
  const nav = actionsRow({ back: () => go(prevOf('backup')), next: () => go(nextOf('backup')) });
  const errs = {};
  const inputs = {};
  const touched = new Set(); // the error is shown once the field is filled or left (so that an empty form does not turn all red at once)
  const errEl = (k) => (errs[k] = h('p', { class: 'err', hidden: true, id: `recover-${k}-error`, 'data-testid': `recover-error-${k}` }));
  const input = (k, props = {}) => (inputs[k] = h('input', { class: 'input', id: `recover-${k}`, 'data-testid': `recover-${k}`, spellcheck: 'false', autocomplete: 'off', value: r[k] ?? '', 'aria-describedby': `recover-${k}-error`,
    oninput: (e) => { r[k] = props.type === 'number' ? (e.target.value === '' ? '' : Number(e.target.value)) : e.target.value; touched.add(k); update(); },
    onblur: () => { touched.add(k); update(); }, ...props }));
  const RECOVER_REQUIRED = new Set(['endpoint', 'accessKey', 'secretKey', 'sftpHost', 'sftpUser', 'sftpPassword', 'sftpPath', 'sftpHostKey']);
  const field = (k, labelKey, props, hintKey) => h('div', { class: 'field' }, h('label', { for: `recover-${k}` }, RECOVER_REQUIRED.has(k) ? req(t(labelKey)) : t(labelKey)), input(k, props), hintKey && hintKey !== 'recover.sftpHostKey.hint' ? foldHint(hintKey) : hintKey ? h('p', { class: 'hint' }, t(hintKey)) : null, errEl(k));
  const sourceChoice = (value) => h('label', { class: `choice ${r.source === value ? 'selected' : ''}`, 'data-recover-source': value },
    h('input', { type: 'radio', name: 'recover-source', value, checked: r.source === value, 'data-testid': `recover-source-${value}`, onchange: () => { r.source = value; update(); } }),
    h('div', null, h('div', { class: 't' }, t(`recover.source.${value}`)), h('div', { class: 'd' }, t(`recover.source.${value}.hint`))));
  const sources = h('div', { class: 'field', role: 'radiogroup', 'aria-label': t('recover.source') }, h('div', { class: 'label' }, t('recover.source')), ['minio', 'sftp'].map(sourceChoice));
  const secureBox = h('input', { type: 'checkbox', id: 'recover-secure', checked: Boolean(r.secure), 'data-testid': 'recover-secure', onchange: (e) => { r.secure = e.target.checked; update(); } });
  const minio = h('div', { 'data-testid': 'recover-minio' },
    h('div', { class: 'row' }, field('endpoint', 'recover.endpoint', { type: 'text', placeholder: '192.0.2.20:9100' }, 'recover.endpoint.hint'), field('bucket', 'recover.bucket', { type: 'text', placeholder: 'qubesight-worm' })),
    h('label', { class: 'choice selected', for: 'recover-secure' }, secureBox, h('div', null, h('div', { class: 't' }, t('recover.secure')), h('div', { class: 'd' }, t('recover.secure.hint')))),
    h('div', { class: 'row' }, field('accessKey', 'recover.accessKey', { type: 'text' }), field('secretKey', 'recover.secretKey', { type: 'password' })));
  const sftp = h('div', { 'data-testid': 'recover-sftp' },
    h('div', { class: 'row' }, field('sftpHost', 'recover.sftpHost', { type: 'text', placeholder: '192.0.2.50' }), field('sftpPort', 'recover.sftpPort', { type: 'number', min: '1', max: '65535', inputmode: 'numeric' })),
    h('div', { class: 'row' }, field('sftpUser', 'recover.sftpUser', { type: 'text' }), field('sftpPassword', 'recover.sftpPassword', { type: 'password' })),
    field('sftpPath', 'recover.sftpPath', { type: 'text', placeholder: '/srv/qubesight-backup' }, 'recover.sftpPath.hint'),
    field('sftpHostKey', 'recover.sftpHostKey', { type: 'text', placeholder: 'SHA256:…' }, 'recover.sftpHostKey.hint'));
  const pass = input('passphrase', { type: 'password' });
  const toggle = h('button', { class: 'btn small', type: 'button', 'data-testid': 'recover-passphrase-toggle', 'aria-controls': 'recover-passphrase', onclick: () => { const show = pass.type === 'password'; pass.type = show ? 'text' : 'password'; toggle.textContent = show ? t('nav.hide') : t('nav.show'); } }, t('nav.show'));
  const passBox = h('div', { class: 'field' }, h('label', { for: 'recover-passphrase' }, t('recover.passphrase')), h('div', { class: 'inline' }, pass, toggle), h('p', { class: 'hint' }, t('recover.passphrase.hint')), errEl('passphrase'));
  const hot = field('hotDays', 'recover.hotDays', { type: 'number', min: '7', max: '3650', inputmode: 'numeric', placeholder: t('recover.hotDays.placeholder') }, 'recover.hotDays.hint');
  const restored = h('div', { class: 'callout info', 'data-testid': 'recover-restored-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('recover.restored')));
  // Test the backup: the location + latest backup + password are tried before installation (nothing is written). If the details change it must be tested again.
  const checkMsg = h('p', { class: S.recoverCheckMsg ? S.recoverCheckMsg.cls : 'hint', 'data-testid': 'recover-check-result' }, S.recoverCheckMsg ? S.recoverCheckMsg.text : '');
  const setCheckMsg = (text, cls) => { S.recoverCheckMsg = { text, cls }; checkMsg.textContent = text; checkMsg.className = cls; };
  const checkBtn = h('button', { type: 'button', class: 'btn', 'data-testid': 'recover-check', onclick: async () => {
    setCheckMsg(t('recover.check.running'), 'hint');
    checkBtn.disabled = true;
    const stepsBefore = visibleSteps().join();
    try {
      const res = await api('POST', '/api/recover/check', recoverPayload(r));
      if (res.ok || res.code === 'no_image') r.checked = recoverCheckKey(r);
      // Location unknown (e.g. the image is not built yet): Network and Components are asked; so that install.sh can use the settings in the backup only the values the user
      // changed are sent (r.described empty).
      if (!res.ok) { r.place = null; r.described = ''; r.productKeyFp = ''; r.productKeyComment = ''; r.trustedKey = ''; }
      if (res.ok) {
        applyRecoverDescription(r, res);
        setCheckMsg(`${t('recover.check.ok', { backup: res.backup || '', host: res.source_host || '?', version: res.source_version || '?' })} ${placeText(r.place)}`.trim(), 'hint ok');
      } else if (res.code === 'schema_newer') {
        // The backup was taken with a newer version than this bundle: said before the install starts (cannot continue).
        setCheckMsg(res.required_version ? t('recover.check.schema_newer', { required: res.required_version, version: res.source_version || '?' }) : t('recover.check.schema_newer.unknown'), 'err');
      } else {
        setCheckMsg(t(`recover.check.${res.code || 'check_failed'}`) + (res.fingerprint ? ` ${res.fingerprint}` : '') + (res.message && !['passphrase'].includes(res.code) ? ` (${res.message})` : ''), 'err');
      }
    } catch { setCheckMsg(t('recover.check.check_failed'), 'err'); }
    checkBtn.disabled = false;
    saveForm();
    // Restoring into the cluster removes (or brings back) the Network and Components steps: the step indicator is redrawn.
    if (visibleSteps().join() !== stepsBefore) renderAll();
    else update();
  } }, t('recover.check'));
  const checkBox = h('div', { class: 'field' }, checkBtn, checkMsg);
  el.append(restored, sources, minio, sftp, passBox, hot, checkBox, nav.el);
  container.append(el);

  function update() {
    sources.querySelectorAll('.choice').forEach((x) => x.classList.toggle('selected', x.dataset.recoverSource === r.source));
    minio.hidden = r.source !== 'minio';
    sftp.hidden = r.source !== 'sftp';
    // An address written with https:// means HTTPS (the server interprets it the same way); http:// is a plain connection.
    const scheme = /^(https?):\/\//i.exec(String(r.endpoint || '').trim());
    if (scheme) secureBox.checked = r.secure = scheme[1].toLowerCase() === 'https';
    const issues = recoverIssues();
    for (const [k, p] of Object.entries(errs)) {
      const show = Boolean(issues[k]) && (touched.has(k) || (r[k] !== '' && r[k] !== undefined && r[k] !== null));
      p.hidden = !show;
      p.textContent = show ? t(issues[k]) : '';
      if (inputs[k]) {
        inputs[k].classList.toggle('invalid', show);
        if (show) inputs[k].setAttribute('aria-invalid', 'true');
        else inputs[k].removeAttribute('aria-invalid');
      }
    }
    checkBtn.disabled = Object.keys(issues).length > 0;
    nav.nextBtn.disabled = Object.keys(issues).length > 0 || r.checked !== recoverCheckKey(r);
    saveForm();
  }
  S.refresh = update;
  update();
}

// Tested backup details (secret values included; in memory only): if changed they must be tested again.
function recoverCheckKey(r) {
  const where = r.source === 'minio' ? [r.endpoint, r.bucket, r.secure, r.accessKey, r.secretKey] : [r.sftpHost, r.sftpPort, r.sftpUser, r.sftpPath, normHostKey(r.sftpHostKey), r.sftpPassword];
  return JSON.stringify([r.source, ...where, r.passphrase]);
}

function recoverPayload(r) {
  return { source: r.source, endpoint: String(r.endpoint || '').trim(), bucket: String(r.bucket || '').trim(), secure: Boolean(r.secure), accessKey: String(r.accessKey || '').trim(),
    secretKey: r.secretKey || '', sftpHost: String(r.sftpHost || '').trim(), sftpPort: r.sftpPort === '' ? 22 : Number(r.sftpPort), sftpUser: String(r.sftpUser || '').trim(),
    sftpPath: String(r.sftpPath || '').trim(), sftpHostKey: normHostKey(r.sftpHostKey), sftpPassword: r.sftpPassword || '', passphrase: r.passphrase || '' };
}

// Short description of the place in the cluster ("Test the backup" result and summary).
function placeText(place) {
  if (!place || !place.mode) return '';
  // Restoring into the cluster, the backup has no install settings for this server: network and component settings are asked.
  const key = place.mode === 'rejoin' && !place.fromBackup ? 'recover.place.rejoin.noprofile' : `recover.place.${place.mode}`;
  return t(key, { node: place.node || '?' });
}

const PROFILE_PORTS = [['ui', 'ui'], ['api', 'api'], ['syslog', 'syslog'], ['kafka', 'kafka'], ['snmp', 'snmp'], ['clickhouseHttp', 'clickhouse_http'], ['clickhouseNative', 'clickhouse_native']];
/**
 * "Yedeği sına"nın okuduğu yedek: bu sunucunun kümedeki yeri ve yedekteki kurulum ayarları (portlar, dinleme adresi, saat dilimi, bileşenler,
 * sunucu adresi; tek sunucuda sanal IP). Kümede yerine dönüşte değerler buradan gelir ve Ağ/Bileşenler adımları atlanır; tek sunucu ya da ilk
 * düğümde bu adımlar yedektekiyle doldurulur (aynı yedek için bir kez: kullanıcının sonradan değiştirdiği korunur).
 */
function applyRecoverDescription(r, res) {
  const f = S.form;
  const s = res.settings || {};
  const c = res.cluster || {};
  r.fromProfile = Boolean(res.install_profile);
  r.place = c.mode ? { mode: c.mode, node: c.node || '', layout: c.layout || '', address: c.address || '', fromBackup: c.layout === 'wizard' || r.fromProfile } : null;
  r.sourceVersion = res.source_version || '';
  r.guiFingerprint = res.gui_fingerprint || '';
  // Product SSH key to add to the root account on cluster restore (SEC-02 #12): the fingerprint is shown in the summary and approval is requested. If another key
  // was read the earlier approval does not apply.
  r.productKeyFp = res.product_key_fingerprint || '';
  r.productKeyComment = res.product_key_comment || '';
  if (r.trustedKey !== r.productKeyFp) r.trustedKey = '';
  r.described = res.backup || '?'; // backup read: Network/Components values were filled from the backup, all are given to install.sh
  const rejoin = c.mode === 'rejoin';
  if (!rejoin && r.prefilled === res.backup) return;
  r.prefilled = res.backup || '';
  if (s.public_host) f.publicHost = s.public_host;
  if (s.bind_public) f.bindPublic = s.bind_public;
  if (s.timezone) f.timezone = s.timezone;
  if (s.ports) for (const [k, key] of PROFILE_PORTS) if (Number.isInteger(s.ports[key])) f.ports[k] = s.ports[key];
  if (typeof s.restore === 'boolean') f.profiles.restore = s.restore;
  // In a cluster the virtual IP is in the cluster definition (the cluster job sets it up); on a single server it is filled from the backup.
  if (rejoin) f.vip = '';
  else if (s.vip) f.vip = s.vip;
  S.portStatus = {};
}

// ---------------------------------------------------------------- 3. network
const portLabel = (k) => t(`network.port.${k}`);

function portConflicts() {
  const seen = new Map();
  const dup = new Set();
  for (const k of PORT_ORDER) {
    const id = `${k === 'snmp' ? 'udp' : 'tcp'}:${S.form.ports[k]}`;
    if (seen.has(id)) { dup.add(k); dup.add(seen.get(id)); } else seen.set(id, k);
  }
  return dup;
}
// Virtual IP field: empty or IPv4[/8-30]; binding to all addresses is required (the server side applies the same rules).
function vipIssue() {
  const f = S.form;
  const v = (f.vip || '').trim();
  if (!v) return '';
  const [addr, prefix] = v.split('/');
  const okAddr = /^(?:\d{1,3}\.){3}\d{1,3}$/.test(addr) && addr.split('.').every((n) => Number(n) <= 255);
  const okPrefix = prefix === undefined || (/^\d{1,2}$/.test(prefix) && Number(prefix) >= 8 && Number(prefix) <= 30);
  if (!okAddr || !okPrefix) return 'network.vip.invalid';
  if (addr === f.publicHost.trim()) return 'network.vip.self';
  if (f.bindPublic !== '0.0.0.0') return 'network.vip.bind';
  return '';
}
function networkValid() {
  const f = S.form;
  if (!/^[A-Za-z0-9._:-]{1,253}$/.test(f.publicHost.trim())) return false;
  if (vipIssue()) return false;
  for (const k of PORT_ORDER) {
    const n = Number(f.ports[k]);
    if (!Number.isInteger(n) || n < 1 || n > 65535) return false;
  }
  if (portConflicts().size) return false;
  return !PORT_ORDER.some((k) => S.portStatus[k] && S.portStatus[k].free === false);
}

function mountNetwork(container) {
  const f = S.form;
  const { el } = card(t('network.title'), t('network.intro'), t('network.intro.info'));
  const nav = actionsRow({ back: () => go(prevOf('network')), next: () => go(nextOf('network')), nextDisabled: !networkValid() });
  const hostErr = h('p', { class: 'err', hidden: true }, t('network.host.hint'));
  const host = h('input', { class: 'input', id: 'public-host', 'data-testid': 'public-host', type: 'text', spellcheck: 'false', value: f.publicHost, oninput: (e) => { f.publicHost = e.target.value; markTouched('publicHost'); update(); } });
  const picks = [...new Set([...(S.pre.host.addresses || []).map((a) => a.address), S.pre.host.hostname, 'localhost'].filter(Boolean))];
  const chips = h('div', { class: 'chips' }, picks.map((p) => h('button', { class: 'pill', type: 'button', onclick: () => { host.value = f.publicHost = p; markTouched('publicHost'); update(); } }, p)));

  const bind = (value, titleKey, hintKey) => h('label', { class: `choice ${f.bindPublic === value ? 'selected' : ''}`, 'data-bind': value }, h('input', { type: 'radio', name: 'bind', value, checked: f.bindPublic === value, 'data-testid': `bind-${value}`, onchange: () => { f.bindPublic = value; markTouched('bindPublic'); bindBox.querySelectorAll('.choice').forEach((c) => c.classList.toggle('selected', c.dataset.bind === value)); saveForm(); } }), h('div', null, h('div', { class: 't' }, t(titleKey)), h('div', { class: 'd' }, t(hintKey))));
  const vipErr = h('p', { class: 'err', hidden: true, 'data-testid': 'vip-error' });
  const vip = h('input', { class: 'input', id: 'vip-address', 'data-testid': 'vip-address', type: 'text', spellcheck: 'false', placeholder: '192.168.1.200/24', value: f.vip || '', oninput: (e) => { f.vip = e.target.value; update(); } });
  const bindBox = h('div', { class: 'field' }, h('div', { class: 'label' }, t('network.bind')), bind('0.0.0.0', 'network.bind.all', 'network.bind.all.hint'), bind('127.0.0.1', 'network.bind.local', 'network.bind.local.hint'));

  const portRows = {};
  const makePort = (k) => {
    const input = h('input', { class: 'input', type: 'number', min: '1', max: '65535', inputmode: 'numeric', value: f.ports[k], 'data-testid': `port-${k}`, 'aria-label': portLabel(k), oninput: (e) => { f.ports[k] = e.target.value === '' ? '' : Number(e.target.value); markTouched(`ports.${k}`); schedulePortCheck(update); update(); } });
    const status = h('div', { class: 'status', 'data-testid': `port-status-${k}` });
    const row = h('div', { class: 'port', 'data-port': k }, h('div', { class: 'name' }, portLabel(k), k === 'ui' ? h('small', null, t('network.port.ui.hint')) : null), input, status);
    portRows[k] = { input, status, row };
    return row;
  };
  const basic = h('div', { class: 'ports' }, BASIC_PORTS.map(makePort), makePort('api'));
  const advanced = h('details', { class: 'adv' }, h('summary', null, t('network.ports.advanced')), h('div', { class: 'ports' }, PORT_ORDER.filter((k) => !BASIC_PORTS.includes(k) && k !== 'api').map(makePort)));
  const handoverNote = h('div', { class: 'callout info', hidden: true, 'data-testid': 'handover-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('network.handover.note', { port: S.info.installerPort })));

  const tz = h('input', { class: 'input', id: 'timezone', type: 'text', spellcheck: 'false', value: f.timezone, 'data-testid': 'timezone', oninput: (e) => { f.timezone = e.target.value; markTouched('timezone'); saveForm(); } });

  function paintPorts() {
    const dup = portConflicts();
    for (const k of PORT_ORDER) {
      const { status, input } = portRows[k];
      clear(status);
      const st = S.portStatus[k];
      const isDup = dup.has(k);
      input.classList.toggle('invalid', isDup || (st && st.free === false));
      if (isDup) status.append(h('span', { class: 'badge busy' }, t('network.port.busy')));
      else if (!st || st.port !== Number(f.ports[k])) status.append(h('span', { class: 'badge' }, t('network.port.checking')));
      else if (st.handover) status.append(h('span', { class: 'badge handover' }, t('network.port.handover')));
      else if (st.free) status.append(h('span', { class: 'badge free' }, t('network.port.free')));
      else {
        status.append(h('span', { class: 'badge busy' }, t('network.port.busy')));
        if (st.suggest) status.append(' ', h('button', { class: 'btn small', type: 'button', onclick: () => { f.ports[k] = st.suggest; markTouched(`ports.${k}`); input.value = st.suggest; schedulePortCheck(update, 0); update(); } }, t('network.port.suggest', { port: st.suggest })));
      }
    }
    handoverNote.hidden = Number(f.ports.ui) !== S.info.installerPort;
  }
  function update() {
    const ok = /^[A-Za-z0-9._:-]{1,253}$/.test(f.publicHost.trim());
    host.classList.toggle('invalid', !ok);
    hostErr.hidden = ok;
    const vi = vipIssue();
    vip.classList.toggle('invalid', !!vi);
    vipErr.hidden = !vi;
    vipErr.textContent = vi ? t(vi) : '';
    paintPorts();
    nav.nextBtn.disabled = !networkValid();
    saveForm();
  }
  el.append(
    h('div', { class: 'field' }, h('label', { for: 'public-host' }, req(t('network.host'))), host, foldHint('network.host.hint'), hostErr, chips),
    h('div', { class: 'field' }, h('label', { for: 'vip-address' }, t('network.vip')), vip, foldHint('network.vip.hint'), vipErr),
    bindBox,
    h('div', { class: 'field' }, h('div', { class: 'label' }, t('network.ports')), basic, handoverNote, advanced),
    h('div', { class: 'field' }, h('label', { for: 'timezone' }, t('network.tz')), tz, foldHint('network.tz.hint')),
    nav.el);
  container.append(el);
  S.refresh = update;
  update();
  schedulePortCheck(update, 0);
}

function schedulePortCheck(done, delay = 350) {
  clearTimeout(S.portTimer);
  S.portTimer = setTimeout(async () => {
    const ports = {};
    for (const k of PORT_ORDER) if (Number.isInteger(Number(S.form.ports[k]))) ports[k] = Number(S.form.ports[k]);
    try {
      const res = await api('POST', '/api/ports/check', { ports });
      S.portStatus = res.ports;
      if (S.refresh) S.refresh();
      if (done) done();
    } catch { /* oturum sorunu api() içinde işlenir */ }
  }, delay);
}

// ---------------------------------------------------------------- 4. components
function mountComponents(container) {
  const f = S.form;
  const { el } = card(t('components.title'), t('components.intro'), t('components.intro.info'));
  const nav = actionsRow({ back: () => go(prevOf('components')), next: () => go(nextOf('components')) });
  const toggle = (obj, key, titleKey, hintKey, testid) => {
    const input = h('input', { type: 'checkbox', checked: Boolean(obj[key]), role: 'switch', 'data-testid': testid, 'aria-label': t(titleKey), onchange: (e) => { obj[key] = e.target.checked; markTouched(key); saveForm(); } });
    return h('div', { class: 'toggle' }, h('div', { class: 'text' }, h('div', { class: 't' }, t(titleKey), ' ', infoBtn(t(hintKey), t(titleKey)))), h('label', { class: 'switch' }, input, h('span', { class: 'track' })));
  };
  // Embedded language model: this server's resources (from the pre-check) and the recommended minimum; a warning if they are not enough (same threshold as install.sh).
  const assistantNote = () => {
    const a = (S.pre && S.pre.assistant) || null;
    if (!a || !a.ncpu) return null;
    const vars = { gib: a.gib, ncpu: a.ncpu, minGib: a.minGib, minCpu: a.minCpu };
    return a.fits
      ? h('p', { class: 'hint', 'data-testid': 'assistant-resources' }, t('components.assistant.fits', vars))
      : h('div', { class: 'callout warn', 'data-testid': 'assistant-lowres' }, h('span', { class: 'icon' }, '!'), h('div', null, t('components.assistant.lowres', vars)));
  };
  el.append(
    h('p', { class: 'core' }, `${t('components.core')}: ${t('components.core.list')}`),
    toggle(f.profiles, 'restore', 'components.restore', 'components.restore.hint', 'toggle-restore'),
    toggle(f.profiles, 'minio', 'components.minio', 'components.minio.hint', 'toggle-minio'),
    toggle(f.profiles, 'assistant', 'components.assistant', 'components.assistant.hint', 'toggle-assistant'),
    assistantNote(),
    dataDiskBox(f),
    toggle(f, 'build', 'components.build', 'components.build.hint', 'toggle-build'),
    buildNote(),
    nav.el);
  container.append(el);
}

// Summary line: where the images come from (if they will be loaded from the bundle it does not say "existing images"; 2.0.138 EC2 P9).
function reviewBuildText(f) {
  if (f.build) return t('review.build.yes');
  const im = (S.pre && S.pre.images) || {};
  if (im.bundle && im.bundleMissing > 0) return t('review.build.bundle', { missing: im.bundleMissing });
  if (im.productReady) return t('review.build.ready', { v: im.version });
  return t('review.build.no');
}

// Explanation under the build switch: offline bundle / ready images (switch off by default) or the network is needed to build.
function buildNote() {
  const im = S.pre && S.pre.images;
  if (!im) return null;
  if (im.bundle) {
    return h('p', { class: 'hint', 'data-testid': 'build-bundle' }, t('components.build.bundle', { n: im.bundleImages, missing: im.bundleMissing }) + (im.model ? ` ${t('components.build.bundle.model')}` : ''));
  }
  if (im.productReady) return h('p', { class: 'hint', 'data-testid': 'build-ready' }, t('components.build.ready', { v: im.version }));
  return h('p', { class: 'hint', 'data-testid': 'build-needed' }, t('components.build.needed'));
}

// Data disk: the disk of the install directory and attached disks larger than it (free space, suggestion). The choice is made only on a first install (install.sh --data-dir).
function dataDiskBox(f) {
  const st = S.pre && S.pre.storage;
  if (!st) return null;
  const box = h('div', { class: 'field', 'data-testid': 'datadisk' }, h('div', { class: 'label' }, t('components.datadisk'), ' ', infoBtn(t('components.datadisk.info'), t('components.datadisk'))));
  if (st.locked) {
    box.append(h('p', { class: 'hint', 'data-testid': 'datadisk-locked' }, st.current ? t('components.datadisk.locked', { dir: st.current }) : t('components.datadisk.locked.install', { dir: st.install.path })));
    return box;
  }
  if (!st.candidates.length) {
    box.append(h('p', { class: 'hint', 'data-testid': 'datadisk-none' }, t('components.datadisk.none', { dir: st.install.path, gib: st.install.availGib })));
    return box;
  }
  const known = new Set(['', ...st.candidates.map((c) => c.path)]);
  const custom = h('input', { class: 'input', type: 'text', spellcheck: 'false', 'data-testid': 'datadisk-custom', placeholder: '/data/qubesight', value: known.has(f.dataDir) ? '' : f.dataDir,
    oninput: (e) => { f.dataDir = e.target.value.trim(); markTouched('dataDir'); saveForm(); paintErr(); box.querySelectorAll('input[name=datadisk]').forEach((r) => { r.checked = r.value === f.dataDir; }); sync(); } });
  const errP = h('p', { class: 'err', hidden: true }, t('components.datadisk.invalid'));
  const paintErr = () => { const v = f.dataDir; errP.hidden = !v || known.has(v) || /^\/[A-Za-z0-9._/-]+$/.test(v) && v !== '/' && !/\/\/|\/\.\.?(\/|$)/.test(v); };
  const sync = () => box.querySelectorAll('.choice').forEach((c) => c.classList.toggle('selected', c.dataset.dir === f.dataDir));
  const opt = (value, label, detail, testid) => {
    const input = h('input', { type: 'radio', name: 'datadisk', value, checked: f.dataDir === value, 'data-testid': testid,
      onchange: () => { f.dataDir = value; custom.value = ''; markTouched('dataDir'); saveForm(); paintErr(); sync(); } });
    return h('label', { class: `choice ${f.dataDir === value ? 'selected' : ''}`, 'data-dir': value }, input, h('div', null, h('div', { class: 't mono' }, label), h('div', { class: 'd' }, detail)));
  };
  st.candidates.forEach((c, i) => box.append(opt(c.path, c.path, t('components.datadisk.disk', { mount: c.mount, gib: c.availGib, total: c.totalGib }) + (i === 0 ? ` · ${t('components.datadisk.recommended')}` : ''), `datadisk-opt-${i}`)));
  box.append(opt('', t('components.datadisk.install'), t('components.datadisk.disk', { mount: st.install.mount || st.install.path, gib: st.install.availGib, total: st.install.totalGib }), 'datadisk-opt-install'));
  box.append(h('div', { class: 'field' }, h('label', null, t('components.datadisk.custom')), custom), errP,
    h('p', { class: 'hint' }, t('components.datadisk.hint')));
  paintErr();
  return box;
}

// ---------------------------------------------------------------- 5. data retention (hot / cold)
// Rules are the same as on the server (lib/validate.mjs); the server still checks.
function coldIssues() {
  const c = S.form.cold;
  const out = {};
  const intIn = (v, min, max) => v !== '' && Number.isInteger(Number(v)) && Number(v) >= min && Number(v) <= max;
  const keyOk = (k, min) => k.length >= min && k.length <= 128 && !/[\s"'`$#\\]/.test(k);
  if (c.hotMode === 'disk') { if (!intIn(c.hotDiskPercent, 50, 95)) out.hotDiskPercent = 'storage.err.hot_disk'; }
  else if (!intIn(c.hotDays, 7, 3650)) out.hotDays = 'storage.err.hot_days';
  const bp = c.backupPass || '';
  if (bp !== '' && [...bp].length < 12) out.backupPass = 'storage.err.backup_short';
  else if (bp !== '' && bp.trim() !== bp) out.backupPass = 'storage.err.backup_space';
  if (bp !== '' && (c.backupPass2 || '') !== bp) out.backupPass2 = 'storage.err.backup_mismatch';
  const loc = backupLocation(c);
  if (loc === 'minio' && !intIn(c.backupLockDays, 1, 3650)) out.backupLockDays = 'storage.err.backup_lock';
  if (loc === 'sftp') {
    if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test((c.bkSftpHost || '').trim())) out.bkSftpHost = 'storage.err.bk_host';
    if (!intIn(c.bkSftpPort, 1, 65535)) out.bkSftpPort = 'storage.err.bk_port';
    if (!/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test((c.bkSftpUser || '').trim())) out.bkSftpUser = 'storage.err.bk_user';
    const path = (c.bkSftpPath || '').trim();
    if (!/^\/[A-Za-z0-9._/-]{0,250}$/.test(path) || path.slice(1).split('/').some((x) => x === '' || x === '.' || x === '..')) out.bkSftpPath = 'storage.err.bk_path';
    if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test(normHostKey(c.bkSftpHostKey))) out.bkSftpHostKey = 'storage.err.bk_host_key';
    if (!c.bkSftpPassword) out.bkSftpPassword = 'storage.err.bk_password';
    if (Object.keys(out).length === 0 && c.bkSftpChecked !== bkSftpCheckKey(c)) out.bkSftpCheck = 'storage.err.bk_check';
  }
  if (c.mode === 'off') return out;
  if (!intIn(c.coldYears, 1, 30)) out.coldYears = 'storage.err.cold_years';
  if (!/^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$/.test((c.bucket || '').trim() || 'qubesight-worm')) out.bucket = 'storage.err.bucket';
  if (c.mode === 'vault') {
    if (!/^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$/.test((c.vaultHost || '').trim())) out.vaultHost = 'storage.err.vault_host';
    if (!/^[a-z_][a-z0-9_-]{0,31}$/.test((c.vaultSshUser || '').trim())) out.vaultSshUser = 'storage.err.vault_user';
    if (!intIn(c.vaultSshPort, 1, 65535)) out.vaultSshPort = 'storage.err.vault_port';
    if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test((c.vaultHostKey || '').trim())) out.vaultHostKey = 'storage.err.vault_host_key';
    if (!c.vaultPassword) out.vaultPassword = 'storage.err.vault_password';
    if (Object.keys(out).length === 0 && c.vaultChecked !== vaultCheckKey(c)) out.vaultCheck = 'storage.err.vault_check';
    return out;
  }
  if (c.mode !== 'external') return out;
  const ep = (c.endpoint || '').trim().replace(/^https?:\/\//i, '').split('/')[0];
  const m = /^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\]):(\d{1,5})$/.exec(ep);
  if (!m || Number(m[3]) < 1 || Number(m[3]) > 65535) out.endpoint = ep.replace(/:\d*$/, '').includes('_') ? 'storage.err.endpoint_underscore' : 'storage.err.endpoint';
  if (!keyOk((c.accessKey || '').trim(), 3)) out.accessKey = 'storage.err.access_key';
  if (c.secretKey === '') { if (!c.hasSecret) out.secretKey = 'storage.err.secret_required'; } else if (!keyOk(c.secretKey, 8)) out.secretKey = 'storage.err.secret_key';
  return out;
}

// Backup location: if not chosen, follow the cold store (locked store if on, otherwise later). The locked store cannot be chosen while the cold store is off.
function backupLocation(c) {
  const loc = c.backupLocation || (c.mode !== 'off' ? 'minio' : 'none');
  return loc === 'minio' && c.mode === 'off' ? 'none' : loc;
}
// Tested SFTP backup location (password included; in memory only): if changed it must be tested again.
function bkSftpCheckKey(c) {
  return [String(c.bkSftpHost || '').trim(), Number(c.bkSftpPort) || 22, String(c.bkSftpUser || '').trim(), String(c.bkSftpPath || '').trim(), normHostKey(c.bkSftpHostKey), c.bkSftpPassword || ''].join('\u0000');
}

// Tested vault details (password included; in memory only): if changed they must be tested again.
function vaultCheckKey(c) {
  return [String(c.vaultHost || '').trim(), Number(c.vaultSshPort) || 22, String(c.vaultSshUser || '').trim(), String(c.vaultHostKey || '').trim(), c.vaultPassword || ''].join('\u0000');
}

function mountStorage(container) {
  const c = S.form.cold;
  const { el } = card(t('storage.title'), t('storage.intro'), t('storage.intro.info'));
  const nav = actionsRow({ back: () => go(prevOf('storage')), next: () => go(nextOf('storage')) });
  const errs = {};
  const errEl = (k) => (errs[k] = h('p', { class: 'err', hidden: true, 'data-testid': `cold-error-${k}` }));
  const inputs = {};
  const input = (k, props) => (inputs[k] = h('input', { class: 'input', id: `cold-${k}`, 'data-testid': `cold-${k}`, spellcheck: 'false', autocomplete: 'off', value: c[k] ?? '', oninput: (e) => { c[k] = props.type === 'number' ? (e.target.value === '' ? '' : Number(e.target.value)) : e.target.value; update(); }, ...props }));
  const modeChoice = (value) => h('label', { class: `choice ${c.mode === value ? 'selected' : ''}`, 'data-cold-mode': value },
    h('input', { type: 'radio', name: 'cold-mode', value, checked: c.mode === value, 'data-testid': `cold-mode-${value}`, onchange: () => { c.mode = value; update(); } }),
    h('div', null, h('div', { class: 't' }, t(`storage.mode.${value}`)), h('div', { class: 'd' }, t(`storage.mode.${value}.hint`))));
  const modes = h('div', { class: 'field' }, h('div', { class: 'label' }, t('storage.mode')), ['local', 'vault', 'external', 'off'].map(modeChoice));
  const yearsField = h('div', { class: 'field' }, h('label', { for: 'cold-coldYears' }, t('storage.years')), input('coldYears', { type: 'number', min: '1', max: '30', inputmode: 'numeric' }), foldHint('storage.years.hint'), errEl('coldYears'));
  const bucketField = h('div', { class: 'field' }, h('label', { for: 'cold-bucket' }, t('storage.bucket')), input('bucket', { type: 'text', placeholder: 'qubesight-worm' }), foldHint('storage.bucket.hint'), errEl('bucket'));
  const secureBox = h('input', { type: 'checkbox', checked: Boolean(c.secure), 'data-testid': 'cold-secure', onchange: (e) => { c.secure = e.target.checked; update(); } });
  const secure = h('label', { class: 'choice selected' }, secureBox, h('div', null, h('div', { class: 't' }, t('storage.secure')), h('div', { class: 'd' }, t('storage.secure.hint'))));
  const secretHint = h('p', { class: 'hint' });
  const external = h('div', { 'data-testid': 'cold-external' },
    h('div', { class: 'field' }, h('label', { for: 'cold-endpoint' }, req(t('storage.endpoint'))), input('endpoint', { type: 'text', placeholder: '192.0.2.20:9100' }), foldHint('storage.endpoint.hint'), errEl('endpoint')),
    secure,
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-accessKey' }, req(t('storage.access'))), input('accessKey', { type: 'text' }), errEl('accessKey')),
      h('div', { class: 'field' }, h('label', { for: 'cold-secretKey' }, t('storage.secret')), input('secretKey', { type: 'password', autocomplete: 'new-password' }), secretHint, errEl('secretKey'))));
  // Vault to another server: the SSH host key is read from the server, the user compares it on the server's console and approves.
  const keyList = h('div', { class: 'hint', 'data-testid': 'vault-keys' });
  const scanBtn = h('button', { type: 'button', class: 'btn', 'data-testid': 'vault-scan', onclick: async () => {
    keyList.textContent = t('storage.vault.scanning');
    try {
      const res = await api('POST', '/api/vault/hostkey', { host: (c.vaultHost || '').trim(), port: Number(c.vaultSshPort) || 22 });
      const keys = (res && res.keys) || [];
      if (!keys.length) { keyList.textContent = t('storage.vault.noKeys'); return; }
      keyList.textContent = keys.map((k) => `${k.type}: ${k.fingerprint}`).join('  ·  ');
      const pick = keys.find((k) => /ED25519/i.test(k.type)) || keys[0];
      c.vaultHostKey = pick.fingerprint;
      inputs.vaultHostKey.value = pick.fingerprint;
      update();
    } catch { keyList.textContent = t('storage.vault.noKeys'); }
  } }, t('storage.vault.scan'));
  const checkMsg = h('p', { class: 'hint', 'data-testid': 'vault-check-result' });
  const checkBtn = h('button', { type: 'button', class: 'btn', 'data-testid': 'vault-check', onclick: async () => {
    checkMsg.textContent = t('storage.vault.checking');
    checkBtn.disabled = true;
    try {
      const res = await api('POST', '/api/vault/check', { host: (c.vaultHost || '').trim(), port: Number(c.vaultSshPort) || 22, user: (c.vaultSshUser || '').trim(),
        hostKey: (c.vaultHostKey || '').trim(), password: c.vaultPassword || '' });
      if (res.ok || res.code === 'no_image') c.vaultChecked = vaultCheckKey(c);
      checkMsg.textContent = res.ok ? t('storage.vault.checkOk') : t(`storage.vault.check_${res.code || 'check_failed'}`) + (res.message && res.code !== 'auth_failed' ? ` (${res.message})` : '');
      checkMsg.className = res.ok ? 'hint ok' : 'err';
    } catch { checkMsg.textContent = t('storage.vault.check_check_failed'); checkMsg.className = 'err'; }
    checkBtn.disabled = false;
    update();
  } }, t('storage.vault.check'));
  const vault = h('div', { 'data-testid': 'cold-vault' },
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-vaultHost' }, req(t('storage.vault.host'))), input('vaultHost', { type: 'text', placeholder: '192.0.2.20' }), errEl('vaultHost')),
      h('div', { class: 'field' }, h('label', { for: 'cold-vaultSshPort' }, t('storage.vault.sshPort')), input('vaultSshPort', { type: 'number', min: '1', max: '65535', inputmode: 'numeric' }), errEl('vaultSshPort'))),
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-vaultSshUser' }, req(t('storage.vault.user'))), input('vaultSshUser', { type: 'text' }), errEl('vaultSshUser')),
      h('div', { class: 'field' }, h('label', { for: 'cold-vaultPassword' }, req(t('storage.vault.password'))), input('vaultPassword', { type: 'password', autocomplete: 'new-password' }), h('p', { class: 'hint' }, t('storage.vault.password.hint')), errEl('vaultPassword'))),
    h('div', { class: 'field' }, h('label', { for: 'cold-vaultHostKey' }, req(t('storage.vault.hostKey'))), input('vaultHostKey', { type: 'text', placeholder: 'SHA256:…' }), scanBtn, keyList,
      h('p', { class: 'hint' }, t('storage.vault.hostKey.hint')), errEl('vaultHostKey')),
    h('div', { class: 'field' }, checkBtn, checkMsg, errEl('vaultCheck')),
    h('div', { class: 'callout warn', 'data-testid': 'vault-licence' }, h('span', { class: 'icon' }, '!'), h('p', null, t('storage.vault.licence'))),
    h('div', { class: 'callout info' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('storage.vault.note'))));
  const lockWarn = h('div', { class: 'callout warn', 'data-testid': 'cold-lock-warning' }, h('span', { class: 'icon' }, '!'), h('div', null, h('strong', null, t('storage.lock.title')), h('p')));
  const localNote = h('div', { class: 'callout info', 'data-testid': 'cold-local-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('storage.local.note')));
  const offNote = h('div', { class: 'callout info', 'data-testid': 'cold-off-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('storage.off.note')));
  const lockDaysField = h('div', { class: 'field' }, h('label', { for: 'cold-backupLockDays' }, t('storage.backupLock')), input('backupLockDays', { type: 'number', min: '1', max: '3650', inputmode: 'numeric' }), h('p', { class: 'hint' }, t('storage.backupLock.hint')), errEl('backupLockDays'));
  const coldBox = h('div', null, h('div', { class: 'row' }, yearsField, bucketField), vault, external, localNote, lockWarn);
  // Backup location: locked store (when the cold store is on) | SFTP | later.
  const locChoice = (value) => h('label', { class: `choice ${backupLocation(c) === value ? 'selected' : ''}`, 'data-backup-location': value },
    h('input', { type: 'radio', name: 'backup-location', value, checked: backupLocation(c) === value, 'data-testid': `backup-location-${value}`, onchange: () => { c.backupLocation = value; update(); } }),
    h('div', null, h('div', { class: 't' }, t(`storage.bk.${value}`)), h('div', { class: 'd' }, t(`storage.bk.${value}.hint`))));
  const locChoices = ['minio', 'sftp', 'none'].map(locChoice);
  const bkKeyList = h('div', { class: 'hint', 'data-testid': 'bk-sftp-keys' });
  const bkScanBtn = h('button', { type: 'button', class: 'btn', 'data-testid': 'bk-sftp-scan', onclick: async () => {
    bkKeyList.textContent = t('storage.vault.scanning');
    try {
      const res = await api('POST', '/api/vault/hostkey', { host: (c.bkSftpHost || '').trim(), port: Number(c.bkSftpPort) || 22 });
      const keys = res.keys || [];
      if (!keys.length) { bkKeyList.textContent = t('storage.vault.noKeys'); return; }
      const pick = keys.find((k) => /ED25519/i.test(k.type)) || keys[0];
      c.bkSftpHostKey = pick.fingerprint;
      inputs.bkSftpHostKey.value = pick.fingerprint;
      bkKeyList.textContent = keys.map((k) => `${k.type}: ${k.fingerprint}`).join('  ·  ');
      update();
    } catch { bkKeyList.textContent = t('storage.vault.noKeys'); }
  } }, t('storage.vault.scan'));
  const bkCheckMsg = h('p', { class: 'hint', 'data-testid': 'bk-sftp-check-result' });
  const bkCheckBtn = h('button', { type: 'button', class: 'btn', 'data-testid': 'bk-sftp-check', onclick: async () => {
    bkCheckMsg.textContent = t('storage.vault.checking');
    bkCheckMsg.className = 'hint';
    try {
      const res = await api('POST', '/api/backup/sftp/check', { sftpHost: (c.bkSftpHost || '').trim(), sftpPort: Number(c.bkSftpPort) || 22, sftpUser: (c.bkSftpUser || '').trim(),
        sftpPath: (c.bkSftpPath || '').trim(), sftpHostKey: normHostKey(c.bkSftpHostKey), sftpPassword: c.bkSftpPassword || '' });
      if (res.ok || res.code === 'no_image') c.bkSftpChecked = bkSftpCheckKey(c);
      bkCheckMsg.textContent = t(`storage.bk.check_${res.code || 'check_failed'}`, { fp: res.fingerprint || '' }) + (!res.ok && res.message && res.code !== 'host_key' ? ` (${res.message})` : '');
      bkCheckMsg.className = res.ok ? 'hint' : 'err';
    } catch { bkCheckMsg.textContent = t('storage.bk.check_check_failed'); bkCheckMsg.className = 'err'; }
    update();
  } }, t('storage.bk.check'));
  const bkSftp = h('div', { 'data-testid': 'backup-sftp' },
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpHost' }, req(t('storage.bk.host'))), input('bkSftpHost', { type: 'text', placeholder: '192.0.2.30' }), errEl('bkSftpHost')),
      h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpPort' }, t('storage.vault.sshPort')), input('bkSftpPort', { type: 'number', min: '1', max: '65535', inputmode: 'numeric' }), errEl('bkSftpPort'))),
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpUser' }, req(t('storage.vault.user'))), input('bkSftpUser', { type: 'text' }), errEl('bkSftpUser')),
      h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpPassword' }, req(t('storage.bk.password'))), input('bkSftpPassword', { type: 'password', autocomplete: 'new-password' }), errEl('bkSftpPassword'))),
    h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpPath' }, req(t('storage.bk.path'))), input('bkSftpPath', { type: 'text', placeholder: '/srv/qubesight-yedek' }), foldHint('storage.bk.path.hint'), errEl('bkSftpPath')),
    h('div', { class: 'field' }, h('label', { for: 'cold-bkSftpHostKey' }, req(t('storage.vault.hostKey'))), input('bkSftpHostKey', { type: 'text', placeholder: 'SHA256:…' }), bkScanBtn, bkKeyList,
      h('p', { class: 'hint' }, t('storage.vault.hostKey.hint')), errEl('bkSftpHostKey')),
    h('div', { class: 'field' }, bkCheckBtn, bkCheckMsg, errEl('bkSftpCheck')),
    h('div', { class: 'callout info' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('storage.bk.sftp.note'))));
  const bkNone = h('div', { class: 'callout warn', 'data-testid': 'backup-none-note' }, h('span', { class: 'icon' }, '!'), h('p', null, t('storage.bk.none.note')));
  const backupBox = h('div', { 'data-testid': 'backup-location' }, h('div', { class: 'label' }, t('storage.bk.title')), h('p', { class: 'hint' }, t('storage.bk.intro')),
    h('div', { class: 'field' }, locChoices), lockDaysField, bkSftp, bkNone);
  const hotChoice = (value) => h('label', { class: `choice ${c.hotMode === value ? 'selected' : ''}`, 'data-hot-mode': value },
    h('input', { type: 'radio', name: 'hot-mode', value, checked: c.hotMode === value, 'data-testid': `hot-mode-${value}`, onchange: () => { c.hotMode = value; update(); } }),
    h('div', null, h('div', { class: 't' }, t(`storage.hotMode.${value}`)), h('div', { class: 'd' }, t(`storage.hotMode.${value}.hint`))));
  const hotModes = h('div', { class: 'field' }, h('div', { class: 'label' }, t('storage.hotMode')), ['days', 'disk'].map(hotChoice));
  const hotDaysField = h('div', { class: 'field' }, h('label', { for: 'cold-hotDays' }, t('storage.hot')), input('hotDays', { type: 'number', min: '7', max: '3650', inputmode: 'numeric' }), foldHint('storage.hot.hint'), errEl('hotDays'));
  const hotDiskField = h('div', { class: 'field' }, h('label', { for: 'cold-hotDiskPercent' }, t('storage.hotDisk')), input('hotDiskPercent', { type: 'number', min: '50', max: '95', inputmode: 'numeric' }), foldHint('storage.hotDisk.hint'), errEl('hotDiskPercent'));
  const passBox = h('div', { 'data-testid': 'backup-passphrase' },
    h('div', { class: 'label' }, t('storage.backupPass.title')),
    h('p', { class: 'hint' }, t('storage.backupPass.intro')),
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'cold-backupPass' }, t('storage.backupPass')), input('backupPass', { type: 'password', autocomplete: 'new-password' }), errEl('backupPass')),
      h('div', { class: 'field' }, h('label', { for: 'cold-backupPass2' }, t('storage.backupPass2')), input('backupPass2', { type: 'password', autocomplete: 'new-password' }), errEl('backupPass2'))),
    h('p', { class: 'hint' }, t('storage.backupPass.hint')));
  el.append(hotModes, hotDaysField, hotDiskField, modes, coldBox, offNote, backupBox, passBox, nav.el);
  container.append(el);

  function update() {
    modes.querySelectorAll('.choice').forEach((x) => x.classList.toggle('selected', x.dataset.coldMode === c.mode));
    coldBox.hidden = c.mode === 'off';
    hotModes.querySelectorAll('.choice').forEach((x) => x.classList.toggle('selected', x.dataset.hotMode === c.hotMode));
    hotDaysField.hidden = c.hotMode === 'disk';
    hotDiskField.hidden = c.hotMode !== 'disk';
    offNote.hidden = c.mode !== 'off';
    external.hidden = c.mode !== 'external';
    vault.hidden = c.mode !== 'vault';
    localNote.hidden = c.mode !== 'local';
    const loc = backupLocation(c);
    locChoices.forEach((x) => { x.classList.toggle('selected', x.dataset.backupLocation === loc); x.hidden = x.dataset.backupLocation === 'minio' && c.mode === 'off'; x.querySelector('input').checked = x.dataset.backupLocation === loc; });
    lockDaysField.hidden = loc !== 'minio';
    bkSftp.hidden = loc !== 'sftp';
    bkNone.hidden = loc !== 'none';
    secretHint.textContent = c.hasSecret ? t('storage.secret.keep') : '';
    // An address written with https:// means HTTPS (the server interprets it the same way); http:// is a plain connection.
    const scheme = /^(https?):\/\//i.exec((c.endpoint || '').trim());
    if (scheme) secureBox.checked = c.secure = scheme[1].toLowerCase() === 'https';
    lockWarn.querySelector('p').textContent = t('storage.lock.body', { years: Number.isInteger(Number(c.coldYears)) && c.coldYears !== '' ? c.coldYears : '?' });
    const issues = coldIssues();
    for (const [k, p] of Object.entries(errs)) {
      p.hidden = !issues[k];
      p.textContent = issues[k] ? t(issues[k]) : '';
      if (inputs[k]) inputs[k].classList.toggle('invalid', Boolean(issues[k]));
    }
    nav.nextBtn.disabled = Object.keys(issues).length > 0;
    saveForm();
  }
  S.refresh = update;
  update();
}

// ---------------------------------------------------------------- 6. load
const tpsValid = () => S.form.sizing.tps === '' || (Number.isInteger(Number(S.form.sizing.tps)) && Number(S.form.sizing.tps) >= 1 && Number(S.form.sizing.tps) <= 1_000_000);
const round1 = (n) => Math.round(Number(n) * 10) / 10;

function fetchSizing() {
  const z = S.form.sizing;
  clearTimeout(S.sizingTimer);
  if (z.tps === '' || !tpsValid()) {
    S.sizing = { state: 'idle', key: '', result: null, error: '' };
    if (S.refresh) S.refresh();
    return;
  }
  const key = `${z.tps}|${z.ingestPath}|${z.sqlProfile}`;
  S.sizing = { ...S.sizing, state: 'loading', key };
  if (S.refresh) S.refresh();
  S.sizingTimer = setTimeout(async () => {
    try {
      const res = await api('GET', `/api/sizing?eps=${encodeURIComponent(z.tps)}&path=${z.ingestPath}&mix=${z.sqlProfile}`);
      if (S.sizing.key === key) S.sizing = { state: 'ok', key, result: res.plan, error: '' };
    } catch (e) {
      if (S.sizing.key === key) S.sizing = { state: 'error', key, result: null, error: (e.body && (e.body.error === 'python_missing' ? 'python_missing' : e.body.detail || e.body.error)) || e.message };
    }
    if (S.refresh) S.refresh();
  }, 400);
}

function mountCapacity(container) {
  const f = S.form;
  const { el } = card(t('capacity.title'), t('capacity.intro'));
  const tps = h('input', { class: 'input', id: 'tps', type: 'number', min: '1', max: '1000000', inputmode: 'numeric', placeholder: t('capacity.tps.placeholder'), value: f.sizing.tps, 'data-testid': 'tps', oninput: (e) => { f.sizing.tps = e.target.value === '' ? '' : Number(e.target.value); fetchSizing(); saveForm(); } });
  const select = (id, key, options, testid) => h('select', { class: 'select', id, 'data-testid': testid, onchange: (e) => { f.sizing[key] = e.target.value; fetchSizing(); saveForm(); } }, options.map(([v, label]) => h('option', { value: v, selected: f.sizing[key] === v }, t(label))));
  const result = h('div', { 'data-testid': 'sizing-result' });
  const nav = actionsRow({ back: () => go(prevOf('capacity')), next: () => go(nextOf('capacity')), nextLabel: f.sizing.tps === '' ? t('nav.skip') : t('nav.next'), nextDisabled: !tpsValid() });
  el.append(
    h('div', { class: 'row' },
      h('div', { class: 'field' }, h('label', { for: 'tps' }, t('capacity.tps')), tps),
      h('div', { class: 'field' }, h('label', { for: 'ingest-path' }, t('capacity.path')), select('ingest-path', 'ingestPath', [['syslog', 'capacity.path.syslog'], ['kafka', 'capacity.path.kafka']], 'ingest-path')),
      h('div', { class: 'field' }, h('label', { for: 'sql-profile' }, t('capacity.sql')), select('sql-profile', 'sqlProfile', [['simple', 'capacity.sql.simple'], ['heavy', 'capacity.sql.heavy']], 'sql-profile'))),
    h('p', { class: 'hint' }, t('capacity.skip.note')), result, nav.el);
  container.append(el);

  const paint = () => {
    clear(result);
    nav.nextBtn.textContent = f.sizing.tps === '' ? t('nav.skip') : t('nav.next');
    nav.nextBtn.disabled = !tpsValid();
    const z = S.sizing;
    if (z.state === 'loading') { result.append(h('p', { class: 'hint' }, t('capacity.loading'))); return; }
    if (z.state === 'error') {
      result.append(h('div', { class: 'callout warn' }, h('span', { class: 'icon' }, '!'), h('p', null, z.error === 'python_missing' ? t('capacity.python_missing') : t('capacity.error', { detail: z.error }))));
      return;
    }
    if (z.state !== 'ok') return;
    const p = z.result;
    const row = (name, val, cls) => h('tr', { class: cls || '' }, h('td', null, name), h('td', null, val));
    const table = h('div', { class: 'table-wrap' }, h('table', { class: 'plan', 'data-testid': 'sizing-table' }, h('thead', null, h('tr', null, h('th', null, t('capacity.component')), h('th', null, t('capacity.resource')))), h('tbody', null,
      row(t('capacity.row.worker'), t('capacity.row.worker.val', { replicas: p.worker.replicas, cpu: p.worker.cpu_each, ram: p.worker.ram_gib_each })),
      p.vector ? row(t('capacity.row.vector'), t('capacity.row.vector.val', { instances: p.vector.instances, cpu: p.vector.cpu_limit_each, ram: p.vector.ram_gib_each })) : null,
      row(t('capacity.row.redpanda'), t('capacity.row.redpanda.val', { cpu: p.redpanda.cpu, ram: p.redpanda.ram_gib })),
      row(t('capacity.row.clickhouse'), t('capacity.row.clickhouse.val', { cpu: p.clickhouse.cpu_recommended, ram: p.clickhouse.ram_recommended_gib, mincpu: p.clickhouse.cpu_min, minram: p.clickhouse.ram_min_gib })),
      row(t('capacity.row.total'), t('capacity.row.total.val', { cpu: round1(p.host_total.cpu), ram: round1(p.host_total.ram_gib) }), 'total'))));
    result.append(table);
    result.append(h('p', { class: 'hint' }, t('capacity.disk', { perDay: round1(p.clickhouse.disk_per_day_bytes / GIB), days: p.clickhouse.retention_days, total: round1(p.clickhouse.disk_total_bytes / 1024 ** 4) })));
    const d = S.pre.docker;
    if (d && d.ncpu && d.memBytes) {
      const cpu = d.ncpu;
      const ram = d.memBytes / GIB;
      const verdict = cpu >= p.host_total.cpu && ram >= p.host_total.ram_gib ? 'ok' : cpu >= p.host_min.cpu && ram >= p.host_min.ram_gib ? 'tight' : 'low';
      result.append(h('div', { class: `callout ${verdict === 'ok' ? 'ok' : verdict === 'tight' ? 'warn' : 'error'}`, 'data-testid': 'sizing-verdict', 'data-verdict': verdict }, h('span', { class: 'icon' }, verdict === 'ok' ? '✓' : '!'), h('div', null, h('strong', null, `${t('capacity.machine')}: ${t('capacity.machine.val', { cpu, ram: round1(ram) })}`), h('p', null, t(`capacity.verdict.${verdict}`)))));
    }
    if (p.worker.replicas > 1) result.append(h('div', { class: 'callout warn' }, h('span', { class: 'icon' }, '!'), h('p', null, t('capacity.multi', { replicas: p.worker.replicas, partitions: p.worker.partitions }))));
    result.append(h('label', { class: 'choice selected' }, h('input', { type: 'checkbox', checked: f.sizing.apply, 'data-testid': 'sizing-apply', onchange: (e) => { f.sizing.apply = e.target.checked; saveForm(); } }), h('div', null, h('div', { class: 't' }, t('capacity.apply')), h('div', { class: 'd' }, t('capacity.apply.hint')))));
  };
  S.refresh = paint;
  if (S.sizing.state === 'idle' && f.sizing.tps !== '') fetchSizing();
  else paint();
}

// ---------------------------------------------------------------- 7. summary
function buildOptions() {
  const f = S.form;
  if (S.mode === 'recover') {
    // Restore from backup: administrator, hot/cold data and the new backup password are not sent (they come from the backup); secret fields are only those of the chosen location.
    const r = f.recover;
    const minio = r.source === 'minio';
    return {
      installMode: 'recover',
      ...commonOptions(f),
      recover: {
        source: r.source,
        ...(minio
          ? { endpoint: String(r.endpoint || '').trim(), bucket: String(r.bucket || '').trim(), secure: Boolean(r.secure), accessKey: String(r.accessKey || '').trim(), secretKey: r.secretKey }
          : { sftpHost: String(r.sftpHost || '').trim(), sftpPort: r.sftpPort === '' ? 22 : Number(r.sftpPort), sftpUser: String(r.sftpUser || '').trim(), sftpPath: String(r.sftpPath || '').trim(), sftpHostKey: normHostKey(r.sftpHostKey), sftpPassword: r.sftpPassword }),
        passphrase: r.passphrase,
        hotDays: r.hotDays === '' || r.hotDays === null ? null : Number(r.hotDays),
        // Approved product SSH key fingerprint (install.sh --trust-backup-ssh-key): only if the approval box in the summary is ticked.
        trustProductKey: productKeyToConfirm() && r.trustedKey === r.productKeyFp ? r.productKeyFp : '',
        // If "Test the backup" could not read the backup (no image yet) Network/Components were filled with defaults: only what the user changed is given,
        // for the rest install.sh applies the install settings in the backup (QS_PROFILE_*).
        profileFallback: !r.described,
        changed: Object.keys(f.touched || {}),
      },
    };
  }
  return {
    installMode: 'new',
    adminUser: f.adminUser.trim(),
    passwordMode: f.passwordMode,
    adminPassword: f.passwordMode === 'custom' ? f.adminPassword : '',
    ...commonOptions(f),
    cold: {
      mode: f.cold.mode,
      hotDays: Number(f.cold.hotDays),
      hotMode: f.cold.hotMode === 'disk' ? 'disk' : 'days',
      hotDiskPercent: Number(f.cold.hotDiskPercent),
      // The lock period only matters when the backup location is the locked store (a leftover invalid value must not block the install).
      backupLockDays: backupLocation(f.cold) === 'minio' ? Number(f.cold.backupLockDays) : undefined,
      coldYears: Number(f.cold.coldYears),
      bucket: String(f.cold.bucket || '').trim(),
      endpoint: String(f.cold.endpoint || '').trim(),
      secure: Boolean(f.cold.secure),
      accessKey: String(f.cold.accessKey || '').trim(),
      secretKey: f.cold.mode === 'external' ? f.cold.secretKey : '',
      ...(f.cold.mode === 'vault' ? { vaultHost: String(f.cold.vaultHost || '').trim(), vaultSshUser: String(f.cold.vaultSshUser || 'root').trim(),
        vaultSshPort: Number(f.cold.vaultSshPort) || 22, vaultHostKey: String(f.cold.vaultHostKey || '').trim(), vaultPassword: f.cold.vaultPassword } : {}),
    },
    backup: backupPayload(f.cold),
    backupPassphrase: f.cold.backupPass || '',
  };
}
function backupPayload(c) {
  const location = backupLocation(c);
  if (location === 'minio') return { location, lockDays: Number(c.backupLockDays) };
  if (location === 'sftp') {
    return { location, sftpHost: String(c.bkSftpHost || '').trim(), sftpPort: Number(c.bkSftpPort) || 22, sftpUser: String(c.bkSftpUser || '').trim(),
      sftpPath: String(c.bkSftpPath || '').trim(), sftpHostKey: normHostKey(c.bkSftpHostKey), sftpPassword: c.bkSftpPassword };
  }
  return { location };
}
// Options that are the same in both modes: address, access, ports, components, load, build, time zone.
function commonOptions(f) {
  // On restore into the cluster the virtual IP is in the cluster definition (the cluster job sets it up): the install does not touch it.
  const rejoin = isRejoin();
  return {
    publicHost: f.publicHost.trim(),
    bindPublic: f.bindPublic,
    vip: rejoin ? '' : (f.vip || '').trim(),
    vipClear: !rejoin && !(f.vip || '').trim() && !!f.vipWas,
    timezone: f.timezone.trim(),
    // The wizard's language becomes the product's default language (only on a new install; 2.0.108: after an English wizard the login page was Turkish).
    language: S.pre && S.pre.defaults && S.pre.defaults.envExists ? '' : getLang(),
    ports: Object.fromEntries(PORT_ORDER.map((k) => [k, Number(f.ports[k])])),
    profiles: { ...f.profiles },
    sizing: { tps: f.sizing.tps === '' ? null : Number(f.sizing.tps), ingestPath: f.sizing.ingestPath, sqlProfile: f.sizing.sqlProfile, apply: f.sizing.apply },
    build: f.build,
    dataDir: f.dataDir || '',
  };
}

// Summary line: backup location (contains no secret value; the SFTP fingerprint is not secret).
function recoverSummary(r) {
  if (r.source === 'minio') {
    const endpoint = String(r.endpoint || '').trim().replace(/^https?:\/\//i, '').split('/')[0];
    return t('review.source.minio', { endpoint, bucket: String(r.bucket || '').trim() || 'qubesight-worm', scheme: r.secure ? 'https' : 'http' });
  }
  return t('review.source.sftp', { user: String(r.sftpUser || '').trim(), host: String(r.sftpHost || '').trim(), port: r.sftpPort === '' ? 22 : r.sftpPort, path: String(r.sftpPath || '').trim(), fp: normHostKey(r.sftpHostKey) });
}

function coldSummary(c) {
  const hot = c.hotMode === 'disk' ? t('review.hot.disk', { pct: c.hotDiskPercent }) : t('review.hot.days', { hot: c.hotDays });
  if (c.mode === 'off') return t('review.cold.off', { hot: c.hotDays }).replace(/^[^·]*·/, hot + ' ·');
  const where = c.mode === 'local' ? t('review.cold.local') : c.mode === 'vault' ? t('review.cold.vault', { host: String(c.vaultHost || '').trim() }) : t('review.cold.external', { endpoint: String(c.endpoint || '').trim().replace(/^https?:\/\//i, '').split('/')[0] });
  return hot + ' · ' + t('review.cold.val', { hot: c.hotDays, years: c.coldYears, where, bucket: String(c.bucket || '').trim() || 'qubesight-worm' }).replace(/^[^·]*·\s*/, '');
}

function backupSummary(c) {
  const loc = backupLocation(c);
  if (loc === 'minio') return t('review.bk.minio', { days: c.backupLockDays });
  if (loc === 'sftp') return t('review.bk.sftp', { user: String(c.bkSftpUser || '').trim(), host: String(c.bkSftpHost || '').trim(), path: String(c.bkSftpPath || '').trim() });
  return t('review.bk.none');
}

function mountReview(container) {
  const f = S.form;
  const adminExists = S.pre.defaults.adminBootstrapped;
  const { el } = card(t('review.title'), t('review.intro'));
  const errBox = h('div', { 'data-testid': 'start-error' });
  const startBtn = h('button', { class: 'btn primary large', type: 'button', 'data-testid': 'start-install', onclick: () => void start() }, t('review.start'));
  const nav = actionsRow({ back: () => go(prevOf('review')) });
  nav.el.querySelector('.right').append(startBtn);
  const comps = [f.profiles.restore && t('components.restore'), f.profiles.minio && t('components.minio'), f.profiles.assistant && t('components.assistant')].filter(Boolean);
  const row = (k, v, testid) => [h('dt', null, k), h('dd', testid ? { 'data-testid': testid } : null, v)];
  const recover = S.mode === 'recover';
  const r = f.recover;
  const place = recoverPlace();
  const rejoin = isRejoin();
  // On restore into the cluster, network and component values come from its place in the cluster (steps skipped): read-only, shown with their source. If the backup has no install
  // settings (old backup) the steps were asked: the values are the user's.
  const fromCluster = (v) => (rejoinFromBackup() ? `${v} ${t('review.fromCluster')}` : v);
  const modeRows = recover
    ? [row(t('review.mode'), t('review.mode.recover')),
      row(t('review.source'), recoverSummary(r)),
      place ? row(t('review.place'), placeText(place), 'review-place') : null,
      r.sourceVersion ? row(t('review.sourceVersion'), r.sourceVersion) : null,
      row(t('review.passphrase'), r.passphrase ? t('review.passphrase.set') : t('review.passphrase.default')),
      row(t('review.recoverHot'), rejoin ? t('review.recoverHot.rejoin') : r.hotDays === '' || r.hotDays === null ? t('review.recoverHot.backup') : t('review.recoverHot.val', { days: r.hotDays })),
      row(t('review.admin'), rejoin ? t('review.admin.cluster') : t('review.admin.recover')),
      row(t('review.cold'), rejoin ? t('review.cold.cluster') : t('review.cold.recover'))]
    : [row(t('review.mode'), t('review.mode.new')),
      row(t('review.admin'), adminExists ? t('review.admin.existing') : t(`review.admin.${f.passwordMode}`, { user: f.adminUser }))];
  const sum = h('dl', { class: 'summary', 'data-testid': 'summary' },
    ...modeRows.filter(Boolean),
    row(t('review.host'), fromCluster(f.publicHost), 'review-host'),
    row(t('review.bind'), fromCluster(f.bindPublic === '0.0.0.0' ? t('review.bind.all') : f.bindPublic === '127.0.0.1' ? t('review.bind.local') : f.bindPublic)),
    row(t('review.vip'), rejoin ? t('review.vip.cluster') : (f.vip || '').trim() || t('review.vip.none'), 'review-vip'),
    row(t('review.ports'), fromCluster(PORT_ORDER.map((k) => `${portLabel(k)} ${f.ports[k]}`).join(' · ')), 'review-ports'),
    row(t('review.components'), fromCluster(comps.length ? comps.join(', ') : t('review.components.none'))),
    recover ? null : row(t('review.cold'), coldSummary(f.cold)),
    recover ? null : row(t('review.bk'), backupSummary(f.cold)),
    row(t('review.tps'), f.sizing.tps === '' ? t('review.tps.none') : t('review.tps.val', { tps: f.sizing.tps, path: t(`capacity.path.${f.sizing.ingestPath}`), sql: t(`capacity.sql.${f.sizing.sqlProfile}`) })),
    row(t('review.build'), reviewBuildText(f)),
    row(t('review.datadir'), f.dataDir || (S.pre && S.pre.storage && S.pre.storage.current) || t('review.datadir.install')),
    row(t('review.tz'), fromCluster(f.timezone || '—')));
  // If an installation exists on this machine, the restore replaces the settings database with the backup: said explicitly.
  const existingWarn = recover && !rejoin && S.pre && (S.pre.defaults.envExists || S.pre.existing.running > 0)
    ? h('div', { class: 'callout warn', 'data-testid': 'recover-existing-warning' }, h('span', { class: 'icon' }, '!'), h('p', null, t('review.recover.existing'))) : null;
  // Restore into the cluster: data comes from the cluster, not the backup. Single server / first node: network and components were filled from the backup (can be changed).
  // If "Test the backup" could not read the backup (no image yet): network and component settings that were not changed are taken from the backup at install time.
  const placeNote = rejoin
    ? h('div', { class: 'callout info', 'data-testid': 'review-rejoin-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t(rejoinFromBackup() ? 'review.rejoin.note' : 'review.rejoin.note.noprofile', { node: place.node || '?' })))
    : recover && !r.described ? h('div', { class: 'callout info', 'data-testid': 'review-profile-fallback' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('review.profile.fallback')))
      : recover && r.fromProfile ? h('div', { class: 'callout info', 'data-testid': 'review-profile-note' }, h('span', { class: 'icon' }, 'i'), h('p', null, t('review.profile.note'))) : null;
  // SEC-02 #12: the product SSH key in the backup is added to the root account only if approved. The fingerprint and its comment are shown; the box does not come ticked.
  // Rejoining does not work without it (the control-plane in the cluster connects to this server with it): the install does not start without approval.
  const keyFp = recover ? productKeyToConfirm() : '';
  const keyBox = keyFp ? h('input', { type: 'checkbox', id: 'review-trust-key', checked: r.trustedKey === keyFp, 'data-testid': 'review-trust-key',
    onchange: (e) => { r.trustedKey = e.target.checked ? keyFp : ''; saveForm(); syncStart(); } }) : null;
  const keyNote = keyFp ? h('div', { class: 'callout warn', 'data-testid': 'review-product-key' }, h('span', { class: 'icon' }, '!'), h('div', null,
    h('strong', null, t('review.key.title')),
    h('p', null, t('review.key.body')),
    h('dl', { class: 'summary' }, h('dt', null, t('review.key.fp')), h('dd', { class: 'mono', 'data-testid': 'review-product-key-fp' }, keyFp),
      h('dt', null, t('review.key.comment')), h('dd', { class: 'mono' }, r.productKeyComment || t('review.key.comment.none'))),
    h('label', { class: 'choice', for: 'review-trust-key' }, keyBox, h('div', null, h('div', { class: 't' }, t('review.key.trust')),
      h('div', { class: 'd' }, t(rejoin ? 'review.key.trust.rejoin' : 'review.key.trust.first')))))) : null;
  const syncStart = () => { if (keyBox) startBtn.disabled = rejoin && !keyBox.checked; };
  syncStart();
  // If the images will not be built (ready images) "will be built" is not written.
  const buildItem = f.build ? null : t('review.what.2.nobuild');
  const what = rejoin ? [1, 2, 3, 4, 5].map((i) => (i === 2 && buildItem) || t(`review.what.rejoin.${i}`))
    : recover ? [1, 2, 3, 4, 5, 6].map((i) => (i === 2 && buildItem) || t(`review.what.recover.${i}`))
      : [1, 2, 3, 4, 5].map((i) => (i === 2 && buildItem) || t(`review.what.${i}`));
  el.append(...[sum, placeNote, keyNote, existingWarn, h('h3', null, t('review.what')), h('ol', { class: 'what', 'data-testid': 'review-what' }, what.map((x) => h('li', null, x))), h('p', { class: 'note' }, t(recover ? 'review.disk.recover' : 'review.disk')), errBox, nav.el].filter(Boolean));
  container.append(el);

  async function start() {
    startBtn.disabled = true;
    clear(errBox);
    try {
      const res = await api('POST', '/api/install/start', buildOptions());
      S.inst = res;
      S.since = res.next || 0;
      S.lines = res.lines || [];
      S.startError = null;
      go('install');
      startPolling();
    } catch (e) {
      startBtn.disabled = false;
      syncStart();
      let msg = t('review.err.generic', { error: e.message });
      if (e.body && e.body.error === 'ports_busy') msg = t('review.err.ports_busy', { ports: e.body.busy.map((b) => `${b.port}/${b.proto}`).join(', ') });
      else if (e.body && e.body.error === 'invalid_options') msg = t('review.err.invalid', { fields: [...new Set(e.body.errors.map((x) => x.field))].join(', ') });
      errBox.append(h('div', { class: 'callout error' }, h('span', { class: 'icon' }, '✕'), h('p', null, msg)));
    }
  }
}

// ---------------------------------------------------------------- 7. install
const HANDOVER_RELOAD_MS = 8000;
function startPolling() {
  stopPolling();
  const tick = async () => {
    try {
      const res = await fetch(`/api/install/state?since=${S.since}`, { credentials: 'same-origin' });
      S.handover.failingSince = 0;
      const isInstaller = res.headers.get('x-qubesight-installer') === '1';
      if (!isInstaller) {
        // The product's front door answers in place of the wizard: the switch is done.
        stopPolling();
        location.replace('/');
        return;
      }
      if (res.status === 401 || res.status === 403) {
        const j = await res.json().catch(() => ({}));
        S.fatal = j.error || 'no_session';
        stopPolling();
        renderAll();
        return;
      }
      const j = await res.json();
      S.since = j.next ?? S.since;
      if (j.lines && j.lines.length) S.lines.push(...j.lines);
      if (S.lines.length > 4000) S.lines.splice(0, S.lines.length - 4000);
      const before = S.inst && S.inst.phase;
      S.inst = j;
      if (j.handover && j.handover.phase === 'failed') S.handover = { ...S.handover, phase: 'failed', error: j.handover.error };
      if (j.phase === 'succeeded' && S.step === 'install') { stopPolling(); go('done'); return; }
      if (S.refresh) S.refresh();
      if (before !== j.phase && S.step === 'install') renderAll();
      if (!['running'].includes(j.phase) && S.step === 'install') stopPolling();
    } catch {
      // Network error: during the switch to the front door the port is closed - keep waiting. When the front door opens it presents a certificate issued from the installation's
      // root certificate; the browser does not apply the permission it gave for the wizard's certificate to it and fetch keeps failing. If the error persists
      // (the front door opens in ~3 s; if it does not start the wizard takes the port back and fetch holds again) the page is reloaded: the browser shows the new
      // certificate or, if the root certificate is trusted, the login page opens directly.
      if (S.handover.phase === 'switching') {
        S.handover.networkErrors = (S.handover.networkErrors || 0) + 1;
        if (!S.handover.failingSince) S.handover.failingSince = Date.now();
        if (Date.now() - S.handover.failingSince >= HANDOVER_RELOAD_MS) {
          stopPolling();
          location.replace('/');
          return;
        }
        if (S.refresh) S.refresh();
      }
    }
  };
  void tick();
  S.pollTimer = setInterval(tick, 1000);
}
function stopPolling() {
  clearInterval(S.pollTimer);
  S.pollTimer = null;
}

function mountInstall(container) {
  const inst = S.inst;
  const failed = inst && inst.phase === 'failed';
  const cancelled = inst && inst.phase === 'cancelled';
  const { el } = card(failed ? t('install.failed') : cancelled ? t('install.cancelled') : t('install.title'), failed || cancelled ? '' : t('install.intro'));
  const bar = h('div', { class: 'progress', role: 'progressbar', 'aria-valuemin': '0', 'aria-valuemax': '100' }, h('div'));
  const meta = h('div', { class: 'meta' }, h('span', { 'data-testid': 'elapsed' }), h('span', { 'data-testid': 'stage-count' }));
  const list = h('ul', { class: 'stages', 'data-testid': 'stages' });
  const errBox = h('div', { 'data-testid': 'install-error' });
  // The approval the install is waiting for (SEC-02 review): if "Test the backup" could not read the backup (no image yet in an online install) the fingerprint of the product SSH
  // key in the backup is asked here, when install.sh reads the backup. The box is redrawn only when the question changes (not every second).
  const confirmBox = h('div', { 'data-testid': 'install-confirm' });
  let confirmShown = '';
  const paintConfirm = (c) => {
    const id = c ? `${c.kind} ${c.fingerprint}` : '';
    if (id === confirmShown) return;
    confirmShown = id;
    clear(confirmBox);
    if (!c || c.kind !== 'product_key') return;
    const status = h('p', { class: 'hint', 'data-testid': 'install-confirm-status' });
    const send = async (accept) => {
      for (const b of confirmBox.querySelectorAll('button')) b.disabled = true;
      status.textContent = '';
      try {
        await api('POST', '/api/install/confirm', { fingerprint: c.fingerprint, accept });
      } catch (e) {
        for (const b of confirmBox.querySelectorAll('button')) b.disabled = false;
        status.textContent = t('install.key.err', { error: e.message });
      }
    };
    confirmBox.append(h('div', { class: 'callout warn', 'data-testid': 'install-product-key' }, h('span', { class: 'icon' }, '!'), h('div', null,
      h('strong', null, t('review.key.title')),
      h('p', null, t('install.key.wait')),
      h('p', null, t('review.key.body')),
      h('dl', { class: 'summary' }, h('dt', null, t('review.key.fp')), h('dd', { class: 'mono', 'data-testid': 'install-product-key-fp' }, c.fingerprint),
        h('dt', null, t('review.key.comment')), h('dd', { class: 'mono' }, c.comment || t('review.key.comment.none'))),
      h('p', null, t(c.mode === 'rejoin' ? 'install.key.rejoin' : 'review.key.trust.first')),
      h('div', { class: 'actions' },
        h('button', { class: 'btn', type: 'button', 'data-testid': 'install-key-reject', onclick: () => void send(false) }, t('install.key.reject')),
        h('button', { class: 'btn primary', type: 'button', 'data-testid': 'install-key-accept', onclick: () => void send(true) }, t('review.key.trust'))),
      status)));
  };
  const logEl = h('pre', { class: 'log mono', 'data-testid': 'install-log', tabindex: '0' });
  const logBox = h('details', { class: 'logbox', open: failed || undefined }, h('summary', null, t('install.log')), logEl);
  const cancelBtn = h('button', { class: 'btn danger', type: 'button', 'data-testid': 'cancel-install', onclick: async () => { if (confirm(t('install.cancel.confirm'))) { try { await api('POST', '/api/install/cancel'); } catch { /* zaten bitti */ } } } }, t('install.cancel'));
  const copyBtn = h('button', { class: 'btn small', type: 'button', onclick: async () => { const ok = await copyText(S.lines.map((l) => l.text).join('\n')); copyBtn.textContent = ok ? t('nav.copied') : t('install.copylog'); } }, t('install.copylog'));
  const actions = h('div', { class: 'actions' }, h('span', null, copyBtn), h('div', { class: 'right', 'data-testid': 'install-actions' }));
  el.append(bar, meta, confirmBox, list, errBox, logBox, actions);
  container.append(el);

  let rendered = 0;
  const paint = () => {
    const s = S.inst;
    if (!s) return;
    const total = s.stages.length || 1;
    const done = s.stages.filter((x) => x.state === 'ok' || x.state === 'skip').length;
    const running = s.stages.some((x) => x.state === 'running');
    const pct = Math.min(100, Math.round(((done + (running ? 0.5 : 0)) / total) * 100));
    bar.firstChild.style.width = `${s.phase === 'succeeded' ? 100 : pct}%`;
    bar.setAttribute('aria-valuenow', String(pct));
    bar.classList.toggle('failed', s.phase === 'failed' || s.phase === 'cancelled');
    meta.firstChild.textContent = t('install.elapsed', { t: fmtDur((s.finishedAt || Date.now()) - (s.startedAt || Date.now())) });
    meta.lastChild.textContent = `${done} / ${total}`;
    paintConfirm(s.phase === 'running' ? s.confirm : null);
    clear(list);
    for (const st of s.stages) {
      const icon = st.state === 'ok' ? '✓' : st.state === 'fail' ? '✕' : st.state === 'skip' ? '–' : '';
      const sub = st.detail || (st.state === 'running' ? (t(`stage.hint.${st.id}`) === `stage.hint.${st.id}` ? '' : t(`stage.hint.${st.id}`)) : '');
      list.append(h('li', { class: st.state, 'data-stage': st.id, 'data-state': st.state },
        h('span', { class: 'ico' }, icon),
        h('div', null, h('div', { class: 'name' }, t(`stage.${st.id}`)), sub ? h('div', { class: 'sub' }, sub) : null),
        st.startedAt && st.endedAt ? h('span', { class: 'time' }, fmtDur(st.endedAt - st.startedAt)) : null));
    }
    // log: only new lines are appended; if the user is at the bottom, scrolling follows
    const atBottom = logEl.scrollHeight - logEl.scrollTop - logEl.clientHeight < 30;
    if (S.lines.length === 0 && rendered === 0) logEl.textContent = t('install.log.empty');
    else {
      if (rendered === 0) logEl.textContent = '';
      for (; rendered < S.lines.length; rendered++) {
        const l = S.lines[rendered];
        logEl.append(h('div', { class: l.src === 'err' ? 'err' : l.src === 'sys' ? 'sys' : '' }, l.text));
      }
      while (logEl.childNodes.length > 500) logEl.removeChild(logEl.firstChild);
      if (atBottom) logEl.scrollTop = logEl.scrollHeight;
    }
    clear(errBox);
    const right = actions.querySelector('.right');
    clear(right);
    if (s.phase === 'running') right.append(cancelBtn);
    if (s.phase === 'failed' && s.error) {
      const stageName = t(`stage.${s.error.stage}`) === `stage.${s.error.stage}` ? s.error.stage : t(`stage.${s.error.stage}`);
      errBox.append(h('div', { class: 'callout error', 'data-testid': 'failure' }, h('span', { class: 'icon' }, '✕'), h('div', null, h('strong', null, t('install.failed.stage', { stage: stageName })), h('p', null, t(`hint.${s.error.hint}`)), s.error.message ? h('p', { class: 'mono hint' }, s.error.message) : null)));
    }
    if (s.phase === 'cancelled') errBox.append(h('div', { class: 'callout warn' }, h('span', { class: 'icon' }, '!'), h('p', null, t('install.cancelled.body'))));
    if (s.phase === 'failed' || s.phase === 'cancelled') {
      // If the backup could not be opened (password, address, key, SFTP fingerprint) the place to fix is the backup location step.
      // If the backup was taken with a newer version (restore_schema_newer) there is nothing to fix: that version's install bundle is needed.
      const restoreFailed = s.phase === 'failed' && s.error && ['restore_keys', 'restore_plan', 'restore_data'].includes(s.error.stage) && s.error.hint !== 'restore_schema_newer' && visibleSteps().includes('backup');
      // If the vault could not be set up (password, host key, access) the place to fix is the data retention step; the rest of the install stays in place.
      const vaultFailed = s.phase === 'failed' && s.error && s.error.stage === 'vault' && visibleSteps().includes('storage');
      right.append(
        restoreFailed ? h('button', { class: 'btn', type: 'button', 'data-testid': 'fix-recover', onclick: () => { S.inst = null; go('backup'); } }, t('install.fixRecover')) : null,
        vaultFailed ? h('button', { class: 'btn', type: 'button', 'data-testid': 'fix-vault', onclick: () => { S.inst = null; S.form.cold.vaultChecked = ''; go('storage'); } }, t('install.fixVault')) : null,
        h('button', { class: 'btn', type: 'button', 'data-testid': 'back-to-settings', onclick: () => { S.inst = null; go('review'); } }, t('install.settings')),
        h('button', { class: 'btn primary', type: 'button', 'data-testid': 'retry-install', onclick: () => void retry() }, t('install.retry')));
    }
  };
  async function retry() {
    // If the page was reloaded the secret fields of restore from backup are empty (not kept in the browser): enter them again first.
    if (S.mode === 'recover' && !recoverValid()) {
      S.inst = null;
      go('backup');
      return;
    }
    try {
      const res = await api('POST', '/api/install/start', buildOptions());
      S.inst = res;
      S.since = res.next || 0;
      S.lines = res.lines || [];
      renderAll();
      startPolling();
    } catch (e) {
      go('review');
      const box = root.querySelector('[data-testid="start-error"]');
      if (box) box.append(h('div', { class: 'callout error' }, h('p', null, e.body && e.body.error === 'ports_busy' ? t('review.err.ports_busy', { ports: e.body.busy.map((b) => `${b.port}/${b.proto}`).join(', ') }) : t('review.err.generic', { error: e.message }))));
    }
  }
  S.refresh = paint;
  paint();
}

// ---------------------------------------------------------------- 8. tamam
function endpoint(label, value) {
  return [h('dt', null, label), h('dd', { class: 'mono' }, value)];
}

function mountDone(container) {
  const s = S.inst;
  const r = (s && s.result) || {};
  const deferred = Boolean(s && s.deferGateway);
  const uiPort = (() => { try { return new URL(r.ui_url).port || (new URL(r.ui_url).protocol === 'https:' ? '443' : '80'); } catch { return String(S.form.ports.ui); } })();
  // The product's UI is HTTPS (unless GATEWAY_TLS=off): even if the wizard was opened with --http the address is shown as https://.
  const uiScheme = (() => { try { return new URL(r.ui_url).protocol; } catch { return r.tls === 'off' ? 'http:' : 'https:'; } })();
  const openUrl = deferred ? `${uiScheme}//${location.host}/` : `${uiScheme}//${location.hostname}:${uiPort}/`;
  // Rejoining the cluster (cluster_node in the result line): data was synced from the cluster, the leader did not change; single-server texts are not shown.
  const rejoinNode = r.cluster_node || '';
  const firstNode = r.cluster_mode === 'first' ? r.cluster_first || '' : '';
  // If the front door was deferred (wizard port) it is not running yet when the install finishes: the certificate the wizard presents is shown as the fingerprint (the front door imports the same one).
  // On rejoining the cluster the front door uses the cluster's GUI certificate: the wizard's is not shown.
  const fingerprint = r.tls_fingerprint || (!rejoinNode && S.info.tls && S.info.tls.fingerprint) || '';
  const clusterCert = Boolean(rejoinNode) || r.tls_source === 'cluster';
  const recover = (s && s.mode === 'recover') || S.mode === 'recover';
  const titleKey = rejoinNode ? 'done.title.rejoin' : recover ? 'done.title.recover' : 'done.title';
  const introKey = rejoinNode ? 'done.intro.rejoin' : firstNode ? 'done.intro.first' : recover ? 'done.intro.recover' : 'done.intro';
  const { el } = card(t(titleKey, { node: rejoinNode }), t(introKey, { node: rejoinNode || firstNode }));
  const hero = h('div', { class: 'hero' }, h('div', { class: 'big' }, '✓'));
  const pwCopy = h('button', { class: 'btn small', type: 'button', onclick: async () => { const ok = await copyText(r.adminPassword); pwCopy.textContent = ok ? t('nav.copied') : t('nav.copy'); } }, t('nav.copy'));
  const pwCode = h('code', { 'data-testid': 'admin-password-value' }, r.adminPassword || '');
  let shown = false;
  const mask = () => { pwCode.textContent = shown ? r.adminPassword : '•'.repeat(Math.min(24, (r.adminPassword || '').length || 12)); };
  const reveal = h('button', { class: 'btn small', type: 'button', 'data-testid': 'reveal-password', onclick: () => { shown = !shown; mask(); reveal.textContent = shown ? t('nav.hide') : t('nav.show'); } }, t('nav.show'));
  mask();
  const cred = h('div', { class: 'cred', 'data-testid': 'credentials' }, h('span', { class: 'k' }, t('done.user')), h('span', { class: 'v' }, h('code', { 'data-testid': 'admin-user-value' }, r.admin_user || '')));
  let pwNote = '';
  if (r.adminPassword) {
    cred.append(h('span', { class: 'k' }, t('done.password')), h('span', { class: 'v' }, pwCode, reveal, pwCopy));
    pwNote = r.adminPasswordGenerated ? t('done.password.once') : t('done.password.custom');
  } else {
    pwNote = t('done.password.existing');
  }
  const login = r.admin_login;
  // On restore, install.sh's login attempt uses the temporary password; it is expected not to match the restored users (no warning shown).
  const loginWarn = !recover && login && !['200', 'skipped'].includes(login) ? h('div', { class: 'callout warn' }, h('span', { class: 'icon' }, '!'), h('p', null, t('done.password.unverified', { code: login }))) : null;
  const loginBox = recover
    ? [h('div', { class: 'callout info', 'data-testid': 'recover-login' }, h('span', { class: 'icon' }, 'i'), h('p', null, t(rejoinNode ? 'done.rejoin.login' : 'done.recover.login')))]
    : [cred, h('p', { class: 'note' }, pwNote), loginWarn];
  const nextItems = rejoinNode ? [1, 2, 3].map((i) => t(`done.next.rejoin.${i}`))
    : recover ? [1, 2, 3].map((i) => (i === 1 && firstNode ? t('done.next.first.1', { node: firstNode }) : t(`done.next.recover.${i}`)))
      : [1, 2, 3, 4].map((i) => t(`done.next.${i}`));
  const eps = h('dl', { class: 'endpoints', 'data-testid': 'endpoints' },
    endpoint(t('done.ui'), openUrl.replace(/\/$/, '')),
    endpoint(t('done.syslog'), r.syslog || ''),
    endpoint(t('done.kafka'), r.kafka || ''),
    endpoint(t('done.snmp'), r.snmp || ''),
    ...(r.api_url ? endpoint(t('done.api'), r.api_url) : []),
    ...(r.tls === 'off' ? [] : [h('dt', null, t('done.certificate')), h('dd', { class: 'mono', 'data-testid': 'done-fingerprint' }, fingerprint ? `SHA-256 ${fingerprint}` : t(clusterCert ? 'done.certificate.cluster.unknown' : 'done.certificate.unknown'))]));
  const switchBox = h('div', { 'data-testid': 'handover-box' });
  const actions = h('div', { class: 'big-actions' });
  // If the fingerprint is unknown (the wizard was opened with --http: the front door generates its own certificate at the switch) the note does not say "same as above" (2.0.138 EC2 P7).
  const certKey = r.tls === 'off' ? 'done.certificate.off' : clusterCert ? 'done.certificate.cluster' : fingerprint ? 'done.certificate.note' : 'done.certificate.note.nofp';
  const certNote = h('div', { class: `callout ${r.tls === 'off' ? 'warn' : 'info'}`, 'data-testid': 'done-certificate-note' }, h('span', { class: 'icon' }, r.tls === 'off' ? '!' : '\u{1F512}'), h('p', null, t(certKey)));
  // On rejoining the cluster a link to System and Cluster -> Cluster tab (the node's place, sync, other nodes).
  const clusterUrl = `${openUrl.replace(/\/$/, '')}/system?tab=cluster`;
  const clusterLink = rejoinNode ? h('p', null, h('a', { class: 'btn', href: clusterUrl, target: '_blank', rel: 'noopener', 'data-testid': 'open-cluster-tab' }, t('done.openCluster'))) : null;
  // Stages that do not stop the install (backup password, SFTP backup location) may have failed: said explicitly on the success screen.
  const softFails = ((s && s.stages) || []).filter((x) => x.state === 'fail' && ['backup_key', 'backup_dest', 'assistant_model'].includes(x.id));
  const softWarn = softFails.length ? h('div', { class: 'callout warn', 'data-testid': 'done-soft-failures' }, h('span', { class: 'icon' }, '!'),
    h('div', null, ...softFails.map((x) => h('p', null, t(`done.softFail.${x.id}`) + (x.detail ? ` (${x.detail})` : ''))))) : null;
  el.append(...[hero, softWarn, h('h3', null, t('done.login')), ...loginBox, h('h3', null, t('done.endpoints')), eps, certNote, switchBox, actions, h('h3', null, t('done.next')), h('ul', { class: 'next', 'data-testid': 'done-next' }, nextItems.map((x) => h('li', null, x))), clusterLink].filter(Boolean));
  container.append(el);

  const paint = () => {
    clear(switchBox);
    clear(actions);
    if (S.finished) {
      switchBox.append(h('div', { class: 'callout ok' }, h('span', { class: 'icon' }, '✓'), h('p', null, t('done.finished'))));
      return;
    }
    const hv = S.handover;
    if (deferred && hv.phase === 'switching') {
      const slow = Date.now() - hv.startedAt > 90000;
      switchBox.append(h('div', { class: 'callout info', 'data-testid': 'handover-switching' }, h('span', { class: 'icon' }, '…'), h('div', null, h('strong', null, t('done.handover.title')), h('p', null, t('done.handover.body')), slow ? h('p', null, t('done.handover.slow'), ' ', h('a', { href: openUrl }, openUrl)) : null)));
      return;
    }
    if (deferred && hv.phase === 'failed') {
      const e = hv.error || {};
      switchBox.append(h('div', { class: 'callout error', 'data-testid': 'handover-failed' }, h('span', { class: 'icon' }, '✕'), h('div', null, h('strong', null, t('done.handover.failed')), h('p', null, t(`hint.${e.hint || 'generic'}`)), e.message ? h('p', { class: 'mono hint' }, e.message) : null)));
      actions.append(h('button', { class: 'btn primary large', type: 'button', 'data-testid': 'handover-retry', onclick: () => void handover() }, t('done.handover.retry')));
      return;
    }
    if (deferred) {
      switchBox.append(h('div', { class: 'callout info' }, h('span', { class: 'icon' }, 'i'), h('p', null, t(rejoinNode ? 'done.deferred.rejoin' : recover ? 'done.deferred.recover' : 'done.deferred'))));
      actions.append(h('button', { class: 'btn primary large', type: 'button', 'data-testid': 'open-qubesight', onclick: () => void handover() }, t('done.open')));
    } else {
      actions.append(h('a', { class: 'btn primary large', href: openUrl, target: '_blank', rel: 'noopener', 'data-testid': 'open-qubesight' }, t('done.open')),
        h('button', { class: 'btn large', type: 'button', 'data-testid': 'finish', onclick: async () => { try { await api('POST', '/api/finish'); } catch { /* kapanıyor */ } S.finished = true; paint(); } }, t('done.finish')));
    }
  };
  async function handover() {
    S.handover = { phase: 'switching', error: null, startedAt: Date.now(), networkErrors: 0 };
    paint();
    try {
      await api('POST', '/api/handover');
    } catch (e) {
      S.handover = { phase: 'failed', error: { message: e.message, hint: 'generic' }, startedAt: 0 };
      paint();
      return;
    }
    startPolling();
  }
  S.refresh = paint;
  paint();
  // If the switch to the front door is in progress (the page may have been reloaded) continue watching.
  if (s && s.handover && ['releasing', 'starting'].includes(s.handover.phase) && S.handover.phase !== 'switching') {
    S.handover = { phase: 'switching', error: null, startedAt: Date.now(), networkErrors: 0 };
    paint();
    startPolling();
  }
}

// ---------------------------------------------------------------- startup
async function boot() {
  setLang(initialLang(null));
  renderAll();
  const m = /(?:^|[#&])t=([0-9a-f]{64})/.exec(location.hash);
  try {
    let res;
    if (m) {
      history.replaceState(null, '', `${location.pathname}${location.search}`); // so that the token does not stay in the address bar and history
      res = await fetch('/api/session', { method: 'POST', headers: { 'x-setup-token': m[1], 'content-type': 'application/json' }, body: '{}', credentials: 'same-origin' });
    } else {
      res = await fetch('/api/session', { credentials: 'same-origin' });
    }
    const json = await res.json().catch(() => ({}));
    if (!res.ok) {
      S.fatal = json.error || 'no_session';
      if (!m && json.tokenState === 'used') S.fatal = 'no_session';
      renderAll();
      return;
    }
    S.csrf = json.csrf;
    S.info = json.info;
    setLang(initialLang(json.info && json.info.lang));
    // Count the open page as "live" (the server closes a wizard that stays silent for a long time); when the wizard closes the request fails silently.
    setInterval(() => { fetch('/api/session', { credentials: 'same-origin' }).catch(() => {}); }, 120000);
  } catch {
    S.fatal = 'unreachable';
    renderAll();
    return;
  }
  // Where we left off: if the page was reloaded, look at the install state on the server.
  try {
    const st = await api('GET', '/api/install/state?since=0');
    if (st.phase !== 'idle') {
      if (INSTALL_MODES.includes(st.mode)) { S.mode = st.mode; saveMode(); }
      S.inst = st;
      S.since = st.next || 0;
      S.lines = st.lines || [];
      await loadPreflight();
      if (st.phase === 'succeeded') S.step = 'done';
      else S.step = 'install';
      S.reached = visibleSteps().indexOf(S.step);
      renderAll();
      if (st.phase === 'running' || (st.handover && ['releasing', 'starting'].includes(st.handover.phase))) startPolling();
      return;
    }
  } catch { /* api() oturum hatasını işler */ }
  renderAll();
}

void boot();
