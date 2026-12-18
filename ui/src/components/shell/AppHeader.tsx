// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { BellRing, BookOpen, Braces, CircleHelp, ExternalLink, LogOut, Menu, Palette, Search, UserRound, X } from 'lucide-react';
import { DecisionIcon } from '@/components/icons/DecisionIcon';
import { useI18n } from '@/i18n';
import { BrandMark, BrandWordmark } from '@/components/ui/Brand';
import { useAuth } from '@/lib/auth';
import { docsUrl } from '@/lib/docsUrl';
import { allowed, visibleNav } from '@/lib/nav';
import { useAccess } from '@/components/shell/useAccess';
import { DESKTOP_NAV_QUERY, useMediaQuery } from '@/components/shell/useMediaQuery';
import { MenuSearchBox, MenuSearchResults, useMenuSearch, useSlashFocus } from '@/components/shell/MenuSearch';
import { useApi } from '@/components/assurance/shared';
import { useDecisionCounts } from '@/lib/useDecisionCounts';

/**
 * Application header: one bar across the top of every signed-in screen.
 * Left: the menu button (desktop: keeps the side menu open or folds it to the icon rail; narrow screens: opens the drawer) and the brand.
 * Middle: the menu search ("/" focuses it; results open in a list under the box).
 * Right: what needs attention now (what waits for a decision, open alerts by severity), Help and the account menu.
 */
export default function AppHeader({
  navOpen,
  onToggleNav,
  pinned,
  onTogglePin,
  menuButtonRef,
}: {
  navOpen: boolean;
  onToggleNav: () => void;
  pinned: boolean;
  onTogglePin: () => void;
  menuButtonRef: React.Ref<HTMLButtonElement>;
}) {
  const { t } = useI18n();
  const isDesktop = useMediaQuery(DESKTOP_NAV_QUERY, true);
  const menuLabel = isDesktop ? (pinned ? t('sidebarX.collapse.close') : t('sidebarX.collapse.open')) : t('sidebarX.mobile.open');
  return (
    <header className="sticky top-0 z-40 flex h-12 w-full min-w-0 max-w-full shrink-0 items-center gap-1 border-b border-border bg-surface px-1 sm:gap-3 sm:px-2 sm:pr-3" data-testid="app-header">
      <button
        ref={menuButtonRef}
        type="button"
        onClick={isDesktop ? onTogglePin : onToggleNav}
        title={menuLabel}
        aria-label={menuLabel}
        aria-expanded={isDesktop ? pinned : navOpen}
        aria-controls="app-sidebar"
        data-testid={isDesktop ? 'sidebar-pin' : 'mobile-nav-toggle'}
        className="flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground"
      >
        <Menu className="h-5 w-5" />
      </button>
      <Link href="/" title={t('sidebarX.brand.homeTitle')} aria-label={t('sidebarX.brand.homeTitle')} className="flex shrink-0 items-center gap-2.5 rounded-md px-1 py-1 lg:w-[188px]">
        <BrandMark className="h-7 w-7" />
        <BrandWordmark className="hidden text-lg sm:block" />
      </Link>
      <HeaderSearch />
      <span className="min-w-0 flex-1" />
      <AttentionChips />
      <HelpMenu />
      <AccountMenu />
    </header>
  );
}

/** Menu search in the header: the result list opens under the box and closes when focus leaves or a result is opened. */
function HeaderSearch() {
  const access = useAccess();
  const router = useRouter();
  const { query, setQuery, results, active } = useMenuSearch(access);
  const [activeIndex, setActiveIndex] = useState(0);
  const { t } = useI18n();
  const [focused, setFocused] = useState(false);
  // Below the sm breakpoint the box is an icon; it opens a full-width bar over the header with the result list under it.
  const [narrowOpen, setNarrowOpen] = useState(false);
  const inputRef = useRef<HTMLInputElement>(null);
  const listId = `menu-search-${useId().replace(/:/g, '')}`;
  useSlashFocus(inputRef, () => setNarrowOpen(true));
  useEffect(() => { if (narrowOpen) inputRef.current?.focus(); }, [narrowOpen]);
  const pick = () => {
    setQuery('');
    setActiveIndex(0);
    inputRef.current?.blur();
    setNarrowOpen(false);
  };
  const open = () => {
    const target = results[Math.min(activeIndex, results.length - 1)];
    if (!target) return;
    router.push(target.href);
    pick();
  };
  return (
    <>
      <button type="button" onClick={() => setNarrowOpen(true)} title={t('hubs.search.label')} aria-label={t('hubs.search.label')} data-testid="header-search-open"
        className="flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground sm:hidden">
        <Search className="h-5 w-5" aria-hidden="true" />
      </button>
      <div
        className={`min-w-0 flex-1 sm:max-w-md ${narrowOpen ? 'fixed inset-x-0 top-0 z-popover flex h-12 items-center gap-2 border-b border-border bg-surface px-2 sm:relative sm:inset-auto sm:z-auto sm:block sm:h-auto sm:gap-0 sm:border-0 sm:bg-transparent sm:px-0' : 'hidden sm:relative sm:block'}`}
        data-testid="header-search"
        onFocus={() => setFocused(true)}
        onBlur={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node | null)) setFocused(false); }}
        onKeyDown={(e) => { if (e.key === 'Escape') setNarrowOpen(false); }}
      >
        <div className="min-w-0 flex-1">
          <MenuSearchBox query={query} setQuery={setQuery} count={results.length} activeIndex={activeIndex} setActiveIndex={setActiveIndex} onOpen={open} listId={listId} inputRef={inputRef} />
        </div>
        {narrowOpen && (
          <button type="button" onClick={() => { setQuery(''); setNarrowOpen(false); }} title={t('hubs.search.close')} aria-label={t('hubs.search.close')} data-testid="header-search-close"
            className="flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground sm:hidden">
            <X className="h-5 w-5" aria-hidden="true" />
          </button>
        )}
      {active && focused && (
        <div className="absolute left-2 right-2 top-full z-popover mt-1 max-h-[calc(100vh-4rem)] sm:left-0 sm:right-0 sm:max-h-[60vh] overflow-auto rounded-lg border border-border-strong bg-surface p-1 shadow-overlay" data-testid="header-search-panel">
          <MenuSearchResults results={results} activeIndex={activeIndex} setActiveIndex={setActiveIndex} listId={listId} onPick={pick} />
        </div>
      )}
      </div>
    </>
  );
}

