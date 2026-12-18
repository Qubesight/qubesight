// 2.0.141: starting the product containers at boot on Podman (qubesight-podman-start@<project>.service) and the order of the CNI hairpin rules.
// Fake docker/systemctl/podman/iptables are used; the real system is not touched (units and scripts are written into the sandbox: QS_SYSTEMD_DIR, QS_SBIN_DIR).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { fileURLToPath } from 'node:url';
import { REPO, makeSandbox, runInstall } from './helpers.mjs';

const HERE = path.dirname(fileURLToPath(import.meta.url));
const FAKE_SYSTEMD = path.join(HERE, 'fixtures', 'systemd');
const boxes = [];
const tmps = [];
afterEach(() => {
  while (boxes.length) boxes.pop().cleanup();
  while (tmps.length) fs.rmSync(tmps.pop(), { recursive: true, force: true });
});
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const read = (f) => (fs.existsSync(f) ? fs.readFileSync(f, 'utf8') : '');

/** Extracts the body (script text) of a quoted heredoc in install.sh. */
export function heredoc(file, tag) {
  const lines = fs.readFileSync(file, 'utf8').split('\n');
  const start = lines.findIndex((l) => l.includes(`<<'${tag}'`));
  assert.ok(start >= 0, `${tag} heredoc yok`);
  const end = lines.findIndex((l, i) => i > start && l === tag);
  return lines.slice(start + 1, end).join('\n') + '\n';
}
const INSTALL_SH = path.join(REPO, 'install.sh');

async function podmanBox(extra = {}) {
  const b = await makeSandbox();
  boxes.push(b);
  const sd = path.join(b.dir, '.fake-systemd');
  b.env = { ...b.env, PATH: `${FAKE_SYSTEMD}:${b.env.PATH}`, FAKE_SYSTEMCTL_STATE: sd, FAKE_DOCKER_NETWORK_BACKEND: 'netavark', ...extra };
  b.enabled = (unit) => fs.existsSync(path.join(sd, `enabled_${unit}`));
  b.sdCalls = () => read(path.join(sd, 'calls.log'));
  b.sbin = (n) => path.join(b.env.QS_SBIN_DIR, n);
  b.unit = (n) => path.join(b.env.QS_SYSTEMD_DIR, n);
  return b;
}
function uninstall(b) {
  return spawnSync('bash', [path.join(b.dir, 'uninstall.sh'), '--yes'], { cwd: b.dir, env: b.env, encoding: 'utf8' });
}

