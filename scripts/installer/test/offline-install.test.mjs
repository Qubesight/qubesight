// Offline bundle and data disk (install.sh): automatically finding the images/ folder, SHA-256 verification and loading, not building
// with ready images, a clear stop on a server without internet, using the model in the bundle, --data-dir and the data disk suggestion. A fake docker
// (fixtures/shim/docker) is used: "docker load" counts the "FAKE-IMAGE <ref>" lines in the fake archive as loaded; disks are given with QS_TEST_DATADISKS.
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import zlib from 'node:zlib';
import { afterEach, describe, it } from 'node:test';
import { makeSandbox, runInstall } from './helpers.mjs';

// The lab address prefix is assembled here so that this file itself never carries it.
const LAB_PREFIX = ['192', '168', '11', ''].join('.');
const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) {
  const b = await makeSandbox(env);
  boxes.push(b);
  return b;
}
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
const stageLines = (out) => out.split('\n').filter((l) => l.startsWith('##QS stage ')).map((l) => l.slice(11));
const sha = (buf) => crypto.createHash('sha256').update(buf).digest('hex');

/** Kurulum dizinine sahte bir çevrimdışı paket yazar: images/IMAGES.txt, SHA256SUMS ve gzip'li sahte arşivler. */
function writeBundle(b, refs = ['qubesight/ui:fake'], { corrupt = '' } = {}) {
  const dir = path.join(b.dir, 'images');
  fs.mkdirSync(dir, { recursive: true });
  const list = [];
  const sums = [];
  for (const ref of refs) {
    const file = `${ref.replace(/[/:@]/g, '_')}.tar.gz`;
    // the fake runtime reports the ID the archive declares (FAKE-ID); IMAGES.txt lists the same one (install.sh compares them after the load)
    const id = sha(Buffer.from(`id ${ref}`));
    const data = zlib.gzipSync(Buffer.from(`FAKE-IMAGE ${ref}\nFAKE-ID sha256:${id}\n`));
    fs.writeFileSync(path.join(dir, file), data);
    list.push(`${ref} sha256:${id} ${file}`);
    sums.push(`${ref === corrupt ? 'f'.repeat(64) : sha(data)}  ${file}`);
  }
  fs.writeFileSync(path.join(dir, 'IMAGES.txt'), `${list.join('\n')}\n`);
  fs.writeFileSync(path.join(dir, 'SHA256SUMS'), `${sums.join('\n')}\n`);
}
const loaded = (b) => { try { return fs.readFileSync(path.join(b.dir, '.fake-docker', 'loaded_images'), 'utf8').split('\n').filter(Boolean); } catch { return []; } };

