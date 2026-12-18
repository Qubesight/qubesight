// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { replaceUrl } from '@/lib/urlState';
import React, { useCallback } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';

/**
 * Sub-menu (one-click principle): splits a long tab into sub-tabs instead of scrolling. A second-level pill-shaped strip right below
 * the page tab. The selected sub-tab is kept in the address as `?sub=`; a shared link opens the same sub-tab, and when the top tab changes
 * (page tab `?tab=` changes) the sub-tab falls back to the first one by itself (since it is not among that tab's ids).
 */
export interface SubTabDef {
  id: string;
  label: React.ReactNode;
  /** Count badge or status marker (e.g. number of problem items). */
  badge?: React.ReactNode;
  hidden?: boolean;
}

export function useSubTab(ids: string[], fallback?: string, param = 'sub'): [string, (id: string) => void] {
  const sp = useSearchParams();
  const router = useRouter();
  const pathname = usePathname();
  const raw = sp.get(param) || '';
  const active = ids.includes(raw) ? raw : fallback && ids.includes(fallback) ? fallback : ids[0] || '';
  const set = useCallback(
    (id: string) => {
      const p = new URLSearchParams(sp.toString());
      if (id === ids[0]) p.delete(param);
      else p.set(param, id);
      const q = p.toString();
      replaceUrl(q ? `${pathname}?${q}` : pathname);
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [sp, pathname, router, param, ids.join('|')],
  );
  return [active, set];
}

export function SubTabs({
  tabs,
  active,
  onTab,
  right,
  className = '',
  testId = 'subtabs',
}: {
  tabs: SubTabDef[];
  active: string;
  onTab: (id: string) => void;
  /** Actions at the right of the strip (e.g. refresh, filter). */
  right?: React.ReactNode;
  className?: string;
  testId?: string;
}) {
  return (
    <div className={`flex items-center gap-2 flex-wrap shrink-0 ${className}`} data-testid={testId}>
      <div className="inline-flex items-center gap-1 overflow-x-auto" role="tablist" aria-orientation="horizontal">
        {tabs
          .filter((x) => !x.hidden)
          .map((x) => {
            const on = x.id === active;
            return (
              <button
                key={x.id}
                type="button"
                role="tab"
                aria-selected={on}
                data-testid={`subtab-${x.id}`}
                onClick={() => onTab(x.id)}
                className={`inline-flex items-center gap-1.5 h-7 px-2.5 rounded-md text-sm whitespace-nowrap cursor-pointer transition-colors ${
                  on ? 'bg-surface-2 text-foreground font-medium' : 'text-muted hover:text-foreground'
                }`}
              >
                {x.label}
                {x.badge != null && x.badge !== false && <span className="text-xs tabular-nums text-muted">{x.badge}</span>}
              </button>
            );
          })}
      </div>
      {right && <div className="ml-auto flex items-center gap-2">{right}</div>}
    </div>
  );
}
