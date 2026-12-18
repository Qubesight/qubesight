// Data disk detection: finds attached disks larger than the install directory's disk and suggests a data directory. The SAME rule as datadisk_candidates in install.sh
// (tests: install-sh.test.mjs and datadisk.test.mjs): a local, writable file system (ext*, xfs, btrfs, zfs, f2fs, jfs); virtual/temporary
// disks, network file systems, Azure's temporary disk (DATALOSS_WARNING_README.txt), the container engine's directories and the install directory's device
// (bind mounts included) do not count; at least 20 GiB free and both larger and with more free space than the install disk.

import fs from 'node:fs';
import path from 'node:path';
import { run } from './preflight.mjs';

const KIB = 1024;
const GIB = 1024 ** 3;
export const MIN_DATA_DISK_GIB = 20;
const FS_TYPES = new Set(['ext2', 'ext3', 'ext4', 'xfs', 'btrfs', 'zfs', 'f2fs', 'jfs']);
const SKIP_EXACT = new Set(['/', '/boot', '/proc', '/sys', '/dev', '/run', '/tmp', '/var/tmp', '/var/lib/docker', '/var/lib/containers', '/mnt/resource']);
const SKIP_PREFIX = ['/boot/', '/proc/', '/sys/', '/dev/', '/run/', '/tmp/', '/var/lib/docker/', '/var/lib/containers/', '/var/lib/kubelet/', '/snap/', '/mnt/resource/'];

/** /proc/mounts satırları → [{ dev, mnt, fstype, opts }] (kaçışlı yollar, ör. boşluk \040, atlanır). */
export function parseMounts(text) {
  const out = [];
  for (const line of String(text || '').split('\n')) {
    const [dev, mnt, fstype, opts] = line.trim().split(/\s+/);
    if (!dev || !mnt || !fstype || mnt.includes('\\')) continue;
    out.push({ dev, mnt, fstype, opts: (opts || '').split(',') });
  }
  return out;
}

/** "df -Pk" çıktısının ilk veri satırı → { totalKb, availKb, mount } ya da null. */
export function parseDf(text) {
  const line = String(text || '').split('\n').filter((l) => l.trim())[1];
  if (!line) return null;
  const f = line.trim().split(/\s+/);
  if (f.length < 6) return null;
  const totalKb = Number(f[1]);
  const availKb = Number(f[3]);
  if (!Number.isFinite(totalKb) || !Number.isFinite(availKb)) return null;
  return { totalKb, availKb, mount: f.slice(5).join(' ') };
}

function skipMount(m) {
  return SKIP_EXACT.has(m) || SKIP_PREFIX.some((p) => m.startsWith(p));
}

/**
 * Saf seçim kuralı (test edilebilir): mounts (parseMounts), df(mnt) → { totalKb, availKb, mount } | null, install: kurulum dizininin df'i,
 * exists(yol) → Azure geçici disk işaretinin varlığı. Boş alana göre büyükten küçüğe aday listesi döner.
 */
export function pickCandidates({ mounts, install, df, exists = () => false }) {
  if (!install) return [];
  const instDev = mounts.filter((m) => m.mnt === install.mount).map((m) => m.dev).pop() || '';
  const seenDev = new Set();
  const out = [];
  for (const m of mounts) {
    if (skipMount(m.mnt) || !FS_TYPES.has(m.fstype) || m.opts.includes('ro')) continue;
    if (m.mnt === install.mount || (instDev && m.dev === instDev)) continue;
    if (exists(path.join(m.mnt, 'DATALOSS_WARNING_README.txt'))) continue;
    const d = df(m.mnt);
    if (!d || d.mount !== m.mnt) continue;
    if (d.availKb < MIN_DATA_DISK_GIB * 1024 * 1024 || d.availKb <= install.availKb || d.totalKb <= install.totalKb) continue;
    if (seenDev.has(m.dev)) continue; // bind mounts of the same device: the first (original) mount counts
    seenDev.add(m.dev);
    out.push({ mount: m.mnt, device: m.dev, fstype: m.fstype, availGib: round1((d.availKb * KIB) / GIB), totalGib: round1((d.totalKb * KIB) / GIB), path: `${m.mnt.replace(/\/$/, '')}/qubesight` });
  }
  return out.sort((a, b) => b.availGib - a.availGib);
}

const round1 = (n) => Math.round(n * 10) / 10;

/** Veri dizini yolu install.sh'ın kabul ettiğiyle aynı mı (mutlak, sade, kök değil). */
export function validDataDir(p) {
  return typeof p === 'string' && p.length <= 200 && /^\/[A-Za-z0-9._/-]+$/.test(p) && p !== '/' && !/\/\/|\/\.\.?(\/|$)/.test(p);
}

/**
 * Kurulum dizini ve aday diskler. current: .env'deki QUBESIGHT_DATA_DIR (varsa seçim kilitlidir: sonradan değişmez).
 * Linux dışında (geliştirici Mac'i) aday aranmaz.
 */
export async function detectDataDisks(repo, { current = '', locked = false } = {}) {
  const instDf = parseDf((await run('df', ['-Pk', repo])).stdout);
  const install = instDf ? { path: repo, mount: instDf.mount, availGib: round1((instDf.availKb * KIB) / GIB), totalGib: round1((instDf.totalKb * KIB) / GIB) } : { path: repo, mount: '', availGib: 0, totalGib: 0 };
  let candidates = [];
  if (process.platform === 'linux' && instDf && fs.existsSync('/proc/mounts')) {
    const mounts = parseMounts(fs.readFileSync('/proc/mounts', 'utf8'));
    const dfs = new Map();
    for (const m of mounts) {
      if (skipMount(m.mnt) || !FS_TYPES.has(m.fstype)) continue;
      // eslint-disable-next-line no-await-in-loop
      dfs.set(m.mnt, parseDf((await run('df', ['-Pk', m.mnt], { timeout: 5000 })).stdout));
    }
    candidates = pickCandidates({ mounts, install: instDf, df: (mnt) => dfs.get(mnt) || null, exists: (p) => fs.existsSync(p) });
  }
  return {
    install,
    candidates,
    recommended: candidates.length ? candidates[0].path : '',
    current,
    locked: Boolean(current) || locked,
  };
}
