// 2.0.140 nodefix: kurulum dizini işareti (madde 1) ve --no-start'ın atladıklarını söylemesi (madde 4). Sahte docker kullanılır.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { REPO, makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box() { const b = await makeSandbox(); boxes.push(b); return b; }
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const README = 'README-DO-NOT-DELETE.txt';

function runUninstall(b, args) {
  return new Promise((resolve) => {
    const child = spawn('bash', [path.join(b.dir, 'uninstall.sh'), ...args], { cwd: b.dir, env: b.env, stdio: ['ignore', 'pipe', 'pipe'], detached: true });
    let stderr = '';
    child.stderr.on('data', (c) => (stderr += c));
    child.on('close', (code) => resolve({ code, stderr }));
  });
}

describe('install dizini işareti (README-DO-NOT-DELETE.txt)', () => {
  it('kurulum işareti yazar: TR + EN, dizin yolu, doğru kaldırma komutu', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const txt = fs.readFileSync(path.join(b.dir, README), 'utf8');
    const real = fs.realpathSync(b.dir);
    assert.ok(txt.includes('[TR]') && txt.includes('[EN]'), 'iki dil');
    assert.ok(txt.includes(`cd ${real} && ./uninstall.sh`), 'dizin yolu ve doğru kaldırma');
    assert.match(txt, /CANLI kurulum dizini/);
    assert.match(txt, /LIVE install directory/);
    assert.ok(!txt.includes('{{DIR}}'), 'yer tutucu kalmamalı');
  });

  it('eski sürümle kurulmuş (işaretsiz) mevcut kurulum, install.sh yeniden çalışınca işareti alır; yol değişmez', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)])).code, 0);
    fs.rmSync(path.join(b.dir, README));
    const envBefore = b.readEnv();
    assert.equal((await runInstall(b, ['--yes', '--no-start'])).code, 0);
    assert.ok(fs.existsSync(path.join(b.dir, README)), 'işaret yeniden yazılmalı');
    assert.equal(b.readEnv(), envBefore, 'mevcut kurulumun .env\'si değişmemeli (yol taşınmaz)');
  });

  it('install.sh ile güncelleme servisinin metni aynıdır (tek kaynak)', () => {
    const sh = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
    const m = sh.match(/# QS_README_BEGIN\n\s*text="\$\(cat <<'QS_README_EOF'\n([\s\S]*?)QS_README_EOF\n/);
    assert.ok(m, 'install.sh içinde QS_README bloğu yok');
    const go = fs.readFileSync(path.join(REPO, 'cmd/control-plane/internal/updater/install_readme.go'), 'utf8');
    const g = go.match(/const InstallReadmeTemplate = `([\s\S]*?)`\n/);
    assert.ok(g, 'Go sabiti yok');
    assert.equal(m[1], g[1]);
  });

  it('uninstall.sh işareti kaldırır (kurulum yok olunca "canlı dizin" yazısı kalmaz)', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--set', 'COMPOSE_PROJECT_NAME=qsfake'])).code, 0);
    assert.ok(fs.existsSync(path.join(b.dir, README)));
    const r = await runUninstall(b, ['--yes']);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(!fs.existsSync(path.join(b.dir, README)));
  });
});

describe('--no-start atladığını söyler', () => {
  it('--recovery-bundle ile: sunucu anahtarlarının yazılmadığı uyarılır, desteklenen yol yazılır, sonuçta skipped=', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--progress', ...setPorts(b), '--recovery-bundle', '/tmp/yok.bundle']);
    assert.equal(r.code, 0, r.stderr);
    const out = r.stdout + r.stderr;
    assert.match(out, /--no-start ATLADI: recovery-bundle:/);
    assert.match(out, /GUARDIUM_SECRET_KEY/);
    assert.match(out, /--no-start OLMADAN yeniden çalıştırın/);
    assert.match(out, /-open-recovery-bundle/);
    assert.match(r.stdout, /##QS result mode=no_start skipped=recovery_bundle/);
  });

  it('--restore-from ile atlananlar yazılır; bayraksız --no-start sessizdir (eski davranış bozulmaz)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--progress', ...setPorts(b), '--restore-from', 'minio', '--restore-endpoint', '192.0.2.9:9400'], { QUBESIGHT_BACKUP_PASSPHRASE: 'x-parola-000' });
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout + r.stderr, /--no-start ATLADI: restore-from:/);
    assert.match(r.stdout, /skipped=restore_from/);
    const b2 = await box();
    const q = await runInstall(b2, ['--yes', '--no-start', '--progress', ...setPorts(b2)]);
    assert.equal(q.code, 0, q.stderr);
    assert.doesNotMatch(q.stdout + q.stderr, /ATLADI/);
    assert.match(q.stdout, /##QS result mode=no_start\s*$/m);
  });
});

