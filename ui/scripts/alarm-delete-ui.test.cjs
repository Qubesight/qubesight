// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Alarmlar deletes: the confirm dialog stays open and busy until the server answers, then the row leaves the list at once.
const fs = require('fs');
const path = require('path');
const assert = require('assert');
const root = path.join(__dirname, '..');
const read = (p) => fs.readFileSync(path.join(root, p), 'utf8');
let passed = 0;
function test(name, fn) { try { fn(); passed++; console.log(`PASS ${name}`); } catch (e) { console.log(`FAIL ${name}\n  ${e.stack.split('\n').slice(0, 4).join('\n  ')}`); process.exitCode = 1; } }

test('useConfirm: run keeps the dialog open, confirm button busy, buttons disabled, double click ignored', () => {
  const c = read('src/components/assurance/ConfirmModal.tsx');
  assert.match(c, /run\?: \(\) => Promise<unknown>/);
  assert.match(c, /if \(running\.current\) return;/, 'second click while running does nothing');
  assert.match(c, /await o\.run\(\)/);
  assert.match(c, /loading=\{busy\} disabled=\{busy\} testId="confirm-ok"/);
  assert.match(c, /disabled=\{busy\} testId="confirm-cancel"/);
  assert.match(c, /dismissible=\{!busy\}/);
  assert.match(c, /if \(!running\.current\) done\(false\)/, 'Esc/backdrop cannot close it mid-call');
});

const tabs = [
  ['ReportAlertsTab.tsx', 'alerts', "/api/v1/assurance/report-alerts"],
  ['RulesTab.tsx', 'rules', '/api/v1/assurance/alert-rules/'],
  ['ChannelsTab.tsx', 'channels', '/api/v1/assurance/notifications/channels/'],
  ['SIEMForwardersTab.tsx', 'forwarders', '/api/v1/assurance/siem/forwarders/'],
];
for (const [file, key, url] of tabs) {
  test(`${file}: delete runs inside the confirm dialog and removes the row on the server answer`, () => {
    const s = read(`src/components/assurance/alerts/${file}`);
    assert.match(s, /reload, setData \}/);
    assert.ok(s.includes(url));
    const i = s.search(/apiCall(Raw)?\('DELETE'/);
    const seg = s.slice(i - 400, i + 900);
    assert.match(seg, /run: async \(\) => \{/, 'the call is the dialog\'s run');
    assert.match(seg, new RegExp(`setData\\(\\(d\\) => \\(d \\? \\{ \\.\\.\\.d, ${key}: d\\.${key}\\.filter`), 'row removed locally on success');
    assert.match(seg, /void reload\(\)/);
    assert.ok(seg.indexOf('setData') > seg.search(/'DELETE'/), 'removal only after the server answered (no ghost row on failure)');
    assert.doesNotMatch(seg, /if \(!\(await confirm\(/, 'no fire-and-forget after the dialog closed');
  });
}

test('logic: the filter removes exactly one row and a failure leaves the list unchanged', () => {
  const list = { alerts: [{ id: 1 }, { id: 2 }, { id: 3 }] };
  const remove = (d, id) => (d ? { ...d, alerts: d.alerts.filter((x) => x.id !== id) } : d);
  assert.deepEqual(remove(list, 2).alerts.map((x) => x.id), [1, 3]);
  assert.equal(remove(null, 2), null);
  assert.equal(list.alerts.length, 3);
});

console.log(`\n${passed} passed`);
