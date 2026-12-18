#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Running AI jobs (2.0.141): the tab is administrator-only under System and Cluster, the view polls the cheap list every 3 s (useApi pauses on a hidden tab), a stop asks for
// confirmation that names the job and goes to the node that holds it, upkeep steps have no stop button, and the waiting line of a chat turn says how many jobs are ahead, on which node,
// and points an administrator to the screen.
// Usage: node scripts/ai-jobs-view.test.cjs
const fs = require('fs');
const path = require('path');
const assert = require('assert');

const src = path.resolve(__dirname, '..', 'src');
const read = (f) => fs.readFileSync(path.join(src, f), 'utf8');
let passed = 0;
const test = (name, fn) => { fn(); passed++; console.log(`PASS ${name}`); };

const nav = read('lib/nav.ts');
const view = read('components/system/AiJobsView.tsx');
const page = read('app/system/page.tsx');
const chat = read('components/assistant/AiChat.tsx');

test('the tab is administrator-only and sits under System and Cluster', () => {
  assert.match(nav, /\{ id: 'aijobs', labelKey: 'hubs\.system\.aijobs', capability: 'analytics', roles: \['admin'\] \}/);
  assert.match(page, /hub\.active === 'aijobs'[\s\S]{0,120}<AiJobsView \/>/);
});

test('the view polls every 3 s, lists every node and stops on the node that holds the job', () => {
  assert.match(view, /useApi<Answer>\('\/api\/v1\/admin\/assistant\/jobs\?cluster=1', 3000\)/);
  assert.match(view, /`\/api\/v1\/admin\/assistant\/jobs\/\$\{encodeURIComponent\(j\.id\)\}\/stop`, \{ node: n\.self \? '' : n\.node \}/);
  assert.match(view, /n\.reachable \?/); // an unreachable node is drawn as unreachable, not left out
  assert.match(view, /aiJobs\.unreachable/);
});

test('a stop asks first, naming the job, and the upkeep steps have no stop button', () => {
  assert.match(view, /const ok = await ask\(\{[\s\S]{0,400}aiJobs\.confirm\.(body|bodyUnnamed)/);
  assert.match(view, /if \(!j\.stoppable\) return <InfoHint text=\{t\('aiJobs\.noStop'\)\}/);
  assert.match(view, /if \(!ok\) return;/);
  assert.match(view, /\{confirmEl\}/); // the dialog is rendered
});

test('the view uses the shared parts: DataTable, InfoHint with a guide, shared date and number formats, empty and no-local states', () => {
  assert.match(view, /import DataTable/);
  assert.match(view, /guide="using\/assistant\/"/);
  assert.match(view, /from '@\/lib\/format'/);
  assert.match(view, /aiJobs\.empty/);
  assert.match(view, /aiJobs\.noLocal/);
  assert.match(view, /aiJobs\.external/);
  assert.doesNotMatch(view, /toLocale(Date|Time)?String|new Intl\./);
});

test('the chat waiting line shows the jobs ahead and the node, and points only an administrator to the screen', () => {
  assert.match(chat, /aichat\.queued\.ahead/);
  assert.match(chat, /aichat\.queued\.onNode/);
  assert.match(chat, /\{isAdmin && <Link href="\/system\?tab=aijobs"/);
  assert.match(chat, /const isAdmin = user\?\.role === 'admin'/);
});

console.log(`${passed} passed`);
