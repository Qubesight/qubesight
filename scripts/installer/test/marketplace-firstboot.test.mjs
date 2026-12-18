// Marketplace first boot (Azure Key Vault / AWS Secrets Manager): the install administrator's "password must be changed on first login" flag must be set
// together with the account (on the control-plane's first start, before any request is accepted) - not by a separate command AFTER install.sh. 2.0.96 Azure E2E
// finding: in the ~1 minute after the UI came up the first password could be used without a change prompt. This test checks the order from the text;
// it fails with the old order (flag only at the end of the install). The control-plane side of the flag: internal/auth/bootstrap_must_change_test.go.
import { describe as describeAll, it } from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import { spawnSync } from 'node:child_process';
import path from 'node:path';
import { fileURLToPath } from 'node:url';
import { MISSING } from './helpers.mjs';
const SKIP = MISSING('deploy/aws/firstboot/qubesight-firstboot.sh', 'deploy/azure/firstboot/qubesight-firstboot.sh');
const describe = (name, fn) => describeAll(name, { skip: SKIP }, fn);

const root = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../../..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');

// The --set values given to the args array before the line where install.sh is called.
function setsBeforeInstall(src) {
  const call = src.search(/\.\/install\.sh "\$\{args\[@\]\}"/);
  assert.ok(call > 0, 'install.sh çağrısı bulunamadı');
  return src.slice(0, call);
}

describe('pazaryeri ilk açılışı: ilk parola değişikliği zorunluluğu hesapla birlikte', () => {
  it('Azure: install.sh BOOTSTRAP_ADMIN_MUST_CHANGE=true (+ Key Vault ipucu) ile çağrılır', () => {
    const pre = setsBeforeInstall(read('deploy/azure/firstboot/qubesight-firstboot.sh'));
    assert.match(pre, /args\+=\(--set BOOTSTRAP_ADMIN_MUST_CHANGE=true\)/);
    assert.match(pre, /--set BOOTSTRAP_ADMIN_CREDENTIALS_IN=azure-key-vault/);
  });

  it('AWS tek sunucu: install.sh BOOTSTRAP_ADMIN_MUST_CHANGE=true (+ Secrets Manager ipucu) ile çağrılır; HA ilk düğümü değil', () => {
    const pre = setsBeforeInstall(read('deploy/aws/firstboot/qubesight-firstboot.sh'));
    const block = pre.match(/if \[ "\$QS_CLUSTER_ROLE" != first \]; then([\s\S]*?)\nfi/g)?.find((b) => b.includes('BOOTSTRAP_ADMIN_MUST_CHANGE'));
    assert.ok(block, 'tek sunucu bloğunda BOOTSTRAP_ADMIN_MUST_CHANGE yok');
    assert.match(block, /--set BOOTSTRAP_ADMIN_MUST_CHANGE=true/);
    assert.match(block, /--set BOOTSTRAP_ADMIN_CREDENTIALS_IN=aws-secrets-manager/);
  });

  it('küme düğümü kaydı root dışı hesapla (imajlar PermitRootLogin no): Azure yönetici hesabı, AWS tek sunucu $QS_CLUSTER_USER', () => {
    const az = setsBeforeInstall(read('deploy/azure/firstboot/qubesight-firstboot.sh'));
    assert.match(az, /LINUX_ADMIN="\$\(imds compute\/osProfile\/adminUsername\)"/);
    assert.match(az, /args\+=\(--cluster-ssh-user "\$LINUX_ADMIN"\)/);
    for (const img of ['deploy/azure/image/scripts/01-os.sh', 'deploy/aws/packer/scripts/01-os.sh']) {
      assert.match(read(img), /^PermitRootLogin no$/m, `${img}: kural değiştiyse bu test de gözden geçirilmeli`);
    }
    const aws = setsBeforeInstall(read('deploy/aws/firstboot/qubesight-firstboot.sh'));
    const single = aws.match(/if \[ "\$QS_CLUSTER_ROLE" != first \]; then([\s\S]*?)\nfi/g)?.find((b) => b.includes('BOOTSTRAP_ADMIN_MUST_CHANGE'));
    assert.match(single, /args\+=\(--cluster-ssh-user "\$QS_CLUSTER_USER"\)/);
  });

  it('control-plane ortamı bayrağı alır (iki compose dosyası) ve install.sh anahtarlara izin verir', () => {
    for (const f of ['docker-compose.yml', 'cmd/control-plane/internal/setup/stack/docker-compose.yml']) {
      const s = read(f);
      assert.match(s, /- BOOTSTRAP_ADMIN_MUST_CHANGE=\$\{BOOTSTRAP_ADMIN_MUST_CHANGE:-\}/, f);
      assert.match(s, /- BOOTSTRAP_ADMIN_CREDENTIALS_IN=\$\{BOOTSTRAP_ADMIN_CREDENTIALS_IN:-\}/, f);
    }
    const allowed = read('install.sh').match(/^SET_ALLOWED=" (.*) "$/m)?.[1].split(' ') ?? [];
    assert.ok(allowed.includes('BOOTSTRAP_ADMIN_MUST_CHANGE') && allowed.includes('BOOTSTRAP_ADMIN_CREDENTIALS_IN'));
  });
});

