// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Draws the model's Markdown answer safely: React text nodes only (no HTML is interpreted). Supported: headings (#, ##, ###), bulleted
// and numbered lists, tables (| a | b |), code blocks (```), inline `code`, **bold**, evidence references ([T3], [E1], [L] ...: onRef on click).

import React from 'react';

const REF = /\[((?:E|T|Q|S|K|G|R)\d+|B|L)\]/g;

function refs(body: string, key: string, onRef?: (id: string) => void, active?: string | null): React.ReactNode[] {
  const nodes: React.ReactNode[] = [];
  let last = 0;
  for (const m of body.matchAll(REF)) {
    const i = m.index ?? 0;
    if (i > last) nodes.push(body.slice(last, i));
    const id = m[1];
    nodes.push(onRef ? (
      <button key={`${key}r${i}`} type="button" onClick={() => onRef(id)}
        className={`mx-0.5 rounded px-1 font-mono text-xs cursor-pointer ${active === id ? 'bg-primary text-primary-foreground' : 'bg-surface-2 text-primary hover:bg-border'}`}>{id}</button>
    ) : <span key={`${key}r${i}`} className="mx-0.5 rounded bg-surface-2 px-1 font-mono text-xs text-primary">{id}</span>);
    last = i + m[0].length;
  }
  if (last < body.length) nodes.push(body.slice(last));
  return nodes;
}