describe('çevrimdışı paket: imajlar', () => {
  it('images/ kendiliğinden bulunur, doğrulanır, eksik imaj yüklenir; hazır imajla derlenmez; yeniden çalıştırmada yüklenmez', async () => {
    const b = await box();
    writeBundle(b, ['qubesight/ui:fake', 'alpine:3.20']);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const st = stageLines(r.stdout);
    assert.ok(st.includes('images start') && st.includes('images ok'), st.join(' | '));
    assert.ok(st.includes('build skip'), `hazır imajla derlenmemeli: ${st.join(' | ')}`);
    assert.ok(!b.calls().includes('compose build'), 'docker compose build çağrılmamalı');
    assert.deepEqual(loaded(b).sort(), ['alpine:3.20', 'qubesight/ui:fake']);
    assert.match(r.stdout, /bütün imajları hazır \(çevrimdışı paket\): kaynaktan derlenmiyor/);
    assert.ok(fs.existsSync(path.join(b.dir, '.qs-bundle-images')), 'paket damgası yazılır');
    // 2.0.138 EC2 P9/P11: on an empty server it does not say "the rest already existed"; the summary of a bundle install (no git) does not recommend "git pull".
    assert.match(r.stdout, /Çevrimdışı paket: 2 imajın hepsi doğrulandı ve yüklendi\./);
    assert.doesNotMatch(r.stdout, /kalanı zaten vardı/);
    assert.doesNotMatch(r.stdout, /git pull/);
    assert.match(r.stdout, /Güncelle\s+Ayarlar → Yama Yönetimi \(imzalı yama, kesintisiz\)\n/);

    const again = await runInstall(b, ['--yes', '--progress']);
    assert.equal(again.code, 0, again.stderr);
    assert.equal(loaded(b).length, 2, 'aynı paket ikinci kez yüklenmez');
    assert.match(again.stdout, /2 imajın hepsi bu sunucuda zaten var/);
  });

  it('imajların bir kısmı sunucuda varsa sayılar tutarlı yazılır (P9)', async () => {
    const b = await box();
    writeBundle(b, ['qubesight/ui:fake', 'alpine:3.20']);
    assert.equal((await runInstall(b, ['--yes', ...setPorts(b)])).code, 0);
    // as if one was deleted from the server: on a re-run with the same bundle only that one is loaded
    fs.writeFileSync(path.join(b.dir, '.fake-docker', 'loaded_images'), 'alpine:3.20\n');
    const r = await runInstall(b, ['--yes']);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Çevrimdışı paket: 2 imajdan 1 tanesi doğrulandı ve yüklendi, 1 tanesi bu sunucuda zaten vardı\./);
  });

  it('bozuk arşiv (SHA-256) ya da listede olup klasörde olmayan dosya kurulumu adını söyleyerek durdurur', async () => {
    const b = await box();
    writeBundle(b, ['qubesight/ui:fake'], { corrupt: 'qubesight/ui:fake' });
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /images\/qubesight_ui_fake\.tar\.gz bozuk \(SHA-256 uyuşmuyor/);
    assert.ok(stageLines(r.stdout).some((l) => l.startsWith('images fail')), stageLines(r.stdout).join(' | '));
    assert.deepEqual(loaded(b), []);

    const c = await box();
    writeBundle(c, ['qubesight/ui:fake']);
    fs.rmSync(path.join(c.dir, 'images', 'qubesight_ui_fake.tar.gz'));
    const r2 = await runInstall(c, ['--yes', ...setPorts(c)]);
    assert.equal(r2.code, 1);
    assert.match(r2.stderr, /Çevrimdışı paket eksik: images\/qubesight_ui_fake\.tar\.gz yok/);
  });

  it('paket bir üst dizindeyse de bulunur (ağaç alt dizine kopyalanmış); QUBESIGHT_BUNDLE_DIR başka bir yeri gösterebilir', async () => {
    const b = await box();
    const inner = path.join(b.dir, 'qubesight');
    fs.mkdirSync(inner);
    for (const f of fs.readdirSync(b.dir)) if (f !== 'qubesight') fs.renameSync(path.join(b.dir, f), path.join(inner, f));
    writeBundle(b, ['qubesight/ui:fake']);
    const r = await runInstall({ ...b, dir: inner }, ['--yes', ...setPorts(b)], { FAKE_DOCKER_STATE: path.join(inner, '.fake-docker') }, { cwd: inner });
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Çevrimdışı paket: 1 imajın hepsi doğrulandı ve yüklendi\./);

    const d = await box();
    const r2 = await runInstall(d, ['--yes', ...setPorts(d)], { QUBESIGHT_BUNDLE_DIR: path.join(d.dir, 'yok') });
    assert.equal(r2.code, 1);
    assert.match(r2.stderr, /QUBESIGHT_BUNDLE_DIR=.*images\/ ya da models\/ yok/);
  });
});

describe('derleme varsayılanı ve çevrimdışı iletiler', () => {
  it('imaj eksik ve sunucu internete çıkamıyorsa derleme denenmeden "çevrimdışı paket" diyerek durur; --build ise yine derler', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], { QS_TEST_ONLINE: '0' });
    assert.equal(r.code, 1);
    assert.match(r.stderr, /Şu imajlar sunucuda yok: qubesight\/ui:fake\. Bu sunucu internete \(Docker Hub\) çıkamıyor/);
    assert.match(r.stderr, /qubesight-<sürüm>-offline\.tar\.gz/);
    assert.ok(!b.calls().includes('compose build'), 'derleme denenmemeli');

    const c = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const r2 = await runInstall(c, ['--yes', '--progress', '--build', ...setPorts(c)], { QS_TEST_ONLINE: '0' });
    assert.equal(r2.code, 0, r2.stderr);
    assert.ok(c.calls().includes('compose build'), '--build açıkça istendi');
  });

  it('imajlar hazırsa (paket olmadan da) bayraksız çalıştırma derlemez', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(stageLines(r.stdout).includes('build skip'));
    assert.ok(stageLines(r.stdout).includes('images skip'));
    assert.match(r.stdout, /bütün imajları hazır: kaynaktan derlenmiyor \(derlemek için --build\)/);
  });
});

