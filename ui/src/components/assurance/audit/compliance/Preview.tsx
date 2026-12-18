// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Page-by-page preview: the SVG twin of the page model the server draws the PDF from (A4 portrait, 595x842 pt). Same pages, text and numbers as the PDF
// (the model is built from the same result JSON with the same layout function); the font is the browser's, so glyph widths may differ slightly.

import React, { useEffect, useState } from 'react';
import { ChevronLeft, ChevronRight } from 'lucide-react';
import { useI18n } from '@/i18n';
import { Btn } from '../../shared';
import type { PageOp, PagesDoc } from './types';

const rgb = (c: [number, number, number]) => `rgb(${Math.round(c[0] * 255)},${Math.round(c[1] * 255)},${Math.round(c[2] * 255)})`;

function Ops({ ops }: { ops: PageOp[] }) {
  return (
    <>
      {ops.map((o, i) => {
        if (o.t === 'r') return <rect key={i} x={o.x} y={o.y} width={o.w} height={o.h} fill={rgb(o.c)} />;
        if (o.t === 'l') return <line key={i} x1={o.x} y1={o.y} x2={o.x2} y2={o.y2} stroke={rgb(o.c)} strokeWidth={o.lw || 0.6} />;
        return (
          <text key={i} x={o.x} y={o.y} fontSize={o.sz} fontWeight={o.b ? 700 : 400} fill={rgb(o.c)} textAnchor={o.al === 'r' ? 'end' : 'start'} fontFamily="'Segoe UI', Helvetica, Arial, sans-serif">
            {o.s}
          </text>
        );
      })}
    </>
  );
}

export default function Preview({ pages, runId }: { pages: PagesDoc; runId: number }) {
  const { t } = useI18n();
  const [i, setI] = useState(0);
  const n = pages.doc.pages.length;
  useEffect(() => setI(0), [runId]);
  const go = (d: number) => setI((x) => Math.min(n - 1, Math.max(0, x + d)));
  const page = pages.doc.pages[Math.min(i, n - 1)];
  return (
    <div className="flex h-full min-h-0 flex-col gap-2" data-testid="compliance-preview">
      <div
        className="min-h-0 flex-1 overflow-hidden rounded-lg border border-border bg-surface-2/50 p-2 flex items-center justify-center"
        tabIndex={0}
        onKeyDown={(e) => {
          if (e.key === 'ArrowRight') go(1);
          if (e.key === 'ArrowLeft') go(-1);
        }}
        aria-label={t('compliance.preview.aria')}
      >
        <svg viewBox={`0 0 ${pages.width} ${pages.height}`} className="h-full max-h-full w-auto max-w-full bg-white" role="img" aria-label={t('compliance.preview.page', { n: i + 1, total: n })} data-testid="compliance-preview-page">
          <Ops ops={page.ops} />
        </svg>
      </div>
      <div className="flex shrink-0 items-center justify-between gap-2 text-xs text-muted">
        <Btn size="sm" onClick={() => go(-1)} disabled={i === 0} title={t('compliance.preview.prev')}>
          <ChevronLeft className="h-3.5 w-3.5" />
        </Btn>
        <span data-testid="compliance-preview-count">{t('compliance.preview.page', { n: i + 1, total: n })}</span>
        <Btn size="sm" onClick={() => go(1)} disabled={i >= n - 1} title={t('compliance.preview.next')}>
          <ChevronRight className="h-3.5 w-3.5" />
        </Btn>
      </div>
    </div>
  );
}
