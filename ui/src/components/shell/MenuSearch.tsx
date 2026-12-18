// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Menu search above the sidebar: searches group, page and tab names (TR and EN) and synonyms (lib/menuSearch.ts).
// Results follow the same visibility rules as the sidebar. Keyboard: "/" focuses the box, Up/Down move between results, Enter opens,
// Esc clears the search. When the query is empty the sidebar shows the usual menu; when filled, the result list replaces the menu.

import React, { useEffect, useId, useMemo, useRef, useState } from 'react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Search, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { buildMenuIndex, searchMenu } from '@/lib/menuSearch';
import type { AccessContext } from '@/lib/nav';

/** If focus is in a text field, the "/" shortcut is just the typed character. */
function typingTarget(el: EventTarget | null): boolean {
  if (!(el instanceof HTMLElement)) return false;
  const tag = el.tagName;
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable;
}

export function useMenuSearch(access: AccessContext) {
  const [query, setQuery] = useState('');
  const index = useMemo(() => buildMenuIndex(access), [access]);
  const results = useMemo(() => searchMenu(index, query), [index, query]);
  return { query, setQuery, results, active: query.trim() !== '' };
}

export function MenuSearchBox({
  query,
  setQuery,
  count,
  activeIndex,
  setActiveIndex,
  onOpen,
  listId,
  inputRef,
  compact = false,
}: {
  query: string;
  setQuery: (q: string) => void;
  count: number;
  activeIndex: number;
  setActiveIndex: (i: number) => void;
  onOpen: () => void;
  listId: string;
  inputRef: React.RefObject<HTMLInputElement>;
  /** On the narrow rail: the box looks like an icon only (no border); the menu widens on focus. */
  compact?: boolean;
}) {
  const { t } = useI18n();
  const onKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (e.key === 'ArrowDown' && count > 0) {
      e.preventDefault();
      setActiveIndex((activeIndex + 1) % count);
    } else if (e.key === 'ArrowUp' && count > 0) {
      e.preventDefault();
      setActiveIndex((activeIndex - 1 + count) % count);
    } else if (e.key === 'Enter' && count > 0) {
      e.preventDefault();
      onOpen();
    } else if (e.key === 'Escape' && query) {
      // Search is cleared first; the Esc that closes the drawer is the second press.
      e.preventDefault();
      e.stopPropagation();
      setQuery('');
    }
  };
  return (
    <div className="relative">
      <Search className="pointer-events-none absolute left-[10px] top-1/2 h-4 w-4 -translate-y-1/2 text-muted" aria-hidden="true" />
      <input
        ref={inputRef}
        type="search"
        value={query}
        onChange={(e) => {
          setQuery(e.target.value);
          setActiveIndex(0);
        }}
        onKeyDown={onKeyDown}
        placeholder={t('hubs.search.placeholder')}
        aria-label={t('hubs.search.label')}
        title={t('hubs.search.hint')}
        role="combobox"
        aria-expanded={query.trim() !== ''}
        aria-controls={listId}
        aria-autocomplete="list"
        aria-activedescendant={query.trim() && count > 0 ? `${listId}-${activeIndex}` : undefined}
        autoComplete="off"
        spellCheck={false}
        data-testid="menu-search"
        className={`h-8 w-full rounded-md border bg-transparent pl-[34px] pr-7 text-sm text-foreground placeholder:text-muted focus:border-primary focus:outline-none [&::-webkit-search-cancel-button]:hidden ${compact ? 'cursor-pointer border-transparent placeholder:opacity-0' : 'border-border-strong'}`}
      />
      {query ? (
        <button
          type="button"
          onClick={() => {
            setQuery('');
            inputRef.current?.focus();
          }}
          title={t('hubs.search.clear')}
          aria-label={t('hubs.search.clear')}
          className="absolute right-1.5 top-1/2 -translate-y-1/2 rounded p-0.5 text-muted hover:text-foreground"
        >
          <X className="h-3.5 w-3.5" />
        </button>
      ) : (
        <kbd className={`pointer-events-none absolute right-2 top-1/2 -translate-y-1/2 rounded border border-border-strong px-1 text-2xs leading-4 text-tertiary ${compact ? 'opacity-0' : ''}`} aria-hidden="true">
          /
        </kbd>
      )}
    </div>
  );
}

