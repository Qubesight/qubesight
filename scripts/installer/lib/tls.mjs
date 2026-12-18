// The wizard's HTTPS certificate.
//
// The wizard carries the password and the single-use token; when reachable over the network these must not travel in clear text. So it serves HTTPS. The certificate is self-signed
// and PERSISTENT: <repo>/secrets/tls/server.crt and server.key. When the install finishes the front door (gateway) imports the same files on first start (docker-compose:
// secrets/tls -> /seed), so when moving from the wizard to the product the browser sees the SAME certificate and the user accepts the warning only once.
//
// Certificate generation is dependency-free: openssl is not needed. Since Node has no X.509 generation API the DER is built by hand (a small, fixed structure: ECDSA P-256 key,
// server certificate, with SAN) and signed with Node's own crypto. The generated certificate is verified on the Go side (internal/tlsmgr) and in browsers.

import crypto from 'node:crypto';
import fs from 'node:fs';
import net from 'node:net';
import os from 'node:os';
import path from 'node:path';

/** Üretilen sertifikanın ömrü: tarayıcılar (Chrome, Safari) ~398 günden uzununu güvenilir saymaz. */
export const VALIDITY_DAYS = 397;
/** Bundan az ömrü kalan sertifika yeniden üretilir. */
export const RENEW_BEFORE_DAYS = 30;
const MAX_NAMES = 50;
const DAY_MS = 24 * 60 * 60 * 1000;
export const ORGANIZATION = 'QubeSight';

// ---------------------------------------------------------------- DER helpers

function derLength(n) {
  if (n < 0x80) return Buffer.from([n]);
  const bytes = [];
  for (let v = n; v > 0; v = Math.floor(v / 256)) bytes.unshift(v & 0xff);
  return Buffer.from([0x80 | bytes.length, ...bytes]);
}

function tlv(tag, ...parts) {
  const body = Buffer.concat(parts);
  return Buffer.concat([Buffer.from([tag]), derLength(body.length), body]);
}

const seq = (...p) => tlv(0x30, ...p);
const set = (...p) => tlv(0x31, ...p);
const octetString = (b) => tlv(0x04, b);
const bitString = (b, unused = 0) => tlv(0x03, Buffer.from([unused]), b);
const utf8String = (s) => tlv(0x0c, Buffer.from(s, 'utf8'));
const bool = (v) => tlv(0x01, Buffer.from([v ? 0xff : 0x00]));

/** Pozitif tamsayı (büyük endian bayt dizisi). */
function integer(buf) {
  let b = Buffer.from(buf);
  while (b.length > 1 && b[0] === 0 && (b[1] & 0x80) === 0) b = b.subarray(1);
  if (b[0] & 0x80) b = Buffer.concat([Buffer.from([0]), b]);
  return tlv(0x02, b);
}

function oid(dotted) {
  const parts = dotted.split('.').map(Number);
  const out = [parts[0] * 40 + parts[1]];
  for (const n of parts.slice(2)) {
    const enc = [n & 0x7f];
    for (let v = Math.floor(n / 128); v > 0; v = Math.floor(v / 128)) enc.unshift((v & 0x7f) | 0x80);
    out.push(...enc);
  }
  return tlv(0x06, Buffer.from(out));
}

const pad = (n, w = 2) => String(n).padStart(w, '0');
/** RFC 5280: 2050'ye kadar UTCTime, sonrası GeneralizedTime. */
function time(date) {
  const y = date.getUTCFullYear();
  const rest = `${pad(date.getUTCMonth() + 1)}${pad(date.getUTCDate())}${pad(date.getUTCHours())}${pad(date.getUTCMinutes())}${pad(date.getUTCSeconds())}Z`;
  if (y >= 1950 && y < 2050) return tlv(0x17, Buffer.from(`${pad(y % 100)}${rest}`, 'ascii'));
  return tlv(0x18, Buffer.from(`${pad(y, 4)}${rest}`, 'ascii'));
}

