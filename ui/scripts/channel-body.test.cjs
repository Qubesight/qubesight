#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// The notification channel form must be able to delete a stored secret (clear_secrets). When the endpoint changes, the server does not send the stored value to the
// new target and says "re-enter or delete"; the UI must send clear_secrets so the channel need not be deleted and recreated.
// Usage: node scripts/channel-body.test.cjs
const ts = require('typescript');
const fs = require('fs');
const path = require('path');
const Module = require('module');
const assert = require('assert');

const dir = path.resolve(__dirname, '..', 'src', 'components', 'assurance', 'alerts');
function load(file) {
  const out = ts.transpileModule(fs.readFileSync(file, 'utf8'), { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019, esModuleInterop: true } }).outputText;
  const m = new Module(file);
  m.filename = file;
  m.paths = Module._nodeModulePaths(path.dirname(file));
  m._compile(out, file);
  return m.exports;
}
const { channelSaveBody, toggleClearSecret } = load(path.join(dir, 'channelBody.ts'));

// Webhook: new address, new HMAC key entered, auth header marked "Delete stored value".
let clear = toggleClearSecret(undefined, 'auth_header');
assert.deepStrictEqual(clear, ['auth_header']);
const edit = { name: 'wh', type: 'webhook', enabled: true, config: { url: 'https://yeni.example/hook' }, secrets: { secret: 'yeni-hmac' }, clear_secrets: clear,
  min_severity: 'info', categories: [], audit_forward: false, audit_categories: [], include_sql: false, rate_limit_per_min: 60 };
let body = channelSaveBody(edit, 'ch-1');
assert.deepStrictEqual(body.clear_secrets, ['auth_header'], 'silinecek kayıtlı değer gövdede olmalı');
assert.deepStrictEqual(body.secrets, { secret: 'yeni-hmac' });

// Undo: the list empties, the field is not sent.
clear = toggleClearSecret(clear, 'auth_header');
assert.deepStrictEqual(clear, []);
assert.ok(!('clear_secrets' in channelSaveBody({ ...edit, clear_secrets: clear }, 'ch-1')));

// A field with a new value is not cleared (the server writes the new value first, then deletes the ones to clear).
body = channelSaveBody({ ...edit, clear_secrets: ['secret', 'auth_header'] }, 'ch-1');
assert.deepStrictEqual(body.clear_secrets, ['auth_header']);

// A new channel has no stored value to delete.
assert.ok(!('clear_secrets' in channelSaveBody({ ...edit, clear_secrets: ['auth_header'] }, '')));

// ChannelsTab builds the body with this function and shows a delete button next to the optional secret fields.
const tab = fs.readFileSync(path.join(dir, 'ChannelsTab.tsx'), 'utf8');
assert.ok(/channelSaveBody\(edit, editId\)/.test(tab), 'ChannelsTab kayıt gövdesini channelSaveBody ile kurmalı');
for (const k of ['password', 'secret', 'auth_header']) {
  assert.ok(tab.includes(`secretHint('${k}'`), `ChannelsTab ${k} alanında kayıtlı değer / sil denetimini göstermeli`);
}
console.log('channel-body: tamam');
