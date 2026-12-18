// Interactive ./install.sh without flags (a real terminal): the customer's "./install.sh" path from the offline bundle.
// Found in the 2.0.107 cloud test (docs/testing/2.0.108/hotfixes.md): read_or_fail was defined in the script AFTER the first question (embedded model) ->
// on a new install "read_or_fail: command not found" and a silent exit with set -e. Other tests ran with stdin closed so the question was never
// asked; this file (1) scans the scripts for "a function called before its definition", (2) runs install.sh under a python pty
// answering the questions.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { PRESENT, REPO, makeSandbox } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });

// Every function reachable (transitively) from each line that runs at the top level (outside function bodies) must be defined before that line.
export function functionsUsedBeforeDefinition(text) {
  const L = text.split('\n');
  const defs = new Map();
  const body = new Map();
  for (let i = 0; i < L.length; i++) {
    const m = L[i].match(/^([A-Za-z_][A-Za-z0-9_]*)\(\)\s*\{/);
    if (!m) continue;
    let e = i;
    const oneLine = /\}\s*(#.*)?$/.test(L[i]) && (L[i].match(/\{/g) || []).length <= (L[i].match(/\}/g) || []).length;
    if (!oneLine) while (e < L.length && !/^\}/.test(L[e])) e++;
    if (!defs.has(m[1])) defs.set(m[1], i);
    body.set(m[1], [i, e]);
    i = e;
  }
  const names = [...defs.keys()];
  const esc = (s) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const callsIn = (t) => names.filter((f) => new RegExp(`(^|[\\s;&|(\`$!])${esc(f)}(\\s|;|$|\\))`, 'm').test(t));
  const fcalls = new Map();
  for (const [f, [s, e]] of body) {
    const lines = L.slice(e > s ? s + 1 : s, e + 1).filter((l) => !l.trimStart().startsWith('#'));
    fcalls.set(f, callsIn(lines.join('\n').split(`${f}()`).join('')));
  }
  const inBody = new Set();
  for (const [s, e] of body.values()) for (let k = s; k <= e; k++) inBody.add(k);
  const bad = [];
  L.forEach((l, k) => {
    if (inBody.has(k) || l.trimStart().startsWith('#')) return;
    const seen = new Set();
    const st = callsIn(l);
    while (st.length) {
      const f = st.pop();
      if (seen.has(f)) continue;
      seen.add(f);
      st.push(...(fcalls.get(f) || []));
    }
    for (const f of seen) if (defs.get(f) > k) bad.push(`line ${k + 1}: ${f} (defined at ${defs.get(f) + 1})`);
  });
  return bad;
}

describe('kabuk betikleri: fonksiyon tanımdan önce çağrılmaz', () => {
  it('tarayıcı 2.0.107 hatasını yakalar (negatif kontrol)', () => {
    const buggy = [
      'fail() { exit 1; }',
      'ask() {',
      '  read_or_fail answer',
      '}',
      'ask',
      'read_or_fail() { read -r "$@" || fail x; }',
    ].join('\n');
    assert.deepEqual(functionsUsedBeforeDefinition(buggy), ['line 5: read_or_fail (defined at 6)']);
  });
  for (const f of PRESENT(['install.sh', 'uninstall.sh', 'setup.sh', 'deploy/aws/firstboot/qubesight-firstboot.sh', 'deploy/azure/firstboot/qubesight-firstboot.sh'])) {
    it(f, () => {
      assert.deepEqual(functionsUsedBeforeDefinition(fs.readFileSync(path.join(REPO, f), 'utf8')), []);
    });
  }
});

// A small driver that answers the questions from the terminal: when the output stops for 0.4 s, if the last line is a question it writes the answer.
const DRIVER = String.raw`
import os, pty, sys, time, select, json, re
answers = json.loads(sys.argv[1]); argv = sys.argv[2:]
pid, fd = pty.fork()
if pid == 0:
    os.execvp(argv[0], argv)
out = b''; last = time.time(); deadline = time.time() + 240; asked = 0
while time.time() < deadline:
    r, _, _ = select.select([fd], [], [], 0.2)
    if r:
        try: chunk = os.read(fd, 4096)
        except OSError: break
        if not chunk: break
        out += chunk; last = time.time(); continue
    if time.time() - last > 0.4:
        tail = out.decode('utf-8', 'replace').rstrip(' ').split('\n')[-1]
        if tail.endswith(':') or tail.endswith(']'):
            ans = ''
            for pat, a in answers:
                if re.search(pat, tail): ans = a; break
            os.write(fd, (ans + '\n').encode()); asked += 1; out += b'\n'; last = time.time()
_, status = os.waitpid(pid, 0)
sys.stdout.write(out.decode('utf-8', 'replace'))
sys.stdout.write('\n##EXIT %d ##ASKED %d\n' % (os.waitstatus_to_exitcode(status), asked))
`;

const hasPython = spawnSync('python3', ['-c', 'import pty'], { stdio: 'ignore' }).status === 0;

describe('bayraksız ./install.sh gerçek terminalde (yeni kurulum)', { skip: !hasPython && 'python3 yok' }, () => {
  it('gömülü model sorusu yanıtlanır, kurulum sonuna kadar gider (read_or_fail tanımlı)', async () => {
    // Small server (8 GiB): the model question defaults to "No"; "h" (the Turkish "hayır" answer) is typed explicitly. Other questions pass with the default.
    const b = await makeSandbox({ FAKE_DOCKER_MEM: String(8 * 1024 ** 3), FAKE_DOCKER_NCPU: '2', QS_ASSISTANT_AUTO: '' });
    boxes.push(b);
    const driver = path.join(b.dir, 'tty-driver.py');
    fs.writeFileSync(driver, DRIVER);
    const answers = [['Gömülü dil modeli kurulsun mu', 'h']];
    const r = spawnSync('python3', ['-I', driver, JSON.stringify(answers), 'bash', path.join(b.dir, 'install.sh')], {
      cwd: b.dir, env: b.env, encoding: 'utf8', timeout: 260000,
    });
    const out = r.stdout || '';
    assert.doesNotMatch(out, /command not found/, out.slice(-3000));
    assert.match(out, /Gömülü dil modeli kurulsun mu\? \[e\/H\]: /, 'soru terminalde sorulmalı');
    const exit = Number((out.match(/##EXIT (-?\d+)/) || [])[1]);
    assert.equal(exit, 0, out.slice(-3000));
    const profiles = ((b.readEnv().match(/^COMPOSE_PROFILES=(.*)$/m) || [])[1] || '').split(',');
    assert.ok(!profiles.includes('assistant'), `"h" yanıtıyla model kapalı kalmalı: ${profiles}`);
    // The default of the hot-limit question is disk fullness: the summary says the disk, not the day count (2.0.107 said "last 365 days").
    assert.match(out, /Veri saklama\s+sıcak: ClickHouse diski %85 dolana kadar ClickHouse'ta · soğuk:/);
  });
});