const OID = {
  ecdsaSha256: '1.2.840.10045.4.3.2',
  cn: '2.5.4.3',
  o: '2.5.4.10',
  basicConstraints: '2.5.29.19',
  keyUsage: '2.5.29.15',
  extKeyUsage: '2.5.29.37',
  subjectAltName: '2.5.29.17',
  serverAuth: '1.3.6.1.5.5.7.3.1',
};

const name = (cn, org) => seq(set(seq(oid(OID.o), utf8String(org))), set(seq(oid(OID.cn), utf8String(cn))));
const extension = (id, critical, value) => seq(oid(id), ...(critical ? [bool(true)] : []), octetString(value));

// ---------------------------------------------------------------- adlar

const DNS_LABEL = /^[a-z0-9_]([a-z0-9_-]{0,61}[a-z0-9_])?$/;

export function validDnsName(h) {
  if (!h || h.length > 253) return false;
  const labels = h.replace(/^\*\./, '').split('.');
  return labels.every((l) => DNS_LABEL.test(l));
}

/** IP adresini bayt dizisine çevirir (IPv4: 4, IPv6: 16 bayt); geçersizse null. */
export function ipBytes(ip) {
  const kind = net.isIP(ip);
  if (kind === 4) return Buffer.from(ip.split('.').map(Number));
  if (kind !== 6) return null;
  let s = ip.split('%')[0];
  const v4 = /(\d+\.\d+\.\d+\.\d+)$/.exec(s);
  if (v4) {
    const b = v4[1].split('.').map(Number);
    s = `${s.slice(0, -v4[1].length)}${((b[0] << 8) | b[1]).toString(16)}:${((b[2] << 8) | b[3]).toString(16)}`;
  }
  const [head, tail] = s.split('::');
  const h = head ? head.split(':') : [];
  const t = tail !== undefined && tail !== '' ? tail.split(':') : [];
  const missing = 8 - h.length - t.length;
  const groups = tail === undefined ? h : [...h, ...Array(Math.max(0, missing)).fill('0'), ...t];
  if (groups.length !== 8) return null;
  const out = Buffer.alloc(16);
  groups.forEach((g, i) => out.writeUInt16BE(parseInt(g || '0', 16), i * 2));
  return out;
}

/** Ad listesini temizler: küçük harf, "[::1]" → "::1", tekrarsız, geçersizler atılır. Döner: { dns: string[], ips: string[] }. */
export function normalizeHosts(list) {
  const dns = [];
  const ips = [];
  const seen = new Set();
  for (const raw of list || []) {
    for (const part of String(raw).split(',')) {
      const h = part.trim().replace(/^\[|\]$/g, '').toLowerCase();
      if (!h || seen.has(h)) continue;
      if (net.isIP(h)) {
        seen.add(h);
        ips.push(h);
      } else if (validDnsName(h)) {
        seen.add(h);
        dns.push(h);
      }
    }
  }
  return { dns, ips };
}

/** Sertifikanın kapsayacağı adlar: loopback, bu makinenin adı ve IP'leri, --allow-host değerleri. */
export function defaultHosts({ allowHosts = [], hostname = os.hostname(), interfaces = os.networkInterfaces() } = {}) {
  const list = ['localhost', '127.0.0.1', '::1'];
  const host = String(hostname || '').toLowerCase();
  if (host) {
    list.push(host);
    if (!host.includes('.')) list.push(`${host}.local`);
  }
  for (const addrs of Object.values(interfaces)) {
    for (const a of addrs || []) {
      if (a.internal) continue;
      if (a.family === 'IPv4') list.push(a.address);
      else if (a.family === 'IPv6' && !/^fe80:/i.test(a.address)) list.push(a.address); // link-local addresses are not written to the browser
    }
  }
  list.push(...allowHosts);
  const { dns, ips } = normalizeHosts(list);
  return [...dns, ...ips].slice(0, MAX_NAMES);
}

// ---------------------------------------------------------------- generation

/**
 * ECDSA P-256 anahtarlı, kendinden imzalı bir SUNUCU sertifikası üretir (SAN: verilen adlar; KeyUsage digitalSignature; EKU serverAuth).
 * Döner: { certPem, keyPem, fingerprint, notAfter, hosts }. organization yalnızca testler içindir ("başkasının" sertifikası üretmek).
 */
