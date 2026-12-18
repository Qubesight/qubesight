// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/** Helpers for printing database object names on screen. In Oracle the database is the schema, so "APP.CUSTOMER" is shown instead of "APP.APP.CUSTOMER". */

const same = (a: string, b: string) => !!a && !!b && a.toLowerCase() === b.toLowerCase();

/** "db.object" joining: if the object name already starts with "db." (Oracle: db_name = schema, object = SCHEMA.TABLE) the db is not repeated. */
export function dbObject(db: string | undefined | null, object: string): string {
  const d = (db || '').trim();
  if (!d) return object;
  if (object.toLowerCase().startsWith(`${d.toLowerCase()}.`)) return object;
  return `${d}.${object}`;
}

/** Masking column name: "db:schema.table.column". The db prefix is dropped when it equals the schema (or the first part of the object name), and the schema is not repeated when the table name already starts with "schema.". */
export function maskColumnName(x: { db?: string; schema?: string; table?: string; column?: string }): string {
  const parts = [x.schema, x.table, x.column].filter(Boolean) as string[];
  if (parts.length > 1 && parts[1].toLowerCase().startsWith(`${parts[0].toLowerCase()}.`)) parts.shift();
  const body = parts.join('.');
  const first = (parts[0] || '').split('.')[0];
  return x.db && !same(x.db, first) && !same(x.db, x.schema || '') ? `${x.db}:${body}` : body;
}
