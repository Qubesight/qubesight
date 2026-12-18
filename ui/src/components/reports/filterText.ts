// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Readable text for the stored report filters the server's default reports use. The stored values are never changed: the text is only how
// they are printed (filter chips, the Save-as summary, the delivery filter summary) and how the editor names them.
//   outcome "=failed"                 -> failed or with error (the Errors report's result filter)
//   "~." / "~\S" (regex, any column)  -> the column is not empty
//   request_type "~^(DB_SQL|DB_ACCESS)$" -> SQL records only

/** The two patterns the server stores for "not empty" (report_catalog.go starter templates: objects "~.", sql_query "~\S"). */
export const NOT_EMPTY_PATTERNS = ['~.', '~\\S'];
export const SQL_ONLY_PATTERN = '~^(DB_SQL|DB_ACCESS)$';
/** What the "not empty" operator stores when the user picks it. */
export const NOT_EMPTY_DEFAULT = '~\\S';

export type SpecialFilter = 'outcomeFailed' | 'notEmpty' | 'sqlOnly';

export function specialFilter(key: string, value: string): SpecialFilter | null {
  const v = value.trim();
  if (NOT_EMPTY_PATTERNS.includes(v)) return 'notEmpty';
  const k = key.toLowerCase();
  if (k === 'outcome' && v.toLowerCase() === '=failed') return 'outcomeFailed';
  if (k === 'request_type' && v === SQL_ONLY_PATTERN) return 'sqlOnly';
  return null;
}

/** Whole human text of a special filter, or null for an ordinary one. `column` is the already translated column label. */
export function specialText(t: (k: string, p?: Record<string, string | number>) => string, key: string, value: string, column: string): string | null {
  const s = specialFilter(key, value);
  if (!s) return null;
  return t(`reportsPage.filterText.${s}`, { col: column });
}