// License screen "Community" in the first minute (AWS 2.0.97 E2E): the trial must be written as soon as the UI opens and the control-plane's exit code must be
// read correctly. In the old code "if cmd; then ...; fi; rc=$?" always gave 0, so the "no trial command in this version" (exit 2) branch never ran.
function extractFn(src, name) {
  const start = src.indexOf(`${name}() {`);
  assert.ok(start >= 0, `${name} fonksiyonu yok`);
  const end = src.indexOf('\n}\n', start);
  return src.slice(start, end + 2);
}

function runStartTrial(file, dockerExit) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-trial-'));
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  // Fake docker: counts every call, returns with the given exit code. sleep returns immediately.
  fs.writeFileSync(path.join(bin, 'docker'), `#!/bin/bash\necho call >> "${dir}/calls"\nexit ${dockerExit}\n`, { mode: 0o755 });
  fs.writeFileSync(path.join(bin, 'sleep'), '#!/bin/bash\nexit 0\n', { mode: 0o755 });
  const script = [
    'set -euo pipefail',
    `STATE="${dir}/state"; APP="${dir}"; LOG="${dir}/log"; INSTANCE_ID=i-1; mkdir -p "$STATE"`,
    'log() { echo "$*" >> "$LOG"; }',
    'imds() { echo vm-1; }',
    extractFn(read(file), 'start_trial'),
    'if start_trial; then echo RESULT=0; else echo RESULT=1; fi',
  ].join('\n');
  const r = spawnSync('bash', ['-c', script], { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` }, encoding: 'utf8' });
  const calls = fs.existsSync(path.join(dir, 'calls')) ? fs.readFileSync(path.join(dir, 'calls'), 'utf8').trim().split('\n').length : 0;
  const log = fs.existsSync(path.join(dir, 'log')) ? fs.readFileSync(path.join(dir, 'log'), 'utf8') : '';
  const started = fs.existsSync(path.join(dir, 'state', 'trial-started'));
  fs.rmSync(dir, { recursive: true, force: true });
  return { out: r.stdout + r.stderr, calls, log, started };
}

describe('pazaryeri ilk açılışı: 30 günlük deneme', () => {
  for (const file of ['deploy/azure/firstboot/qubesight-firstboot.sh']) {
    it(`${path.basename(path.dirname(path.dirname(file)))}: başarı bir kez çağırır ve kaydı işaretler`, () => {
      const r = runStartTrial(file, 0);
      assert.match(r.out, /RESULT=0/);
      assert.equal(r.calls, 1);
      assert.ok(r.started);
    });
    it(`${path.basename(path.dirname(path.dirname(file)))}: çıkış 2 (komut yok) yeniden denemeden atlanır`, () => {
      const r = runStartTrial(file, 2);
      assert.match(r.out, /RESULT=0/);
      assert.equal(r.calls, 1, 'çıkış 2 dalı çalışmalı (eski kodda 6 kez deneniyordu)');
      assert.match(r.log, /deneme komutu yok/);
      assert.ok(r.started);
    });
    it(`${path.basename(path.dirname(path.dirname(file)))}: hata 6 kez denenir, sonra başarısız döner`, () => {
      const r = runStartTrial(file, 1);
      assert.match(r.out, /RESULT=1/);
      assert.equal(r.calls, 6);
      assert.ok(!r.started);
    });
  }

  it('tek sunucu: deneme install.sh\'den hemen sonra, hesap yöneticisi ve parola adımlarından önce başlatılır', () => {
    for (const file of ['deploy/azure/firstboot/qubesight-firstboot.sh']) {
      const src = read(file);
      const install = src.search(/\.\/install\.sh "\$\{args\[@\]\}"/);
      const call = src.indexOf('start_trial || log', install);
      const accessmgr = src.indexOf('accessmgr_password', install);
      assert.ok(call > install && call < accessmgr, `${file}: start_trial install.sh ile accessmgr arasında çağrılmalı`);
    }
  });
});

// 2.0.99: on 2.0.98 images the trial was written after install.sh finished, so the UI showed "Community" for ~6 min on AWS and ~2 min 40 s on Azure
// (install.sh opens the UI in the middle; then come Kafka SASL, the backup password, the 2.5 GB model copy, cluster registration). The early watcher
// runs in the background alongside install.sh and writes the trial as soon as the control-plane answers.
function runStartTrialEarly(file, { failFirst = 0, exitAfter = 0 } = {}) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-trial-early-'));
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  // Fake docker: returns 1 on the first failFirst calls (no container / migrations running), then exitAfter.
  fs.writeFileSync(path.join(bin, 'docker'), `#!/bin/bash\necho call >> "${dir}/calls"\nn=$(wc -l < "${dir}/calls")\n[ "$n" -le ${failFirst} ] && exit 1\nexit ${exitAfter}\n`, { mode: 0o755 });
  fs.writeFileSync(path.join(bin, 'sleep'), '#!/bin/bash\nexit 0\n', { mode: 0o755 });
  const script = [
    'set -euo pipefail',
    `STATE="${dir}/state"; APP="${dir}"; LOG="${dir}/log"; INSTANCE_ID=i-1; mkdir -p "$STATE"`,
    'log() { echo "$*" >> "$LOG"; }',
    'imds() { echo vm-1; }',
    extractFn(read(file), 'start_trial_early'),
    'TRIAL_EARLY_PID=""',
    'start_trial_early',
    '[ -n "$TRIAL_EARLY_PID" ] && echo BG=1',
    'wait "$TRIAL_EARLY_PID"',
  ].join('\n');
  const r = spawnSync('bash', ['-c', script], { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` }, encoding: 'utf8' });
  const calls = fs.existsSync(path.join(dir, 'calls')) ? fs.readFileSync(path.join(dir, 'calls'), 'utf8').trim().split('\n').length : 0;
  const log = fs.existsSync(path.join(dir, 'log')) ? fs.readFileSync(path.join(dir, 'log'), 'utf8') : '';
  const started = fs.existsSync(path.join(dir, 'state', 'trial-started'));
  fs.rmSync(dir, { recursive: true, force: true });
  return { out: r.stdout + r.stderr, calls, log, started };
}

describe('pazaryeri ilk açılışı: deneme arayüzle birlikte (2.0.99)', () => {
  for (const file of ['deploy/azure/firstboot/qubesight-firstboot.sh']) {
    const name = path.basename(path.dirname(path.dirname(file)));
    it(`${name}: erken izleyici install.sh'den ÖNCE arka planda başlatılır`, () => {
      const src = read(file);
      const install = src.search(/\.\/install\.sh "\$\{args\[@\]\}"/);
      const early = src.lastIndexOf('start_trial_early', install);
      assert.ok(install > 0 && early > 0 && early < install, `${file}: start_trial_early install.sh çağrısından önce çağrılmalı`);
      assert.ok(src.slice(Math.max(0, early - 200), early).includes('TRIAL_EARLY_PID=""'), 'PID değişkeni önce sıfırlanmalı');
      const after = src.indexOf('start_trial || log', install);
      const kill = src.indexOf('kill "$TRIAL_EARLY_PID"', install);
      assert.ok(kill > install && kill < after, 'install.sh sonrası izleyici durdurulup start_trial güvence olarak çağrılmalı');
    });
    it(`${name}: control-plane yanıt verene kadar yeniden dener, verince denemeyi yazar`, () => {
      const r = runStartTrialEarly(file, { failFirst: 3, exitAfter: 0 });
      assert.match(r.out, /BG=1/);
      assert.equal(r.calls, 4);
      assert.ok(r.started);
      assert.match(r.log, /arayüzle birlikte başlatıldı/);
    });
    it(`${name}: çıkış 2 (komut yok) bir kez dener ve bırakır`, () => {
      const r = runStartTrialEarly(file, { failFirst: 0, exitAfter: 2 });
      assert.equal(r.calls, 1);
      assert.ok(r.started);
      assert.match(r.log, /deneme komutu yok/);
    });
  }
});

