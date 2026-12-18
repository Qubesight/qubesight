// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Editable field + suggestion list (instead of the native <input list>/<datalist>): the native list is the browser's own window; inside a scrolled dialog
// it opened detached from its field (at the window's corner), could not be styled and did not flip upward when there was no room. In this component the list is part of the page:
// it opens right below the field (above it if there is no room), follows the field when it scrolls or the window resizes, and a scrolled dialog does not clip it
// (drawn in the browser's top layer; otherwise a high z-index). Keyboard: Down/Up navigate, Enter selects, Esc closes only the list (the dialog stays open).

import React, { useCallback, useEffect, useId, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ChevronDown } from 'lucide-react';
import { computeListPlacement, type ListPlacement } from '@/lib/listPlacement';

const INPUT_CLS = 'w-full h-8 pl-2.5 pr-8 bg-background border border-border-strong rounded-md text-sm text-foreground placeholder:text-muted focus:outline-none focus:border-primary disabled:opacity-75 disabled:cursor-not-allowed';

export interface ComboInputProps {
  value: string;
  onChange: (v: string) => void;
  options: string[];
  placeholder?: string;
  maxLength?: number;
  disabled?: boolean;
  className?: string;
  testId?: string;
  /** Accessible name of the list button. */
  toggleLabel: string;
  /** Row shown in the list when no suggestion matches the typed text. */
  emptyText: string;
}

type Popover = HTMLDivElement & { showPopover?: () => void; hidePopover?: () => void };

