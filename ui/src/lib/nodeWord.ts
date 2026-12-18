// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * English texts say "node X" for a cluster node; a node whose name already starts with "node" ("node-1") is not called "node node-1".
 * Used as the {nodeWord} parameter of the English dictionaries (the Turkish texts keep the plain name before the word for node).
 */
export function nodeWord(name: string): string {
  const n = name.trim();
  return /^node/i.test(n) ? n : `node ${n}`;
}