// AWS (2.0.117-r2): NO timed Enterprise trial. The product opens as Community (unlimited); Enterprise only with a vendor license or
// AWS License Manager entitlement. Azure behaviour is tested unchanged above.
describe('AWS ilk açılışı: süreli deneme yok (2.0.117-r2)', () => {
  const aws = () => read('deploy/aws/firstboot/qubesight-firstboot.sh');
  it('betik deneme komutunu çağırmaz, işaret dosyası adı ve deneme işlevleri yok', () => {
    const src = aws();
    assert.doesNotMatch(src, /-start-trial/);
    assert.doesNotMatch(src, /trial-started/);
    assert.doesNotMatch(src, /start_trial/);
    assert.doesNotMatch(src, /TRIAL_EARLY_PID/);
  });
  it('hygiene-check imajda deneme işaretinin yokluğunu denetler', () => {
    const h = read('deploy/aws/packer/scripts/hygiene-check.sh');
    assert.match(h, /no evaluation start in first-boot script/);
    assert.match(h, /no evaluation marker file on the image/);
  });
  it('HA: lisans (LicenseKey sırrı) küme kurulumundan önce, yönetici API\'siyle yüklenir; geçersizse anlamlı hatayla durur', () => {
    const src = aws();
    assert.match(src, /apply_license\(\) \{/);
    assert.match(src, /api POST \/api\/v1\/license "\$f"/);
    const wait = extractFn(src, 'wait_ha_cluster');
    assert.match(wait, /apply_license \|\| form_fail/);
    assert.ok(wait.indexOf('apply_license') < wait.indexOf('/api/v1/assurance/cluster/nodes'), 'lisans küme API\'si beklenmeden önce yüklenmeli');
    const form = src.indexOf('wait_ha_cluster\n', src.indexOf('form_phase() {'));
    assert.ok(form > 0 && form < src.indexOf('/cluster/nodes/$target/join'), 'lisans adımı katılımdan önce');
    // the license value is not written to the log/command line
    const lic = extractFn(src, 'apply_license');
    assert.doesNotMatch(lic, /log "[^"]*\$lic/);
    assert.match(lic, /jq -n '\{token:env\.L\}'/);
  });
});

