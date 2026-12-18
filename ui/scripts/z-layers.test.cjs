#!/usr/bin/env node
// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* Layer order (rc3 RA1: a row menu opened behind the Failed-logins dialog).
 * - the z-popover and z-toast tokens (tailwind.config.ts) are above every dialog/drawer layer in the source (fixed inset-0 with a z);
 * - every floating menu, list box, tooltip or popover (role menu/listbox/tooltip, popover attribute, or a fixed/portalled panel with
 *   a z-index) uses z-popover (z-toast for toasts), never a number of its own.
 * Usage: node scripts/z-layers.test.cjs */
'use strict';
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const root = path.resolve(__dirname, '..');
const config = fs.readFileSync(path.join(root, 'tailwind.config.ts'), 'utf8');
const token = (name) => {
  const m = new RegExp(`\\b${name}:\\s*"(\\d+)"`).exec(config.slice(config.indexOf('zIndex:')));
  assert.ok(m, `tailwind.config.ts has no zIndex.${name}`);
  return Number(m[1]);
};
const popover = token('popover');
const toast = token('toast');

function srcFiles(dir = path.join(root, 'src')) {
  const out = [];
  for (const e of fs.readdirSync(dir, { withFileTypes: true })) {
    const p = path.join(dir, e.name);
    if (e.isDirectory()) out.push(...srcFiles(p));
    else if (/\.tsx$/.test(e.name)) out.push(p);
  }
  return out;
}

/** Opening JSX tag that starts at src[start] ("<"): ends at the first ">" outside braces and strings that is not part of "=>". */
function openingTag(src, start) {
  let depth = 0;
  for (let i = start + 1; i < src.length; i++) {
    const c = src[i];
    if (c === '"' || c === "'" || c === '`') {
      const end = src.indexOf(c, i + 1);
      if (end < 0) break;
      i = end;
      continue;
    }
    if (c === '{') depth++;
    else if (c === '}') depth--;
    else if (c === '>' && depth === 0 && src[i - 1] !== '=') return src.slice(start, i + 1);
  }
  return src.slice(start, start + 800);
}

const zOf = (cls) => {
  const m = /(?:^|[\s"'`])z-(?:\[(\d+)\]|(\d+))(?=[\s"'`]|$)/.exec(cls);
  return m ? Number(m[1] || m[2]) : null;
};

let maxModal = 0;
let modalAt = '';
const bad = [];
let popups = 0;
for (const f of srcFiles()) {
  const src = fs.readFileSync(f, 'utf8');
  const rel = path.relative(root, f);
  for (let i = src.indexOf('<'); i >= 0; i = src.indexOf('<', i + 1)) {
    if (!/[a-zA-Z]/.test(src[i + 1] || '')) continue;
    const tag = openingTag(src, i);
    const line = src.slice(0, i).split('\n').length;
    const fixed = /\bfixed\b/.test(tag) || /position:\s*'fixed'/.test(tag);
    const z = zOf(tag);
    if (/\bfixed inset-0\b/.test(tag) && z !== null && z < popover) {
      if (z > maxModal) {
        maxModal = z;
        modalAt = `${rel}:${line}`;
      }
    }
    const floating = /role="(?:menu|listbox|tooltip)"/.test(tag) || /popover:\s*'manual'/.test(tag) || /data-info-content/.test(tag);
    if (/zIndex:\s*\d+/.test(tag) && fixed) bad.push(`${rel}:${line} numeric zIndex on a fixed panel (use z-popover)`);
    if (floating && fixed) {
      popups++;
      if (!/\bz-(?:popover|toast)\b/.test(tag)) bad.push(`${rel}:${line} floating menu/popover without z-popover${z !== null ? ` (z-${z})` : ''}`);
    }
  }
}

assert.ok(maxModal >= 1000, `dialog layers not found (max ${maxModal}): the scan no longer works`);
assert.ok(popups >= 6, `only ${popups} floating menus/popovers found: the scan no longer works`);
assert.ok(popover > maxModal, `z-popover (${popover}) must be above the highest dialog layer (${maxModal} at ${modalAt})`);
assert.ok(toast > popover, `z-toast (${toast}) must be above z-popover (${popover})`);
assert.deepEqual(bad, [], `floating layers below the dialog layer:\n${bad.join('\n')}`);
const toastSrc = fs.readFileSync(path.join(root, 'src/components/ui/Toast.tsx'), 'utf8');
assert.match(toastSrc, /\bz-toast\b/, 'toasts use z-toast');
console.log(`z-layers: ${popups} floating menus/popovers on z-popover (${popover}) above the highest dialog (${maxModal}, ${modalAt}); toasts ${toast}`);
