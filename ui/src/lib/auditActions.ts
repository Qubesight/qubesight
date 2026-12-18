// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Display names for self-audit action codes (audit_events.action). The code comes from two sources (Go, internal/api/assurance.go):
//  1) a name the handler writes explicitly (login_success, password_change_failed, channel_created...) -> dictionary "codes";
//  2) generic request log: "<method>_<path>" (classifyRequest; e.g. put_assurance_identity_sso, post_assurance_cluster_nodes_5_join,
//     view_assurance_audit_events). The path is turned into a sentence using known resource names ("res") and the trailing operation ("op"):
//     "SSO settings updated", "Cluster node: join started". IDs in the path (numbers, hex, ign_...) are skipped.
// An unknown code is made readable by removing underscores word by word; the raw code can still be shown via title.
// Codes that more than one feature writes are told apart by the event category ("byCategory"); target types have their own names
// ("targets"). Dictionary: i18n/dictionaries/auditActions.{tr,en}.ts.

import { getStaticLocale, translate } from '@/i18n';

const NS = 'auditActions';
const METHODS = new Set(['get', 'post', 'put', 'patch', 'delete', 'view']);
// Prefixes classifyRequest uses instead of the method: Guardium restore from archive and report export.
const PREFIX_METHOD: Record<string, string> = { restore: 'save', report: 'post' };
// Resources whose POST reads as "saved" rather than "created" (setting/policy records).
const SAVE_RE = /(?:^|_)(?:settings|config|policy|smtp|snmp|params|sso|ldap|topology|vip|key|catalog|time_zone|lifecycle|reclassify)$/;
// Short prefixes prepended to an id (noise suggestion id "ign_<hex>", person ticket id "TCK-1034").
const ID_PREFIXES = new Set(['ign', 'tck']);

function lookup(group: string, key: string): string | undefined {
  if (!key || !/^[a-z0-9_]+$/.test(key)) return undefined;
  const full = `${NS}.${group}.${key}`;
  const s = translate(full);
  return s === full ? undefined : s;
}

function fill(pattern: string, params: Record<string, string>): string {
  const key = `${NS}.fmt.${pattern}`;
  return translate(key, params);
}

function isId(tok: string): boolean {
  if (/^\d+$/.test(tok)) return true;
  if (/\d/.test(tok) && /^[0-9a-f]{4,}$/.test(tok)) return true;
  return tok.length >= 12 && /\d/.test(tok);
}

function dropIds(tokens: string[]): string[] {
  const out: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    const tok = tokens[i];
    if (!tok || isId(tok)) continue;
    if (ID_PREFIXES.has(tok) && i + 1 < tokens.length && isId(tokens[i + 1])) continue;
    out.push(tok);
  }
  return out;
}

function capitalize(s: string): string {
  return s ? s.charAt(0).toLocaleUpperCase(getStaticLocale()) + s.slice(1) : s;
}

/** Turns words into readable text using the dictionary "words" entries (as-is when missing). */
function humanize(tokens: string[]): string {
  const out: string[] = [];
  for (let i = 0; i < tokens.length; i++) {
    const two = i + 1 < tokens.length ? `${tokens[i]}_${tokens[i + 1]}` : '';
    const w2 = two ? lookup('words', two) : undefined;
    if (w2) {
      out.push(w2);
      i++;
      continue;
    }
    out.push(lookup('words', tokens[i]) || tokens[i]);
  }
  return out.join(' ');
}

/** Longest known resource prefix; remaining words are added in parentheses. */
function resolveRes(tokens: string[]): { key: string; label: string } | null {
  for (let n = tokens.length; n > 0; n--) {
    const key = tokens.slice(0, n).join('_');
    const label = lookup('res', key);
    if (label) {
      const rest = tokens.slice(n);
      return { key, label: rest.length ? `${label} (${humanize(rest)})` : label };
    }
  }
  return null;
}

function doneVerb(method: string, resKey: string): string {
  const m = method === 'post' && SAVE_RE.test(resKey) ? 'save' : method;
  return lookup('done', m) || method;
}

function describeRequest(method: string, tokens: string[]): string {
  const toks = dropIds(tokens);
  if (toks.length === 0) return lookup('verbs', method) || method;
  const exact = lookup('res', toks.join('_'));
  if (exact) return fill('resDone', { res: exact, done: doneVerb(method, toks.join('_')) });
  // Trailing operation (e.g. _test, _dry_run, _reset_password).
  if (toks.length > 1) {
    for (const n of [2, 1]) {
      if (toks.length <= n) continue;
      const opKey = toks.slice(-n).join('_');
      const op = lookup('op', opKey);
      if (!op) continue;
      const body = toks.slice(0, -n);
      const r = resolveRes(body);
      return fill('resOp', { res: r ? r.label : capitalize(humanize(body)), op });
    }
  }
  const r = resolveRes(toks);
  if (r) return fill('resDone', { res: r.label, done: doneVerb(method, r.key) });
  return fill('resDone', { res: capitalize(humanize(toks)), done: doneVerb(method, toks.join('_')) });
}

