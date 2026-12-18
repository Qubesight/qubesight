// 2.0.139 install fixes (2.0.138 EC2 install test P1, P2): starting at boot on Podman (podman-restart.service) and
// finding the data directory after --keep-data. A fake docker + fake systemctl (test/fixtures/systemd) are used; the real system is not touched.
import assert from 'node:assert/strict';
import { spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { makeSandbox, runInstall } from './helpers.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const FAKE_SYSTEMD = path.join(HERE, 'fixtures', 'systemd');
const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);

/** Podman gibi davranan sahte motor + sahte systemctl ile sandbox. */
async function podmanBox(extra = {}) {
  const b = await makeSandbox();
  boxes.push(b);
  const sd = path.join(b.dir, '.fake-systemd');
  b.env = { ...b.env, PATH: `${FAKE_SYSTEMD}:${b.env.PATH}`, FAKE_SYSTEMCTL_STATE: sd, FAKE_DOCKER_NETWORK_BACKEND: 'netavark', ...extra };
  b.enabled = (unit = 'podman-restart.service') => fs.existsSync(path.join(sd, `enabled_${unit}`));
  b.enable = (unit = 'podman-restart.service') => { fs.mkdirSync(sd, { recursive: true }); fs.writeFileSync(path.join(sd, `enabled_${unit}`), ''); };
  b.sdCalls = () => { try { return fs.readFileSync(path.join(sd, 'calls.log'), 'utf8'); } catch { return ''; } };
  return b;
}
function runScript(b, script, args, env = {}) {
  return new Promise((resolve) => {
    const child = spawn('bash', [path.join(b.dir, script), ...args], { cwd: b.dir, env: { ...b.env, ...env }, stdio: ['ignore', 'pipe', 'pipe'], detached: true });
    let stdout = '';
    let stderr = '';
    child.stdout.on('data', (c) => (stdout += c));
    child.stderr.on('data', (c) => (stderr += c));
    child.on('close', (code) => resolve({ code, stdout, stderr }));
  });
}
const state = (b) => { try { return fs.readFileSync(path.join(b.dir, '.qs-install-state'), 'utf8'); } catch { return ''; } };