describe('--rejoin-kit (kayıp düğümü canlı kümeden yeniden kurma, madde 3) ve kayıttaki ayarlar (madde 5/6)', () => {
  const planFile = (b, lines) => { const f = path.join(b.dir, '.fake-plan'); fs.writeFileSync(f, `${lines.join('\n')}\n`); return f; };
  const kitFile = (b) => { const f = path.join(b.dir, 'qs-rejoin-node-1.kit'); fs.writeFileSync(f, 'sahte-sifreli-takim'); return f; };
  const rejoinPlan = ['QS_PLAN_MODE=rejoin', 'QS_PLAN_NODE=node-1', 'QS_PLAN_LAYOUT=install', 'QS_PLAN_ROLE=full', 'QS_PLAN_PUBKEY_B64=', 'QS_SOURCE_VERSION=2.0.140', 'QS_SOURCE_SCHEMA=40', 'QS_KNOWN_SCHEMA=40'];

  it('takım dosyası salt okunur bağlanır, kaynak kit olur, parola ortamdan gelir, kurulum dizini kümeye bildirilir (madde 5)', async () => {
    const b = await box();
    const kit = kitFile(b);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), '--rejoin-kit', kit], {
      QUBESIGHT_REJOIN_PASSPHRASE: 'yedek-parolasi-123', FAKE_DOCKER_PLAN_FILE: planFile(b, rejoinPlan) });
    assert.equal(r.code, 0, r.stderr);
    const calls = b.calls();
    assert.ok(calls.includes(`-v ${kit}:/qs/rejoin.kit:ro`), 'takım bağlanmalı');
    assert.match(calls, /-disaster-restore --print-env --source kit --kit-file \/qs\/rejoin\.kit/);
    assert.match(calls, /-disaster-restore --plan --source kit --kit-file \/qs\/rejoin\.kit/);
    const real = fs.realpathSync(b.dir);
    assert.match(calls, new RegExp(`-disaster-restore --rejoin --source kit --kit-file /qs/rejoin\\.kit --install-dir ${real.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')} --host-addrs`), 'gerçek kurulum dizini küme kayıtlarına gider');
    assert.doesNotMatch(calls, /-disaster-restore --yes/, 'takım veriyi geri yüklemez');
    assert.ok(!r.stdout.includes('yedek-parolasi-123') && !r.stderr.includes('yedek-parolasi-123') && !b.readEnv().includes('takim-parolasi'), 'parola sızmamalı');
  });

  it('takım planı geri katılım çıkarmazsa durulur; --restore-from ile karıştırılamaz; dosya yoksa reddedilir', async () => {
    const b = await box();
    const kit = kitFile(b);
    const r = await runInstall(b, ['--yes', ...setPorts(b), '--rejoin-kit', kit], { QUBESIGHT_REJOIN_PASSPHRASE: 'yedek-parolasi-123', FAKE_DOCKER_PLAN_FILE: planFile(b, ['QS_PLAN_MODE=standalone']) });
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /Takım bu sunucuyu kümeye geri katacak bir plan çıkarmadı/);
    assert.doesNotMatch(b.calls(), /compose up /);
    const m = await runInstall(b, ['--yes', ...setPorts(b), '--rejoin-kit', kit, '--restore-from', 'minio'], { QUBESIGHT_REJOIN_PASSPHRASE: 'yedek-parolasi-123' });
    assert.notEqual(m.code, 0);
    assert.match(m.stderr, /birlikte kullanılmaz/);
    const n = await runInstall(b, ['--yes', ...setPorts(b), '--rejoin-kit', '/yok/takim.kit'], { QUBESIGHT_REJOIN_PASSPHRASE: 'yedek-parolasi-123' });
    assert.match(n.stderr, /okunamıyor/);
    const o = await runInstall(b, ['--yes', ...setPorts(b), '--rejoin-kit', kit]);
    assert.match(o.stderr, /QUBESIGHT_REJOIN_PASSPHRASE/);
  });

  it('kurulum kaydı sunucunun ayarlı sınırlarını (tuning) taşır; yalnız izinli anahtarlar, sır yok (madde 6)', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b), ], { FAKE_DOCKER_NCPU: '16' });
    assert.equal(r.code, 0, r.stderr);
    const p = JSON.parse(fs.readFileSync(path.join(b.dir, '.fake-docker', 'install_profile.stdin'), 'utf8'));
    const envv = Object.fromEntries(b.readEnv().split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
    assert.ok(envv.CLICKHOUSE_CPUS, 'bu sunucuda hesaplanmış bir sınır olmalı');
    assert.equal(p.tuning.CLICKHOUSE_CPUS, envv.CLICKHOUSE_CPUS, '.env\'deki değer kayda girer');
    for (const k of Object.keys(p.tuning)) assert.match(k, /_(CPUS|MEMORY|SMP|MODE|DAYS|PERCENT|YEARS)$/, `${k} izinli bir ayar olmalı`);
    assert.ok(!JSON.stringify(p.tuning).match(/PASSWORD|KEY|TOKEN/));
  });
});
