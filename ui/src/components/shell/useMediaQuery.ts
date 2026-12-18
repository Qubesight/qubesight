// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useEffect, useState } from 'react';

/**
 * Current result of a CSS media query. On first paint (and on the server) it returns `initial`, and in the browser switches to the real value immediately,
 * so there is no hydration mismatch. Use only where JS has to decide (layout differences are solved with Tailwind modifiers).
 */
export function useMediaQuery(query: string, initial = false): boolean {
  const [matches, setMatches] = useState(initial);
  useEffect(() => {
    if (typeof window === 'undefined' || typeof window.matchMedia !== 'function') return undefined;
    const mq = window.matchMedia(query);
    const update = () => setMatches(mq.matches);
    update();
    mq.addEventListener('change', update);
    return () => mq.removeEventListener('change', update);
  }, [query]);
  return matches;
}

/** Smallest width at which the sidebar stays fixed (Tailwind `lg`); below it a drawer is used. */
export const DESKTOP_NAV_QUERY = '(min-width: 1024px)';