/** "/" shortcut: focuses the visible search box (inactive while typing in a field or when pressed with a modifier key). */
export function useSlashFocus(inputRef: React.RefObject<HTMLInputElement>, onUnavailable?: () => void) {
  const fallback = useRef(onUnavailable);
  fallback.current = onUnavailable;
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key !== '/' || e.metaKey || e.ctrlKey || e.altKey || typingTarget(e.target)) return;
      const input = inputRef.current;
      // The box in a closed drawer stays in the DOM but is invisible (visibility: hidden): it must not receive focus.
      if (input && input.getClientRects().length > 0 && getComputedStyle(input).visibility !== 'hidden') {
        e.preventDefault();
        input.focus();
        input.select();
      } else if (fallback.current) {
        e.preventDefault();
        fallback.current();
      }
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [inputRef]);
}

/** Search results: "Group > Page > Tab" rows; the active row is chosen with Up/Down. */
export function MenuSearchResults({
  results,
  activeIndex,
  setActiveIndex,
  listId,
  onPick,
}: {
  results: ReturnType<typeof searchMenu>;
  activeIndex: number;
  setActiveIndex: (i: number) => void;
  listId: string;
  onPick: () => void;
}) {
  const { t } = useI18n();
  if (results.length === 0) {
    return (
      <p className="px-3 py-2 text-xs text-muted" role="status" data-testid="menu-search-empty">
        {t('hubs.search.empty')}
      </p>
    );
  }
  return (
    <div>
      <p className="sr-only" role="status">{t('hubs.search.results', { n: results.length })}</p>
      <ul id={listId} role="listbox" aria-label={t('hubs.search.label')} className="space-y-0.5" data-testid="menu-search-results">
        {results.map((r, i) => (
          <li key={r.href} id={`${listId}-${i}`} role="option" aria-selected={i === activeIndex}>
            <Link
              href={r.href}
              onClick={onPick}
              onMouseEnter={() => setActiveIndex(i)}
              data-testid="menu-search-result"
              data-href={r.href}
              tabIndex={-1}
              className={`block rounded-md px-3 py-1.5 text-sm transition-colors ${i === activeIndex ? 'bg-surface-2 text-primary' : 'text-muted hover:bg-surface-2 hover:text-foreground'}`}
            >
              <span className="block truncate font-medium text-foreground">{t(r.tabKey || r.pageKey)}</span>
              <span className="block truncate text-xs text-muted">
                {[t(r.groupKey), t(r.pageKey), r.tabKey ? t(r.tabKey) : ''].filter(Boolean).join(' › ')}
              </span>
            </Link>
          </li>
        ))}
      </ul>
    </div>
  );
}

/** Search embedded in the sidebar: box + (if there is a query) the result list. children is the usual menu shown when the query is empty. */
export default function MenuSearch({
  access,
  onNavigate,
  onRailExpand,
  focusSignal = 0,
  compact = false,
  children,
}: {
  access: AccessContext;
  /** When a result is opened (to close the drawer). */
  onNavigate: () => void;
  /** In the narrow (icon-only) view, pressing "/" expands the menu; only then is the box visible. */
  onRailExpand?: () => void;
  /** When it changes (and is above zero) the box takes focus: when moving from the narrow view to search. */
  focusSignal?: number;
  /** Narrow rail: the box is in icon view. */
  compact?: boolean;
  children: React.ReactNode;
}) {
  const router = useRouter();
  const { query, setQuery, results, active } = useMenuSearch(access);
  const [activeIndex, setActiveIndex] = useState(0);
  const inputRef = useRef<HTMLInputElement>(null);
  const listId = `menu-search-${useId().replace(/:/g, '')}`;
  useSlashFocus(inputRef, onRailExpand);
  useEffect(() => {
    if (focusSignal > 0) inputRef.current?.focus();
  }, [focusSignal]);
  const pick = () => {
    setQuery('');
    setActiveIndex(0);
    onNavigate();
  };
  const open = () => {
    const target = results[Math.min(activeIndex, results.length - 1)];
    if (!target) return;
    router.push(target.href);
    pick();
  };
  return (
    <>
      <div className="pb-0.5">
        <MenuSearchBox
          query={query}
          setQuery={setQuery}
          count={results.length}
          activeIndex={activeIndex}
          setActiveIndex={setActiveIndex}
          onOpen={open}
          listId={listId}
          inputRef={inputRef}
          compact={compact}
        />
      </div>
      {active ? <MenuSearchResults results={results} activeIndex={activeIndex} setActiveIndex={setActiveIndex} listId={listId} onPick={pick} /> : children}
    </>
  );
}
