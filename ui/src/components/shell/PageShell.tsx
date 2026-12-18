// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Page skeleton and tabs: header (icon, name, description, actions), tab bar and a scrollable content area.
// Assurance Center, dashboards and all "hub" pages use the same skeleton; tab state is kept in the URL's ?tab= value.

import React, { Suspense, useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ChevronDown } from 'lucide-react';
import { useI18n } from '@/i18n';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import { splitSubtitle } from '@/lib/subtitle';

export interface TabDef {
  id: string;
  label: string;
  hidden?: boolean;
  /** Tabs in the same group sit side by side; a thin divider is drawn when the group changes. */
  group?: string;
  /** Moves under the "More" menu when the strip has more than MAX_TABS visible tabs (least used tabs, e.g. configuration). */
  more?: boolean;
}

/** Most tabs shown in one row; beyond this, tabs marked `more` go into the "More" menu at the end of the strip. */
export const MAX_TABS = 7;

/**
 * Old ids of removed/moved tabs: old id -> target. The target is either a tab on the same page ('users'), with an optional extra
 * parameter ('directory?src=sso'), or another page ('/guardium?tab=accounts'). Old links keep working this way.
 */
export type TabAliases = Readonly<Record<string, string>>;

/**
 * Full address of an alias target: current query parameters are kept, the old 'tab' is dropped; the target's own parameters (including the tab) win.
 */
export function tabAliasHref(pathname: string, current: URLSearchParams, alias: string): string {
  const cross = alias.startsWith('/');
  const qi = alias.indexOf('?');
  const head = qi < 0 ? alias : alias.slice(0, qi);
  const p = new URLSearchParams(current.toString());
  p.delete('tab');
  if (!cross) p.set('tab', head);
  new URLSearchParams(qi < 0 ? '' : alias.slice(qi + 1)).forEach((v, k) => p.set(k, v));
  const q = p.toString();
  return `${cross ? head : pathname}${q ? `?${q}` : ''}`;
}

/** Tab state that keeps the URL's ?tab= value in sync. Old tab ids (aliases) are redirected to their new places. */
export function useTab(tabs: TabDef[], fallback?: string, aliases?: TabAliases): [string, (id: string) => void] {
  const router = useRouter();
  const pathname = usePathname();
  const sp = useSearchParams();
  const visible = tabs.filter((x) => !x.hidden);
  const requested = sp.get('tab') || '';
  const alias = (requested && aliases && Object.prototype.hasOwnProperty.call(aliases, requested) && aliases[requested]) || '';
  const cross = alias.startsWith('/');
  const wanted = alias && !cross ? alias.split('?')[0] : requested;
  // A tab moved to another page: no tab is opened until the redirect finishes (so the first tab's data is not loaded in vain).
  const active = cross ? '' : visible.find((x) => x.id === wanted)?.id || fallback || visible[0]?.id || '';
  useEffect(() => {
    if (alias) router.replace(tabAliasHref(pathname, new URLSearchParams(sp.toString()), alias));
  }, [alias, pathname, router, sp]);
  const set = useCallback(
    (id: string) => {
      const p = new URLSearchParams(sp.toString());
      // When the top tab changes, that tab's sub-tab (?sub=, SubTabs) is not carried over: the new tab opens with its own first sub-tab.
      if (p.get('tab') !== id) p.delete('sub');
      p.set('tab', id);
      // A tab change does not go to the server: Next's history integration (replaceState) updates useSearchParams immediately, so the tab opens in the same frame.
      const href = `${pathname}?${p.toString()}`;
      if (typeof window !== 'undefined') window.history.replaceState(null, '', href);
      else router.replace(href);
    },
    [pathname, router, sp],
  );
  return [active, set];
}

const TAB_CLS = (on: boolean) =>
  `px-3 py-2 text-sm font-medium border-b-2 whitespace-nowrap cursor-pointer transition-colors ${on ? 'border-primary text-foreground' : 'border-transparent text-muted hover:text-foreground'}`;

/**
 * "More" tab: a menu of the overflow tabs. While one of them is active the button carries its name and the selected style, so the user
 * always sees where they are. The menu is drawn in a portal because the strip scrolls horizontally and would clip it.
 */