interface AlertStats { open: number; open_by_severity?: Record<string, number> }

/** What waits for a decision (one button to the Decision Center, same numbers as the menu badge) and open alerts (critical + high, medium): each opens its screen. Hidden for roles that cannot open those screens. */
function AttentionChips() {
  const { t } = useI18n();
  const access = useAccess();
  const leaves = useMemo(() => new Set(visibleNav(access).flatMap((g) => g.items.map((l) => l.id))), [access]);
  const showAlerts = leaves.has('assurance-alerts');
  const showDecisions = leaves.has('decisions');
  const decisions = useDecisionCounts();
  const alerts = useApi<{ stats?: AlertStats }>(showAlerts ? '/api/v1/assurance/alerts?limit=1' : null, 60000);
  if (!showAlerts && !showDecisions) return null;
  const sev = alerts.data?.stats?.open_by_severity ?? {};
  const high = (sev.critical ?? 0) + (sev.high ?? 0);
  const medium = sev.medium ?? 0;
  const open = alerts.data?.stats?.open ?? 0;
  const waiting = decisions.total;
  const chip = 'inline-flex h-7 items-center gap-1 rounded-full px-2 text-xs font-semibold tabular-nums';
  const quiet = 'flex h-9 shrink-0 items-center gap-0.5 rounded-md px-1 text-muted sm:gap-1.5 sm:px-2 hover:bg-surface-2 hover:text-foreground';
  return (
    <div className="flex min-w-0 shrink items-center gap-0.5 overflow-hidden sm:shrink-0 sm:gap-1 sm:overflow-visible" data-testid="header-attention">
      {showDecisions && waiting > 0 && (
        <Link href="/decisions" title={t('decisions.header', { n: waiting })} aria-label={t('decisions.header', { n: waiting })} data-testid="header-decisions" className={quiet}>
          <DecisionIcon className="h-[18px] w-[18px]" aria-hidden="true" />
          <span className={`${chip} bg-primary/15 text-primary`}>{waiting}</span>
        </Link>
      )}
      {showAlerts && (
        <Link href="/assurance/alerts" title={t('sidebarX.header.alerts', { n: open })} aria-label={t('sidebarX.header.alerts', { n: open })} data-testid="header-alerts" className={quiet}>
          <BellRing className="h-[18px] w-[18px]" aria-hidden="true" />
          {high > 0 && <span className={`${chip} bg-danger/15 text-danger`} data-testid="header-alerts-high" title={t('sidebarX.header.alertsHigh', { n: high })}>{high}</span>}
          {medium > 0 && <span className={`${chip} bg-warning/15 text-warning`} data-testid="header-alerts-medium" title={t('sidebarX.header.alertsMedium', { n: medium })}>{medium}</span>}
        </Link>
      )}
    </div>
  );
}

/** A small menu under a header button: closes on Esc (focus returns to the button), on an outside click and when an item is chosen. */
function useHeaderMenu() {
  const [open, setOpen] = useState(false);
  const boxRef = useRef<HTMLDivElement>(null);
  const buttonRef = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    if (!open) return undefined;
    const onDown = (e: MouseEvent) => { if (!boxRef.current?.contains(e.target as Node)) setOpen(false); };
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      setOpen(false);
      buttonRef.current?.focus();
    };
    document.addEventListener('mousedown', onDown);
    document.addEventListener('keydown', onKey);
    return () => {
      document.removeEventListener('mousedown', onDown);
      document.removeEventListener('keydown', onKey);
    };
  }, [open]);
  return { open, setOpen, boxRef, buttonRef };
}

const MENU_PANEL = 'absolute right-0 top-full z-popover mt-1 min-w-[220px] rounded-lg border border-border-strong bg-surface p-1 shadow-overlay';
const MENU_ROW = 'flex h-9 w-full cursor-pointer items-center gap-2.5 rounded-md px-2.5 text-left text-sm text-foreground hover:bg-surface-2';
const ICON_BTN = 'flex h-9 w-9 shrink-0 cursor-pointer items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground';