describe('offline bundle: language model', () => {
  it("an older bundle's models/<any>.gguf is used as if --assistant-model was given (GGUF checked, nothing downloaded)", async () => {
    const FAKE = Buffer.concat([Buffer.from('GGUF'), Buffer.from('-bundle-model\n'.repeat(50))]);
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    fs.mkdirSync(path.join(b.dir, 'models'));
    fs.writeFileSync(path.join(b.dir, 'models', 'bundled.gguf'), FAKE);
    const r = await runInstall(b, ['--yes', '--progress', '--with-assistant', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /models\/ içinde tek bir model dosyası bulundu/);
    assert.ok(stageLines(r.stdout).includes('assistant_model ok'), stageLines(r.stdout).join(' | '));
    assert.ok(fs.readFileSync(path.join(b.dir, '.fake-docker', 'assistant_vol', 'model.gguf')).equals(FAKE));
    assert.ok(fs.existsSync(path.join(b.dir, 'models', 'bundled.gguf')), 'the file in the bundle is not deleted');
  });
});

describe('veri diski (--data-dir)', () => {
  it('--data-dir: .env, bağlama yolları ve büyüyen birimler veri dizinine; sonuç satırı ve özet söyler', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const data = path.join(b.dir, 'veri', 'qubesight');
    const r = await runInstall(b, ['--yes', '--progress', '--data-dir', data, ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const env = envOf(b.readEnv());
    assert.equal(env.QUBESIGHT_DATA_DIR, data);
    assert.equal(env.CLICKHOUSE_COLD_DIR, `${data}/clickhouse_cold`);
    for (const [k, v] of [['QUBESIGHT_VOL_VECTOR', 'vector_data'], ['QUBESIGHT_VOL_PGDATA', 'metadata_pgdata'], ['QUBESIGHT_VOL_BACKUPS', 'qubesight_backups'],
      ['QUBESIGHT_VOL_MODELS', 'qubesight_models'], ['QUBESIGHT_VOL_RESTORE_MYSQL', 'restore_mysql_data'], ['QUBESIGHT_VOL_RESTORE_SCRATCH', 'restore_scratch']]) {
      assert.equal(env[k], `${data}/${v}`, k);
      assert.ok(fs.existsSync(`${data}/${v}`), v);
    }
    for (const d of ['clickhouse_data', 'redpanda_data', 'archive_drop']) assert.ok(fs.existsSync(path.join(data, d)), d);
    assert.ok(!fs.existsSync(path.join(b.dir, 'clickhouse_data')), 'kurulum dizininde veri dizini açılmaz');
    assert.ok(stageLines(r.stdout).includes('datadir ok'));
    assert.ok(r.stdout.includes(`data_dir=${data}`));
    assert.match(r.stdout, new RegExp(`Veri dizini\\s+${data.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}`));

    // A re-run with the same directory is fine; a different directory is rejected (data is not moved).
    const same = await runInstall(b, ['--yes', '--data-dir', data]);
    assert.equal(same.code, 0, same.stderr);
    const other = await runInstall(b, ['--yes', '--data-dir', path.join(b.dir, 'baska')]);
    assert.equal(other.code, 1);
    assert.match(other.stderr, /Veri dizini kurulumdan sonra değiştirilemez/);
    assert.equal(envOf(b.readEnv()).QUBESIGHT_DATA_DIR, data);
  });

  it('var olan birim (önceki kurulum) taşınmaz; verisi olan kurulumda ilk kez --data-dir verilemez; geçersiz yol reddedilir', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake', FAKE_DOCKER_VOLUMES: 'qubesight_vector_data' });
    const data = path.join(b.dir, 'data');
    const r = await runInstall(b, ['--yes', '--data-dir', data, ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const env = envOf(b.readEnv());
    assert.ok(!env.QUBESIGHT_VOL_VECTOR, 'var olan birim olduğu yerde kalır');
    assert.match(r.stderr, /Birim qubesight_vector_data zaten var/);

    const c = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const first = await runInstall(c, ['--yes', ...setPorts(c)]);
    assert.equal(first.code, 0, first.stderr);
    fs.writeFileSync(path.join(c.dir, 'clickhouse_data', 'part'), 'x');
    const late = await runInstall(c, ['--yes', '--data-dir', path.join(c.dir, 'data')]);
    assert.equal(late.code, 1);
    assert.match(late.stderr, /Veri dizini kurulumdan sonra değiştirilemez \(şu an: kurulum dizini/);

    for (const bad of ['data', '/', '/a/../b', '/a b']) {
      const x = await runInstall(c, ['--yes', '--no-start', '--data-dir', bad]);
      assert.equal(x.code, 1, bad);
      assert.match(x.stderr, /--data-dir mutlak bir yol olmalı/, bad);
    }
  });

  it('daha büyük disk varsa: --yes ile soru sorulmaz, veri kurulum dizininde kalır ve bayrak önerilir', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)], { QS_TEST_DATADISKS: '600000000 610000000 /data;30000000 40000000 /mnt/ek' });
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Daha büyük bir disk var: \/data \(572 GiB boş\)\. .*--data-dir \/data\/qubesight/);
    assert.ok(!envOf(b.readEnv()).QUBESIGHT_DATA_DIR);
  });
});

