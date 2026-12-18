// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtTime } from '@/lib/format';
import { tokenizeSummary, type Part, type PartTone } from '@/lib/summaryHighlight';

const LEAD_TONE: Record<PartTone, string> = { danger: 'text-danger', warning: 'text-warning', success: 'text-success' };
const BADGE_TONE = { danger: 'danger', warning: 'warn', success: 'ok' } as const;

function PartView({ part }: { part: Part }) {
  switch (part.kind) {
    case 'lead':
      return <span className={`font-semibold ${part.tone ? LEAD_TONE[part.tone] : 'text-foreground'}`}>{part.text}</span>;
    case 'number':
      return <span className="font-semibold tabular-nums text-foreground">{part.text}</span>;
    case 'time':
      return <span className="font-semibold text-foreground" title={part.text}>{fmtTime(part.text)}</span>;
    case 'state':
      return <StatusBadge tone={BADGE_TONE[part.tone ?? 'warning']} label={part.text.slice(1, -1)} dot={false} className="align-baseline" />;
    case 'id':
    case 'source':
      return <span className="font-mono text-primary">{part.text}</span>;
    case 'entity':
      return <span className="font-semibold text-foreground">{part.text}</span>;
    default:
      return <>{part.text}</>;
  }
}

/** The briefing summary, one sentence per line, with numbers, times, states, identifiers and names styled (text only; no markup is built from the summary). */
export default function HighlightedSummary({ text, entities, leadTone, testId = 'briefing-summary' }: { text: string; entities?: readonly string[]; leadTone?: PartTone; testId?: string }) {
  const sentences = tokenizeSummary(text, { entities, leadTone });
  return (
    <div className="space-y-1 text-sm leading-relaxed text-foreground" data-testid={testId}>
      {sentences.map((parts, i) => (
        <p key={i}>
          {parts.map((p, j) => <PartView key={j} part={p} />)}
        </p>
      ))}
    </div>
  );
}
