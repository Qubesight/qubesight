// 2.0.140: the browser suite used to skip silently when puppeteer-core was missing (329 -> 311 tests, nobody noticed).
// Under CI / QS_REQUIRE_BROWSER=1 a missing browser stack must FAIL, not skip. Negative control: run the suite with puppeteer hidden.
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { test } from 'node:test';
import { fileURLToPath } from 'node:url';

const HERE = path.dirname(fileURLToPath(import.meta.url));

test('tarayıcı testleri puppeteer yokken QS_REQUIRE_BROWSER=1 altında sessizce atlanmaz, hata verir', () => {
  // Copy the suite next to a fake ui/ without node_modules so that require('puppeteer-core') cannot resolve.
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-browser-req-'));
  const t = path.join(dir, 'scripts', 'installer', 'test');
  fs.mkdirSync(t, { recursive: true });
  fs.mkdirSync(path.join(dir, 'ui'), { recursive: true });
  fs.writeFileSync(path.join(dir, 'ui', 'package.json'), '{}');
  fs.copyFileSync(path.join(HERE, 'browser.test.mjs'), path.join(t, 'browser.test.mjs'));
  fs.writeFileSync(path.join(t, 'helpers.mjs'), 'export const REPO="",freePorts=()=>{},makeSandbox=()=>{},startWizard=()=>{},validOptions={};\n');
  const run = (env) => spawnSync(process.execPath, ['--test', path.join(t, 'browser.test.mjs')], { env: { PATH: process.env.PATH, ...env }, encoding: 'utf8' });
  const strict = run({ QS_REQUIRE_BROWSER: '1' });
  assert.notEqual(strict.status, 0, 'missing browser stack must fail under QS_REQUIRE_BROWSER=1');
  assert.match(strict.stdout + strict.stderr, /zorunlu/);
  const lax = run({});
  assert.equal(lax.status, 0, 'without the flag a missing browser stack still skips (local developer machines)');
  fs.rmSync(dir, { recursive: true, force: true });
});
