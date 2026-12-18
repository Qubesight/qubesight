// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React from 'react';
import { fmtCount, fmtCountExact } from '@/lib/format';

/**
 * A count on a dashboard card in compact form ("1,2 Mn"); the exact number is the hover text and is what a screen reader reads.
 * Below 10.000 it is the exact number and nothing is added. `approx` puts an approximately-equal sign in front (windows served from a summary).
 */
export default function Num({ value, approx = false, className }: { value?: number | null; approx?: boolean; className?: string }) {
  const exact = fmtCountExact(value);
  const text = `${approx ? '≈ ' : ''}${fmtCount(value)}`;
  if (!exact) return <span className={className}>{text}</span>;
  const full = `${approx ? '≈ ' : ''}${exact}`;
  // `relative`: the sr-only text is absolutely positioned; without a positioned parent it escapes the card's clipping/scroll box and, when the number sits
  // in the hidden part of a scrolling card, stretches the scroller of the whole tab (R9-N3).
  return (
    <span className={`relative ${className ?? ''}`} title={full}>
      <span aria-hidden="true">{text}</span>
      <span className="sr-only">{full}</span>
    </span>
  );
}
