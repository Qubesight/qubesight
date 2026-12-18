// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Report screen search box: how the term is searched. Same rules as parseReportSearch on the server (cmd/control-plane/internal/api/report_search.go);
// the UI uses it only to show the user a hint such as "searching as session id"; the server builds the filter.
// Test: ui/scripts/report-search.test.cjs (same examples as the Go test).

type ReportSearchKind = '' | 'text' | 'session' | 'log_id' | 'ip' | 'user';

interface ReportSearch {
  kind: ReportSearchKind;
  /** Identifier kinds: the value. Text: the terms joined by one space (display only). */
  term: string;
  /** Text search only: every term must match (any order, any searched column); a quoted phrase is one term. */
  terms: string[];
}

const MAX_TERMS = 8;

/** `login "guardium cas" foo` -> ['login', 'guardium cas', 'foo']. Quoted = exact phrase; the rest splits on whitespace; an unclosed quote is dropped. Same as splitSearchTerms in report_search.go. */
export function splitSearchTerms(q: string): string[] {
  const out: string[] = [];
  const cs = Array.from(q);
  let word = '';
  const flush = () => {
    for (const w of word.trim().split(/\s+/)) if (w) out.push(w);
    word = '';
  };
  for (let i = 0; i < cs.length; i++) {
    if (cs[i] !== '"') { word += cs[i]; continue; }
    const end = cs.indexOf('"', i + 1);
    if (end < 0) continue;
    flush();
    const ph = cs.slice(i + 1, end).join('').trim();
    if (ph) out.push(ph);
    i = end;
  }
  flush();
  return out.slice(0, MAX_TERMS);
}

function textSearch(q: string): ReportSearch {
  const terms = splitSearchTerms(q);
  return terms.length ? { kind: 'text', term: terms.join(' '), terms } : { kind: '', term: '', terms: [] };
}

const PREFIXES: Record<string, ReportSearchKind> = {
  text: 'text', sql: 'text',
  session: 'session', sid: 'session',
  id: 'log_id', log: 'log_id', log_id: 'log_id',
  ip: 'ip',
  user: 'user', db_user: 'user',
};

const UUID_RE = /^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$/;
const SESSION_RE = /^[0-9]{6,}$/;
const IPV4_RE = /^(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)(\.(25[0-5]|2[0-4]\d|1\d\d|[1-9]?\d)){3}$/;

function isIPv6(s: string): boolean {
  if (!s.includes(':') || /[^0-9a-fA-F:.]/.test(s)) return false;
  const dbl = s.split('::');
  if (dbl.length > 2) return false;
  const groups = s.split(':').filter((g) => g !== '');
  if (groups.some((g) => g.length > 4 && !IPV4_RE.test(g))) return false;
  return dbl.length === 2 ? groups.length <= 7 : groups.length === 8;
}

export function parseReportSearch(raw: string): ReportSearch {
  const q = raw.trim();
  if (!q) return { kind: '', term: '', terms: [] };
  if (q.startsWith('"')) return textSearch(q); // a search that starts with a quote is always text
  const i = q.indexOf(':');
  if (i > 0) {
    const kind = PREFIXES[q.slice(0, i).toLowerCase()];
    if (kind) {
      const rest = q.slice(i + 1).trim();
      if (!rest) return { kind: '', term: '', terms: [] };
      if (kind === 'text') return textSearch(rest);
      return { kind, term: kind === 'log_id' ? rest.toLowerCase() : rest, terms: [] };
    }
  }
  if (q.includes('"')) return textSearch(q);
  if (UUID_RE.test(q)) return { kind: 'log_id', term: q.toLowerCase(), terms: [] };
  if (!/\s/.test(q) && (IPV4_RE.test(q) || isIPv6(q))) return { kind: 'ip', term: q, terms: [] };
  if (SESSION_RE.test(q)) return { kind: 'session', term: q, terms: [] };
  return textSearch(q);
}
