// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Name of a report saved automatically by "Open in report". Pure function; Node test: scripts/report-auto-name.test.cjs.

/**
 * Name for the assistant's report: from the question (question mark and extra whitespace dropped, first letter capitalized, at most 60 characters, cut at a word boundary); if no question a
 * fallback name. If the same name exists (case-insensitive) " (2)", " (3)" ... is appended. Pure: scripts/report-auto-name.test.cjs.
 */
export function autoReportName(hint: string, taken: Set<string>, fallback: string): string {
  let base = (hint || '').replace(/\s+/g, ' ').trim().replace(/[?？!.…\s]+$/u, '').trim();
  if (base.length > 60) {
    const cut = base.slice(0, 60);
    const sp = cut.lastIndexOf(' ');
    base = (sp > 30 ? cut.slice(0, sp) : cut).trim() + '…';
  }
  if (base) base = base.charAt(0).toLocaleUpperCase('tr-TR') + base.slice(1);
  if (!base) base = fallback;
  let name = base;
  for (let i = 2; taken.has(name.toLowerCase().trim()) && i < 100; i++) name = `${base} (${i})`;
  return name;
}

const PRESET_SPANS: [string, number][] = [['1h', 3600e3], ['24h', 86400e3], ['7d', 7 * 86400e3], ['30d', 30 * 86400e3], ['1y', 365 * 86400e3]];

/**
 * If the range extends to now (end at most 10 min ago) and its length matches a preset range within 3%, that preset range ('1h' ... '1y'); otherwise
 * null (a custom range remains). `now` is given for tests.
 */
export function relativePresetFor(from: string, to: string, now: number = Date.now()): '1h' | '24h' | '7d' | '30d' | '1y' | null {
  const f = Date.parse(from);
  const t = Date.parse(to);
  if (!Number.isFinite(f) || !Number.isFinite(t) || t <= f) return null;
  if (Math.abs(now - t) > 10 * 60e3) return null;
  const span = t - f;
  for (const [k, ms] of PRESET_SPANS) {
    if (Math.abs(span - ms) <= ms * 0.03) return k as '1h' | '24h' | '7d' | '30d' | '1y';
  }
  return null;
}
