// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// System policy types, where the screen lists them and what they do (the server is the source of truth):
//   - PARSER_RULE (Vector): splits the line into fields -> Pipeline -> Parsing -> Your rules.
//   - IGNORE (matched in Vector, the line is tagged with the rule name; the worker does NOT store it and counts it) -> Storage rules -> Raw-text rules.
//   - DB_ALERT (worker): writes the matching event with severity CRITICAL + risk 100 -> Threats and marking -> Critical marking.
// Inert types (no new records can be created; existing ones are listed so they can be deleted):
//   - SYSTEM_ALERT / SYSTEM_INFO: tagged the event in Vector but nothing read the tag.
//   - SYSTEM_EVENT: produces no rule in Vector.
//   - DB_RULE: no longer applied by the worker.
// A type outside the known list must still appear somewhere (otherwise it could not be deleted): DB_ prefixed ones fall into 'alert', others into 'raw'.

export type PolicyScope = 'parse' | 'raw' | 'alert';

const SCOPE_OF: Record<string, PolicyScope> = {
  PARSER_RULE: 'parse',
  IGNORE: 'raw',
  SYSTEM_ALERT: 'raw',
  SYSTEM_INFO: 'raw',
  SYSTEM_EVENT: 'raw',
  DB_ALERT: 'alert',
  DB_RULE: 'alert',
};

/** Types selectable for a new record in each scope (the first is the default). */
export const SCOPE_TYPES: Record<PolicyScope, readonly string[]> = {
  parse: ['PARSER_RULE'],
  raw: ['IGNORE'],
  alert: ['DB_ALERT'],
};

const INERT = new Set(['SYSTEM_ALERT', 'SYSTEM_INFO', 'SYSTEM_EVENT', 'DB_RULE']);

const norm = (type?: string | null) => String(type ?? '').trim().toUpperCase();

export function isKnownPolicyType(type?: string | null): boolean {
  return norm(type) in SCOPE_OF;
}

/** Inert type: the record does nothing and is listed only so it can be deleted. Unknown types are inert too. */
export function isInertPolicyType(type?: string | null): boolean {
  const t = norm(type);
  return INERT.has(t) || !(t in SCOPE_OF);
}

/** Scope that lists the policy; every type (unknown ones included) falls into exactly one scope. */
export function policyScope(type?: string | null): PolicyScope {
  const t = norm(type);
  if (t in SCOPE_OF) return SCOPE_OF[t];
  return t.startsWith('DB_') ? 'alert' : 'raw';
}