/** The Help entries (API docs, Documentation): one list for the Help menu (sm and up) and for the account menu on a phone. */
function HelpEntries({ onPick, api, docs }: { onPick: () => void; api: string; docs: string }) {
  const { t } = useI18n();
  const access = useAccess();
  // API docs are not a menu page; they are offered to every role except the access manager.
  const showApiDocs = allowed({}, access);
  return (
    <>
      {showApiDocs && (
        <Link href="/apidocs" onClick={onPick} data-testid={api} className={MENU_ROW}>
          <Braces className="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
          <span className="flex-1">{t('sidebarX.dock.apiFull')}</span>
        </Link>
      )}
      <a href={docsUrl('')} target="_blank" rel="noopener" onClick={onPick} data-testid={docs} className={MENU_ROW}>
        <BookOpen className="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
        <span className="flex-1">{t('sidebarX.dock.docsFull')}</span>
        <ExternalLink className="h-3 w-3 shrink-0 text-tertiary" aria-hidden="true" />
      </a>
    </>
  );
}

function HelpMenu() {
  const { t } = useI18n();
  const m = useHeaderMenu();
  return (
    <div ref={m.boxRef} className="relative hidden shrink-0 sm:block">
      <button ref={m.buttonRef} type="button" onClick={() => m.setOpen((v) => !v)} aria-expanded={m.open} aria-controls="nav-help-menu" title={t('sidebarX.dock.help')} aria-label={t('sidebarX.dock.help')} data-testid="nav-help" className={`${ICON_BTN} ${m.open ? 'bg-surface-2 text-foreground' : ''}`}>
        <CircleHelp className="h-[18px] w-[18px]" aria-hidden="true" />
      </button>
      <div id="nav-help-menu" hidden={!m.open} className={MENU_PANEL} data-testid="nav-help-menu">
        <HelpEntries onPick={() => m.setOpen(false)} api="nav-footer-api" docs="nav-footer-docs" />
      </div>
    </div>
  );
}

function AccountMenu() {
  const { t } = useI18n();
  const { user, logout } = useAuth();
  const m = useHeaderMenu();
  if (!user) return null;
  const roleKey = `assurance.role.${user.role}`;
  const role = user.role ? (t(roleKey) === roleKey ? user.role : t(roleKey)) : t('sidebarX.user.defaultRole');
  const label = t('sidebarX.user.accountOf', { name: user.username });
  return (
    <div ref={m.boxRef} className="relative shrink-0" data-testid="header-account-box">
      <button ref={m.buttonRef} type="button" onClick={() => m.setOpen((v) => !v)} aria-expanded={m.open} aria-controls="nav-account-menu" title={label} aria-label={label} data-testid="nav-account" className={`flex h-9 cursor-pointer items-center gap-2 rounded-md pl-1 pr-1 hover:bg-surface-2 lg:pr-2 ${m.open ? 'bg-surface-2' : ''}`}>
        <span className="flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-surface-2 text-sm font-medium text-foreground">{user.username ? user.username.charAt(0).toUpperCase() : 'U'}</span>
        <span className="hidden min-w-0 max-w-[140px] leading-tight lg:block">
          <span className="block truncate text-left text-sm font-medium text-foreground">{user.username}</span>
          <span className="block truncate text-left text-2xs text-muted">{role}</span>
        </span>
      </button>
      <div id="nav-account-menu" hidden={!m.open} className={MENU_PANEL} data-testid="nav-account-menu">
        <div className="border-b border-border px-2.5 pb-2 pt-1.5 lg:hidden">
          <span className="block truncate text-sm font-medium text-foreground">{user.username}</span>
          <span className="block truncate text-xs text-muted">{role}</span>
        </div>
        <Link href="/account/security" onClick={() => m.setOpen(false)} data-testid="nav-account-security" className={MENU_ROW}>
          <UserRound className="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
          {t('sidebarX.user.account')}
        </Link>
        <Link href="/settings" onClick={() => m.setOpen(false)} data-testid="nav-appearance" className={MENU_ROW}>
          <Palette className="h-4 w-4 shrink-0 text-muted" aria-hidden="true" />
          {t('sidebarX.appearance.menu')}
        </Link>
        {/* On a phone the Help button is hidden: the same entries live here, under a separator. */}
        <div className="sm:hidden" data-testid="nav-account-help">
          <div className="my-1 border-t border-border" role="separator" />
          <HelpEntries onPick={() => m.setOpen(false)} api="nav-account-api" docs="nav-account-docs" />
          <div className="my-1 border-t border-border" role="separator" />
        </div>
        <button type="button" onClick={() => { m.setOpen(false); logout(); }} data-testid="nav-logout" className={`${MENU_ROW} hover:bg-danger/10 hover:text-danger`}>
          <LogOut className="h-4 w-4 shrink-0" aria-hidden="true" />
          {t('sidebarX.user.logout')}
        </button>
      </div>
    </div>
  );
}
