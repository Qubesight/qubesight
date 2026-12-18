// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { useI18n } from '@/i18n';

// Busy indicator (inside a button/row): thin ring, takes the text color (currentColor); size comes from the Tailwind w-N/h-N class (same usage as
// lucide icons). Not used for panel loading (skeletons are used there); it only shows on the control itself that an action is in progress.
// The name is a leftover from the old 3D cube (39 call sites); with "reduce motion" it does not spin and stays a filled ring.

function sizeFromClass(className: string): number {
  const m = /(?:^|\s)(?:w|h|size)-(\d+(?:\.5)?)(?=\s|$)/.exec(className);
  return m ? parseFloat(m[1]) * 4 : 16;
}

export function CubeLoader({ className = '', label }: { className?: string; label?: string }) {
  const { t } = useI18n();
  const px = sizeFromClass(className);
  const cls = className.replace(/(?:^|\s)animate-spin(?=\s|$)/g, ' ').trim();
  return (
    <span
      className={`qs-ring-loader inline-block shrink-0 rounded-full ${cls}`}
      style={{ width: px, height: px, borderWidth: Math.max(1.5, px / 10) }}
      role="status"
      aria-label={label || t('common.loading')}
    />
  );
}
