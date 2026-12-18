// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import Link from 'next/link';
import { ChevronDown, MoreHorizontal } from 'lucide-react';
import { useI18n } from '@/i18n';
import Switch from './Switch';

export interface RowAction {
  id: string;
  label: string;
  icon?: React.ElementType;
  /** Run on select; or give `href` to navigate. */
  onSelect?: () => void;
  href?: string;
  /** Destructive action: drawn in the danger colour and kept last. */
  danger?: boolean;
  disabled?: boolean;
  /** Tooltip on the item, e.g. why it is disabled. */
  title?: string;
  /** Draws a divider line above this item (groups the menu, e.g. creation actions above the edit action). */
  separatorBefore?: boolean;
  /** Role- or state-dependent items are passed with hidden: true instead of being filtered by the caller. */
  hidden?: boolean;
  /** With `href`: a file download (plain anchor with the download attribute, no client-side routing); a string names the file. */
  download?: boolean | string;
  /** data-testid of the menu item; defaults to `row-action-<id>`. Lets a screen keep the test ids its existing tests pin. */
  testId?: string;
}

export interface RowActionsProps {
  /** Enable/disable switch shown first in the row. */
  toggle?: { checked: boolean; onChange: (checked: boolean) => void; label: string; disabled?: boolean; testId?: string };
  /** Items of the overflow ("...") menu. */
  items?: RowAction[];
  /** Accessible name of the menu button (e.g. "Actions for <name>"). Defaults to "More actions". */
  menuLabel?: string;
  /** Show the menu button as a labelled secondary button (text + chevron) instead of the "..." icon, e.g. "Export" or "Downloads"
   *  above a table. The text is also the accessible name. */
  buttonLabel?: string;
  testId?: string;
  className?: string;
}

const MENU_W = 200;

/**
 * Row actions cell: switch + overflow menu. Clicks never reach the row's own click handler.
 * Keyboard: the menu button opens with Enter/Space/ArrowDown; inside the menu ArrowUp/ArrowDown/Home/End move, Enter/Space selects,
 * Escape and Tab close and return focus to the button (Tab then moves on from the button). The menu is drawn in a portal so table scroll containers do not clip it.
 */