// Inline: **bold** first (it may contain `code`), then `code`, then references.
function inline(text: string, onRef?: (id: string) => void, active?: string | null): React.ReactNode[] {
  const out: React.ReactNode[] = [];
  text.split(/(\*\*(?:(?!\*\*).)+\*\*)/g).forEach((bp, bi) => {
    const bold = bp.startsWith('**') && bp.endsWith('**') && bp.length > 4;
    const body = bold ? bp.slice(2, -2) : bp;
    const parts: React.ReactNode[] = [];
    body.split(/(`[^`]+`)/g).forEach((cp, ci) => {
      if (cp.startsWith('`') && cp.endsWith('`') && cp.length > 1) {
        parts.push(<code key={`c${bi}-${ci}`} className="rounded bg-surface-2 px-1 font-mono text-xs [overflow-wrap:anywhere]">{cp.slice(1, -1)}</code>);
      } else if (cp) {
        parts.push(...refs(cp, `t${bi}-${ci}`, onRef, active));
      }
    });
    out.push(bold ? <strong key={`b${bi}`} className="font-semibold text-foreground">{parts}</strong> : <React.Fragment key={`f${bi}`}>{parts}</React.Fragment>);
  });
  return out;
}

function splitRow(line: string): string[] {
  return line.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map((c) => c.trim());
}

/**
 * One-line plain text of a Markdown answer, for table cells and tooltips: the markers (headings, list bullets, **bold**, `code`, code
 * fences, table pipes) are dropped and the lines joined. Pure string work - the result is rendered as a text node, never as HTML.
 */
export function markdownToPlain(text: string | null | undefined): string {
  return (text || '')
    .split('\n')
    .map((l) => l
      .replace(/^\s*```.*$/, '')
      .replace(/^\s*\|?\s*:?-{3,}.*$/, '')
      .replace(/^\s{0,3}#{1,6}\s+/, '')
      .replace(/^\s*(?:[-*+]|\d+[.)])\s+/, '')
      .replace(/\*\*((?:(?!\*\*).)+)\*\*/g, '$1')
      .replace(/`([^`]+)`/g, '$1')
      .replace(/\s*\|\s*/g, ' ')
      .trim())
    .filter(Boolean)
    .join(' ');
}

export default function ChatMarkdown({ text, onRef, activeRef }: { text: string; onRef?: (id: string) => void; activeRef?: string | null }) {
  const lines = text.replace(/\r\n/g, '\n').split('\n');
  const blocks: React.ReactNode[] = [];
  let i = 0;
  let k = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (line.trim().startsWith('```')) {
      const body: string[] = [];
      i++;
      while (i < lines.length && !lines[i].trim().startsWith('```')) body.push(lines[i++]);
      i++;
      blocks.push(<pre key={k++} className="overflow-x-auto rounded-md bg-surface-2 p-2 font-mono text-xs whitespace-pre-wrap break-all">{body.join('\n')}</pre>);
      continue;
    }
    const h = /^(#{1,4})\s+(.*)$/.exec(line);
    if (h) {
      const cls = h[1].length <= 2 ? 'text-sm font-semibold' : 'text-sm font-medium';
      blocks.push(<p key={k++} className={`${cls} text-foreground mt-1`}>{inline(h[2], onRef, activeRef)}</p>);
      i++;
      continue;
    }
    if (/^\s*\|.*\|\s*$/.test(line) && i + 1 < lines.length && /^\s*\|?\s*:?-{2,}/.test(lines[i + 1])) {
      const head = splitRow(line);
      i += 2;
      const rows: string[][] = [];
      while (i < lines.length && /^\s*\|.*\|\s*$/.test(lines[i])) rows.push(splitRow(lines[i++]));
      blocks.push(
        <div key={k++} className="overflow-x-auto rounded-md border border-border">
          <table className="w-full text-left text-sm">
            <thead className="border-b border-border-strong text-xs text-muted"><tr>{head.map((c, j) => <th key={j} className="px-2 py-1.5 font-normal">{inline(c, onRef, activeRef)}</th>)}</tr></thead>
            <tbody>{rows.map((r, ri) => <tr key={ri} className="border-t border-border">{r.map((c, j) => <td key={j} className="px-2 py-1.5 align-top break-words">{inline(c, onRef, activeRef)}</td>)}</tr>)}</tbody>
          </table>
        </div>,
      );
      continue;
    }
    if (/^\s*>/.test(line)) {
      const quote: string[] = [];
      while (i < lines.length && /^\s*>/.test(lines[i])) quote.push(lines[i++].replace(/^\s*>\s?/, ''));
      blocks.push(<blockquote key={k++} className="border-l border-border-strong pl-3 text-muted whitespace-pre-wrap">{inline(quote.join('\n').trim(), onRef, activeRef)}</blockquote>);
      continue;
    }
    if (/^\s*([-*•]|\d+[.)])\s+/.test(line)) {
      const ordered = /^\s*\d+[.)]\s+/.test(line);
      const items: string[] = [];
      while (i < lines.length && /^\s*([-*•]|\d+[.)])\s+/.test(lines[i])) {
        items.push(lines[i].replace(/^\s*([-*•]|\d+[.)])\s+/, ''));
        i++;
      }
      const Tag = ordered ? 'ol' : 'ul';
      blocks.push(<Tag key={k++} className={`${ordered ? 'list-decimal' : 'list-disc'} pl-5 space-y-0.5 [overflow-wrap:anywhere]`}>{items.map((it, j) => <li key={j}>{inline(it, onRef, activeRef)}</li>)}</Tag>);
      continue;
    }
    if (line.trim() === '') {
      i++;
      continue;
    }
    const para: string[] = [];
    while (i < lines.length && lines[i].trim() !== '' && !/^\s*>/.test(lines[i]) && !/^(#{1,4})\s+/.test(lines[i]) && !/^\s*([-*•]|\d+[.)])\s+/.test(lines[i]) && !lines[i].trim().startsWith('```') && !/^\s*\|.*\|\s*$/.test(lines[i])) {
      para.push(lines[i++]);
    }
    if (para.length === 0) {
      blocks.push(<p key={k++}>{inline(line, onRef, activeRef)}</p>);
      i++;
      continue;
    }
    blocks.push(<p key={k++} className="whitespace-pre-wrap">{inline(para.join('\n'), onRef, activeRef)}</p>);
  }
  return <div className="space-y-2 text-sm leading-relaxed" data-testid="chat-markdown">{blocks}</div>;
}