/** "Person tickets: Delete" - what a generic request code tried to do, without saying it was done. */
function describeAttempt(code: string): string {
  const tokens = code.split('_').filter(Boolean);
  const head = tokens[0] || '';
  const method = METHODS.has(head) ? head : PREFIX_METHOD[head] ? head : '';
  if (!method) return auditActionLabel(code);
  const toks = dropIds(tokens.slice(1));
  const r = resolveRes(PREFIX_METHOD[head] ? dropIds(tokens) : toks);
  const res = r ? r.label : capitalize(humanize(toks));
  // A POST to a resource collection itself (no id, no trailing operation) tried to create (or save a setting record).
  const collection = method === 'post' && r !== null && r.key === toks.join('_') && toks.length === tokens.length - 1;
  const verbKey = collection ? (SAVE_RE.test(r.key) ? 'save' : 'create') : method;
  const verb = lookup('verbs', verbKey) || method;
  return res ? fill('attempt', { res, verb }) : verb;
}

/** Codes of requests that did not complete; their details carry the code of what was attempted (attempted_action). */
const NOT_DONE: Record<string, string> = { request_refused: 'refusedAttempt', request_failed: 'failedAttempt' };

function scoped(category: string | null | undefined, code: string): string | undefined {
  const cat = String(category || '').trim().toLowerCase();
  return cat && /^[a-z0-9_]+$/.test(cat) ? lookup(`byCategory.${cat}`, code) : undefined;
}

/**
 * Readable name of the action code (in the selected language). A dash for an empty code. The event category picks the meaning of a
 * code that more than one feature writes (rule_saved is an alert rule under "alert" and a classification rule under "sensitive").
 * For a refused or failed request (request_refused / request_failed) the details' attempted_action names what was tried.
 */
export function auditActionLabel(action?: string | null, category?: string | null, details?: Record<string, unknown> | null): string {
  if (action === undefined || action === null || action === '') return '—';
  const code = String(action).trim().toLowerCase();
  const attempted = typeof details?.attempted_action === 'string' ? details.attempted_action.trim().toLowerCase() : '';
  if (NOT_DONE[code] && /^[a-z0-9_]+$/.test(attempted)) return fill(NOT_DONE[code], { x: describeAttempt(attempted) });
  const known = scoped(category, code) || lookup('codes', code);
  if (known) return known;
  if (code.endsWith('_failed')) {
    const baseCode = code.slice(0, -'_failed'.length);
    const base = scoped(category, baseCode) || lookup('codes', baseCode);
    if (base) return fill('failed', { x: base });
  }
  const tokens = code.split('_').filter(Boolean);
  const head = tokens[0] || '';
  if (METHODS.has(head)) return describeRequest(head, tokens.slice(1));
  if (PREFIX_METHOD[head] && tokens.length > 1) {
    // restore_... / report_... : the resource name is looked up together with the prefix (restore_envs, report_export).
    const toks = dropIds(tokens);
    const r = resolveRes(toks);
    if (r) return fill('resDone', { res: r.label, done: doneVerb(PREFIX_METHOD[head], r.key) });
  }
  return capitalize(humanize(dropIds(tokens)) || code);
}

/** Readable name of a self-audit category (auth, account, config...); the raw value if unknown. */
export function auditCategoryLabel(category?: string | null): string {
  if (!category) return '—';
  return lookup('categories', String(category).trim().toLowerCase()) || String(category);
}

/** Readable name of an audit target type (user, person_ticket...); unknown types are made readable from their words. */
export function auditTargetLabel(targetType?: string | null): string {
  if (!targetType) return '';
  const tt = String(targetType).trim().toLowerCase();
  return lookup('targets', tt) || capitalize(humanize(tt.split('_').filter(Boolean)));
}

/** "Type: id" text of an audit event target with the type labelled; the raw id is kept. */
export function auditTargetText(targetType?: string | null, targetId?: string | null): string {
  const label = auditTargetLabel(targetType);
  const id = targetId ? String(targetId) : '';
  return label && id ? `${label}: ${id}` : label || id;
}