export default function RowActions({ toggle, items = [], menuLabel, buttonLabel, testId, className = '' }: RowActionsProps) {
  const { t } = useI18n();
  const shown = items.filter((x) => !x.hidden).sort((a, b) => Number(!!a.danger) - Number(!!b.danger));
  const [open, setOpen] = useState(false);
  const [pos, setPos] = useState<{ top: number; left: number } | null>(null);
  const btn = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const menuId = useId();

  const close = useCallback((focus = true) => {
    setOpen(false);
    if (focus) btn.current?.focus();
  }, []);

  useLayoutEffect(() => {
    if (!open || !btn.current) return;
    const r = btn.current.getBoundingClientRect();
    const left = Math.max(8, Math.min(r.right - MENU_W, window.innerWidth - MENU_W - 8));
    const h = menu.current?.offsetHeight ?? 0;
    const below = r.bottom + 4;
    const top = h && below + h > window.innerHeight - 8 ? Math.max(8, r.top - h - 4) : below;
    setPos({ top, left });
  }, [open]);

  useEffect(() => {
    if (!open) return undefined;
    const first = menu.current?.querySelector<HTMLElement>('[role="menuitem"]:not([aria-disabled="true"])');
    first?.focus();
    const onDown = (e: MouseEvent) => {
      if (!menu.current?.contains(e.target as Node) && !btn.current?.contains(e.target as Node)) close(false);
    };
    const onScroll = () => close(false);
    document.addEventListener('mousedown', onDown);
    window.addEventListener('resize', onScroll);
    window.addEventListener('scroll', onScroll, true);
    return () => {
      document.removeEventListener('mousedown', onDown);
      window.removeEventListener('resize', onScroll);
      window.removeEventListener('scroll', onScroll, true);
    };
  }, [open, close]);

  const onMenuKey = (e: React.KeyboardEvent) => {
    const list = [...(menu.current?.querySelectorAll<HTMLElement>('[role="menuitem"]:not([aria-disabled="true"])') ?? [])];
    const i = list.indexOf(document.activeElement as HTMLElement);
    if (e.key === 'ArrowDown') list[(i + 1) % list.length]?.focus();
    else if (e.key === 'ArrowUp') list[(i - 1 + list.length) % list.length]?.focus();
    else if (e.key === 'Home') list[0]?.focus();
    else if (e.key === 'End') list[list.length - 1]?.focus();
    else if (e.key === 'Escape') close();
    // Tab: back on the button first, so the browser (or the focus trap of a dialog around the row) moves on from there and not from
    // the menu drawn at the end of the page.
    else if (e.key === 'Tab') close();
    else return;
    if (e.key !== 'Tab') e.preventDefault();
  };
  // Keys never reach the row's own handlers (Enter on the row opens it), except the ones a dialog around the row needs while the menu
  // is closed: Escape closes the dialog and Tab moves within its focus trap. With the menu open, Escape closes only the menu.
  const onCellKey = (e: React.KeyboardEvent) => {
    if (e.key === 'Tab' || (e.key === 'Escape' && !open)) return;
    e.stopPropagation();
  };

  const itemCls = (x: RowAction) =>
    `${x.separatorBefore ? 'mt-1 border-t border-border ' : ''}flex h-8 w-full items-center gap-2 px-3 text-left text-sm outline-none ${x.disabled ? 'cursor-not-allowed opacity-50' : 'cursor-pointer hover:bg-surface-2 focus:bg-surface-2'} ${x.danger ? 'text-danger' : 'text-foreground'}`;

  return (
    <span className={`inline-flex items-center justify-end gap-2 ${className}`} data-testid={testId} onClick={(e) => e.stopPropagation()} onKeyDown={onCellKey}>
      {toggle && <Switch checked={toggle.checked} onChange={toggle.onChange} label={toggle.label} disabled={toggle.disabled} testId={toggle.testId} />}
      {shown.length > 0 && (
        <button
          ref={btn}
          type="button"
          aria-label={buttonLabel || menuLabel || t('miscUi.rowActions.more')}
          title={buttonLabel ? undefined : menuLabel || t('miscUi.rowActions.more')}
          aria-haspopup="menu"
          aria-expanded={open}
          aria-controls={open ? menuId : undefined}
          data-testid={testId ? `${testId}-menu` : 'row-actions-menu'}
          onClick={() => setOpen((o) => !o)}
          onKeyDown={(e) => {
            if (e.key === 'ArrowDown' && !open) {
              e.preventDefault();
              setOpen(true);
            }
          }}
          className={
            buttonLabel
              ? 'inline-flex h-8 cursor-pointer items-center gap-1.5 whitespace-nowrap rounded-md border border-border-strong px-3 text-sm font-medium text-foreground hover:bg-surface-2'
              : 'inline-flex h-7 w-7 cursor-pointer items-center justify-center rounded-md text-muted hover:bg-surface-2 hover:text-foreground'
          }
        >
          {buttonLabel ? (
            <>
              {buttonLabel}
              <ChevronDown className="h-3.5 w-3.5 text-muted" aria-hidden="true" />
            </>
          ) : (
            <MoreHorizontal className="h-4 w-4" aria-hidden="true" />
          )}
        </button>
      )}
      {open &&
        typeof document !== 'undefined' &&
        createPortal(
          <div
            ref={menu}
            id={menuId}
            role="menu"
            aria-label={menuLabel || t('miscUi.rowActions.more')}
            onKeyDown={onMenuKey}
            onClick={(e) => e.stopPropagation()}
            style={{ position: 'fixed', top: pos?.top ?? -9999, left: pos?.left ?? -9999, width: MENU_W }}
            className="z-popover overflow-hidden rounded-md border border-border bg-surface py-1 shadow-overlay"
          >
            {shown.map((x) => {
              const Icon = x.icon;
              const content = (
                <>
                  {Icon && <Icon className="h-3.5 w-3.5 shrink-0" aria-hidden="true" />}
                  <span className="truncate">{x.label}</span>
                </>
              );
              const tid = x.testId ?? `row-action-${x.id}`;
              if (x.href && !x.disabled && x.download !== undefined && x.download !== false) {
                return (
                  <a key={x.id} href={x.href} download={x.download === true ? '' : x.download} role="menuitem" tabIndex={-1} title={x.title} className={itemCls(x)} data-testid={tid} onClick={() => close(false)}>
                    {content}
                  </a>
                );
              }
              if (x.href && !x.disabled) {
                return (
                  <Link key={x.id} href={x.href} role="menuitem" tabIndex={-1} title={x.title} className={itemCls(x)} data-testid={tid} onClick={() => close(false)}>
                    {content}
                  </Link>
                );
              }
              return (
                <button
                  key={x.id}
                  type="button"
                  role="menuitem"
                  tabIndex={-1}
                  aria-disabled={x.disabled || undefined}
                  title={x.title}
                  className={itemCls(x)}
                  data-testid={tid}
                  onClick={() => {
                    if (x.disabled) return;
                    close();
                    x.onSelect?.();
                  }}
                >
                  {content}
                </button>
              );
            })}
          </div>,
          document.body,
        )}
    </span>
  );
}
