// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// F7: cluster table shows what really runs (UI build stamp, differs-from-installed marker, front door note).
const test = require('node:test'); const assert = require('node:assert'); const fs = require('node:fs'); const path = require('node:path');
const r = (p) => fs.readFileSync(path.join(__dirname, '..', p), 'utf8');
test('Dockerfile stamps build into version.json', () => { const d = r('Dockerfile'); assert.match(d, /QUBESIGHT_BUILD/); assert.match(d, /"build":"%s"/); });
test('panel marks differing builds with a hint, gateway excluded from comparison', () => {
  const m = r('src/components/assurance/continuity/versionCompare.ts'); assert.match(m, /\['control-plane', 'worker', 'ui'\]/);
  const p = r('src/components/assurance/continuity/ClusterNodesPanel.tsx'); assert.match(p, /cluster-differs-/); assert.match(p, /gatewayUnchanged/);
});
test('both dictionaries carry the keys', () => {
  for (const l of ['tr', 'en']) { const a = r(`src/i18n/dictionaries/assurance.${l}.ts`); for (const k of ['differs:', 'differsHint:', 'gatewayUnchanged:']) assert.ok(a.includes(k), l + k);
    const pt = r(`src/i18n/dictionaries/patch.${l}.ts`); assert.ok(pt.includes('runningBuild:') && pt.includes('runningBuildHint:')); }
});
test('installed-version field shows running build', () => { assert.match(r('src/components/settings/PatchManagementView.tsx'), /patch-running-build/); });
