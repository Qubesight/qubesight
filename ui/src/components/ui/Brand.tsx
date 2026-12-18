// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import React, { useId } from 'react';

/**
 * QubeSight brand mark (the cube with one lit cell) and wordmark. Dark theme: the brand's original tones (light indigo #a5b4fc, as on qubesight.io).
 * Light theme: a darker indigo scale so the mark and the wordmark read on a white background (tokens --qs-mark-* / --qs-wordmark-sight in globals.css;
 * wordmark #4338ca on white is 8.6:1, WCAG AA needs 4.5:1). "Qube" takes the text colour.
 */
export function BrandMark({ className = 'h-6 w-6' }: { className?: string }) {
  const id = `qs${useId().replace(/:/g, '')}`;
  return (
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="8 4 104 112" className={`shrink-0 ${className}`} aria-hidden="true" data-testid="brand-mark">
      <defs>
        <linearGradient id={`${id}-top`} x1="0" y1="0" x2="1" y2="1"><stop offset="0" style={{ stopColor: 'var(--qs-mark-top-a)' }} /><stop offset="1" style={{ stopColor: 'var(--qs-mark-top-b)' }} /></linearGradient>
        <linearGradient id={`${id}-left`} x1="0" y1="0" x2="0" y2="1"><stop offset="0" style={{ stopColor: 'var(--qs-mark-left-a)' }} /><stop offset="1" style={{ stopColor: 'var(--qs-mark-left-b)' }} /></linearGradient>
        <linearGradient id={`${id}-right`} x1="0" y1="0" x2="0" y2="1"><stop offset="0" style={{ stopColor: 'var(--qs-mark-right-a)' }} /><stop offset="1" style={{ stopColor: 'var(--qs-mark-right-b)' }} /></linearGradient>
        <linearGradient id={`${id}-sight`} x1="0" y1="0" x2="1" y2="1"><stop offset="0" style={{ stopColor: 'var(--qs-mark-sight-a)' }} /><stop offset="1" style={{ stopColor: 'var(--qs-mark-sight-b)' }} /></linearGradient>
      </defs>
      <g>
        <polygon points="17.97,34.00 29.98,27.07 41.99,34.00 29.98,40.93" fill={`url(#${id}-top)`} />
        <polygon points="32.98,42.67 44.99,35.73 57.00,42.67 44.99,49.60" fill={`url(#${id}-top)`} />
        <polygon points="47.99,51.33 60.00,44.40 72.01,51.33 60.00,58.27" fill={`url(#${id}-top)`} />
        <polygon points="32.98,25.33 44.99,18.40 57.00,25.33 44.99,32.27" fill={`url(#${id}-top)`} />
        <polygon points="47.99,34.00 60.00,27.07 72.01,34.00 60.00,40.93" fill={`url(#${id}-top)`} />
        <polygon points="63.00,42.67 75.01,35.73 87.02,42.67 75.01,49.60" fill={`url(#${id}-top)`} />
        <polygon points="47.99,16.67 60.00,9.73 72.01,16.67 60.00,23.60" fill={`url(#${id}-top)`} />
        <polygon points="63.00,25.33 75.01,18.40 87.02,25.33 75.01,32.27" fill={`url(#${id}-top)`} />
        <polygon points="78.01,34.00 90.02,27.07 102.03,34.00 90.02,40.93" fill={`url(#${id}-top)`} />
        <polygon points="16.47,36.60 28.48,43.53 28.48,57.40 16.47,50.47" fill={`url(#${id}-left)`} />
        <polygon points="16.47,53.93 28.48,60.87 28.48,74.73 16.47,67.80" fill={`url(#${id}-left)`} />
        <polygon points="16.47,71.27 28.48,78.20 28.48,92.07 16.47,85.13" fill={`url(#${id}-left)`} />
        <polygon points="31.48,45.27 43.49,52.20 43.49,66.07 31.48,59.13" fill={`url(#${id}-left)`} />
        <polygon points="31.48,62.60 43.49,69.53 43.49,83.40 31.48,76.47" fill={`url(#${id}-left)`} />
        <polygon points="31.48,79.93 43.49,86.87 43.49,100.73 31.48,93.80" fill={`url(#${id}-left)`} />
        <polygon points="46.49,53.93 58.50,60.87 58.50,74.73 46.49,67.80" fill={`url(#${id}-left)`} />
        <polygon points="46.49,71.27 58.50,78.20 58.50,92.07 46.49,85.13" fill={`url(#${id}-left)`} />
        <polygon points="46.49,88.60 58.50,95.53 58.50,109.40 46.49,102.47" fill={`url(#${id}-left)`} />
        <polygon points="61.50,60.87 73.51,53.93 73.51,67.80 61.50,74.73" fill={`url(#${id}-right)`} />
        <polygon points="61.50,78.20 73.51,71.27 73.51,85.13 61.50,92.07" fill={`url(#${id}-right)`} />
        <polygon points="61.50,95.53 73.51,88.60 73.51,102.47 61.50,109.40" fill={`url(#${id}-right)`} />
        <polygon points="76.51,52.20 88.52,45.27 88.52,59.13 76.51,66.07" fill={`url(#${id}-right)`} />
        <polygon points="76.51,69.53 88.52,62.60 88.52,76.47 76.51,83.40" fill={`url(#${id}-sight)`} />
        <polygon points="76.51,86.87 88.52,79.93 88.52,93.80 76.51,100.73" fill={`url(#${id}-right)`} />
        <polygon points="91.52,43.53 103.53,36.60 103.53,50.47 91.52,57.40" fill={`url(#${id}-right)`} />
        <polygon points="91.52,60.87 103.53,53.93 103.53,67.80 91.52,74.73" fill={`url(#${id}-right)`} />
        <polygon points="91.52,78.20 103.53,71.27 103.53,85.13 91.52,92.07" fill={`url(#${id}-right)`} />
      </g>
    </svg>
  );
}

// The product name is not translated.
const BRAND = ['Qube', 'Sight'] as const;

export function BrandWordmark({ className = '' }: { className?: string }) {
  return (
    <span className={`whitespace-nowrap font-semibold tracking-tight text-foreground ${className}`} data-testid="brand-wordmark">
      {BRAND[0]}<span className="text-[color:var(--qs-wordmark-sight)]">{BRAND[1]}</span>
    </span>
  );
}
