// Access control of the installation wizard.
//
// - Single-use token: generated randomly at start, only its digest is kept in memory, valid for 15 minutes and usable once.
// It is added to the link in the # (fragment) part of the URL: it never goes to the server, does not enter logs or the Referer; the page passes it in a request header and cleans the address.
// The token is never accepted in the query string (?token=).
// - Session: after the token exchange an HttpOnly + SameSite=Strict cookie; the client that made the first exchange is pinned to its address (IP).
// - CSRF: every modifying request carries the token given with the session in the x-qs-csrf header; if Origin is present it must be the same as Host.
// - Host check: only this machine's names/addresses (and --allow-host) are accepted (against DNS rebinding attacks).
// - Wrong token attempts are limited.

import crypto from 'node:crypto';

export const COOKIE_NAME = 'qs_install_session';
export const TOKEN_TTL_MS = 15 * 60 * 1000;
export const SESSION_TTL_MS = 6 * 60 * 60 * 1000;
const MAX_FAILURES = 8;
const FAILURE_WINDOW_MS = 5 * 60 * 1000;

const sha256 = (value) => crypto.createHash('sha256').update(value).digest();
const safeEqual = (a, b) => a.length === b.length && crypto.timingSafeEqual(a, b);

function parseCookies(header) {
  const out = {};
  for (const part of String(header || '').split(';')) {
    const i = part.indexOf('=');
    if (i > 0) out[part.slice(0, i).trim()] = part.slice(i + 1).trim();
  }
  return out;
}

/** "host:port" ya da "[::1]:3000" → küçük harfli ana makine adı. */
export function hostnameOf(hostHeader) {
  const h = String(hostHeader || '').trim().toLowerCase();
  if (!h) return '';
  if (h.startsWith('[')) return h.slice(0, h.indexOf(']') + 1);
  const i = h.lastIndexOf(':');
  return i > 0 ? h.slice(0, i) : h;
}

export function normalizeRemote(address) {
  const a = String(address || '');
  return a.startsWith('::ffff:') ? a.slice(7) : a;
}

export function createSecurity({ now = Date.now, allowedHosts = [], tokenTtlMs = TOKEN_TTL_MS, sessionTtlMs = SESSION_TTL_MS } = {}) {
  const token = crypto.randomBytes(32).toString('hex');
  const tokenHash = sha256(token);
  const tokenExpiresAt = now() + tokenTtlMs;
  let tokenUsed = false;
  let session = null; // { hash, csrf, ip, expiresAt, lastSeen }
  const failures = new Map(); // ip → { count, first }
  const allowed = new Set(allowedHosts.map((h) => h.toLowerCase()));

  const security = {
    token,
    tokenExpiresAt,

    addAllowedHosts(list) {
      for (const h of list) allowed.add(String(h).toLowerCase());
    },

    hostAllowed(hostHeader) {
      const name = hostnameOf(hostHeader);
      return name !== '' && allowed.has(name);
    },

    tokenState() {
      if (tokenUsed) return 'used';
      return now() >= tokenExpiresAt ? 'expired' : 'valid';
    },

    hasSession() {
      return Boolean(session) && now() < session.expiresAt;
    },

    /** Jeton değişimi. Başarıda { ok, cookie, csrf, expiresAt }; aksi halde { ok:false, status, error }. */
    exchange(presented, remoteAddress, secure = false) {
      const ip = normalizeRemote(remoteAddress);
      const t = now();
      const f = failures.get(ip);
      if (f && t - f.first < FAILURE_WINDOW_MS && f.count >= MAX_FAILURES) return { ok: false, status: 429, error: 'too_many_attempts' };
      const fail = (error) => {
        const cur = failures.get(ip);
        if (!cur || t - cur.first >= FAILURE_WINDOW_MS) failures.set(ip, { count: 1, first: t });
        else cur.count++;
        return { ok: false, status: 401, error };
      };
      if (!presented || typeof presented !== 'string') return fail('token_required');
      if (tokenUsed) return fail('token_used');
      if (t >= tokenExpiresAt) return fail('token_expired');
      if (!safeEqual(sha256(presented.trim()), tokenHash)) return fail('token_invalid');
      tokenUsed = true;
      const id = crypto.randomBytes(32).toString('hex');
      session = { hash: sha256(id), csrf: crypto.randomBytes(24).toString('hex'), ip, expiresAt: t + sessionTtlMs, lastSeen: t };
      failures.delete(ip);
      const maxAge = Math.floor(sessionTtlMs / 1000);
      const cookie = `${COOKIE_NAME}=${id}; Path=/; Max-Age=${maxAge}; HttpOnly; SameSite=Strict${secure ? '; Secure' : ''}`;
      return { ok: true, cookie, csrf: session.csrf, expiresAt: session.expiresAt };
    },

    /** İstekten oturumu doğrular (çerez + sabitlenen istemci adresi). */
    authenticate(req) {
      if (!session) return { ok: false, status: 401, error: 'no_session' };
      const t = now();
      if (t >= session.expiresAt) return { ok: false, status: 401, error: 'session_expired' };
      const id = parseCookies(req.headers.cookie)[COOKIE_NAME];
      if (!id || !safeEqual(sha256(id), session.hash)) return { ok: false, status: 401, error: 'unauthorized' };
      if (normalizeRemote(req.socket.remoteAddress) !== session.ip) return { ok: false, status: 403, error: 'client_mismatch' };
      session.lastSeen = t;
      return { ok: true, csrf: session.csrf, expiresAt: session.expiresAt };
    },

    csrfOk(req) {
      if (!session) return false;
      const presented = String(req.headers['x-qs-csrf'] || '');
      if (!safeEqual(sha256(presented), sha256(session.csrf))) return false;
      const origin = req.headers.origin;
      if (origin) {
        try {
          if (new URL(origin).host.toLowerCase() !== String(req.headers.host || '').toLowerCase()) return false;
        } catch {
          return false;
        }
      }
      return String(req.headers['content-type'] || '').toLowerCase().startsWith('application/json');
    },

    /** Bir istek tamamlanınca (uzun süren istekler dahil) oturumu "az önce görüldü" say. */
    touch() {
      if (session) session.lastSeen = now();
    },

    lastSeen() {
      return session ? session.lastSeen : 0;
    },
  };
  return security;
}
