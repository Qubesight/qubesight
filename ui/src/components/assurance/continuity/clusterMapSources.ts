// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/** A node row of the cluster map as far as the version column needs it. */
export interface VersionNode { name: string; address: string; versions?: Record<string, string> }
export interface VersionMap<N extends VersionNode = VersionNode> { nodes: N[]; checked_at?: string }

const has = (v?: Record<string, string>) => !!v && Object.values(v).some(Boolean);

/**
 * Versions of one node for the version column: the live map when it carries them, otherwise the map the server built earlier
 * (GET /assurance/cluster/map?cached=1, answered at once), marked as last known with the time it was read. The live read takes
 * 7-11 s (every node over SSH), so the column would stay empty that long on a fresh page load.
 */
export function pickVersions<N extends VersionNode>(
  live: VersionMap<N> | null | undefined,
  cached: VersionMap<N> | null | undefined,
  node: { name: string; address: string },
): { versions?: Record<string, string>; stale: boolean; at?: string } {
  const find = (m?: VersionMap<N> | null) => m?.nodes?.find((x) => x.address === node.address || x.name === node.name);
  const l = find(live);
  if (has(l?.versions)) return { versions: l?.versions, stale: false };
  const c = find(cached);
  if (has(c?.versions)) return { versions: c?.versions, stale: true, at: cached?.checked_at };
  return { stale: false };
}
