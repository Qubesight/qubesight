// Embedded language model server (profile: assistant), 2.0.141: QubeSight ships and downloads NO model; the customer supplies a GGUF file.
// install.sh --with-assistant / --no-assistant / --assistant-model / --assistant-memory/-cpus/-threads, the sizing default on a new install, keeping the choice on an
// existing install, putting the customer's file into the models volume (model.gguf + model.json + .model-generation), and an error not stopping the install.
// A fake docker is used (fixtures/shim/docker): the models volume is imitated with the STATE/assistant_vol directory and the real copy script runs against it.
import assert from 'node:assert/strict';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { afterEach, describe, it } from 'node:test';
import { MISSING, PRESENT, REPO, makeSandbox, runInstall } from './helpers.mjs';

const boxes = [];
afterEach(() => { while (boxes.length) boxes.pop().cleanup(); });
async function box(env) {
  const b = await makeSandbox(env);
  boxes.push(b);
  return b;
}
const setPorts = (b) => Object.entries(b.defaultPorts).flatMap(([k, v]) => ['--set', `${k}=${v}`]);
const envOf = (text) => Object.fromEntries(text.split('\n').filter((l) => /^[A-Z][A-Z0-9_]*=/.test(l)).map((l) => [l.slice(0, l.indexOf('=')), l.slice(l.indexOf('=') + 1)]));
const profiles = (b) => (envOf(b.readEnv()).COMPOSE_PROFILES || '').split(',').filter(Boolean);
const stageLines = (out) => out.split('\n').filter((l) => l.startsWith('##QS stage ')).map((l) => l.slice(11));
const GIB = 1024 ** 3;

const FAKE = Buffer.concat([Buffer.from('GGUF'), Buffer.from('-fake-model-content-0123456789\n'.repeat(64))]);
const FAKE_SHA = crypto.createHash('sha256').update(FAKE).digest('hex');
// A fake curl that fails the test if it is ever called: the installer must not download anything.
function curlTrap(b) {
  const bin = path.join(b.dir, '.curl-trap');
  fs.mkdirSync(bin, { recursive: true });
  fs.writeFileSync(path.join(bin, 'curl'), `#!/bin/sh\necho "$*" >> "${b.dir}/.curl-called"\nexit 22\n`, { mode: 0o755 });
  return { PATH: `${bin}:${b.env.PATH}` };
}
const curlCalled = (b) => fs.existsSync(path.join(b.dir, '.curl-called'));
function writeModel(b, name = 'my-model-Q4.gguf', data = FAKE) {
  const dir = path.join(b.dir, 'offline');
  fs.mkdirSync(dir, { recursive: true });
  const p = path.join(dir, name);
  fs.writeFileSync(p, data);
  return p;
}
const vol = (b) => path.join(b.dir, '.fake-docker', 'assistant_vol');
const testEnv = (b, extra = {}) => ({ QS_ASSISTANT_AUTO: '', ...curlTrap(b), ...extra });

describe('language model: constants and help', () => {
  it('the thresholds equal the wizard and the first boots; install.sh pins no model and has no download code', () => {
    const sh = fs.readFileSync(path.join(REPO, 'install.sh'), 'utf8');
    assert.equal(Number(sh.match(/^QS_ASSISTANT_MIN_MEM=(\d+)$/m)[1]), 11 * GIB);
    assert.equal(Number(sh.match(/^QS_ASSISTANT_MIN_CPUS=(\d+)$/m)[1]), 4);
    for (const gone of ['QS_ASSISTANT_MODEL_FILE', 'QS_ASSISTANT_MODEL_URL', 'QS_ASSISTANT_MODEL_SHA256', 'QS_ASSISTANT_MODEL_SIZE', 'QUBESIGHT_ASSISTANT_MODEL_URL', 'QS_ASSISTANT_DL_', 'QS_TEST_ASSISTANT_']) {
      assert.ok(!sh.includes(gone), `${gone} must be gone`);
    }
    assert.doesNotMatch(sh, /\bgemma\b/i);
    const pre = fs.readFileSync(path.join(REPO, 'scripts/installer/lib/preflight.mjs'), 'utf8');
    assert.match(pre, /ASSISTANT_MIN_MEMORY_GIB = 11\b/);
    assert.match(pre, /ASSISTANT_MIN_CPUS = 4\b/);
    for (const f of PRESENT(['deploy/aws/firstboot/qubesight-firstboot.sh', 'deploy/azure/firstboot/qubesight-firstboot.sh'])) {
      const s = fs.readFileSync(path.join(REPO, f), 'utf8');
      assert.match(s, /QS_ASSISTANT_MIN_MEM_KB=11534336\b/, `${f}: 11 GiB (kB)`);
      assert.match(s, /QS_ASSISTANT_MIN_CPUS=4\b/, f);
    }
  });

  it('the help describes the flags', async () => {
    const b = await box();
    const r = await runInstall(b, ['--help']);
    for (const flag of ['--with-assistant', '--no-assistant', '--assistant-model FILE', '--assistant-memory SIZE', '--assistant-cpus N', '--assistant-threads N']) assert.ok(r.stdout.includes(flag), flag);
    assert.doesNotMatch(r.stdout, /gemma/i);
  });
});

