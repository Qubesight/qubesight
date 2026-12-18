// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Ctrl+F-style highlighting of the report search term (and, lighter, of active "contains" filters) in the result cells.
// Pure and markup-free: it only splits text into hit / non-hit segments; the renderer draws <mark> elements (never HTML strings).
//
// Same semantics as the server (cmd/control-plane/internal/api/report_search.go + report_fold.go):
//  - the search text is split into terms (lib/reportSearch.ts): a quoted phrase is ONE term, unquoted words are separate terms; the server requires
//    every term (any order); here every term is highlighted. The prefixes text:/sql: are stripped.
//  - plain text: case-insensitive substring with ONE Turkish-aware fold (2.0.140, owner: small and capital letters are the same): dotted/dotless
//    I variants all fold to "i" (U+0130, "I", U+0131 -> "i"), every other letter folds to its lower case (the Turkish s/c/g/o/u with cedilla,
//    breve, diaeresis included), in sql_query, db_user, objects, client_ip and db_name only
//  - session / log id / ip / user prefixes: exact value of their own columns (user: case-insensitive); the whole cell is the hit
//  - the term is never a regex and _ / % are ordinary characters
import { parseReportSearch } from '@/lib/reportSearch';

export type HitTone = 'search' | 'filter';
export interface Seg { text: string; hit: boolean; tone?: HitTone }
export interface HighlightSpec {
  search: { kind: 'text' | 'session' | 'log_id' | 'ip' | 'user'; term: string; terms: string[] } | null;
  /** active "contains" filters: cleaned column key -> term */
  filters: { col: string; term: string }[];
}

/** Terms shorter than this (in characters) are not highlighted: one letter would light up half of every cell. */
export const MIN_TERM = 2;

export const TEXT_COLUMNS = ['sql_query', 'db_user', 'objects', 'client_ip', 'db_name'];
const EXACT_COLUMNS: Record<string, string[]> = { session: ['session_id'], log_id: ['log_id'], ip: ['client_ip', 'server_ip', 'analyzed_client_ip'], user: ['db_user'] };

const DOTTED_CAPITAL_I = String.fromCharCode(0x130);
const DOTLESS_SMALL_I = String.fromCharCode(0x131);

/** The one fold (same as foldSQL on the server): U+0130, "I" and U+0131 -> "i"; any other char -> its lower case when that is a single code point, else unchanged. */
export function foldChar(ch: string): string {
  if (ch === DOTTED_CAPITAL_I || ch === DOTLESS_SMALL_I || ch === 'I') return 'i';
  const l = ch.toLowerCase();
  return Array.from(l).length === 1 ? l : ch;
}

/** Non-overlapping, left-to-right occurrences of `term` in `text` (case-insensitive by foldChar), as hit/non-hit segments. null when nothing matches. */
export function splitMatches(text: string, term: string, tone: HitTone = 'search'): Seg[] | null {
  const tc = Array.from(term).map(foldChar);
  if (tc.length < MIN_TERM || text.length < tc.length) return null;
  const cs = Array.from(text);
  const fc = cs.map(foldChar);
  const out: Seg[] = [];
  let last = 0;
  let i = 0;
  const first = tc[0];
  while (i + tc.length <= fc.length) {
    if (fc[i] === first) {
      let k = 1;
      while (k < tc.length && fc[i + k] === tc[k]) k++;
      if (k === tc.length) {
        if (i > last) out.push({ text: cs.slice(last, i).join(''), hit: false });
        out.push({ text: cs.slice(i, i + tc.length).join(''), hit: true, tone });
        i += tc.length;
        last = i;
        continue;
      }
    }
    i++;
  }
  if (out.length === 0) return null;
  if (last < cs.length) out.push({ text: cs.slice(last).join(''), hit: false });
  return out;
}

/** Hits of several terms merged: overlapping / touching hits of different terms become one segment. null when nothing matches. */
export function splitMatchesMulti(text: string, terms: string[], tone: HitTone = 'search'): Seg[] | null {
  if (terms.length === 1) return splitMatches(text, terms[0], tone);
  const cs = Array.from(text);
  const marked = new Array<boolean>(cs.length).fill(false);
  let any = false;
  for (const t of terms) {
    const segs = splitMatches(text, t, tone);
    if (!segs) continue;
    let at = 0;
    for (const sg of segs) {
      const n = Array.from(sg.text).length;
      if (sg.hit) { for (let k = at; k < at + n; k++) marked[k] = true; any = true; }
      at += n;
    }
  }
  if (!any) return null;
  const out: Seg[] = [];
  let i = 0;
  while (i < cs.length) {
    let j = i;
    while (j < cs.length && marked[j] === marked[i]) j++;
    out.push(marked[i] ? { text: cs.slice(i, j).join(''), hit: true, tone } : { text: cs.slice(i, j).join(''), hit: false });
    i = j;
  }
  return out;
}