describe('install.sh / uninstall.sh: qubesight-podman-start birimi', () => {
  it('podman (netavark): betik + şablon birim yazılır, örnek etkinleşir; yeniden çalıştırma aynı dosyaları yazar; uninstall hepsini kaldırır', async () => {
    const b = await podmanBox();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(b.enabled('qubesight-podman-start@qubesight.service'), 'örnek etkin olmalı');
    assert.ok(b.enabled('podman-restart.service'), 'podman-restart.service de etkinleşir (sanal IP/kasa konteynerleri "always")');
    const script = read(b.sbin('qubesight-podman-start'));
    assert.equal(script, heredoc(INSTALL_SH, 'QSSTART'));
    assert.equal(fs.statSync(b.sbin('qubesight-podman-start')).mode & 0o111, 0o111, 'çalıştırılabilir olmalı');
    const unit = read(b.unit('qubesight-podman-start@.service'));
    assert.match(unit, /^After=.*network-online\.target.*podman-restart\.service/m, 'podman-restart.service\'ten sonra sıralanmalı');
    assert.match(unit, new RegExp(`^ExecStart=${b.sbin('qubesight-podman-start').replace(/[.*+?^${}()|[\]\\]/g, '\\$&')} %i$`, 'm'));
    assert.match(unit, /^Type=oneshot$/m);
    assert.match(unit, /^WantedBy=multi-user\.target$/m);
    assert.match(r.stdout, /qubesight-podman-start@qubesight\.service etkinleştirildi/);
    assert.equal(fs.existsSync(b.unit('qubesight-cni-hairpin.service')), false, 'netavark: hairpin kurulmaz');

    const again = await runInstall(b, ['--yes', '--no-start']);
    assert.equal(again.code, 0, again.stderr);
    assert.equal(read(b.unit('qubesight-podman-start@.service')), unit, 're-run idempotent');
    assert.equal(read(b.sbin('qubesight-podman-start')), script);

    const u = uninstall(b);
    assert.equal(u.status, 0, u.stderr);
    assert.equal(b.enabled('qubesight-podman-start@qubesight.service'), false);
    assert.equal(fs.existsSync(b.unit('qubesight-podman-start@.service')), false, 'şablon kaldırılmalı');
    assert.equal(fs.existsSync(b.sbin('qubesight-podman-start')), false, 'betik kaldırılmalı');
  });

  it('proje adı (--set COMPOSE_PROJECT_NAME) örnek adı olur', async () => {
    const b = await podmanBox();
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b), '--set', 'COMPOSE_PROJECT_NAME=qskept']);
    assert.equal(r.code, 0, r.stderr);
    assert.ok(b.enabled('qubesight-podman-start@qskept.service'));
    assert.equal(b.enabled('qubesight-podman-start@qubesight.service'), false);
    const u = uninstall(b);
    assert.equal(u.status, 0, u.stderr);
    assert.equal(b.enabled('qubesight-podman-start@qskept.service'), false);
  });

  it('Docker motorunda hiçbir şey yazılmaz ve systemctl çağrılmaz', async () => {
    const b = await podmanBox({ FAKE_DOCKER_NETWORK_BACKEND: '' });
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(fs.existsSync(b.sbin('qubesight-podman-start')), false);
    assert.equal(fs.existsSync(b.unit('qubesight-podman-start@.service')), false);
    assert.doesNotMatch(b.sdCalls(), /qubesight/);
    assert.doesNotMatch(r.stdout + r.stderr, /qubesight-podman-start/);
    const u = uninstall(b);
    assert.equal(u.status, 0, u.stderr);
    assert.doesNotMatch(b.sdCalls(), /disable/);
  });

  it('rootless podman: birim yazılmaz', async () => {
    const b = await podmanBox({ FAKE_DOCKER_ROOTLESS: 'true' });
    const r = await runInstall(b, ['--yes', '--no-start', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(fs.existsSync(b.unit('qubesight-podman-start@.service')), false);
  });

  it('etkinleştirme başarısızsa kurulum sürer; özet DİKKAT der ve elle komutu yazar', async () => {
    const b = await podmanBox({ FAKE_SYSTEMCTL_FAIL: 'enable' });
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /qubesight-podman-start@qubesight\.service etkinleştirilemedi.*sudo systemctl enable qubesight-podman-start@qubesight\.service/s);
    assert.match(r.stdout, /Açılışta\s+DİKKAT/);
  });

  it('veri diski varsa şablon birime de RequiresMountsFor eklenir (veri diski bağlanmadan başlamaz)', async () => {
    const b = await podmanBox({ FAKE_SYSTEMCTL_UNITS: 'podman-restart.service podman.service' });
    // fake findmnt: the data directory is on a separate mount point
    const bin = path.join(b.dir, '.fake-bin');
    fs.mkdirSync(bin, { recursive: true });
    fs.writeFileSync(path.join(bin, 'findmnt'), '#!/bin/sh\nfor a in "$@"; do [ "$a" = --fstab ] && exit 0; done\necho /mnt/qsdata\n', { mode: 0o755 });
    b.env.PATH = `${bin}:${b.env.PATH}`;
    const data = path.join(b.dir, 'datadisk', 'qubesight');
    const r = await runInstall(b, ['--yes', '--no-start', '--data-dir', data, ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    const dropin = read(path.join(b.env.QS_SYSTEMD_DIR, 'qubesight-podman-start@.service.d', '50-qubesight-data.conf'));
    assert.match(dropin, /RequiresMountsFor=.*datadisk\/qubesight/);
    const u = uninstall(b);
    assert.equal(u.status, 0, u.stderr);
    assert.equal(fs.existsSync(path.join(b.env.QS_SYSTEMD_DIR, 'qubesight-podman-start@.service.d')), false);
  });
});

/** Fake podman: containers are in STATE/c_<id> files ("key project policy running"). */
function startRig() {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-start-'));
  tmps.push(dir);
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'podman'), `#!/bin/bash
S="$FAKE_PODMAN_DIR"; echo "podman $*" >> "$S/calls.log"
case "$1" in
  ps)
    for a in "$@"; do case "$a" in label=*) lbl="\${a#label=}" ;; esac; done
    key="\${lbl%%=*}"; val="\${lbl#*=}"
    for f in "$S"/c_*; do [ -f "$f" ] || continue; read -r id k proj pol run < "$f"; [ "$k" = "$key" ] && [ "$proj" = "$val" ] && echo "$id"; done ;;
  container)
    shift; shift; [ "$1" = --format ] && shift 2
    for id in "$@"; do read -r i k proj pol run < "$S/c_$id"; echo "$i $pol $run"; done ;;
  start)
    shift
    for id in "$@"; do
      case " \${FAKE_STUCK:-} " in *" $id "*) continue ;; esac
      if [[ " \${FAKE_STUCK_ONCE:-} " == *" $id "* && ! -f "$S/once_$id" ]]; then : > "$S/once_$id"; continue; fi
      read -r i k proj pol run < "$S/c_$id"; echo "$i $k $proj $pol true" > "$S/c_$id"
    done ;;
esac
exit 0
`, { mode: 0o755 });
  const ctr = (id, proj, policy, running = false, key = 'com.docker.compose.project') => fs.writeFileSync(path.join(dir, `c_${id}`), `${id} ${key} ${proj} ${policy} ${running}\n`);
  const state = (id) => read(path.join(dir, `c_${id}`)).trim().split(' ')[4];
  const run = (proj, env = {}, script = heredoc(INSTALL_SH, 'QSSTART')) => {
    const sbin = path.join(dir, 'sbin');
    fs.mkdirSync(sbin, { recursive: true });
    fs.writeFileSync(path.join(sbin, 'qubesight-podman-start'), script, { mode: 0o755 });
    return spawnSync('sh', [path.join(sbin, 'qubesight-podman-start'), ...(proj ? [proj] : [])], {
      env: { PATH: `${bin}:/usr/bin:/bin`, QS_MSG_LANG: 'tr', FAKE_PODMAN_DIR: dir, QS_START_PAUSE: '0', QS_START_TRIES: '3', ...env }, encoding: 'utf8',
    });
  };
  return { dir, ctr, state, run, sbin: path.join(dir, 'sbin'), calls: () => read(path.join(dir, 'calls.log')) };
}