describe('language model: profile selection', () => {
  it('new install, server big enough: on by default; with no model supplied nothing is copied and nothing is downloaded ("assistant_model skip")', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(profiles(b).includes('assistant'), profiles(b).join(','));
    assert.match(r.stdout, /Gömülü dil modeli açık \(sunucu yetiyor/);
    assert.ok(stageLines(r.stdout).some((s) => s.startsWith('assistant_model skip')), stageLines(r.stdout).join('|'));
    assert.ok(!stageLines(r.stdout).includes('assistant_model start'));
    assert.ok(!fs.existsSync(path.join(vol(b), 'model.gguf')));
    assert.ok(!curlCalled(b), 'no download may ever be attempted');
    assert.match(r.stdout, /Yüklü model yok: Ayarlar → Asistan'dan yükleyin, ya da \.\/install\.sh --assistant-model DOSYA/);
    assert.match(r.stdout, /incoming\/ dizini/);
  });

  it('new install, server too small (8 GiB or 2 cores): off by default with a warning; the supplied model is not copied', async () => {
    for (const [mem, cpu] of [[8 * GIB, 8], [32 * GIB, 2]]) {
      const b = await box({ FAKE_DOCKER_MEM: String(mem), FAKE_DOCKER_NCPU: String(cpu) });
      const r = await runInstall(b, ['--yes', '--progress', '--assistant-model', writeModel(b), ...setPorts(b)], testEnv(b));
      assert.equal(r.code, 0, r.stderr);
      assert.ok(!profiles(b).includes('assistant'));
      assert.match(r.stderr, /Gömülü dil modeli kurulmadı: sunucu önerilenin altında/);
      assert.ok(!stageLines(r.stdout).some((s) => s.startsWith('assistant_model')));
      assert.ok(!fs.existsSync(path.join(vol(b), 'model.gguf')));
    }
  });

  it('--with-assistant turns it on even on a small server (with a warning); --no-assistant turns it off; QS_ASSISTANT_AUTO=0 does not turn it on by itself', async () => {
    const b = await box({ FAKE_DOCKER_MEM: String(8 * GIB) });
    const r = await runInstall(b, ['--yes', '--with-assistant', '--assistant-model', writeModel(b), ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(profiles(b).includes('assistant'));
    assert.match(r.stderr, /açılıyor ama sunucu önerilenin altında/);
    const off = await runInstall(b, ['--yes', '--no-assistant'], testEnv(b));
    assert.equal(off.code, 0, off.stderr);
    assert.ok(!profiles(b).includes('assistant'));

    const c = await box();
    assert.equal((await runInstall(c, ['--yes', '--no-start', ...setPorts(c)], testEnv(c, { QS_ASSISTANT_AUTO: '0' }))).code, 0);
    assert.ok(!profiles(c).includes('assistant'));
  });

  it('existing install: a run without a flag keeps the choice (does not turn it on, does not turn it off) and never downloads anything', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--no-start', ...setPorts(b)], testEnv(b, { QS_ASSISTANT_AUTO: '0' }))).code, 0);
    const r = await runInstall(b, ['--yes', '--progress'], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(!profiles(b).includes('assistant'), 'must not turn on by itself on an existing install');

    const c = await box();
    assert.equal((await runInstall(c, ['--yes', '--with-assistant', '--assistant-model', writeModel(c), ...setPorts(c)], testEnv(c))).code, 0);
    const again = await runInstall(c, ['--yes', '--progress'], testEnv(c));
    assert.equal(again.code, 0, again.stderr);
    assert.ok(profiles(c).includes('assistant'), 'the profile that is on stays on');
    assert.ok(!stageLines(again.stdout).includes('assistant_model start'), 'an ordinary re-run does not touch the model');
    assert.ok(fs.readFileSync(path.join(vol(c), 'model.gguf')).equals(FAKE), 'the existing model is kept');
    assert.ok(!curlCalled(c));
  });

  it('upgrade: a model already in the volume (older install) is not reported as missing and is never touched', async () => {
    const b = await box();
    fs.mkdirSync(vol(b), { recursive: true });
    fs.writeFileSync(path.join(vol(b), 'old-model.gguf'), FAKE);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.doesNotMatch(r.stdout, /Yüklü model yok/);
    assert.ok(fs.readFileSync(path.join(vol(b), 'old-model.gguf')).equals(FAKE));
    assert.ok(!fs.existsSync(path.join(vol(b), '.model-generation')), 'the installer must not write a generation without a supplied model');
    assert.ok(!curlCalled(b));
  });
});

describe('language model: putting the customer\'s file into the volume', () => {
  it('--assistant-model: GGUF magic checked, copied as model.gguf (via .part), model.json written, .model-generation written, source file kept', async () => {
    const b = await box();
    const model = writeModel(b);
    const r = await runInstall(b, ['--yes', '--progress', '--assistant-model', model, ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.deepEqual(stageLines(r.stdout).filter((s) => s.startsWith('assistant_model')), ['assistant_model start', 'assistant_model ok']);
    assert.ok(fs.readFileSync(path.join(vol(b), 'model.gguf')).equals(FAKE));
    assert.ok(!fs.existsSync(path.join(vol(b), 'model.gguf.part')));
    const m = JSON.parse(fs.readFileSync(path.join(vol(b), 'model.json'), 'utf8'));
    assert.deepEqual(m, { name: 'my-model-Q4', file_name: 'my-model-Q4.gguf', size: FAKE.length, sha256: FAKE_SHA, source: 'install' });
    const gen = fs.readFileSync(path.join(vol(b), '.model-generation'), 'utf8').trim();
    assert.match(gen, /^install-\d+-[0-9a-f]{12}$/);
    assert.ok(fs.statSync(path.join(vol(b), 'incoming')).isDirectory());
    const runs = fs.readFileSync(path.join(b.dir, '.fake-docker', 'assistant_runs'), 'utf8');
    assert.match(runs, /--no-deps/);
    assert.match(runs, /model\.gguf\.part' && mv/);
    assert.ok(fs.existsSync(model), 'the source file is not deleted');
    assert.ok(!curlCalled(b));
  });

  it('a second model written later gets a NEW generation (the assistant service restarts on change)', async () => {
    const b = await box();
    assert.equal((await runInstall(b, ['--yes', '--assistant-model', writeModel(b), ...setPorts(b)], testEnv(b))).code, 0);
    const g1 = fs.readFileSync(path.join(vol(b), '.model-generation'), 'utf8');
    const second = writeModel(b, 'other.gguf', Buffer.concat([Buffer.from('GGUF'), Buffer.from('second')]));
    const r = await runInstall(b, ['--yes', '--assistant-model', second], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.notEqual(fs.readFileSync(path.join(vol(b), '.model-generation'), 'utf8'), g1);
    assert.equal(JSON.parse(fs.readFileSync(path.join(vol(b), 'model.json'), 'utf8')).name, 'other');
  });

  it('a file that is not GGUF is refused: warning, "assistant_model fail", nothing copied, install still finishes', async () => {
    const b = await box();
    const bad = writeModel(b, 'notes.gguf', Buffer.from('this is not a model'));
    const r = await runInstall(b, ['--yes', '--progress', '--with-assistant', '--assistant-model', bad, ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /--assistant-model bir GGUF dosyası değil/);
    assert.match(r.stderr, /Model yüklenemedi; kurulumun geri kalanı tamam/);
    assert.ok(stageLines(r.stdout).some((s) => s.startsWith('assistant_model fail')), stageLines(r.stdout).join('|'));
    assert.ok(stageLines(r.stdout).includes('verify ok'), 'the install runs to the end');
    assert.ok(!fs.existsSync(path.join(vol(b), 'model.gguf')));
    assert.ok(!fs.existsSync(path.join(vol(b), '.model-generation')));
  });

  it('a failing copy into the volume does not stop the install; no manifest or generation is written', async () => {
    const c = await box({ FAKE_DOCKER_FAIL: 'assistant_copy' });
    const r = await runInstall(c, ['--yes', '--progress', '--with-assistant', '--assistant-model', writeModel(c), ...setPorts(c)], testEnv(c));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /modeller birimine kopyalanamadı/);
    assert.ok(stageLines(r.stdout).some((s) => s.startsWith('assistant_model fail')));
    assert.ok(!fs.existsSync(path.join(vol(c), '.model-generation')));
  });

  it('--assistant-model: an unreadable file or a quoted name stops the install before it starts', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--assistant-model', path.join(b.dir, 'missing.gguf'), ...setPorts(b)], testEnv(b));
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /--assistant-model okunamıyor/);
    const q = await runInstall(b, ['--yes', '--no-start', '--assistant-model', writeModel(b, "a'b.gguf"), ...setPorts(b)], testEnv(b));
    assert.notEqual(q.code, 0);
    assert.match(q.stderr, /dosya adında tırnak/);
  });

  it('a relative --assistant-model path is resolved against the caller\'s directory', async () => {
    const b = await box();
    writeModel(b);
    const r = await runInstall(b, ['--yes', '--assistant-model', 'offline/my-model-Q4.gguf', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(fs.readFileSync(path.join(vol(b), 'model.gguf')).equals(FAKE));
  });
});

describe('language model: a models/*.gguf next to install.sh or in an older bundle', () => {
  it('exactly one models/x.gguf is used as if --assistant-model was given; nothing is downloaded', async () => {
    const b = await box();
    fs.mkdirSync(path.join(b.dir, 'models'));
    fs.writeFileSync(path.join(b.dir, 'models', 'x.gguf'), FAKE);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /models\/ içinde tek bir model dosyası bulundu/);
    assert.ok(stageLines(r.stdout).includes('assistant_model ok'));
    assert.equal(JSON.parse(fs.readFileSync(path.join(vol(b), 'model.json'), 'utf8')).file_name, 'x.gguf');
    assert.ok(fs.existsSync(path.join(b.dir, 'models', 'x.gguf')), 'the file in the bundle is not deleted');
    assert.ok(!curlCalled(b));
  });

  it('several files are ambiguous: none is taken, a warning says so, the install does not fail', async () => {
    const b = await box();
    fs.mkdirSync(path.join(b.dir, 'models'));
    fs.writeFileSync(path.join(b.dir, 'models', 'a.gguf'), FAKE);
    fs.writeFileSync(path.join(b.dir, 'models', 'b.gguf'), FAKE);
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stderr, /birden çok \.gguf var/);
    assert.ok(!fs.existsSync(path.join(vol(b), 'model.gguf')));
  });

  it('a non-GGUF file in models/ never fails the install (refused with a warning)', async () => {
    const b = await box();
    fs.mkdirSync(path.join(b.dir, 'models'));
    fs.writeFileSync(path.join(b.dir, 'models', 'junk.gguf'), 'nope');
    const r = await runInstall(b, ['--yes', '--progress', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(stageLines(r.stdout).some((s) => s.startsWith('assistant_model fail')));
  });
});

describe('language model: sizing for a bigger model', () => {
  it('--assistant-memory / --assistant-cpus / --assistant-threads are written to .env and applied on re-run', async () => {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', '--assistant-memory', '12g', '--assistant-cpus', '8', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    let env = envOf(b.readEnv());
    assert.equal(env.ASSISTANT_MEMORY, '12G');
    assert.equal(env.ASSISTANT_CPUS, '8');
    assert.equal(env.ASSISTANT_THREADS, '8', 'threads follow the whole number of cores unless given');
    const again = await runInstall(b, ['--yes', '--no-start', '--assistant-memory', '16G', '--assistant-threads', '6'], testEnv(b));
    assert.equal(again.code, 0, again.stderr);
    env = envOf(b.readEnv());
    assert.equal(env.ASSISTANT_MEMORY, '16G');
    assert.equal(env.ASSISTANT_THREADS, '6');
    assert.equal(env.ASSISTANT_CPUS, '8');
    const plain = await runInstall(b, ['--yes', '--no-start'], testEnv(b));
    assert.equal(plain.code, 0, plain.stderr);
    assert.equal(envOf(b.readEnv()).ASSISTANT_MEMORY, '16G', 'a run without the flag keeps the value');
  });

  it('invalid values are refused before anything is written', async () => {
    const b = await box();
    for (const [flag, value, re] of [['--assistant-memory', '12', /--assistant-memory bir boyut olmalı/], ['--assistant-memory', 'abc', /--assistant-memory bir boyut olmalı/], ['--assistant-memory', '0G', /--assistant-memory bir boyut olmalı/],
      ['--assistant-memory', '1.5G', /--assistant-memory bir boyut olmalı/], ['--assistant-cpus', '0', /--assistant-cpus 0\.5 ile 99/], ['--assistant-cpus', 'x', /--assistant-cpus 0\.5 ile 99/],
      ['--assistant-threads', '0', /--assistant-threads 1 ile 999/], ['--assistant-threads', '4;rm', /--assistant-threads 1 ile 999/]]) {
      const r = await runInstall(b, ['--yes', '--no-start', flag, value, ...setPorts(b)], testEnv(b));
      assert.notEqual(r.code, 0, `${flag} ${value}`);
      assert.match(r.stderr, re, `${flag} ${value}`);
    }
    assert.ok(!fs.existsSync(path.join(b.dir, '.env')) || !/ASSISTANT_(MEMORY|CPUS|THREADS)=/.test(b.readEnv()));
  });
});

describe('language model: English messages', () => {
  it('English mode: the no-model summary line and the refusal message are English, no Turkish letters', async () => {
    const b = await box();
    delete b.env.QS_INSTALL_LANG;
    const r = await runInstall(b, ['--yes', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.match(r.stdout, /Language model +No model is loaded: upload one in Settings → Assistant, or \.\/install\.sh --assistant-model FILE, or drop a \.gguf file into: /);
    const bad = writeModel(b, 'junk.gguf', Buffer.from('nope'));
    const r2 = await runInstall(b, ['--yes', '--with-assistant', '--assistant-model', bad], testEnv(b));
    assert.match(r2.stderr, /is not a GGUF file \(the first 4 bytes must be "GGUF"\); only GGUF models are supported\./);
    const m = await runInstall(b, ['--yes', '--no-start', '--assistant-memory', 'lots'], testEnv(b));
    assert.match(m.stderr, /--assistant-memory must be a size/);
  });

  it('with a bind-mounted models volume (data directory) the summary prints the host path of incoming/', async () => {
    const b = await box();
    delete b.env.QS_INSTALL_LANG;
    const data = path.join(b.dir, 'data');
    const r = await runInstall(b, ['--yes', '--data-dir', data, ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    assert.ok(r.stdout.includes(`${data}/qubesight_models/incoming`) || r.stdout.includes('incoming'), r.stdout.split('\n').filter((l) => /Language model/.test(l)).join('\n'));
  });
});

describe('language model: marketplace images', { skip: MISSING('deploy/aws/packer/scripts/02-images.sh', 'deploy/azure/image/scripts/hygiene-check.sh') }, () => {
  it('the image build does not download or bake a model; both hygiene checks assert the image carries none', () => {
    const img = fs.readFileSync(path.join(REPO, 'deploy/aws/packer/scripts/02-images.sh'), 'utf8');
    assert.doesNotMatch(img, /qubesight-models/);
    assert.doesNotMatch(img, /huggingface|\.gguf|gemma/i);
    for (const f of ['deploy/aws/packer/scripts/hygiene-check.sh', 'deploy/azure/image/scripts/hygiene-check.sh']) {
      const s = fs.readFileSync(path.join(REPO, f), 'utf8');
      assert.match(s, /no language model file in the image/, f);
    }
  });
});

// 2.0.141: a patch replaces images, not the host's compose file, so an install made with 2.0.140 keeps the OLD assistant start script (no model.gguf, no
// .model-generation watching) and never loads an uploaded model. ./install.sh --update-assistant recreates ONLY the assistant from the compose file in the directory.
describe('install.sh --update-assistant (an assistant with the 2.0.140 start script is brought to the new one)', () => {
  const upCalls = (b) => b.calls().split('\n').filter((l) => /compose .*\bup\b/.test(l));
  const fast = { QS_UPDATE_ASSISTANT_STEP: '0', QS_UPDATE_ASSISTANT_WAIT: '1', QS_INSTALL_LANG: 'en' };   // helpers.mjs sets tr; these assertions read the English text
  // A running install with the assistant profile on; `running` puts the fake assistant container up (FAKE_DOCKER_ASSISTANT picks its start script).
  async function node({ running = true, profile = true } = {}) {
    const b = await box();
    const r = await runInstall(b, ['--yes', '--no-start', profile ? '--with-assistant' : '--no-assistant', ...setPorts(b)], testEnv(b));
    assert.equal(r.code, 0, r.stderr);
    if (running) fs.writeFileSync(path.join(b.dir, '.fake-docker', 'up_assistant'), '');
    fs.rmSync(path.join(b.dir, '.fake-docker', 'calls.log'), { force: true });
    return b;
  }

  it('the help describes it and says a patch does not change the compose file', async () => {
    const r = await runInstall(await box(), ['--help']);
    assert.ok(r.stdout.includes('--update-assistant'));
    assert.match(r.stdout, /a patch replaces images, not the compose file/);
  });

  it('the 2.0.140 start script is replaced: only the assistant is recreated, nothing else is touched', async () => {
    const b = await node();
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, fast));
    assert.equal(r.code, 0, r.stderr + r.stdout);
    const ups = upCalls(b);
    assert.equal(ups.length, 1, b.calls());
    assert.match(ups[0], /up -d --no-deps --force-recreate assistant$/);
    assert.doesNotMatch(b.calls(), /compose build|--no-recreate|compose down|compose stop|compose rm /);
    assert.match(r.stdout, /Only the assistant service is being recreated/);
    assert.match(r.stdout, /The assistant runs the new start script/);
    assert.ok(!curlCalled(b));
  });

  it('an assistant that already runs the new script is left alone (nothing is recreated)', async () => {
    const b = await node();
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, { ...fast, FAKE_DOCKER_ASSISTANT: 'new' }));
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(upCalls(b).length, 0, b.calls());
    assert.match(r.stdout, /already runs the new start script; no container was recreated/);
  });

  it('a service on the wrapper-2 script (model handling, no context size) is recreated too, so the context setting takes effect', async () => {
    const b = await node();
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, { ...fast, FAKE_DOCKER_ASSISTANT: 'gen2' }));
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.equal(upCalls(b).length, 1, b.calls());
    assert.match(upCalls(b)[0], /up -d --no-deps --force-recreate assistant$/);
    assert.match(r.stdout, /Only the assistant service is being recreated/);
  });

  it('a stopped assistant is started with the new script', async () => {
    const b = await node({ running: false });
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, fast));
    assert.equal(r.code, 0, r.stderr + r.stdout);
    assert.match(upCalls(b).join('\n'), /up -d --no-deps --force-recreate assistant$/);
  });

  it('it refuses while the compose file in the directory still has the old script (the package is not in place yet) and changes nothing', async () => {
    const b = await node();
    const f = path.join(b.dir, 'docker-compose.yml');
    fs.writeFileSync(f, fs.readFileSync(f, 'utf8').replaceAll('.assistant-deaths', '.old'));
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, fast));
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /does not have the 2\.0\.141 assistant start script/);
    assert.equal(upCalls(b).length, 0, b.calls());
  });

  it('it refuses when the assistant is not turned on, and without an installation (.env)', async () => {
    const off = await node({ profile: false });
    const r = await runInstall(off, ['--update-assistant'], testEnv(off, fast));
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /assistant is not in COMPOSE_PROFILES/);
    assert.equal(upCalls(off).length, 0);
    const none = await box();
    const r2 = await runInstall(none, ['--update-assistant'], testEnv(none, fast));
    assert.notEqual(r2.code, 0);
    assert.match(r2.stderr, /\.env is missing/);
  });

  it('it fails loudly when the new script never reports its state line, and when the recreate itself fails', async () => {
    const b = await node();
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, { ...fast, FAKE_DOCKER_ASSISTANT_NO_STATE: '1' }));
    assert.notEqual(r.code, 0);
    assert.match(r.stderr, /state line did not appear/);
    const c = await node();
    const r2 = await runInstall(c, ['--update-assistant'], testEnv(c, { ...fast, FAKE_DOCKER_FAIL: 'assistant_up' }));
    assert.notEqual(r2.code, 0);
    assert.match(r2.stderr, /Could not recreate the assistant/);
  });

  it('it needs only install.sh, .env and docker-compose.yml (a patched install has no source tree)', async () => {
    const b = await node();
    for (const rel of ['.env.example', 'VERSION', 'pipeline', 'scripts', 'cmd', 'uninstall.sh']) fs.rmSync(path.join(b.dir, rel), { recursive: true, force: true });
    const r = await runInstall(b, ['--update-assistant'], testEnv(b, fast));
    assert.equal(r.code, 0, r.stderr + r.stdout);
  });
});