describe('uninstall.sh: veri dizini', () => {
  it('veri dizinindeki kurulum verisi ve QUBESIGHT_VOL_* yolları silinir; dizindeki başka dosyalar kalır', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
    const data = path.join(b.dir, 'data');
    assert.equal((await runInstall(b, ['--yes', '--data-dir', data, ...setPorts(b)])).code, 0);
    fs.writeFileSync(path.join(data, 'clickhouse_data', 'part'), 'x');
    fs.writeFileSync(path.join(data, 'baskasinin-dosyasi'), 'x');
    const { spawnSync } = await import('node:child_process');
    const u = spawnSync('bash', [path.join(b.dir, 'uninstall.sh'), '--yes'], { cwd: b.dir, env: b.env, encoding: 'utf8' });
    assert.equal(u.status, 0, u.stderr + u.stdout);
    for (const d of ['clickhouse_data', 'redpanda_data', 'vector_data', 'metadata_pgdata', 'qubesight_backups']) assert.ok(!fs.existsSync(path.join(data, d)), d);
    assert.ok(fs.existsSync(path.join(data, 'baskasinin-dosyasi')), 'başka dosyalara dokunulmaz');
  });
});

describe('docker-compose.yml: veri dizini anahtarları', () => {
  it('bağlama yolları ${QUBESIGHT_DATA_DIR:-.}/…; büyüyen birimler ${QUBESIGHT_VOL_*:-birim} (ayar yokken eski yapılandırma); ClickHouse açık dosya sınırı', async () => {
    const { REPO } = await import('./helpers.mjs');
    const y = fs.readFileSync(path.join(REPO, 'docker-compose.yml'), 'utf8');
    for (const d of ['clickhouse_data', 'redpanda_data', 'minio_data', 'archive_drop']) {
      assert.ok(!new RegExp(`- \\./${d}:`).test(y), `${d} düz ./ yoluyla bağlanmamalı`);
      assert.ok(y.includes(`- \${QUBESIGHT_DATA_DIR:-.}/${d}:`), d);
    }
    for (const [k, v] of [['QUBESIGHT_VOL_VECTOR', 'vector_data'], ['QUBESIGHT_VOL_PGDATA', 'metadata_pgdata'], ['QUBESIGHT_VOL_BACKUPS', 'qubesight_backups'],
      ['QUBESIGHT_VOL_MODELS', 'qubesight_models'], ['QUBESIGHT_VOL_RESTORE_MYSQL', 'restore_mysql_data'], ['QUBESIGHT_VOL_RESTORE_SCRATCH', 'restore_scratch']]) {
      assert.ok(!new RegExp(`^\\s+- ${v}:/`, 'm').test(y), `${v} anahtarsız bağlanmamalı`);
      assert.ok(y.includes(`- \${${k}:-${v}}:/`), k);
      assert.ok(new RegExp(`^  ${v}:$`, 'm').test(y), `${v} adlandırılmış birim olarak tanımlı kalmalı`);
    }
    // The hot data limit chosen at install passes to the control-plane (2.0.107 fix: only days passed, the disk mode was lost).
    for (const k of ['QUBESIGHT_HOT_DAYS', 'QUBESIGHT_HOT_MODE', 'QUBESIGHT_HOT_DISK_PERCENT']) assert.ok(y.includes(`- ${k}=\${${k}:-}`), k);
    assert.match(y, /clickhouse:[\s\S]*?ulimits:\s*\n\s*nofile: \{soft: 262144, hard: 262144\}[\s\S]*?clickhouse_data/);
  });
});

