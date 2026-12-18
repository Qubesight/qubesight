// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Draft logic of the directory and SSO settings dialogs (LDAP and SSO share one rule). Kept pure (no React or path-alias imports)
// so scripts/access-manager-ui.test.cjs can load it directly.
//
// Why: a successful "Test connection" re-reads the settings to show the last test time; overwriting the form with that saved copy
// used to drop unsaved input (server, bind DN, mappings, password...). Rule: a view from the server replaces the form ONLY when the
// user has no unsaved change, or when explicitly asked (after save, "Revert").

export interface DraftState<T> {
  /** Settings being edited in the form; null until loaded. */
  draft: T | null;
  /** JSON of the last saved settings (unsaved changes are compared against it). */
  base: string;
}

/** Does the form hold unsaved changes? extraDirty: draft flags that are not part of the JSON (e.g. SSO "clear secret"). */
export function draftDirty<T>(s: DraftState<T>, extraDirty = false): boolean {
  return !!s.draft && (extraDirty || JSON.stringify(s.draft) !== s.base);
}

/**
 * New form state when a fresh view (saved settings converted to form shape) arrives from the server.
 * - force (after save, "Revert"): the saved settings replace the form.
 * - Empty form or no unsaved change: the saved settings replace the form.
 * - Unsaved change present (refresh after a test, capability reload, save from another tab...): the draft is kept and only the
 *   comparison base moves to the new saved settings (a draft equal to them no longer shows as unsaved).
 */
export function reconcileDraft<T>(prev: DraftState<T>, savedForm: T, opts: { force?: boolean; extraDirty?: boolean } = {}): DraftState<T> {
  const base = JSON.stringify(savedForm);
  if (opts.force || !draftDirty(prev, !!opts.extraDirty)) return { draft: savedForm, base };
  return { draft: prev.draft, base };
}
