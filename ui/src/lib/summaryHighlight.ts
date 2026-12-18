// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Briefing summary: a pure tokenizer. It splits the text into sentences and each sentence into typed parts so a renderer can style numbers,
// times, states, identifiers and names. Text stays text: nothing here produces markup.

export type PartKind = 'text' | 'lead' | 'number' | 'time' | 'state' | 'id' | 'source' | 'entity';
export type PartTone = 'danger' | 'success' | 'warning';

export interface Part {
  kind: PartKind;
  text: string;
  /** state: the tone of the quoted word; lead: the briefing's overall tone. */
  tone?: PartTone;
}

// State words as the server writes them in either language (matched data, not UI text; the file is on the hard-coded-literals allow list).
const BAD = ['inactive', 'down', 'failed', 'kapalı', 'kapali', 'çalışmıyor', 'calismiyor', 'hata', 'başarısız', 'basarisiz', 'unknown', 'bilinmiyor'];
const GOOD = ['healthy', 'sağlıklı', 'saglikli', 'active', 'aktif', 'ok', 'başarılı', 'basarili'];

/** Tone of a quoted state word: bad list = danger, good list = success, anything else = warning. */
export function stateTone(word: string): PartTone {
  const w = word.trim().toLowerCase();
  if (BAD.includes(w)) return 'danger';
  if (GOOD.includes(w)) return 'success';
  return 'warning';
}

/** Sentences of a paragraph (a new line also ends one). A full stop inside a number ("3.771") or an ISO time does not split. */
export function splitSentences(text: string): string[] {
  return text
    .split(/\n+/)
    .flatMap((line) => line.split(/(?<=[.!?])\s+(?=[\p{Lu}\d"“(])/u))
    .map((s) => s.trim())
    .filter(Boolean);
}

const escapeRe = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');

/**
 * Splits one sentence. Recognised, in this order at each position: quoted states, ISO timestamps, identifiers in parentheses (contain ":" "." or "_"
 * and no space), the given entity names, ALL-CAPS names of 3+ letters, numbers (thousands separators, decimals, "%13" and "13%"). A `lead` part is
 * the text up to the first colon (only when `withLead`), with the given overall tone.
 */
export function tokenizeSentence(sentence: string, opts: { entities?: readonly string[]; withLead?: boolean; leadTone?: PartTone } = {}): Part[] {
  const parts: Part[] = [];
  let rest = sentence;
  if (opts.withLead) {
    const i = sentence.indexOf(':');
    if (i > 0 && i <= 80) {
      parts.push({ kind: 'lead', text: sentence.slice(0, i + 1), tone: opts.leadTone });
      rest = sentence.slice(i + 1);
    }
  }
  const names = (opts.entities ?? []).filter((n) => n.length >= 3).sort((a, b) => b.length - a.length).map(escapeRe);
  const re = new RegExp(
    [
      '(?<quoted>["“«][^"“”«»\\n]{1,40}["”»])',
      '(?<time>\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}(?::\\d{2}(?:\\.\\d+)?)?(?:Z|[+-]\\d{2}:?\\d{2})?)',
      '(?<paren>\\((?<inner>[^\\s()]*[:._][^\\s()]*)\\))',
      names.length ? `(?<entity>(?<![\\p{L}\\d_-])(?:${names.join('|')})(?![\\p{L}\\d_-]))` : '(?<entity>(?!))',
      '(?<source>(?<![\\p{L}\\d_-])[A-Z]{3,}(?![\\p{L}\\d_-]))',
      '(?<number>(?<![\\p{L}\\d_.:-])%?\\d+(?:[.,]\\d+)*%?(?![\\p{L}\\d_]))',
    ].join('|'),
    'gu',
  );
  let last = 0;
  const text = (s: string) => { if (s) parts.push({ kind: 'text', text: s }); };
  for (const m of rest.matchAll(re)) {
    const g = m.groups ?? {};
    const at = m.index ?? 0;
    // A parenthesised number such as "(3.5)" is a number, not an identifier.
    if (g.paren && /^[\d.,%]+$/.test(g.inner)) continue;
    text(rest.slice(last, at));
    last = at + m[0].length;
    if (g.quoted) {
      const inner = g.quoted.slice(1, -1);
      parts.push({ kind: 'state', text: g.quoted, tone: stateTone(inner) });
    } else if (g.time) parts.push({ kind: 'time', text: g.time });
    else if (g.paren) {
      parts.push({ kind: 'text', text: '(' });
      parts.push({ kind: 'id', text: g.inner });
      parts.push({ kind: 'text', text: ')' });
    } else if (g.entity) parts.push({ kind: 'entity', text: g.entity });
    else if (g.source) parts.push({ kind: 'source', text: g.source });
    else if (g.number) parts.push({ kind: 'number', text: g.number });
  }
  text(rest.slice(last));
  return parts;
}

/** The whole summary as sentences of parts; the first sentence carries the lead. */
export function tokenizeSummary(summary: string, opts: { entities?: readonly string[]; leadTone?: PartTone } = {}): Part[][] {
  return splitSentences(summary).map((s, i) => tokenizeSentence(s, { entities: opts.entities, withLead: i === 0, leadTone: opts.leadTone }));
}
