// Veri diski seçimi (web sihirbazı, lib/datadisk.mjs): install.sh'taki datadisk_candidates ile aynı kural.
import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { parseDf, parseMounts, pickCandidates, validDataDir } from '../lib/datadisk.mjs';

const KB = (gib) => gib * 1024 * 1024;
// Lab .10 benzeri: kök 54 GB, /data 590 GB; /opt/qubesight elle /data/qubesight'tan bağlanmış (bind mount) olabilir.
const MOUNTS = `/dev/sda3 / xfs rw,relatime 0 0
proc /proc proc rw 0 0
tmpfs /run tmpfs rw 0 0
/dev/sda1 /boot xfs rw 0 0
/dev/sdb /data ext4 rw,noatime 0 0
overlay /var/lib/containers/storage/overlay overlay rw 0 0
nas:/export /mnt/nas nfs4 rw 0 0
/dev/sdc /mnt/ro ext4 ro 0 0
/dev/sdd /mnt/resource ext4 rw 0 0
/dev/sde /yedek xfs rw 0 0
/dev/sdf /kucuk ext4 rw 0 0
`;
const DF = {
  '/': { totalKb: KB(54), availKb: KB(28), mount: '/' },
  '/data': { totalKb: KB(590), availKb: KB(580), mount: '/data' },
  '/mnt/ro': { totalKb: KB(900), availKb: KB(900), mount: '/mnt/ro' },
  '/mnt/resource': { totalKb: KB(300), availKb: KB(300), mount: '/mnt/resource' },
  '/yedek': { totalKb: KB(200), availKb: KB(150), mount: '/yedek' },
  '/kucuk': { totalKb: KB(60), availKb: KB(15), mount: '/kucuk' },
  '/opt/qubesight': { totalKb: KB(590), availKb: KB(580), mount: '/opt/qubesight' },
};

describe('veri diski adayları', () => {
  it('kökten büyük yerel diskler, boş alana göre; ağ, salt okunur, Azure geçici diski ve küçük disk sayılmaz', () => {
    const mounts = parseMounts(MOUNTS);
    const c = pickCandidates({ mounts, install: DF['/'], df: (m) => DF[m] || null });
    assert.deepEqual(c.map((x) => [x.mount, x.path, x.availGib]), [['/data', '/data/qubesight', 580], ['/yedek', '/yedek/qubesight', 150]]);
  });

  it('kurulum dizini büyük diskin bind mount\'ındaysa o disk önerilmez', () => {
    const mounts = parseMounts(`${MOUNTS}/dev/sdb /opt/qubesight ext4 rw,noatime 0 0\n`);
    const c = pickCandidates({ mounts, install: DF['/opt/qubesight'], df: (m) => DF[m] || null });
    assert.deepEqual(c.map((x) => x.mount), []);
  });

  it('aynı aygıtın ikinci bağlaması (bind mount) ayrı aday değildir; Azure işaret dosyası olan disk atlanır', () => {
    const mounts = parseMounts(`${MOUNTS}/dev/sdb /srv/veri ext4 rw 0 0\n`);
    const df = (m) => (m === '/srv/veri' ? { ...DF['/data'], mount: '/srv/veri' } : DF[m] || null);
    assert.deepEqual(pickCandidates({ mounts, install: DF['/'], df }).map((x) => x.mount), ['/data', '/yedek']);
    assert.deepEqual(pickCandidates({ mounts: parseMounts(MOUNTS), install: DF['/'], df, exists: (p) => p === '/data/DATALOSS_WARNING_README.txt' }).map((x) => x.mount), ['/yedek']);
  });

  it('df ayrıştırma ve yol doğrulaması (install.sh ile aynı kural)', () => {
    assert.deepEqual(parseDf('Filesystem 1024-blocks Used Available Capacity Mounted on\n/dev/sdb 618658736 7529764 579669400 2% /data\n'),
      { totalKb: 618658736, availKb: 579669400, mount: '/data' });
    assert.equal(parseDf(''), null);
    for (const ok of ['/data/qubesight', '/srv/qs-data', '/a.b/c_d']) assert.ok(validDataDir(ok), ok);
    for (const bad of ['', '/', 'data', '/a/../b', '/a/./b', '/a//b', '/a b', '/a/b/..', '/$x']) assert.ok(!validDataDir(bad), bad);
  });
});
