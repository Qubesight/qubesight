// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Standing infrastructure notice (2.0.141): administrator only, no dismiss button, mounted in the shell next to the licence banner,
// and the update screen offers one confirmation per irreversible step with both language dictionaries in step.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const src = (p) => fs.readFileSync(path.join(__dirname, '..', 'src', p), 'utf8');

test('banner reads the summary only for the administrator and has no dismiss control', () => {
  const s = src('components/shell/InfraBehindBanner.tsx');
  assert.match(s, /roleMayRead\(user\?\.role, \['admin'\]\)/);
  assert.match(s, /\/api\/v1\/admin\/infra-update\/summary/);
  const code = s.replace(/\/\*[\s\S]*?\*\//g, '').replace(/^\s*\/\/.*$/gm, '');
  assert.doesNotMatch(code, /dismiss|onClose|localStorage|sessionStorage/i);
  assert.match(s, /!st\.known \|\| !st\.active/);
});

test('shell mounts the banner next to the licence banner', () => {
  const s = src('components/AppShell.tsx');
  assert.match(s, /<LicenseBanner \/>\s*<InfraBehindBanner \/>/);
});

test('every confirmation the engine can ask for has a text in both languages', () => {
  for (const lang of ['en', 'tr']) {
    const d = src(`i18n/dictionaries/infraUpdate.${lang}.ts`);
    for (const k of ['clickhouse_downtime', 'clickhouse_no_rollback', 'clickhouse_single_node', 'redpanda_downtime', 'vector_gap']) {
      assert.match(d, new RegExp(`\\b${k}:`), `${lang}: ${k}`);
    }
  }
});

test('the update screen sends the confirmed preview digest, the services and the confirmations', () => {
  const s = src('components/settings/InfraUpdatePanel.tsx');
  assert.match(s, /plan_hash: plan\.plan_hash, services: plan\.selected, confirm: confirmed/);
  assert.match(s, /infra-update\/preview/);
});