describe('qubesight-podman-start betiği', () => {
  it('yalnız bu projenin unless-stopped/always konteynerlerini başlatır; "no", çalışan ve yabancı proje dokunulmaz', () => {
    const r = startRig();
    r.ctr('a1', 'qubesight', 'unless-stopped');
    r.ctr('a2', 'qubesight', 'always');
    r.ctr('a3', 'qubesight', 'no');                         // a one-shot job like data-init
    r.ctr('a4', 'qubesight', 'unless-stopped', true);       // already running
    r.ctr('b1', 'baska', 'unless-stopped');                 // foreign project
    r.ctr('c1', 'qubesight', 'unless-stopped', false, 'io.podman.compose.project'); // podman-compose etiketi
    const res = r.run('qubesight');
    assert.equal(res.status, 0, res.stderr);
    assert.deepEqual(['a1', 'a2', 'a3', 'a4', 'b1', 'c1'].map((i) => r.state(i)), ['true', 'true', 'false', 'true', 'false', 'true']);
    assert.doesNotMatch(r.calls(), /start .*b1/);
    assert.doesNotMatch(r.calls(), /start --all/, '--all ile her konteyner başlatılmamalı');
  });

  it('ilk turda başlamayan konteyner yeniden denenir; hep başlamayan için çıkış 1 olur ve sonraki işler yine de yapılır (hairpin çağrılır)', () => {
    const r = startRig();
    r.ctr('a1', 'qubesight', 'unless-stopped');
    r.ctr('a2', 'qubesight', 'unless-stopped');
    fs.mkdirSync(r.sbin, { recursive: true });
    fs.writeFileSync(path.join(r.sbin, 'qubesight-cni-hairpin'), `#!/bin/sh\necho hairpin >> "${r.dir}/hairpin.log"\n`, { mode: 0o755 });
    const ok = r.run('qubesight', { FAKE_STUCK_ONCE: 'a1' });
    assert.equal(ok.status, 0, ok.stderr);
    assert.equal(r.state('a1'), 'true');
    assert.equal(read(path.join(r.dir, 'hairpin.log')), 'hairpin\n'.repeat(3), 'hairpin her başlatma turundan sonra (2 tur) ve sonda bir kez çalışır');
    assert.ok(r.calls().indexOf('podman start') < r.calls().length);

    const r2 = startRig();
    r2.ctr('a1', 'qubesight', 'unless-stopped');
    fs.mkdirSync(r2.sbin, { recursive: true });
    fs.writeFileSync(path.join(r2.sbin, 'qubesight-cni-hairpin'), `#!/bin/sh\necho hairpin >> "${r2.dir}/hairpin.log"\n`, { mode: 0o755 });
    const bad = r2.run('qubesight', { FAKE_STUCK: 'a1' });
    assert.equal(bad.status, 1);
    assert.match(bad.stderr, /hâlâ çalışmıyor/);
    assert.equal(read(path.join(r2.dir, 'hairpin.log')), 'hairpin\n'.repeat(4), 'başarısızlıkta da hairpin uygulanır (3 tur + son)');
    assert.equal((r2.calls().match(/podman start/g) || []).length, 3, 'tur sayısı sınırlı');
  });

  it('proje adı zorunlu; konteyner yoksa sessizce 0 ile biter', () => {
    const r = startRig();
    assert.equal(r.run('').status, 2);
    assert.equal(r.run('qubesight').status, 0);
  });
});

