// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import { ChevronDown, X } from 'lucide-react';
import { BrandMark, BrandWordmark } from '@/components/ui/Brand';
import { Skeleton } from '@/components/ui/Skeleton';
import Notice from '@/components/ui/Notice';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import { useAccess } from '@/components/shell/useAccess';
import { DESKTOP_NAV_QUERY, useMediaQuery } from '@/components/shell/useMediaQuery';
import { leafActive, visibleNav, type NavGroup, type NavLeaf } from '@/lib/nav';
import { tabbables } from '@/components/ui/useModalFocus';
import { useDecisionCounts } from '@/lib/useDecisionCounts';

// Collapsed groups are stored per browser (the open/folded state of the menu itself lives in AppShell: the header button changes it).
const CLOSED_GROUPS_KEY = 'qubesight-nav-closed-groups';

function readStored<T>(key: string, fallback: T, parse: (raw: string) => T): T {
  try {
    const raw = localStorage.getItem(key);
    return raw === null ? fallback : parse(raw);
  } catch {
    return fallback; // Storage may be unavailable.
  }
}

/**
 * Side menu under the application header: group -> page hierarchy; the content comes from lib/nav.ts.
 *
 * Desktop (>= lg): open (248 px) or folded to an icon rail (56 px) with the header's menu button; the rail shows its labels on hover or
 * keyboard focus. Each group is a row of its own (group icon, name, chevron) and its pages are listed under it, indented, text only;
 * pages of a group without a header (Assistant) are top-level rows with their own icon. The active page has a primary bar and a neutral
 * tint. The rail shows one icon per top-level row, so nothing moves while it widens. Narrow screens get a drawer that slides in from the
 * left (Esc, the overlay or a link closes it).
 *
 * Search, alerts, Help and the account live in the header (components/shell/AppHeader.tsx).
 */
