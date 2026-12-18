// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// A short box for what the user must know BEFORE an action (prerequisite, irreversible consequence). The `info` tone can be dismissed and collapsed; the choice
// is remembered per user + id in localStorage (without storage the box appears normally every time). The `warning` and `danger` tones can NEVER
// be dismissed or collapsed: the type definition does not allow it either. Usage rules: docs/ux/EXPLANATION_COMPONENTS.md.

import React, { useEffect, useState } from 'react';
import { AlertTriangle, ChevronRight, Info, OctagonAlert, X } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';

const PREFIX = 'qs.infobox.';

type Stored = '' | 'collapsed' | 'dismissed';

function readStored(key: string): Stored {
  try {
    const v = window.localStorage.getItem(key);
    return v === 'collapsed' || v === 'dismissed' ? v : '';
  } catch {
    return '';
  }
}
function writeStored(key: string, v: Stored) {
  try {
    if (v) window.localStorage.setItem(key, v);
    else window.localStorage.removeItem(key);
  } catch {
    /* storage unavailable: the preference only applies to this session */
  }
}

/** "Show tips again": resets all of this user's dismissed/collapsed boxes (Settings -> General calls this). */
export function resetInfoBoxes(userId: string): void {
  try {
    const p = `${PREFIX}${userId}.`;
    const drop: string[] = [];
    for (let i = 0; i < window.localStorage.length; i++) {
      const k = window.localStorage.key(i);
      if (k && k.startsWith(p)) drop.push(k);
    }
    drop.forEach((k) => window.localStorage.removeItem(k));
  } catch {
    /* storage unavailable */
  }
}

type Common = { id: string; title: React.ReactNode; children?: React.ReactNode; className?: string; testId?: string };
export type InfoBoxProps =
  | (Common & { tone?: 'info'; /** Is the detail body closed on first view. */ defaultCollapsed?: boolean })
  | (Common & { tone: 'warning' | 'danger'; dismissible?: never; defaultCollapsed?: never });

export default function InfoBox(props: InfoBoxProps) {
  const { t } = useI18n();
  const { user } = useAuth();
  const { id, title, children, className = '', testId } = props;
  const tone = props.tone ?? 'info';
  const key = `${PREFIX}${user?.id || 'anon'}.${id}`;
  const [state, setState] = useState<Stored | null>(tone === 'info' ? null : '');
  const defaultCollapsed = props.tone === undefined || props.tone === 'info' ? !!props.defaultCollapsed : false;

  useEffect(() => {
    if (tone !== 'info') return;
    setState(readStored(key) || (defaultCollapsed ? 'collapsed' : ''));
  }, [key, tone, defaultCollapsed]);

  if (state === null || state === 'dismissed') return null;

  if (tone !== 'info') {
    const danger = tone === 'danger';
    const Icon = danger ? OctagonAlert : AlertTriangle;
    return (
      <div
        role={danger ? 'alert' : 'status'}
        data-tone={tone}
        data-keep-visible=""
        data-testid={testId}
        className={`flex items-start gap-2 rounded-lg border border-border px-3 py-2 text-xs ${danger ? 'text-danger' : 'text-warning'} ${className}`}
      >
        <Icon className="mt-0.5 h-3.5 w-3.5 shrink-0" aria-hidden />
        <div className="min-w-0 flex-1 text-foreground">
          <p className="font-semibold">{title}</p>
          {children && <div className="mt-0.5 leading-relaxed">{children}</div>}
        </div>
      </div>
    );
  }

  const collapsed = state === 'collapsed';
  const set = (v: Stored) => {
    setState(v);
    writeStored(key, v);
  };
  return (
    <div data-tone="info" data-testid={testId} className={`rounded-lg border border-border px-3 py-2 text-xs ${className}`}>
      <div className="flex items-start gap-2">
        <Info className="mt-0.5 h-3.5 w-3.5 shrink-0 text-primary" aria-hidden />
        <p className="min-w-0 flex-1 font-semibold text-foreground">{title}</p>
        {children && (
          <button type="button" aria-expanded={!collapsed} aria-label={collapsed ? t('info.expand') : t('info.collapse')} onClick={() => set(collapsed ? '' : 'collapsed')} className="rounded p-0.5 text-muted hover:text-foreground focus:outline-none">
            <ChevronRight className={`h-3.5 w-3.5 transition-transform ${collapsed ? '' : 'rotate-90'}`} aria-hidden />
          </button>
        )}
        <button type="button" aria-label={t('info.dismiss')} onClick={() => set('dismissed')} className="rounded p-0.5 text-muted hover:text-foreground focus:outline-none">
          <X className="h-3.5 w-3.5" aria-hidden />
        </button>
      </div>
      {children && (
        <div hidden={collapsed} className="mt-1 pl-[22px] leading-relaxed text-muted">
          {children}
        </div>
      )}
    </div>
  );
}