export function generateSelfSigned({ hosts, now = new Date(), organization = ORGANIZATION } = {}) {
  const { dns, ips } = normalizeHosts(hosts && hosts.length ? hosts : defaultHosts());
  if (dns.length + ips.length === 0) throw new Error('no valid host name or IP address for the certificate');
  if (dns.length + ips.length > MAX_NAMES) throw new Error(`at most ${MAX_NAMES} names are allowed`);
  const { publicKey, privateKey } = crypto.generateKeyPairSync('ec', { namedCurve: 'P-256' });
  const first = dns[0] || ips[0] || ORGANIZATION;
  const cn = first.length > 64 ? ORGANIZATION : first; // RFC 5280: CN is at most 64 characters (the Go side does the same)
  const serial = crypto.randomBytes(16);
  serial[0] = (serial[0] & 0x7f) || 1;
  const notBefore = new Date(now.getTime() - 5 * 60 * 1000);
  const notAfter = new Date(now.getTime() + VALIDITY_DAYS * DAY_MS);
  const alg = seq(oid(OID.ecdsaSha256));
  const san = seq(
    ...dns.map((d) => tlv(0x82, Buffer.from(d, 'ascii'))),
    ...ips.map((ip) => tlv(0x87, ipBytes(ip))),
  );
  const extensions = tlv(0xa3, seq(
    extension(OID.basicConstraints, true, seq()),
    extension(OID.keyUsage, true, bitString(Buffer.from([0x80]), 7)), // digitalSignature
    extension(OID.extKeyUsage, false, seq(oid(OID.serverAuth))),
    extension(OID.subjectAltName, false, san),
  ));
  const tbs = seq(
    tlv(0xa0, integer(Buffer.from([2]))), // version v3
    integer(serial),
    alg,
    name(cn, organization),
    seq(time(notBefore), time(notAfter)),
    name(cn, organization),
    publicKey.export({ type: 'spki', format: 'der' }),
    extensions,
  );
  const signature = crypto.sign('sha256', tbs, { key: privateKey, dsaEncoding: 'der' });
  const der = seq(tbs, alg, bitString(signature));
  const certPem = toPem('CERTIFICATE', der);
  const keyPem = privateKey.export({ type: 'pkcs8', format: 'pem' });
  return { certPem, keyPem, fingerprint: new crypto.X509Certificate(certPem).fingerprint256, notAfter, hosts: [...dns, ...ips] };
}

function toPem(label, der) {
  const b64 = der.toString('base64').match(/.{1,64}/g).join('\n');
  return `-----BEGIN ${label}-----\n${b64}\n-----END ${label}-----\n`;
}

// ---------------------------------------------------------------- persistence

function readExisting(crtPath, keyPath) {
  const haveCrt = fs.existsSync(crtPath);
  const haveKey = fs.existsSync(keyPath);
  if (!haveCrt && !haveKey) return null;
  if (!haveCrt || !haveKey) return { incomplete: true };
  try {
    const certPem = fs.readFileSync(crtPath, 'utf8');
    const keyPem = fs.readFileSync(keyPath, 'utf8');
    try {
      const x509 = new crypto.X509Certificate(certPem);
      return { certPem, keyPem, x509, keyMatches: x509.checkPrivateKey(crypto.createPrivateKey(keyPem)) };
    } catch {
      return { certPem, keyPem, x509: null, keyMatches: false };
    }
  } catch {
    return { incomplete: true }; // cannot be read
  }
}

/** Bizim ürettiğimiz sertifika: kendinden imzalı ve O=QubeSight. Başka her şey (kurumsal sertifika dahil) başkasınındır. */
export const isOurs = (x509) => x509.issuer === x509.subject && /(^|\n)O=QubeSight(\n|$)/.test(x509.subject);

function covers(x509, { dns, ips }) {
  return dns.every((d) => Boolean(x509.checkHost(d))) && ips.every((ip) => Boolean(x509.checkIP(ip)));
}

