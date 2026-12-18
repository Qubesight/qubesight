// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Numbered steps: a short single line per step (<= 70 characters), an optional status marker, an InfoHint for the step's detail and a free slot
// for a value to copy (CopyField). The empty state of setup/integration screens is also this component (docs/ux/EXPLANATION_COMPONENTS.md).

import React from 'react';
import { Check, TriangleAlert } from 'lucide-react';
import InfoHint from './InfoHint';

export interface StepDef {
  id: string;
  /** A single short line. */
  title: React.ReactNode;
  /** Detail: the step's InfoHint. */
  info?: React.ReactNode;
  guide?: string;
  /** Marker coming from the live state; if not given only the number is shown. */
  status?: 'todo' | 'done' | 'attention';
  /** Value/command to copy (CopyField) or another control, below the step's line. */
  slot?: React.ReactNode;
}

export default function Stepper({ steps, className = '', testId = 'stepper' }: { steps: StepDef[]; className?: string; testId?: string }) {
  return (
    <ol className={`space-y-2 ${className}`} data-testid={testId}>
      {steps.map((s, i) => {
        const done = s.status === 'done';
        const warn = s.status === 'attention';
        return (
          <li key={s.id} className="flex items-start gap-2.5" data-step={s.id} data-status={s.status}>
            <span aria-hidden className={`mt-px flex h-5 w-5 shrink-0 items-center justify-center rounded-full border text-xs font-bold ${done ? 'border-success/40 bg-success/10 text-success' : warn ? 'border-warning/40 bg-warning/10 text-warning' : 'border-border bg-surface-2 text-muted'}`}>
              {done ? <Check className="h-3 w-3" /> : warn ? <TriangleAlert className="h-3 w-3" /> : i + 1}
            </span>
            <div className="min-w-0 flex-1 space-y-1">
              <p className="text-sm text-foreground">
                <span className="sr-only">{`${i + 1}. `}</span>
                {s.title}
                {s.info && <InfoHint text={s.info} guide={s.guide} side="top" className="ml-1" />}
              </p>
              {s.slot}
            </div>
          </li>
        );
      })}
    </ol>
  );
}