/** The filters worth highlighting: unprefixed "contains" values with no LIKE wildcard, the ones the server evaluates as a plain substring. */
export function containsFilters(params: Record<string, unknown> | undefined, cleanKey: (k: string) => string): { col: string; term: string }[] {
  const out: { col: string; term: string }[] = [];
  for (const [k, v] of Object.entries(params ?? {})) {
    if (k === 'search' || k === 'group_by' || typeof v !== 'string') continue;
    const s = v.trim();
    if (!s || /^(=|!=|!?group:|range:|~|@|%)/.test(s) || /[%_]/.test(s)) continue;
    out.push({ col: cleanKey(k), term: s });
  }
  return out;
}

export function buildHighlight(rawSearch: string | undefined, params: Record<string, unknown> | undefined, cleanKey: (k: string) => string): HighlightSpec | null {
  const p = parseReportSearch(rawSearch ?? '');
  const terms = p.kind === 'text' ? p.terms.filter((x) => Array.from(x).length >= MIN_TERM) : [];
  const search = p.kind === 'text' ? (terms.length ? { kind: p.kind, term: p.term, terms } : null) : p.kind && Array.from(p.term).length >= MIN_TERM ? { kind: p.kind, term: p.term, terms: [] } : null;
  const filters = containsFilters(params, cleanKey).filter((f) => Array.from(f.term).length >= MIN_TERM);
  return search || filters.length ? { search, filters } : null;
}

/** Whether the search can match inside this (cleaned) column at all. */
export function searchColumns(kind: NonNullable<HighlightSpec['search']>['kind']): string[] {
  return kind === 'text' ? TEXT_COLUMNS : EXACT_COLUMNS[kind] ?? [];
}

const memo = new Map<string, Seg[] | null>();

/** Segments of one cell, or null when the cell has no hit. `col` is the cleaned column key. Search hits win over filter hits in the same cell. */
export function highlightCell(spec: HighlightSpec | null, col: string, text: string): Seg[] | null {
  if (!spec || !text) return null;
  const key = `${col}\u0001${spec.search ? spec.search.kind + spec.search.terms.join('\u0003') + spec.search.term : ''}\u0001${spec.filters.map((f) => f.col + f.term).join('\u0002')}\u0001${text}`;
  if (text.length < 4000 && memo.has(key)) return memo.get(key) ?? null;
  let res: Seg[] | null = null;
  const s = spec.search;
  if (s && searchColumns(s.kind).includes(col)) {
    if (s.kind === 'text') res = splitMatchesMulti(text, s.terms, 'search');
    else {
      const same = s.kind === 'user' || s.kind === 'log_id' ? foldAll(text.trim()) === foldAll(s.term) : text.trim() === s.term;
      if (same) res = [{ text, hit: true, tone: 'search' }];
    }
  }
  if (!res) for (const f of spec.filters) if (f.col === col) { res = splitMatches(text, f.term, 'filter'); if (res) break; }
  if (text.length < 4000) { if (memo.size > 3000) memo.clear(); memo.set(key, res); }
  return res;
}

const foldAll = (s: string) => Array.from(s).map(foldChar).join('');

/** Where (character offset) the first hit of a cell starts, for the "match is beyond the visible part" hint; -1 when none. */
export function firstHitOffset(segs: Seg[] | null): number {
  if (!segs) return -1;
  let n = 0;
  for (const s of segs) { if (s.hit) return n; n += s.text.length; }
  return -1;
}

/** Short snippet around the first hit for a tooltip. */
export function snippetAround(segs: Seg[], width = 40): string {
  const flat = segs.map((s) => s.text).join('');
  const at = firstHitOffset(segs);
  const hitLen = segs.find((s) => s.hit)?.text.length ?? 0;
  const from = Math.max(0, at - width), to = Math.min(flat.length, at + hitLen + width);
  return `${from > 0 ? '\u2026' : ''}${flat.slice(from, to).replace(/\s+/g, ' ')}${to < flat.length ? '\u2026' : ''}`;
}
