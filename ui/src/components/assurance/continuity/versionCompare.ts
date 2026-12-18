// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Cluster screen: does a running component differ from the installed release record? (scripts/cluster-version-compare.test.cjs)

/** Edition labels / placeholders that are never a version or a build stamp. */
const NOT_A_BUILD = new Set(['official', 'source', 'dev', 'unknown']);

/**
 * Canonical form for comparing versions: trimmed, "v" prefix dropped. Edition labels, "dev" and empty values come back as '' (= unknown:
 * shown as given, but never a reason for a "differs" warning). A build stamp such as "dev-1581eaf8e" stays as it is.
 */
export function normalizeVersion(v: string | undefined | null): string {
  const s = String(v ?? '').trim();
  if (!s || NOT_A_BUILD.has(s.toLowerCase())) return '';
  return s.replace(/^[vV](?=\d)/, '');
}

/** Application components other than the front door whose running build differs from the installed release record: [component, build]. */
export function runningDiffers(v: Record<string, string> | undefined, installed: string | undefined): [string, string][] {
  const want = normalizeVersion(installed);
  if (!v || !want) return [];
  const out: [string, string][] = [];
  for (const k of ['control-plane', 'worker', 'ui']) {
    const have = normalizeVersion(v[k]);
    if (have && have !== want) out.push([k, v[k]]);
  }
  return out;
}