/** Fake iptables + podman: the FORWARD and nat chains are in a file; every call is written to the log. */
function hairpinRig(nets = '192.0.2.0/24 198.51.100.0/24') {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-hp-'));
  tmps.push(dir);
  const bin = path.join(dir, 'bin');
  fs.mkdirSync(bin);
  fs.writeFileSync(path.join(bin, 'iptables'), `#!/bin/bash
S="$FAKE_IPT_DIR"; echo "iptables $*" >> "$S/calls.log"
tbl=filter; [ "$1" = -t ] && { tbl="$2"; shift 2; }
f="$S/$tbl"; touch "$f"
op="$1"; chain="$2"; shift 2
case "$op" in
  -S) echo "-P $chain ACCEPT"; grep -F -- "-A $chain " "$f" ;;
  -C) grep -qxF -- "-A $chain $*" "$f" ;;
  -I) shift; { echo "-A $chain $*"; cat "$f"; } > "$f.n" && mv "$f.n" "$f" ;;
  -D) awk -v r="-A $chain $*" '!d && $0 == r { d = 1; next } { print } END { exit !d }' "$f" > "$f.n"; rc=$?; [ $rc = 0 ] && mv "$f.n" "$f" || rm -f "$f.n"; exit $rc ;;
esac
`, { mode: 0o755 });
  fs.writeFileSync(path.join(bin, 'podman'), `#!/bin/sh
case "$2" in ls) echo qubesight_a; echo qubesight_b ;; *) echo "${nets} " ;; esac
`, { mode: 0o755 });
  const script = path.join(dir, 'qubesight-cni-hairpin');
  fs.writeFileSync(script, heredoc(INSTALL_SH, 'HAIRPIN'), { mode: 0o755 });
  const env = { PATH: `${bin}:/usr/bin:/bin`, QS_MSG_LANG: 'tr', FAKE_IPT_DIR: dir, QS_LOCK: path.join(dir, 'lock') };
  return {
    dir,
    set: (lines) => fs.writeFileSync(path.join(dir, 'filter'), lines.length ? lines.join('\n') + '\n' : ''),
    run: () => spawnSync('sh', [script], { env, encoding: 'utf8' }),
    forward: () => read(path.join(dir, 'filter')).split('\n').filter(Boolean),
    nat: () => read(path.join(dir, 'nat')).split('\n').filter(Boolean),
    calls: () => read(path.join(dir, 'calls.log')).split('\n').filter((l) => /^iptables (-I|-D|-t nat -I|-t nat -D)/.test(l)),
    clearCalls: () => fs.writeFileSync(path.join(dir, 'calls.log'), ''),
  };
}
const CNI_JUMPS = ['-A FORWARD -m comment --comment "CNI firewall plugin rules" -j CNI-FORWARD', '-A FORWARD -j CNI-ISOLATION-STAGE-1'];
const OURS = (n) => [`-A FORWARD -s ${n} -m conntrack --ctstate DNAT --ctdir ORIGINAL -j ACCEPT`, `-A FORWARD -d ${n} -m conntrack --ctstate DNAT --ctdir REPLY -j ACCEPT`];
const idx = (lines, re) => lines.findIndex((l) => re.test(l));

