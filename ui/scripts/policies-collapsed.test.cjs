// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Guardium > Policies: rules open COLLAPSED by default, opened rules are remembered within the session, ?policy= opens a single policy (source check).
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const src = fs.readFileSync(path.join(__dirname, '../src/components/guardium/PoliciesView.tsx'), 'utf8');
assert.ok(!/fetchedRules\.forEach\(\(r, idx\) => \{\s*expMap\[r\.rule_id \|\| idx\] = true;/.test(src), 'rules must not be expanded on load');
assert.ok(src.includes('setExpandedRules(loadExpanded(policy.policy_name))'), 'expanded state comes from sessionStorage only');
assert.ok(src.includes("qs-pol-exp:"), 'per-policy session key');
assert.ok(src.includes("get('policy')"), 'deep link opens one policy');
assert.ok(src.includes('collapseAllRules') && src.includes('expandAllRules'), 'expand/collapse all kept');
assert.ok(src.includes('data-testid="policies-counts"'), 'header counts');
console.log('policies-collapsed: ok');