describe('Podman: açılışta başlatma (P1)', () => {
  it('kapalı podman-restart.service etkinleştirilir, durum dosyasına işaretlenir; ikinci çalıştırma "zaten etkin" der; uninstall kapatır', async () => {
    const b = await podmanBox();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(b.enabled(), 'podman-restart.service etkin olmalı');
    assert.match(r.stdout, /podman-restart\.service etkinleştirildi/);
    assert.match(state(b), /^QS_PODMAN_RESTART_ENABLED_BY_INSTALLER=1$/m);
    assert.equal((fs.statSync(path.join(b.dir, '.qs-install-state')).mode & 0o777).toString(8), '600');

    const again = await runInstall(b, ['--yes', '--no-start']);
    assert.equal(again.code, 0, again.stderr);
    assert.match(again.stdout, /podman-restart\.service zaten etkin/);
    assert.equal((b.sdCalls().match(/systemctl enable podman-restart\.service/g) || []).length, 1, 'yeniden çalıştırma ikinci kez etkinleştirmemeli');
    assert.match(state(b), /QS_PODMAN_RESTART_ENABLED_BY_INSTALLER=1/, 'ilk çalıştırmanın işareti kalmalı');

    const u = await runScript(b, 'uninstall.sh', ['--yes']);
    assert.equal(u.code, 0, u.stderr);
    assert.equal(b.enabled(), false, 'kurulumun açtığı servis kaldırmada kapanmalı');
    assert.match(u.stdout, /podman-restart\.service kapatıldı/);
    assert.equal(fs.existsSync(path.join(b.dir, '.qs-install-state')), false, 'tam kaldırmadan sonra durum dosyası kalmamalı');
  });

  it('önceden etkinse dokunulmaz: işaret yazılmaz, uninstall kapatmaz', async () => {
    const b = await podmanBox();
    b.enable();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /zaten etkin/);
    assert.doesNotMatch(state(b), /QS_PODMAN_RESTART_ENABLED_BY_INSTALLER/);
    const u = await runScript(b, 'uninstall.sh', ['--yes']);
    assert.equal(u.code, 0, u.stderr);
    assert.ok(b.enabled(), 'kullanıcının açtığı servis açık kalmalı');
    assert.doesNotMatch(b.sdCalls(), /disable podman-restart/);   // 2.0.141: the product's own unit (qubesight-podman-start@) is disabled, the user's podman-restart is not touched
  });

  it('Docker motorunda hiçbir şey yapılmaz', async () => {
    const b = await podmanBox({ FAKE_DOCKER_NETWORK_BACKEND: '' });
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.doesNotMatch(b.sdCalls(), /podman-restart/);
    assert.doesNotMatch(r.stdout + r.stderr, /podman-restart/);
  });

  it('rootless podman: etkinleştirmez, kullanıcı servisi + linger komutunu yazar; özet uyarır', async () => {
    const b = await podmanBox({ FAKE_DOCKER_ROOTLESS: 'true' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(b.enabled(), false);
    assert.match(r.stderr, /rootless.*systemctl --user enable podman-restart\.service.*enable-linger/s);
    assert.match(r.stdout, /Açılışta\s+DİKKAT/);
  });

  it('etkinleştirme başarısızsa (root değil) kurulum sürer, elle komut yazılır, işaret yazılmaz', async () => {
    const b = await podmanBox({ FAKE_SYSTEMCTL_FAIL: 'enable' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /etkinleştirilemedi.*sudo systemctl enable podman-restart\.service/);
    assert.doesNotMatch(state(b), /QS_PODMAN_RESTART_ENABLED_BY_INSTALLER/);
  });

  it('başarılı kurulumun özeti açılış satırını yazar', async () => {
    const b = await podmanBox();
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Açılışta\s+qubesight-podman-start@qubesight\.service etkin/);
  });
});

describe('uninstall.sh --keep-data sonra tam kaldırma (P2)', () => {
  it('veri dizini ve proje adı kayda yazılır, yeri söylenir; sonraki tam kaldırma .env olmadan da veri dizinini siler', async () => {
    const b = await makeSandbox();
    boxes.push(b);
    const data = path.join(b.dir, 'datadisk', 'qubesight');
    const r = await runInstall(b, ['--yes', '--no-start', '--data-dir', data, ...setPorts(b), '--set', 'COMPOSE_PROJECT_NAME=qskept']);
    assert.equal(r.code, 0, r.stderr);
    fs.writeFileSync(path.join(data, 'clickhouse_data', 'x'), 'veri');
    const pg = b.readEnv().match(/^QUBESIGHT_VOL_PGDATA=(.*)$/m)[1];
    fs.mkdirSync(pg, { recursive: true });
    fs.writeFileSync(path.join(pg, 'PG_VERSION'), '16');

    const kept = await runScript(b, 'uninstall.sh', ['--yes', '--keep-data']);
    assert.equal(kept.code, 0, kept.stderr);
    assert.equal(fs.existsSync(path.join(b.dir, '.env')), false, '.env --keep-data ile silinir (belgelenmiş)');
    assert.ok(fs.existsSync(path.join(data, 'clickhouse_data', 'x')), 'veri kalmalı');
    const st = state(b);
    assert.match(st, new RegExp(`^QUBESIGHT_DATA_DIR=${data.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}$`, 'm'));
    assert.match(st, /^COMPOSE_PROJECT_NAME=qskept$/m);
    assert.match(st, /^QUBESIGHT_VOL_PGDATA=/m);
    assert.match(kept.stdout, /Veriler korundu/);
    assert.ok(kept.stdout.includes(path.join(data, 'clickhouse_data')), 'korunan verinin yeri yazılmalı');
    assert.match(kept.stdout, /\.qs-install-state/);

    // full removal without confirmation: the directories in the record are listed, nothing is deleted
    const ask = await runScript(b, 'uninstall.sh', []);
    assert.equal(ask.code, 1);
    assert.ok(ask.stdout.includes(data), `onay listesinde veri dizini olmalı: ${ask.stdout}`);
    assert.ok(fs.existsSync(path.join(data, 'clickhouse_data', 'x')));

    const full = await runScript(b, 'uninstall.sh', ['--yes']);
    assert.equal(full.code, 0, full.stderr);
    assert.match(full.stdout, /önceki --keep-data kaldırmasının kaydından/);
    assert.match(b.calls(), /compose -p qskept down --remove-orphans --timeout 20 -v/);
    assert.equal(fs.existsSync(data), false, `veri dizini silinmeli: ${full.stdout}`);
    assert.equal(fs.existsSync(pg), false);
    assert.equal(fs.existsSync(path.join(b.dir, '.qs-install-state')), false, 'kayıt tam kaldırmadan sonra silinmeli');
  });

  it('--keep-data --keep-config: .env kalır, kayıt da yazılır; tam kaldırma ikisini birleştirir', async () => {
    const b = await makeSandbox();
    boxes.push(b);
    const data = path.join(b.dir, 'dd');
    const r = await runInstall(b, ['--yes', '--no-start', '--data-dir', data, ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const kept = await runScript(b, 'uninstall.sh', ['--yes', '--keep-data', '--keep-config']);
    assert.equal(kept.code, 0, kept.stderr);
    assert.ok(fs.existsSync(path.join(b.dir, '.env')));
    const full = await runScript(b, 'uninstall.sh', ['--yes']);
    assert.equal(full.code, 0, full.stderr);
    assert.equal(fs.existsSync(data), false);
  });
});
