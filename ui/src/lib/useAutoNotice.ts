// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Auto-dismissing notice state. Each new notice cancels the previous timer, so an old notice's
// timer does not close the new one early. The timer is cleared when the component unmounts.

import { useCallback, useEffect, useRef, useState } from 'react';

export function useAutoNotice<T>(defaultMs?: number): [T | null, (next: T | null, ms?: number) => void] {
  const [notice, setNoticeState] = useState<T | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);

  const setNotice = useCallback(
    (next: T | null, ms: number | undefined = defaultMs) => {
      if (timer.current) {
        clearTimeout(timer.current);
        timer.current = null;
      }
      setNoticeState(next);
      if (next !== null && ms && ms > 0) {
        timer.current = setTimeout(() => {
          timer.current = null;
          setNoticeState(null);
        }, ms);
      }
    },
    [defaultMs],
  );

  useEffect(
    () => () => {
      if (timer.current) clearTimeout(timer.current);
    },
    [],
  );

  return [notice, setNotice];
}