describe('qubesight-cni-hairpin: kural sırası', () => {
  it('lab 14 Aralık: kurallar CNI atlamalarının ALTINDA kalmışsa üste taşınır, yinelenen olmaz', () => {
    const r = hairpinRig();
    r.set([...CNI_JUMPS, ...OURS('192.0.2.0/24'), ...OURS('198.51.100.0/24'), '-A FORWARD -j ACCEPT']);
    const res = r.run();
    assert.equal(res.status, 0, res.stderr);
    const f = r.forward();
    const firstCni = idx(f, /-j CNI-/);
    for (const n of ['192.0.2.0/24', '198.51.100.0/24']) {
      for (const rule of OURS(n)) {
        assert.equal(f.filter((l) => l === rule).length, 1, `tek kopya: ${rule}`);
        assert.ok(f.indexOf(rule) < firstCni, `CNI atlamasının üstünde olmalı: ${rule}`);
      }
    }
    assert.match(res.stdout, /üstüne taşındı/);
  });

  it('sıra doğruysa ikinci çalıştırma FORWARD ve nat zincirine hiç dokunmaz (zamanlayıcı için güvenli)', () => {
    const r = hairpinRig();
    r.set([...CNI_JUMPS]);
    assert.equal(r.run().status, 0);                // no rules: added on top
    assert.ok(r.forward().indexOf(OURS('192.0.2.0/24')[0]) < idx(r.forward(), /-j CNI-/));
    r.clearCalls();
    const again = r.run();
    assert.equal(again.status, 0, again.stderr);
    assert.deepEqual(r.calls(), [], 'değişiklik çağrısı olmamalı');
    assert.equal(again.stdout, '');
  });

  it('CNI atlaması hiç yokken (boş zincir) kurallar eklenir; sonradan CNI üste gelirse sonraki çalıştırma düzeltir', () => {
    const r = hairpinRig();
    r.set([]);
    assert.equal(r.run().status, 0);
    assert.equal(r.forward().length, 4);
    // CNI puts a jump at the very top with the first container (boot-order fault)
    r.set([...CNI_JUMPS, ...r.forward()]);
    assert.equal(r.run().status, 0);
    const f = r.forward();
    assert.equal(f.length, 6);
    assert.ok(f.indexOf(OURS('192.0.2.0/24')[0]) < idx(f, /-j CNI-/));
    assert.ok(f.indexOf(OURS('198.51.100.0/24')[1]) < idx(f, /-j CNI-/));
  });

  it('yönsüz eski kurallar kaldırılır; dışarıdan gelen bağlantı kuralı eklenmez (yalnız ORIGINAL -s / REPLY -d)', () => {
    const r = hairpinRig('192.0.2.0/24');
    r.set([...CNI_JUMPS, '-A FORWARD -s 192.0.2.0/24 -m conntrack --ctstate DNAT -j ACCEPT', '-A FORWARD -d 192.0.2.0/24 -m conntrack --ctstate DNAT -j ACCEPT']);
    assert.equal(r.run().status, 0);
    const f = r.forward();
    assert.equal(f.filter((l) => /-j ACCEPT/.test(l) && !/--ctdir/.test(l)).length, 0, 'yönsüz kural kalmamalı');
    assert.equal(f.filter((l) => /--ctdir/.test(l)).length, 2);
    assert.equal(r.nat().filter((l) => /MASQUERADE/.test(l)).length, 1);
  });
});