function MoreTabs({ tabs, active, onTab }: { tabs: TabDef[]; active?: string; onTab?: (id: string) => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const current = tabs.find((x) => x.id === active);
  useLayoutEffect(() => {
    if (!open || !btn.current) return;
    const r = btn.current.getBoundingClientRect();
    setPos({ top: r.bottom + 2, left: Math.max(8, Math.min(r.left, window.innerWidth - 240)) });
  }, [open]);
  useEffect(() => {
    if (!open) return undefined;
    menu.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus();
    const onDown = (e: MouseEvent) => {
      if (!menu.current?.contains(e.target as Node) && !btn.current?.contains(e.target as Node)) setOpen(false);
    };
    const onScroll = () => setOpen(false);
    document.addEventListener('mousedown', onDown);
    window.addEventListener('resize', onScroll);
    return () => {
      document.removeEventListener('mousedown', onDown);
      window.removeEventListener('resize', onScroll);
    };
  }, [open]);
  const onMenuKey = (e: React.KeyboardEvent) => {
    const list = [...(menu.current?.querySelectorAll<HTMLElement>('[role="menuitem"]') ?? [])];
    const i = list.indexOf(document.activeElement as HTMLElement);
    if (e.key === 'ArrowDown') list[(i + 1) % list.length]?.focus();
    else if (e.key === 'ArrowUp') list[(i - 1 + list.length) % list.length]?.focus();
    else if (e.key === 'Escape') {
      setOpen(false);
      btn.current?.focus();
    } else if (e.key === 'Tab') {
      // Back on the button first, so Tab moves on from there and not from the menu drawn at the end of the page.
      setOpen(false);
      btn.current?.focus();
    }
    else return;
    if (e.key !== 'Tab') e.preventDefault();
  };
  return (
    <>
      <button
        ref={btn}
        type="button"
        role="tab"
        aria-selected={!!current}
        aria-haspopup="menu"
        aria-expanded={open}
        data-testid="tab-more"
        onClick={() => setOpen((o) => !o)}
        onKeyDown={(e) => {
          if (e.key === 'ArrowDown' && !open) {
            e.preventDefault();
            setOpen(true);
          }
        }}
        className={`inline-flex items-center gap-1 ${TAB_CLS(!!current)}`}
      >
        {current ? current.label : t('miscUi.tabs.more')}
        <ChevronDown className="h-3.5 w-3.5" aria-hidden="true" />
      </button>
      {open &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            ref={menu}
            role="menu"
            aria-label={t('miscUi.tabs.more')}
            onKeyDown={onMenuKey}
            style={{ position: 'fixed', top: pos?.top ?? -9999, left: pos?.left ?? -9999, minWidth: 200 }}
            className="z-popover overflow-hidden rounded-md border border-border bg-surface py-1 shadow-overlay"
          >
            {tabs.map((x) => (
              <button
                key={x.id}
                type="button"
                role="menuitem"
                tabIndex={-1}
                aria-current={x.id === active ? 'page' : undefined}
                data-testid={`tab-${x.id}`}
                onClick={() => {
                  setOpen(false);
                  onTab?.(x.id);
                }}
                className={`flex h-8 w-full cursor-pointer items-center px-3 text-left text-sm outline-none hover:bg-surface-2 focus:bg-surface-2 ${x.id === active ? 'font-medium text-foreground' : 'text-foreground'}`}
              >
                {x.label}
              </button>
            ))}
          </div>,
          document.body,
        )}
    </>
  );
}

/** Tab buttons (the strip under the header block or in the thin bar). Beyond MAX_TABS visible tabs, tabs marked `more` move into "More". */
export function TabStrip({ tabs, active, onTab, className = '' }: { tabs: TabDef[]; active?: string; onTab?: (id: string) => void; className?: string }) {
  const stripRef = React.useRef<HTMLDivElement>(null);
  // On strips wider than the screen (e.g. Guardium) the active tab is scrolled into view; otherwise a tab opened by URL stays hidden on the right.
  useEffect(() => {
    const el = stripRef.current?.querySelector<HTMLElement>('[role="tab"][aria-selected="true"]');
    el?.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  }, [active]);
  const visible = tabs.filter((x) => !x.hidden);
  const overflow = visible.length > MAX_TABS ? visible.filter((x) => x.more) : [];
  const main = overflow.length ? visible.filter((x) => !x.more) : visible;
  return (
    <div ref={stripRef} className={`flex gap-1 overflow-x-auto ${className}`} role="tablist">
      {main.map((x, i, list) => (
        <React.Fragment key={x.id}>
          {i > 0 && x.group !== list[i - 1].group && <span aria-hidden className="mx-1.5 self-center h-4 w-px bg-border shrink-0" />}
          <button type="button" role="tab" aria-selected={active === x.id} data-testid={`tab-${x.id}`} onClick={() => onTab?.(x.id)} className={TAB_CLS(active === x.id)}>
            {x.label}
          </button>
        </React.Fragment>
      ))}
      {overflow.length > 0 && <MoreTabs tabs={overflow} active={active} onTab={onTab} />}
    </div>
  );
}