describe('kasa (başka sunucudaki kilitli depo) sürüm etiketi', () => {
  it('install.sh ve web sihirbazı kasayı Enterprise olarak anlatır; yerel kilitli depo Community; kurulum durmaz ama sonraki yönetim için not düşülür', async () => {
    const { REPO } = await import('./helpers.mjs');
    const sh = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
    assert.ok(!/kasa[^\n(]*\(Community\)|vault \(Community\)/i.test(sh), 'install.sh kasayı Community diye anlatmamalı');
    assert.match(sh, /\[1\] Bu sunucuda yerel MinIO \(Community\)  \[2\] Başka sunucuya MinIO kasası kur \(Enterprise\)/);
    assert.match(sh, /vault \(Enterprise: immutable_vault\)/);
    assert.match(sh, /qs_stage vault\n  vault_licence_note/);
    assert.match(sh, /kasayı sonradan yönetmek ya da değiştirmek Enterprise lisansı ister/);
    const i18n = fs.readFileSync(path.join(REPO, 'scripts', 'installer', 'web', 'i18n.js'), 'utf8');
    assert.match(i18n, /'storage\.mode\.vault': "Başka sunucuya MinIO kasası kur \(Enterprise\)"/);
    assert.match(i18n, /'storage\.mode\.vault': "Install a MinIO vault on another server \(Enterprise\)"/);
    assert.equal((i18n.match(/'storage\.vault\.licence':/g) || []).length, 2, 'TR ve EN');
    assert.ok(!/vault[^\n]*\(Community\)|kasası[^\n]*\(Community\)/.test(i18n));
  });

  it('--cold-mode vault kurulumu lisanssız durmaz; kasa aşamasında lisans notu yazılır', async () => {
    const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4' });
    const r = await runInstall(b, ['--yes', '--progress', '--cold-mode', 'vault', '--vault-host', '10.0.0.5', '--vault-host-key', `SHA256:${'A'.repeat(43)}`, ...setPorts(b)],
      { QUBESIGHT_VAULT_SSH_PASSWORD: 'kasa-parolasi-123' });
    assert.match(r.stderr, /Kasa \(başka sunucudaki kilitli depo\) Enterprise özelliğidir: kurulum kasayı lisanssız da kurar/);
    assert.ok(stageLines(r.stdout).includes('vault start'), stageLines(r.stdout).join(' | '));
  });
});

describe('yer tutucularda lab ağı yok', () => {
  it('web sihirbazı ve install.sh yardımı örnek adres olarak belge aralığını (192.0.2.0/24) kullanır', async () => {
    const { REPO } = await import('./helpers.mjs');
    for (const rel of ['scripts/installer/web/app.js', 'scripts/installer/web/i18n.js']) {
      assert.ok(!fs.readFileSync(path.join(REPO, rel), 'utf8').includes(LAB_PREFIX), rel);
    }
    const help = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8').split('\n').filter((l) => !/^\s*#/.test(l) || /^# /.test(l)).filter((l) => !/Lab, Ekim|host_cidr\(\)/.test(l));
    assert.ok(!help.some((l) => l.includes(LAB_PREFIX)), help.filter((l) => l.includes(LAB_PREFIX)).join('\n'));
  });
});

describe('kaynak kodsuz kurulum dizini (.qs-no-source, plan B14)', () => {
  const mark = (b) => fs.writeFileSync(path.join(b.dir, '.qs-no-source'), 'no source\n');

  it('imajlar hazırsa kurulur ve derlenmez', async () => {
    const b = await box();
    mark(b);
    writeBundle(b, ['qubesight/ui:fake']);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(!b.calls().includes('compose build'), 'derleme çağrılmamalı');
  });

  it('imaj eksikse (internet VAR olsa bile) derleme denenmez; paketin images/ klasörünü söyleyerek durur', async () => {
    const b = await box();
    mark(b);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)]);
    assert.equal(r.code, 1);
    assert.match(r.stderr, /ürün kaynak kodu içermez, imajlar derlenemez/);
    assert.ok(!b.calls().includes('compose build'), 'derleme denenmemeli');
  });

  it('--build ve --force-build kabul edilmez', async () => {
    for (const flag of ['--build', '--force-build']) {
      const b = await box({ FAKE_DOCKER_IMAGES: 'qubesight/ui:fake' });
      mark(b);
      const r = await runInstall(b, ['--yes', flag, ...setPorts(b)]);
      assert.equal(r.code, 1, flag);
      assert.match(r.stderr, /kaynak kodu içermez \(\.qs-no-source\)/);
      assert.ok(!b.calls().includes('compose build'), flag);
    }
  });
});
