// The wizard's tests BEFORE the install (SFTP backup location, vault SSH, restore from backup) run in the control-plane image. On a brand-new
// server, with the images not yet loaded, these tests said "the install bundle has not been loaded yet" (2.0.107 cloud test). 2.0.108: if the image is missing
// and an offline bundle exists, ONLY the required image is loaded from the bundle: the archive is first verified against SHA256SUMS (same rule as install.sh), then
// docker load. install.sh does not reload the image with the same id afterwards.

import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { spawn } from 'node:child_process';
import zlib from 'node:zlib';

/** Çevrimdışı paketin dizini (images/IMAGES.txt olan ilk aday) ya da ''. Aday sırası preflight.detectImages ile aynı. */
export function bundleDirOf(repo, env = process.env) {
  for (const d of [env.QUBESIGHT_BUNDLE_DIR, repo, path.dirname(repo)].filter(Boolean)) {
    if (fs.existsSync(path.join(d, 'images', 'IMAGES.txt'))) return d;
  }
  return '';
}

/** IMAGES.txt ("İMAJ KİMLİK DOSYA") + SHA256SUMS → { file, sha } ya da null. Dosya adı yalnız images/ içinde bir ad olabilir. */
export function bundleEntry(bundleDir, image) {
  const dir = path.join(bundleDir, 'images');
  let file = '';
  for (const line of fs.readFileSync(path.join(dir, 'IMAGES.txt'), 'utf8').split('\n')) {
    const f = line.trim().split(/\s+/);
    if (f[0] === image && f[2]) { file = f[2]; break; }
  }
  if (!file || file.includes('/') || file.startsWith('.')) return null;
  let sha = '';
  try {
    for (const line of fs.readFileSync(path.join(dir, 'SHA256SUMS'), 'utf8').split('\n')) {
      const m = line.trim().match(/^([0-9a-f]{64})\s+\*?(.+)$/);
      if (m && m[2] === file) { sha = m[1]; break; }
    }
  } catch { return null; }
  return sha ? { file: path.join(dir, file), sha } : null;
}

function sha256File(file) {
  return new Promise((resolve, reject) => {
    const h = crypto.createHash('sha256');
    fs.createReadStream(file).on('error', reject).on('data', (d) => h.update(d)).on('end', () => resolve(h.digest('hex')));
  });
}

function dockerLoad(file, { docker = 'docker', timeoutMs = 15 * 60_000 } = {}) {
  return new Promise((resolve) => {
    const ch = spawn(docker, ['load', '-q'], { stdio: ['pipe', 'ignore', 'pipe'] });
    let err = '';
    ch.stderr.on('data', (d) => { err += d; });
    const timer = setTimeout(() => ch.kill('SIGKILL'), timeoutMs);
    const src = fs.createReadStream(file);
    const stream = file.endsWith('.gz') ? src.pipe(zlib.createGunzip()) : src;
    stream.on('error', () => ch.kill('SIGKILL'));
    stream.pipe(ch.stdin);
    ch.stdin.on('error', () => { /* docker erken çıktı */ });
    ch.on('close', (code) => { clearTimeout(timer); resolve({ code: code ?? -1, err: err.trim().slice(0, 300) }); });
    ch.on('error', () => { clearTimeout(timer); resolve({ code: -1, err: 'docker çalıştırılamadı' }); });
  });
}

const inflight = new Map();

/**
 * İmaj yoksa çevrimdışı paketten yükler. { ok, loaded, code? }: ok=true imaj artık var (loaded=true paketten yüklendi); code: no_bundle (paket
 * yok ya da imaj pakette değil), bundle_corrupt (SHA-256 uymadı), load_failed. Aynı imaj için eşzamanlı çağrılar tek yüklemeyi bekler.
 */
export function ensureImageFromBundle(image, { repo, env = process.env, docker = 'docker', present } = {}) {
  if (inflight.has(image)) return inflight.get(image);
  const p = (async () => {
    if (await present(image)) return { ok: true, loaded: false };
    const dir = bundleDirOf(repo, env);
    const entry = dir && bundleEntry(dir, image);
    if (!entry || !fs.existsSync(entry.file)) return { ok: false, loaded: false, code: 'no_bundle' };
    if ((await sha256File(entry.file)) !== entry.sha) return { ok: false, loaded: false, code: 'bundle_corrupt' };
    const r = await dockerLoad(entry.file, { docker });
    if (r.code !== 0 || !(await present(image))) return { ok: false, loaded: false, code: 'load_failed', message: r.err };
    return { ok: true, loaded: true };
  })().finally(() => inflight.delete(image));
  inflight.set(image, p);
  return p;
}