/**
 * Page header: icon box, title, one-line description, actions on the right and the tab strip below. PageShell and hub pages
 * (HubShell) use the same header, so the title appears once on every page in the same layout.
 */
export function PageHeader({
  title,
  subtitle,
  info,
  guide,
  subtitleOnce,
  tabs,
  active,
  onTab,
  actions,
  testId,
}: {
  /** Accepted for compatibility with old callers; the header icon is not drawn (design language 4). */
  icon?: React.ElementType;
  title: string;
  /** At most one line (<= 90 characters); longer plain text is truncated and the full text moves to the header's InfoHint. */
  subtitle?: React.ReactNode;
  /** The (i) explanation next to the title (+ optional guide path). */
  info?: React.ReactNode;
  guide?: string;
  /**
   * The hub subtitle is shown once: it stays as a line only on the first tab; on the other tabs the same text moves to the header's InfoHint
   * (so the same sentence does not repeat on every tab). No effect if there are no tabs.
   */
  subtitleOnce?: boolean;
  tabs?: TabDef[];
  active?: string;
  onTab?: (id: string) => void;
  actions?: React.ReactNode;
  testId?: string;
}) {
  const first = tabs?.find((x) => !x.hidden)?.id;
  const repeat = subtitleOnce && !!first && !!active && active !== first && subtitle != null;
  const sub = repeat ? { line: undefined, hint: info ?? subtitle } : splitSubtitle(subtitle, info);
  return (
    <div className="px-6 pt-4 pb-0 border-b border-border shrink-0" data-testid={testId}>
      <div className="flex items-center justify-between gap-3 flex-wrap pb-2">
        <div className="flex items-center gap-3 min-w-0">
          <div className="min-w-0">
            <div className="flex min-w-0 items-center gap-1.5">
              <h1 className="text-title font-semibold text-foreground truncate">{title}</h1>
              {sub.hint && <InfoHint text={sub.hint} guide={guide} side="bottom" />}
            </div>
            {sub.line && <p className={`text-xs text-muted ${typeof sub.line === 'string' && sub.hint ? 'truncate' : ''}`}>{sub.line}</p>}
            {/* The subtitle moved to the (i) on this tab: its line keeps its height so the tab row does not jump between tabs. */}
            {repeat && <p className="h-4" aria-hidden="true" />}
          </div>
        </div>
        {actions && <div className="flex items-center gap-2 flex-wrap min-w-0 max-w-full">{actions}</div>}
      </div>
      {tabs && tabs.length > 0 && <TabStrip tabs={tabs} active={active} onTab={onTab} className="-mb-px" />}
    </div>
  );
}

export function PageShell({
  title,
  subtitle,
  info,
  guide,
  subtitleOnce,
  tabs,
  active,
  onTab,
  actions,
  children,
  fit = false,
  fill = false,
}: {
  icon?: React.ElementType;
  title: string;
  subtitle?: React.ReactNode;
  info?: React.ReactNode;
  guide?: string;
  subtitleOnce?: boolean;
  tabs?: TabDef[];
  active?: string;
  onTab?: (id: string) => void;
  actions?: React.ReactNode;
  children: React.ReactNode;
  /**
   * Fit to screen (one-click principle): on a wide/tall screen (Tailwind `fit:`) the content area does not scroll and children share the remaining
   * height in a vertical flex box (`fit:flex-1 fit:min-h-0`). On a small screen the normal flow and scrolling remain.
   */
  fit?: boolean;
  /** Single-screen layout (Activity Summary): the content area fills the height; a child flexes with `flex-1 min-h-*` and scrolls below the minimum height on a small screen. */
  fill?: boolean;
}) {
  return (
    <div className="flex-1 flex flex-col h-screen max-h-screen overflow-hidden bg-background">
      <PageHeader title={title} subtitle={subtitle} info={info} guide={guide} subtitleOnce={subtitleOnce} tabs={tabs} active={active} onTab={onTab} actions={actions} />
      <div
        className={`flex-1 overflow-y-auto custom-scrollbar px-6 py-5 ${fill ? 'flex flex-col' : 'space-y-4'} ${fit ? 'fit:flex fit:flex-col fit:space-y-0 fit:gap-3 fit:px-6 fit:py-4' : ''}`}
        data-fit={fit ? '1' : undefined}
      >
        {children}
      </div>
    </div>
  );
}

/** Suspense wrapper for pages that use useSearchParams. */
export function WithSuspense({ children }: { children: React.ReactNode }) {
  return <Suspense fallback={<SkeletonPanel className="py-2" testId="tab-loading" />}>{children}</Suspense>;
}
