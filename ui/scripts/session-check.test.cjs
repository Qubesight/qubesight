#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Session read decision of the shell (lib/publicPaths.ts, used by lib/auth.tsx): /api/v1/auth/me is asked once per page load, never on
// a sessionless page or the sign-in page, and again after sign-in, sign-out or a 401 from another call; a signed-in tab also reads it
// again when it comes back (at most every 5 minutes) and after a 403 from an API call (at most once a minute), so an administrator's
// role change shows without a reload. Only lib/auth.tsx requests the path.
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { pathToFileURL } = require('node:url');

const src = path.resolve(__dirname, '../src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let passed = 0;
async function test(name, fn) {
  try {
    await fn();
    passed++;
    console.log(`ok   ${name}`);
  } catch (e) {
    console.log(`FAIL ${name}\n  ${e && e.message}`);
    process.exitCode = 1;
  }
}

/** Mirrors the provider: a navigation runs the check effect; events reset `checked`. Returns the number of /auth/me requests. */
function simulate(shouldCheckSession, steps) {
  let checked = false;
  let path = '';
  let asks = 0;
  const effect = () => {
    if (path.startsWith('/r/')) return;
    if (!shouldCheckSession(path, checked)) return;
    checked = true;
    asks++;
  };
  for (const s of steps) {
    if (s.go !== undefined) { path = s.go; effect(); }
    if (s.event === 'login') { checked = false; effect(); }
    if (s.event === 'logout' || s.event === 'unauthorized') checked = false;
  }
  return asks;
}

(async () => {
  let mod;
  try {
    mod = await import(pathToFileURL(path.join(src, 'lib/publicPaths.ts')).href);
  } catch (e) {
    if (/Unknown file extension|ERR_UNKNOWN_FILE_EXTENSION|strip/i.test(String(e && (e.code || e.message)))) {
      console.log(`SKIP: this Node version cannot load .ts (${process.version})`);
      return;
    }
    throw e;
  }
  const { shouldCheckSession, skipsSessionCheck, shouldRecheckSession, RETURN_RECHECK_MS, FORBIDDEN_RECHECK_MS } = mod;

  await test('S1: public pages never ask, protected pages ask until checked', () => {
    for (const p of ['/r/abc', '/login']) {
      assert.equal(skipsSessionCheck(p), true, p);
      assert.equal(shouldCheckSession(p, false), false, p);
    }
    for (const p of ['/', '/reports', '/a/token', '/change-password', '/account/security', '/loginx']) {
      assert.equal(shouldCheckSession(p, false), true, p);
      assert.equal(shouldCheckSession(p, true), false, p);
    }
  });

  await test('S2: in-app navigation asks once per page load', () => {
    assert.equal(simulate(shouldCheckSession, [{ go: '/' }, { go: '/reports' }, { go: '/assurance/alerts' }, { go: '/settings' }]), 1);
  });

  await test('S3: a protected page opened signed out asks once (redirect to /login does not ask again)', () => {
    assert.equal(simulate(shouldCheckSession, [{ go: '/reports' }, { go: '/login' }]), 1);
  });

  await test('S4: sign-in reads the session once more, then navigation does not ask', () => {
    assert.equal(simulate(shouldCheckSession, [{ go: '/login' }, { event: 'login' }, { go: '/reports' }, { go: '/' }]), 1);
    assert.equal(simulate(shouldCheckSession, [{ go: '/reports' }, { go: '/login' }, { event: 'login' }, { go: '/reports' }, { go: '/system' }]), 2);
  });

  await test('S5: a 401 from another call makes the next protected page ask again; the sign-in page does not', () => {
    assert.equal(simulate(shouldCheckSession, [{ go: '/' }, { event: 'unauthorized' }, { go: '/login' }]), 1);
    assert.equal(simulate(shouldCheckSession, [{ go: '/' }, { event: 'unauthorized' }, { go: '/login' }, { event: 'login' }, { go: '/' }]), 2);
  });

  await test('S6: the sessionless reply page never asks', () => {
    assert.equal(simulate(shouldCheckSession, [{ go: '/r/tok' }]), 0);
  });

  await test('S7: auth.tsx uses the decision and resets it on sign-in, sign-out and 401 only', () => {
    const auth = read('lib/auth.tsx');
    assert.match(auth, /shouldCheckSession\(pathname, checked\.current\)/);
    const resets = auth.match(/checked\.current = false;/g) || [];
    assert.equal(resets.length, 3, 'reset in completeLogin, logout and the 401 handler');
    assert.match(auth, /const handleUnauthorized = \(\) => \{[\s\S]{0,300}checked\.current = false;/);
    assert.match(auth, /const completeLogin = [\s\S]{0,900}checked\.current = false;/);
    assert.match(auth, /setUser\(null\);\n\s*checked\.current = false;\n\s*const target = reason/);
    // The 401 listener is registered once (it reads the path from a ref), not again on every navigation.
    assert.match(auth, /window\.removeEventListener\('qubesight:unauthorized', handleUnauthorized\);\n\s*\};\n\s*\}, \[router\]\);/);
    // Gates that need a fresh session read keep calling checkAuth explicitly.
    assert.match(read('app/change-password/page.tsx'), /await checkAuth\(\)/);
    assert.match(read('app/account/security/page.tsx'), /await checkAuth\(\)/);
  });


  await test('S8: tab return re-reads the session at most every 5 minutes, a 403 at most once a minute', () => {
    assert.equal(RETURN_RECHECK_MS, 5 * 60_000);
    assert.equal(FORBIDDEN_RECHECK_MS, 60_000);
    const t0 = 1_000_000;
    // Return: measured against the last read of any kind.
    assert.equal(shouldRecheckSession('return', t0 + 4 * 60_000, t0, true, '/reports'), false);
    assert.equal(shouldRecheckSession('return', t0 + 5 * 60_000, t0, true, '/reports'), true);
    // 403: once a minute.
    assert.equal(shouldRecheckSession('forbidden', t0 + 30_000, t0, true, '/settings'), false);
    assert.equal(shouldRecheckSession('forbidden', t0 + 60_000, t0, true, '/settings'), true);
    assert.equal(shouldRecheckSession('forbidden', t0, 0, true, '/settings'), true, 'first 403 re-reads at once');
    // Never signed out, never on public or sessionless pages.
    for (const r of ['return', 'forbidden']) {
      assert.equal(shouldRecheckSession(r, t0 * 10, 0, false, '/reports'), false, `${r} signed out`);
      for (const p of ['/login', '/licenses', '/r/tok']) assert.equal(shouldRecheckSession(r, t0 * 10, 0, true, p), false, `${r} ${p}`);
    }
    // A burst of 403s within one minute makes one re-read.
    let last = 0;
    let reads = 0;
    for (let i = 0; i < 20; i++) {
      const now = t0 + i * 2_000;
      if (shouldRecheckSession('forbidden', now, last, true, '/x')) { last = now; reads++; }
    }
    assert.equal(reads, 1);
  });

  await test('S9: the provider wires tab return, focus and 403 to the re-read; netwatch announces 403s', () => {
    const auth = read('lib/auth.tsx');
    assert.match(auth, /document\.addEventListener\('visibilitychange', onReturn\)/);
    assert.match(auth, /window\.addEventListener\('focus', onReturn\)/);
    assert.match(auth, /window\.addEventListener\(FORBIDDEN_EVENT, onForbidden\)/);
    assert.match(auth, /shouldRecheckSession\('return', Date\.now\(\), lastReadAt\.current/);
    assert.match(auth, /shouldRecheckSession\('forbidden', now, lastForbiddenAt\.current/);
    const nw = read('lib/netwatch.ts');
    assert.match(nw, /res\.status === 403/);
    assert.match(nw, /!path\.startsWith\('\/api\/v1\/auth\/'\)/);
  });

  await test('S10: no file outside lib/auth.tsx requests /api/v1/auth/me', () => {
    const offenders = [];
    (function walk(dir) {
      for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
        const p = path.join(dir, e.name);
        if (e.isDirectory()) { walk(p); continue; }
        if (!/\.(tsx?|jsx?)$/.test(e.name)) continue;
        const rel = path.relative(src, p).split(path.sep).join('/');
        if (rel === 'lib/auth.tsx') continue;
        const code = fs.readFileSync(p, 'utf8').replace(/\/\*[\s\S]*?\*\//g, '').replace(/(^|[^:])\/\/.*$/gm, '$1');
        if (/['"`]\/api\/v1\/auth\/me\b/.test(code)) offenders.push(rel);
      }
    })(src);
    assert.deepEqual(offenders, []);
    for (const f of ['components/settings/LicenseView.tsx', 'components/guardium/PoliciesView.tsx']) assert.match(read(f), /const \{ user: currentUser \} = useAuth\(\);/, f);
    assert.match(read('components/IdleGuard.tsx'), /void refreshSession\(\);/);
  });

  console.log(`${passed} passed`);
})();