export default function ComboInput({ value, onChange, options, placeholder, maxLength, disabled, className = '', testId, toggleLabel, emptyText }: ComboInputProps) {
  const uid = useId();
  const listId = `${uid}-list`;
  const wrapRef = useRef<HTMLDivElement>(null);
  const inputRef = useRef<HTMLInputElement>(null);
  const listRef = useRef<HTMLDivElement>(null);
  const [open, setOpen] = useState(false);
  // Opened with the button, all suggestions are visible; once typing starts they are filtered by the text.
  const [filtering, setFiltering] = useState(false);
  const [active, setActive] = useState(-1);
  const [pos, setPos] = useState<ListPlacement | null>(null);
  const [mounted, setMounted] = useState(false);
  useEffect(() => setMounted(true), []);

  const shown = filtering && value.trim() ? options.filter((o) => o.toLowerCase().includes(value.trim().toLowerCase())) : options;
  const hasList = options.length > 0 && !disabled;

  const close = useCallback(() => {
    setOpen(false);
    setFiltering(false);
    setActive(-1);
  }, []);

  const reposition = useCallback(() => {
    const w = wrapRef.current;
    const l = listRef.current;
    if (!w || !l) return;
    const r = w.getBoundingClientRect();
    // If the field scrolls out of the visible area the list must not float in the air.
    if (r.bottom < 0 || r.top > window.innerHeight) {
      close();
      return;
    }
    const next = computeListPlacement({ top: r.top, bottom: r.bottom, left: r.left, width: r.width }, l.scrollHeight, { w: window.innerWidth, h: window.innerHeight });
    setPos((cur) => (cur && cur.top === next.top && cur.left === next.left && cur.width === next.width && cur.maxHeight === next.maxHeight && cur.side === next.side ? cur : next));
  }, [close]);

  // Top layer: must be opened before reposition (it has to be shown to be measured).
  useLayoutEffect(() => {
    const el = listRef.current as Popover | null;
    if (!el || typeof el.showPopover !== 'function' || typeof el.hidePopover !== 'function') return;
    try {
      const isOpen = el.matches(':popover-open');
      if (open && !isOpen) el.showPopover();
      else if (!open && isOpen) el.hidePopover();
    } catch {
      /* yedek: z-index */
    }
  }, [open, mounted]);

  useLayoutEffect(() => {
    if (open) reposition();
  }, [open, reposition, shown.length]);

  useEffect(() => {
    if (!open) return;
    const onScroll = () => reposition();
    const onDown = (e: PointerEvent) => {
      const n = e.target as Node;
      if (wrapRef.current?.contains(n) || listRef.current?.contains(n)) return;
      close();
    };
    window.addEventListener('scroll', onScroll, true);
    window.addEventListener('resize', onScroll);
    document.addEventListener('pointerdown', onDown, true);
    return () => {
      window.removeEventListener('scroll', onScroll, true);
      window.removeEventListener('resize', onScroll);
      document.removeEventListener('pointerdown', onDown, true);
    };
  }, [open, reposition, close]);

  // Keep the active row visible.
  useEffect(() => {
    if (open && active >= 0) listRef.current?.querySelector<HTMLElement>(`[data-idx="${active}"]`)?.scrollIntoView({ block: 'nearest' });
  }, [open, active]);

  const pick = (v: string) => {
    onChange(v);
    close();
    inputRef.current?.focus();
  };

  const onKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    if (!hasList) return;
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault();
      if (!open) {
        setOpen(true);
        setActive(e.key === 'ArrowDown' ? 0 : options.length - 1);
        return;
      }
      if (!shown.length) return;
      setActive((a) => (e.key === 'ArrowDown' ? (a + 1) % shown.length : (a <= 0 ? shown.length - 1 : a - 1)));
    } else if (e.key === 'Enter' && open && active >= 0 && shown[active] !== undefined) {
      e.preventDefault();
      pick(shown[active]);
    } else if (e.key === 'Escape' && open) {
      // So the dialog does not see Esc and close: the list closes first.
      e.preventDefault();
      e.stopPropagation();
      e.nativeEvent.stopImmediatePropagation();
      close();
    } else if (e.key === 'Tab') {
      close();
    }
  };

  const list = (
    <div
      ref={listRef}
      id={listId}
      role="listbox"
      hidden={!open}
      {...({ popover: 'manual' } as Record<string, string>)}
      data-testid={testId ? `${testId}-list` : undefined}
      data-side={pos?.side}
      style={{ position: 'fixed', inset: 'auto', margin: 0, top: pos?.top ?? 0, left: pos?.left ?? 0, width: pos?.width ?? 0, maxHeight: pos?.maxHeight ?? 240, visibility: pos ? 'visible' : 'hidden' }}
      className="z-popover overflow-y-auto rounded-md border border-border bg-surface py-1 text-sm text-foreground shadow-overlay"
    >
      {shown.length === 0 && <div className="px-2.5 py-1.5 text-xs text-muted">{emptyText}</div>}
      {shown.map((o, i) => (
        <div
          key={o}
          id={`${uid}-opt-${i}`}
          data-idx={i}
          role="option"
          aria-selected={o === value}
          // mousedown: select without the field losing focus.
          onMouseDown={(e) => {
            e.preventDefault();
            pick(o);
          }}
          onMouseEnter={() => setActive(i)}
          className={`cursor-pointer truncate px-2.5 py-1.5 ${i === active ? 'bg-surface-2' : ''} ${o === value ? 'font-medium' : ''}`}
          title={o}
        >
          {o}
        </div>
      ))}
    </div>
  );

  return (
    <div ref={wrapRef} className={`relative ${className}`}>
      <input
        ref={inputRef}
        type="text"
        role="combobox"
        aria-expanded={hasList ? open : false}
        aria-controls={hasList ? listId : undefined}
        aria-autocomplete="list"
        aria-activedescendant={open && active >= 0 ? `${uid}-opt-${active}` : undefined}
        autoComplete="off"
        data-testid={testId}
        value={value}
        placeholder={placeholder}
        maxLength={maxLength}
        disabled={disabled}
        onChange={(e) => {
          onChange(e.target.value);
          if (hasList) {
            setFiltering(true);
            setOpen(true);
            setActive(-1);
          }
        }}
        onKeyDown={onKeyDown}
        className={INPUT_CLS}
      />
      {hasList && (
        <button
          type="button"
          tabIndex={-1}
          aria-label={toggleLabel}
          aria-expanded={open}
          aria-controls={listId}
          // mousedown: so the button does not take the field's focus (the field keeps focus, Esc and arrows work).
          onMouseDown={(e) => {
            e.preventDefault();
            if (open) close();
            else {
              setFiltering(false);
              setActive(Math.max(0, options.indexOf(value)));
              setOpen(true);
              inputRef.current?.focus();
            }
          }}
          className="absolute inset-y-0 right-0 flex w-8 items-center justify-center text-muted hover:text-foreground cursor-pointer"
        >
          <ChevronDown className="h-4 w-4" aria-hidden />
        </button>
      )}
      {mounted && hasList ? createPortal(list, document.body) : null}
    </div>
  );
}
