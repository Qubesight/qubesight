// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/*
 * Content parity check: collects the texts visible in all tabs and sub-tabs of a page.
 * Run it against two UIs showing the same data (same backend), an older build and a newer build, then
 * compare the two sets: every title/label/row visible in the old build must also be visible in the new build (in some tab or sub-tab).
 *
 * Usage (browser console or automation): run this file's contents in the page, then
 *   await window.__qsParity.collect(['/assurance/identity', '/guardium'])   -> { '/guardium': [...text lines], ... }
 * To compare two results: window.__qsParity.diff(old, new) -> { '/guardium': { missing: [...], added: n } }
 *
 * Normalization: digits become '#' (live numbers and times differ between two measurements), whitespace is collapsed, and lines shorter than 2 characters or
 * made only of symbols/digits are dropped. Closed collapsible sections (details) are opened before measuring. Nothing is saved;
 * only tab and sub-tab buttons are clicked (never delete/save buttons).
 */
(function () {
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
  const norm = (s) => s.replace(/\d+/g, '#').replace(/\s+/g, ' ').trim();
  const keep = (s) => s.length >= 3 && /[A-Za-zÇĞİÖŞÜçğıöşü]/.test(s);
  const content = () => document.querySelector('[data-fit]') || [...document.querySelectorAll('div.overflow-y-auto, main')].filter((e) => e.clientHeight > 300).sort((a, b) => b.clientHeight - a.clientHeight)[0] || document.body;
  const grab = (set) => {
    const el = content();
    el.querySelectorAll('details:not([open])').forEach((d) => d.setAttribute('open', ''));
    // innerText yields only visible (display/visibility on) text; text that scrolls or is clipped inside a card is included.
    String(el.innerText || '').split('\n').map(norm).filter(keep).forEach((l) => set.add(l));
  };
  const tabsIn = (root, sel) => [...root.querySelectorAll(sel)].filter((t) => t.offsetParent && !/sil|delete|kaydet|save/i.test(t.textContent || ''));
  async function walkSubtabs(set, depth) {
    grab(set);
    if (depth > 2) return;
    const subs = tabsIn(content(), '[role=tab]').map((t) => t.textContent.trim());
    for (const name of subs) {
      const t = tabsIn(content(), '[role=tab]').find((x) => x.textContent.trim() === name);
      if (!t || t.getAttribute('aria-selected') === 'true') continue;
      t.click();
      await sleep(3500);
      await walkSubtabs(set, depth + 1);
    }
  }
  async function collect(hrefs, wait = 3500) {
    const out = {};
    for (const h of hrefs) {
      const a = document.querySelector(`nav a[href="${h}"]`);
      if (!a) { out[h] = null; continue; }
      a.click();
      await sleep(wait);
      const set = new Set();
      const top = tabsIn(document, 'header [role=tablist] [role=tab], [data-testid^="tab-"]').map((t) => t.textContent.trim());
      const names = top.length ? [...new Set(top)] : [null];
      for (const n of names) {
        if (n) {
          const t = tabsIn(document, '[role=tab]').find((x) => x.textContent.trim() === n);
          t?.click();
          await sleep(wait);
        }
        await walkSubtabs(set, 0);
      }
      out[h] = [...set].sort();
    }
    return out;
  }
  function diff(before, after) {
    const res = {};
    for (const k of Object.keys(before)) {
      const b = new Set(before[k] || []);
      const a = new Set(after[k] || []);
      res[k] = { missing: [...b].filter((x) => !a.has(x)), added: [...a].filter((x) => !b.has(x)).length, before: b.size, after: a.size };
    }
    return res;
  }
  window.__qsParity = { collect, diff, norm };
})();