describe('podman + CNI: hairpin birimi, zamanlayıcı ve sıralama (tam kurulum)', { skip: process.getuid && process.getuid() === 0 ? 'root: kurulum /etc/sysctl.d yazardı' : false }, () => {
  it('hairpin servisi + 5 dakikalık zamanlayıcı yazılır ve etkinleşir; uninstall hepsini kaldırır', async () => {
    const rig = hairpinRig();
    rig.set([...CNI_JUMPS]);
    const b = await podmanBox({ FAKE_DOCKER_NETWORK_BACKEND: 'cni', QUBESIGHT_PODMAN_KEEP_CNI: '1', FAKE_IPT_DIR: rig.dir, QS_LOCK: path.join(rig.dir, 'lock') });
    b.env.PATH = `${path.join(rig.dir, 'bin')}:${b.env.PATH}`;
    const r = await runInstall(b, ['--yes', ...setPorts(b)]);
    assert.equal(r.code, 0, r.stderr);
    assert.equal(read(b.sbin('qubesight-cni-hairpin')), heredoc(INSTALL_SH, 'HAIRPIN'));
    const svc = read(b.unit('qubesight-cni-hairpin.service'));
    assert.match(svc, /^ExecStart=.*qubesight-cni-hairpin$/m);
    assert.doesNotMatch(svc, /RemainAfterExit/, 'zamanlayıcı her tetiklemede yeniden çalıştırabilsin');
    assert.match(read(b.unit('qubesight-cni-hairpin.timer')), /^OnUnitActiveSec=5min$/m);
    assert.ok(b.enabled('qubesight-cni-hairpin.service') && b.enabled('qubesight-cni-hairpin.timer'));
    assert.ok(b.enabled('qubesight-podman-start@qubesight.service'));
    // the install applied the rules: on top
    const f = rig.forward();
    assert.ok(f.indexOf(OURS('192.0.2.0/24')[0]) < idx(f, /-j CNI-/));
    const u = uninstall(b);
    assert.equal(u.status, 0, u.stderr);
    for (const n of ['qubesight-cni-hairpin.service', 'qubesight-cni-hairpin.timer', 'qubesight-podman-start@.service']) assert.equal(fs.existsSync(b.unit(n)), false, n);
    assert.equal(fs.existsSync(b.sbin('qubesight-cni-hairpin')), false);
    assert.equal(b.enabled('qubesight-cni-hairpin.timer'), false);
  });
});