export default function Sidebar({
  mobileOpen,
  onMobileClose,
  returnFocusRef,
  pinned,
}: {
  /** Desktop: the menu is kept open (true) or folded to the icon rail (false); changed with the header's menu button. */
  pinned: boolean;
  /** Whether the drawer is open on narrow screens (ignored on desktop). */
  mobileOpen: boolean;
  onMobileClose: () => void;
  /** Button that gets focus back when the drawer closes (the menu button of the top bar). */
  returnFocusRef?: React.RefObject<HTMLElement>;
}) {
  const routePath = usePathname();
  // Optimistic navigation: a clicked menu item is highlighted at once; the page catches up.
  const [pending, setPending] = useState<string | null>(null);
  useEffect(() => setPending(null), [routePath]);
  useEffect(() => {
    if (!pending) return undefined;
    const id = window.setTimeout(() => setPending(null), 4000);
    return () => window.clearTimeout(id);
  }, [pending]);
  const pathname = pending ?? routePath;
  const { t } = useI18n();
  const { capabilities, loading, error, refresh } = useCapabilities();
  const access = useAccess();
  const decisions = useDecisionCounts();
  const isDesktop = useMediaQuery(DESKTOP_NAV_QUERY, true);
  const drawer = !isDesktop;
  const drawerOpen = drawer && mobileOpen;
  const [hover, setHover] = useState(false);
  const [focusIn, setFocusIn] = useState(false);
  const hoverTimer = useRef<number | null>(null);
  // Labelled in the drawer; on desktop when pinned, hovered or while keyboard focus is inside.
  const expanded = drawer || pinned || hover || focusIn;
  const [closed, setClosed] = useState<string[]>([]); // collapsed group ids (applied only to the pinned menu)
  const asideRef = useRef<HTMLElement>(null);
  const closeRef = useRef(onMobileClose);
  closeRef.current = onMobileClose;

  useEffect(() => {
    setClosed(readStored(CLOSED_GROUPS_KEY, [] as string[], (v) => (JSON.parse(v) as unknown[]).filter((x): x is string => typeof x === 'string')));
  }, []);
  useEffect(() => () => { if (hoverTimer.current) window.clearTimeout(hoverTimer.current); }, []);

  const enter = () => {
    if (hoverTimer.current) window.clearTimeout(hoverTimer.current);
    hoverTimer.current = window.setTimeout(() => setHover(true), 120);
  };
  const leave = () => {
    if (hoverTimer.current) window.clearTimeout(hoverTimer.current);
    hoverTimer.current = window.setTimeout(() => setHover(false), 160);
  };

  // Open drawer: focus stays inside (Tab wraps), Esc closes it, the page behind does not scroll; on close focus returns to the menu button.
  useEffect(() => {
    if (!drawerOpen) return undefined;
    const aside = asideRef.current;
    const returnTo = returnFocusRef?.current; // the menu button is on screen while the drawer opens
    // Same list as the dialogs' focus trap (inputs such as the menu search included).
    const focusable = () => (aside ? tabbables(aside) : []);
    (aside?.querySelector<HTMLElement>('[data-drawer-close]') ?? aside)?.focus();
    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        // Esc in the menu search or the help menu is handled there first (it marks the event); the drawer closes on the next press.
        if (e.defaultPrevented) return;
        e.preventDefault();
        closeRef.current();
        return;
      }
      if (e.key !== 'Tab') return;
      const list = focusable();
      if (list.length === 0) return;
      const first = list[0];
      const last = list[list.length - 1];
      const active = document.activeElement;
      if (!aside?.contains(active) || (!e.shiftKey && active === last)) {
        e.preventDefault();
        first.focus();
      } else if (e.shiftKey && active === first) {
        e.preventDefault();
        last.focus();
      }
    };
    document.addEventListener('keydown', onKey);
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = 'hidden';
    return () => {
      document.removeEventListener('keydown', onKey);
      document.body.style.overflow = previousOverflow;
      returnTo?.focus();
    };
  }, [drawerOpen, returnFocusRef]);

  // A window that grows to desktop size (rotation, resize) closes an open drawer.
  useEffect(() => {
    if (isDesktop) closeRef.current();
  }, [isDesktop]);

  const groups = useMemo(() => visibleNav(access), [access]);
  // Until the capabilities arrive the menu would show only the items that need none (Settings); a skeleton keeps its shape meanwhile.
  const navPending = loading && !capabilities;
  const activeGroup = groups.find((g) => g.items.some((l) => leafActive(l, pathname)))?.id;

  // The group of the active page stays open even when it was collapsed before.
  useEffect(() => {
    if (activeGroup) setClosed((prev) => (prev.includes(activeGroup) ? prev.filter((id) => id !== activeGroup) : prev));
  }, [activeGroup]);

  const persistClosed = (next: string[]) => {
    setClosed(next);
    try { localStorage.setItem(CLOSED_GROUPS_KEY, JSON.stringify(next)); } catch { /* the in-memory state is enough */ }
  };
  const toggleGroup = (id: string) => persistClosed(closed.includes(id) ? closed.filter((x) => x !== id) : [...closed, id]);
  const leafTestId = (leaf: NavLeaf) => leaf.testId || `sidebar-nav-${leaf.id}`;

  // Page tabs are not menu items; they are found through the menu search.
  const go = (leaf: NavLeaf) => {
    setPending(leaf.href);
    onMobileClose();
  };

  // Top-level rows keep their icon in the 56 px icon column, so the rail and the open menu draw them in the same place. Row height follows the
  // viewport height: the whole menu fits without scrolling from 800 px up and gets roomier on taller screens.
  const labelCls = `min-w-0 flex-1 truncate whitespace-nowrap text-left ${expanded ? 'opacity-100' : 'opacity-0'}`;
  const rowH = 'h-8 [@media(max-height:860px)]:h-7 [@media(min-height:1000px)]:h-9';
  const rowBase = `relative flex ${rowH} w-full items-center gap-3 rounded-md pl-[10px] pr-2 text-sm transition-colors`;
  const quietRow = 'text-muted hover:bg-surface-2/60 hover:text-foreground';
  const activeBar = <span className="absolute inset-y-1 left-0 w-0.5 rounded-full bg-primary" aria-hidden="true" />;

  // Top-level page (group without a header): icon + name.
  const topLink = (leaf: NavLeaf) => {
    const Icon = leaf.icon;
    const active = leafActive(leaf, pathname);
    // Decision Center: the number of things waiting for a person (a pill in the open menu, a dot on the rail icon).
    const badge = leaf.id === 'decisions' ? decisions.total : 0;
    return (
      <Link key={leaf.id} href={leaf.href} prefetch onClick={() => go(leaf)} title={badge > 0 ? `${t(leaf.labelKey)} (${t('decisions.menuBadge', { n: badge })})` : t(leaf.labelKey)} data-testid={leafTestId(leaf)} aria-current={active ? 'page' : undefined} className={`${rowBase} font-medium ${active ? 'bg-surface-2 text-foreground' : quietRow}`}>
        {active && activeBar}
        <span className="relative shrink-0">
          <Icon className={`h-[18px] w-[18px] ${active ? 'text-primary' : ''}`} />
          {badge > 0 && !expanded && <span className="absolute -right-0.5 -top-0.5 h-2 w-2 rounded-full bg-primary" data-testid="sidebar-decisions-dot" aria-hidden="true" />}
        </span>
        <span className={labelCls}>{t(leaf.labelKey)}</span>
        {badge > 0 && expanded && (
          <span className="inline-flex h-5 min-w-5 shrink-0 items-center justify-center rounded-full bg-primary/15 px-1.5 text-xs font-semibold tabular-nums text-primary" data-testid="sidebar-decisions-count" title={t('decisions.menuBadge', { n: badge })}>
            {badge}
          </span>
        )}
      </Link>
    );
  };

  // Page inside a group: text only, indented under the group name.
  const childLink = (leaf: NavLeaf) => {
    const active = leafActive(leaf, pathname);
    return (
      <Link key={leaf.id} href={leaf.href} prefetch onClick={() => go(leaf)} title={t(leaf.labelKey)} data-testid={leafTestId(leaf)} aria-current={active ? 'page' : undefined} className={`relative flex ${rowH} items-center rounded-md pl-10 pr-2 text-sm transition-colors ${active ? 'bg-surface-2 font-medium text-foreground' : quietRow}`}>
        {active && activeBar}
        <span className="min-w-0 flex-1 truncate whitespace-nowrap">{t(leaf.labelKey)}</span>
      </Link>
    );
  };

  const groupBlock = (group: NavGroup, index: number) => {
    const hasActive = activeGroup === group.id;
    const open = !closed.includes(group.id);
    const gap = index > 0 ? 'mt-2 [@media(min-height:1000px)]:mt-3' : '';
    if (group.flat) return <div key={group.id} data-testid={`sidebar-group-${group.id}`} className={gap}>{group.items.map(topLink)}</div>;
    const Icon = group.icon;
    // On the rail the group row is the way into its pages: the icon is tinted when the open page is inside.
    const lit = hasActive && (!expanded || !open);
    return (
      <div key={group.id} data-testid={`sidebar-group-${group.id}`} className={gap}>
        <button
          type="button"
          onClick={() => toggleGroup(group.id)}
          title={expanded ? t('hubs.nav.toggleGroup') : t(group.labelKey)}
          aria-expanded={expanded && open}
          data-testid={`sidebar-group-toggle-${group.id}`}
          className={`${rowBase} cursor-pointer select-none font-semibold ${lit ? 'bg-surface-2 text-foreground' : 'text-foreground hover:bg-surface-2/60'}`}
        >
          <Icon className={`h-[18px] w-[18px] shrink-0 ${hasActive ? 'text-primary' : 'text-muted'}`} />
          <span className={labelCls}>{t(group.labelKey)}</span>
          {expanded && <ChevronDown className={`h-3.5 w-3.5 shrink-0 text-muted transition-transform ${open ? 'rotate-180' : ''}`} aria-hidden="true" />}
        </button>
        {expanded && open && <div className="mt-0.5 space-y-0.5">{group.items.map(childLink)}</div>}
      </div>
    );
  };

  // Desktop: the outer box holds the menu's place under the header (56 px rail, 248 px when kept open); the inner strip opens over the page on hover.
  // Narrow screens: pushed off screen, slides in over the header when opened (base classes are for narrow screens, lg: draws the desktop).
  const wrapClass = [
    'shrink-0 fixed inset-y-0 left-0 z-50 w-72 max-w-[85vw]',
    drawerOpen ? 'translate-x-0 transition-transform' : '-translate-x-full invisible transition-[transform,visibility]',
    `lg:sticky lg:top-[var(--app-header-h)] lg:bottom-auto lg:left-auto lg:h-screen lg:z-30 lg:max-w-none lg:translate-x-0 lg:visible lg:transition-[width] lg:duration-100 ${pinned ? 'lg:w-[248px]' : 'lg:w-[56px]'}`,
  ].join(' ');
  const innerClass = [
    'flex h-full w-full select-none flex-col overflow-hidden border-r border-border bg-surface',
    'lg:absolute lg:inset-y-0 lg:left-0 lg:transition-[width] lg:duration-100',
    expanded ? 'lg:w-[248px]' : 'lg:w-[56px]',
    expanded && !pinned ? 'lg:shadow-overlay' : '',
  ].join(' ');

  return (
    <>
      {drawerOpen && <div className="fixed inset-0 z-40 bg-black/50 lg:hidden" onClick={onMobileClose} aria-hidden="true" data-testid="mobile-nav-overlay" />}
      <div className={wrapClass} data-testid="sidebar-wrap" data-expanded={expanded ? 'true' : 'false'} data-pinned={pinned ? 'true' : 'false'}>
        <aside
          id="app-sidebar"
          ref={asideRef}
          className={innerClass}
          tabIndex={-1}
          aria-label={t('sidebarX.mobile.navLabel')}
          role={drawerOpen ? 'dialog' : undefined}
          aria-modal={drawerOpen ? true : undefined}
          data-drawer={drawer ? (drawerOpen ? 'open' : 'closed') : undefined}
          onMouseEnter={enter}
          onMouseLeave={leave}
          onFocus={() => setFocusIn(true)}
          onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFocusIn(false); }}
        >
          {/* Drawer only: brand and the close button (on desktop the brand is in the header). */}
          {drawer && (
            <div className="flex h-12 shrink-0 items-center gap-1 border-b border-border pl-[18px] pr-2">
              <Link href="/" onClick={onMobileClose} title={t('sidebarX.brand.homeTitle')} aria-label={t('sidebarX.brand.homeTitle')} className="flex min-w-0 items-center gap-3 rounded-md">
                <BrandMark className="h-7 w-7" />
                <BrandWordmark className="text-lg" />
              </Link>
              <span className="flex-1" />
              <button type="button" data-drawer-close onClick={onMobileClose} title={t('sidebarX.mobile.close')} aria-label={t('sidebarX.mobile.close')} data-testid="mobile-nav-close" className="flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground">
                <X className="h-4 w-4" />
              </button>
            </div>
          )}

          {/* Navigation */}
          <nav className="custom-scrollbar flex-1 overflow-y-auto overflow-x-hidden px-2 py-2" data-testid="sidebar-navigation" data-capability-loading={loading ? 'true' : 'false'}>
            {navPending && (
              // Shape of the menu until the capabilities arrive, so a few capability-free items do not show alone and then "fill up".
              <div role="status" aria-busy="true" data-testid="sidebar-capability-loading" className="space-y-4 pt-1" title={t('sidebarX.caps.loadingTitle')}>
                <span className="sr-only">{t('sidebarX.caps.loading')}</span>
                {[2, 3, 5, 3].map((n, g) => (
                  <div key={g} className="space-y-3">
                    {Array.from({ length: n }, (_, i) => (
                      <div key={i} className="flex items-center gap-3 pl-[10px]">
                        <Skeleton className="h-4 w-4 shrink-0" />
                        <Skeleton className={`h-3 ${i % 2 ? 'w-24' : 'w-32'}`} />
                      </div>
                    ))}
                  </div>
                ))}
              </div>
            )}
            {error && (
              <Notice variant="strip" tone={capabilities ? 'warn' : 'danger'} role="alert" testId="sidebar-capability-error" className={`mb-2 ${expanded ? '' : 'px-1.5'}`}>
                <Notice tone={capabilities ? 'warn' : 'danger'} size="xs" className={expanded ? '' : '[&>span]:sr-only'}>
                  <span className="block">{capabilities ? t('sidebarX.caps.staleError') : t('sidebarX.caps.error')}</span>
                  <button type="button" onClick={() => void refresh()} aria-label={t('sidebarX.caps.errorRetryAria')} className="mt-1 font-medium text-primary hover:underline">
                    {t('common.retry')}
                  </button>
                </Notice>
              </Notice>
            )}
            {!navPending && <div>{groups.map(groupBlock)}</div>}
          </nav>
        </aside>
      </div>
    </>
  );
}