// Embedded language model server (2.0.141: no model is shipped; the customer loads one later): the first-boot profile turns it on only if the VM is sufficient
// (>= 11 GiB, >= 4 vCPU), otherwise leaves it off and writes the reason to the log. It goes to install.sh with an explicit flag (--with-assistant / --no-assistant),
// never with --assistant-model.
function runAssistantArgs(file, { memKb, cpus }) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-asst-'));
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(dir, 'meminfo'), `MemTotal:       ${memKb} kB\nMemFree:        1000 kB\n`);
  fs.writeFileSync(path.join(bin, 'nproc'), `#!/bin/bash\necho ${cpus}\n`, { mode: 0o755 });
  const src = read(file);
  const start = src.indexOf('QS_ASSISTANT_MIN_MEM_KB=');
  assert.ok(start > 0, `${file}: gömülü model bloğu yok`);
  const end = src.indexOf('\n}\n', src.indexOf('assistant_args() {', start));
  const script = [
    'set -euo pipefail',
    `APP="${dir}/app"; LOG="${dir}/log"; QS_MEMINFO="${dir}/meminfo"`,
    'log() { echo "$*" >> "$LOG"; }',
    src.slice(start, end + 2),
    'assistant_args',
    'printf "ARGS=%s\\n" "${ASSISTANT_ARGS[*]}"',
  ].join('\n');
  const r = spawnSync('bash', ['-c', script], { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` }, encoding: 'utf8' });
  const log = fs.existsSync(path.join(dir, 'log')) ? fs.readFileSync(path.join(dir, 'log'), 'utf8') : '';
  fs.rmSync(dir, { recursive: true, force: true });
  return { args: (r.stdout.match(/^ARGS=(.*)$/m) || [])[1], log, err: r.stderr };
}

describe('pazaryeri ilk açılışı: gömülü dil modeli', () => {
  for (const file of ['deploy/azure/firstboot/qubesight-firstboot.sh']) {
    const name = path.basename(path.dirname(path.dirname(file)));
    it(`${name}: 16 GiB / 4 vCPU -> profile on, no model argument`, () => {
      const r = runAssistantArgs(file, { memKb: 16 * 1024 * 1024 - 400000, cpus: 4 });
      assert.equal(r.args, '--with-assistant', r.err);
      assert.match(r.log, /gömülü dil modeli sunucusu açık/);
    });
    it(`${name}: 8 GiB or 2 vCPU -> off, with the reason in the log`, () => {
      for (const [memKb, cpus] of [[8 * 1024 * 1024, 4], [32 * 1024 * 1024, 2]]) {
        const r = runAssistantArgs(file, { memKb, cpus });
        assert.equal(r.args, '--no-assistant', r.err);
        assert.match(r.log, /gömülü dil modeli sunucusu kapalı: VM önerilenin altında/);
      }
    });
    it(`${name}: the script no longer mentions a bundled model`, () => {
      assert.doesNotMatch(read(file), /QS_MODEL_BUNDLE|qubesight-models|gemma/i);
    });
    it(`${name}: bayraklar install.sh çağrısından önce args'a eklenir`, () => {
      const pre = setsBeforeInstall(read(file));
      assert.match(pre, /assistant_args\nargs\+=\("\$\{ASSISTANT_ARGS\[@\]\}"\)/);
    });
  }
});

