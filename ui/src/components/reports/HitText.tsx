// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Renders text with the search / contains-filter hits wrapped in <mark> (plain text children only: HTML-like content stays escaped by React,
// copy-paste of the cell gives the plain text). No layout shift: a mark only adds a background colour.
import React from 'react';
import { highlightCell, type HighlightSpec } from './searchHighlight';

const TONE = {
  search: 'rounded-sm bg-warning/30 text-foreground',
  filter: 'rounded-sm bg-info/20 text-foreground',
} as const;

export function HitText({ text, col, spec }: { text: string; col: string; spec: HighlightSpec | null | undefined }) {
  const segs = React.useMemo(() => highlightCell(spec ?? null, col, text), [spec, col, text]);
  if (!segs) return <>{text}</>;
  return (
    <>
      {segs.map((s, i) => s.hit
        ? <mark key={i} className={TONE[s.tone ?? 'search']} data-testid="report-hit" data-tone={s.tone}>{s.text}</mark>
        : <React.Fragment key={i}>{s.text}</React.Fragment>)}
    </>
  );
}