function writeAtomic(file, data, mode) {
  const tmp = `${file}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, data, { mode });
  fs.chmodSync(tmp, mode);
  fs.renameSync(tmp, file);
}

function describe(certPem, extra) {
  const x = new crypto.X509Certificate(certPem);
  return { fingerprint: x.fingerprint256, notAfter: new Date(x.validTo), ...extra };
}

/**
 * Sihirbazın sertifikasını hazırlar: dizindekini kullanır ya da üretip yazar.
 *  - Dizindeki dosyalar BİZİM üretimimiz olduğu kesin değilse (kurumsal sertifika, okunamayan/eksik dosya) ASLA ezilmez: kullanılabilir bir sertifikaysa olduğu gibi
 *    kullanılır, değilse bellekte geçici bir sertifika kullanılır (note: existing_unusable | existing_incomplete).
 *  - Bizim ürettiğimiz sertifika, ömrü RENEW_BEFORE_DAYS'ten azsa ya da gereken adlardan birini kapsamıyorsa yenilenir.
 *  - Dizin yazılabilir değilse sertifika yalnızca bellekte tutulur (persisted=false): sihirbaz çalışır, ön kapı ise kendi sertifikasını üretir.
 * Döner: { certPem, keyPem, fingerprint, notAfter, source: 'generated'|'reused'|'existing', persisted, note? }.
 */
export function ensureCertificate({ dir, hosts, now = new Date() }) {
  const crt = path.join(dir, 'server.crt');
  const key = path.join(dir, 'server.key');
  const wanted = normalizeHosts(hosts);
  const existing = readExisting(crt, key);
  const temporary = (note) => ({ ...generateSelfSigned({ hosts, now }), source: 'generated', persisted: false, note });

  if (existing && existing.incomplete) return temporary('existing_incomplete');
  if (existing && !existing.x509) return temporary('existing_incomplete'); // an unreadable certificate file: not clearly ours

  if (existing) {
    const x = existing.x509;
    const notAfter = new Date(x.validTo);
    if (!isOurs(x)) {
      const usable = existing.keyMatches && notAfter > now && new Date(x.validFrom) <= new Date(now.getTime() + 10 * 60 * 1000);
      return usable ? { certPem: existing.certPem, keyPem: existing.keyPem, ...describe(existing.certPem, { source: 'existing', persisted: true }) } : temporary('existing_unusable');
    }
    if (existing.keyMatches && notAfter.getTime() - now.getTime() >= RENEW_BEFORE_DAYS * DAY_MS && covers(x, wanted)) {
      return { certPem: existing.certPem, keyPem: existing.keyPem, ...describe(existing.certPem, { source: 'reused', persisted: true }) };
    }
  }

  const gen = generateSelfSigned({ hosts, now });
  try {
    fs.mkdirSync(dir, { recursive: true, mode: 0o755 });
    writeAtomic(crt, gen.certPem, 0o644);
    // The key stays at 0600 (readable only by this user) until install.sh makes the files 0644 so that the front door can read them.
    writeAtomic(key, gen.keyPem, 0o600);
    return { ...gen, source: 'generated', persisted: true };
  } catch (e) {
    return { ...gen, source: 'generated', persisted: false, note: 'not_writable', error: String(e.message || e) };
  }
}

/** Depodaki sertifika dizini: <depo>/secrets/tls (ön kapının /seed bağlama noktasıyla aynı). */
export function tlsDir(repo) {
  return path.join(repo, 'secrets', 'tls');
}

/** secrets/ 0700, secrets/tls 0755 (install.sh ile aynı kipler). */
export function prepareDirs(repo) {
  const secrets = path.join(repo, 'secrets');
  try {
    fs.mkdirSync(secrets, { recursive: true, mode: 0o700 });
    fs.chmodSync(secrets, 0o700);
    fs.mkdirSync(tlsDir(repo), { recursive: true, mode: 0o755 });
    fs.chmodSync(tlsDir(repo), 0o755);
  } catch {
    /* yazılamıyorsa ensureCertificate bellekte kalır */
  }
}