// 2.0.101 (AWS cluster test F1/F2) + 2.0.117-r2: cluster install waiting for Enterprise (ha_cluster). No timed trial: first the vendor license
// (LicenseKey secret) is loaded; every result is written to the log and the status file; if the capability does not open within 10 min after the license was loaded it exits with a meaningful error;
// if there is no license secret (AWS License Manager entitlement) it waits 2 hours.
function runWaitHA({ codes, licenseSecret = false, licenseOk = true }) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-waitha-'));
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'sleep'), '#!/bin/bash\nexit 0\n', { mode: 0o755 });
  fs.writeFileSync(path.join(dir, 'codes'), codes.join('\n') + '\n');
  const src = read('deploy/aws/firstboot/qubesight-firstboot.sh');
  const script = [
    'set -euo pipefail',
    `STATE="${dir}/state"; LOG="${dir}/log"; mkdir -p "$STATE"`,
    licenseSecret ? 'QS_LICENSE_SECRET_ARN=arn:aws:secretsmanager:us-east-1:1:secret:x' : 'QS_LICENSE_SECRET_ARN=""',
    'log() { echo "$*" >> "$LOG"; }',
    `apply_license() { echo lic >> "${dir}/lic-calls"; ${licenseOk ? 'return 0' : 'return 1'}; }`,
    'api_login() { return 0; }',
    // Fake API: gives the next code, repeats the last when codes run out. Body is capability_disabled.
    `api() { local n; n=$(($(wc -l < "${dir}/calls" 2>/dev/null || echo 0)+1)); echo x >> "${dir}/calls"; API_CODE=$(sed -n "\${n}p" "${dir}/codes"); [ -n "$API_CODE" ] || API_CODE=$(tail -1 "${dir}/codes"); API_BODY='{"code":"capability_disabled","error_en":"ha_cluster requires Enterprise"}'; }`,
    `form_fail() { echo "FAIL: $*"; exit 1; }`,
    'API_CODE=000; API_BODY=""',
    src.match(/^form_status\(\) \{.*\}$/m)[0],
    extractFn(src, 'wait_ha_cluster'),
    'wait_ha_cluster; echo WAITED_OK',
  ].join('\n');
  const r = spawnSync('bash', ['-c', script], { env: { ...process.env, PATH: `${bin}:${process.env.PATH}` }, encoding: 'utf8' });
  const n = (f) => (fs.existsSync(path.join(dir, f)) ? fs.readFileSync(path.join(dir, f), 'utf8').trim().split('\n').length : 0);
  const res = {
    out: r.stdout + r.stderr,
    calls: n('calls'),
    licCalls: n('lic-calls'),
    log: fs.existsSync(path.join(dir, 'log')) ? fs.readFileSync(path.join(dir, 'log'), 'utf8') : '',
    status: fs.existsSync(path.join(dir, 'state', 'form-status')) ? fs.readFileSync(path.join(dir, 'state', 'form-status'), 'utf8') : '',
  };
  fs.rmSync(dir, { recursive: true, force: true });
  return res;
}

