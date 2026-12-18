// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// G3 (lab round 6): with the home page open the browser sent 17 badge-counter calls a minute and one report call every 10 s. The decision counters are read once per
// URL for all hook instances (menu badge, header button, page), poll every two minutes only while the tab is visible, and still refresh on a change, on return and on focus;
// the live activity card polls every 20 s only while visible and reads at once when the tab becomes visible again.
const test = require('node:test'); const assert = require('node:assert'); const fs = require('node:fs'); const path = require('node:path');
const r = (p) => fs.readFileSync(path.join(__dirname, '..', p), 'utf8');

test('decision counters: one shared read per URL, quiet poll, no poll in a hidden tab', () => {
  const s = r('src/lib/useDecisionCounts.ts');
  assert.match(s, /const POLL_MS = 120000;/);
  assert.match(s, /const SHARE_MS = 5000;/);
  // every source read goes through the shared read
  assert.equal((s.match(/await sharedGet</g) || []).length, 3);
  assert.doesNotMatch(s, /await apiGet</);
  // the interval does nothing while the tab is hidden
  assert.match(s, /window\.setInterval\(\(\) => \{ if \(!document\.hidden\) void reload\(\); \}, POLL_MS\)/);
  // a stored change invalidates the shared reads and re-reads; return to the tab and focus re-read too
  assert.match(s, /changedAt = Date\.now\(\)/);
  assert.match(s, /hit\.at >= changedAt/);
  assert.match(s, /addEventListener\('visibilitychange', onBack\)/);
  assert.match(s, /addEventListener\('focus', onBack\)/);
});

test('live activity card: 20 s, visible tab only, reads on return', () => {
  const s = r('src/components/dashboards/LatestActivity.tsx');
  assert.match(s, /const POLL_MS = 20_000;/);
  assert.match(s, /if \(!document\.hidden\) void load\(\); \}, POLL_MS\)/);
  assert.match(s, /addEventListener\('visibilitychange', onVisible\)/);
  assert.match(s, /removeEventListener\('visibilitychange', onVisible\)/);
});

test('home overview poll already pauses in a hidden tab and refreshes on return', () => {
  const s = r('src/components/dashboards/ActivitySummary.tsx');
  assert.match(s, /document\.hidden\) return;/);
  assert.match(s, /addEventListener\('visibilitychange', onVisibility\)/);
});