describe('AWS HA küme kurulumunun Enterprise beklemesi (2.0.101, lisans 2.0.117-r2)', () => {
  it('lisans sırrı varsa önce yüklenir (bir kez), sonra küme API\'si açılınca devam eder', () => {
    const r = runWaitHA({ codes: ['501', '200'], licenseSecret: true });
    assert.match(r.out, /WAITED_OK/);
    assert.equal(r.licCalls, 1, 'lisans beklemeden önce bir kez yüklenmeli');
    assert.match(r.log, /HTTP 501: capability_disabled: ha_cluster requires Enterprise/);
    assert.match(r.status, /license_ok/);
  });
  it('lisans yüklenemez/geçersizse anlamlı hatayla hemen çıkılır (küme API\'si hiç beklenmez)', () => {
    const r = runWaitHA({ codes: ['501'], licenseSecret: true, licenseOk: false });
    assert.match(r.out, /FAIL: satıcı lisansı yüklenemedi ya da geçersiz \(LicenseKey parametresi\)/);
    assert.equal(r.calls, 0);
  });
  it('lisans yüklendiği hâlde yetenek 10 dakikada açılmazsa (20 deneme) anlamlı hatayla çıkılır — 2 saat beklenmez', () => {
    const r = runWaitHA({ codes: ['501'], licenseSecret: true });
    assert.match(r.out, /FAIL: Enterprise lisansı etkin değil — ha_cluster kapalı \(HTTP 501: capability_disabled/);
    assert.equal(r.calls, 20);
    assert.match(r.status, /waiting_license HTTP 501/);
  });
  it('lisans sırrı yoksa (AWS License Manager yetkisi) 2 saat bekler ve son yanıtla çıkar; lisans yüklenmeye çalışılmaz', () => {
    const r = runWaitHA({ codes: ['403'] });
    assert.match(r.out, /FAIL: Enterprise yetkisi 2 saatte etkinleşmedi — ha_cluster kapalı \(son yanıt HTTP 403/);
    assert.equal(r.calls, 240);
    assert.equal(r.licCalls, 0);
    assert.match(r.log, /HTTP 403/);
  });
  it('form_phase beklemeyi wait_ha_cluster ile yapar (yalnız 403 dinleyen eski döngü yok)', () => {
    const src = read('deploy/aws/firstboot/qubesight-firstboot.sh');
    const form = extractFn(src, 'form_phase');
    assert.match(form, /\n  wait_ha_cluster\n/);
    assert.doesNotMatch(form, /403\) if \[ \$\(\(i % 10\)\) = 1 \]/);
  });
});
