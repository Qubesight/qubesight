// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useAuth } from '@/lib/auth';
import Button from '@/components/ui/Button';
import { useI18n } from '@/i18n';

const ACTIVITY_KEY = 'qubesight_last_activity';
const EVENTS: (keyof WindowEventMap)[] = ['mousemove', 'mousedown', 'keydown', 'wheel', 'scroll', 'touchstart', 'click'];

function readShared(): number {
  try {
    return Number(localStorage.getItem(ACTIVITY_KEY)) || 0;
  } catch {
    return 0;
  }
}

/**
 * Signs the session out when the idle time of the password policy runs out (PCI DSS 8.2.8). Background polling refreshes the
 * server-side "last seen", so user input is the real measure; tabs share one session, so activity is shared between tabs
 * (localStorage): while one tab is active none of them signs out. While the user is active the server idle counter is also
 * refreshed through a session read (lib/auth.tsx).
 */
export default function IdleGuard() {
  const { user, logout, refreshSession } = useAuth();
  const { t } = useI18n();
  const minutes = user?.idle_timeout_minutes || 0;
  const last = useRef(Date.now());
  const lastPing = useRef(Date.now());
  const lastShared = useRef(0);
  const [left, setLeft] = useState(0);

  const bump = useCallback(() => {
    const now = Date.now();
    last.current = now;
    if (now - lastShared.current > 5000) {
      lastShared.current = now;
      try {
        localStorage.setItem(ACTIVITY_KEY, String(now));
      } catch {
        /* without storage only this tab's activity counts */
      }
    }
  }, []);

  useEffect(() => {
    if (!minutes) return;
    const limit = minutes * 60_000;
    const warnWindow = Math.min(60_000, limit / 2);
    const pingEvery = Math.min(limit / 3, 4 * 60_000);
    bump();
    let moveTimer = 0;
    const onActivity = () => {
      // mouse moves fire very often; sample once a second
      if (moveTimer) return;
      moveTimer = window.setTimeout(() => {
        moveTimer = 0;
      }, 1000);
      bump();
      const now = Date.now();
      if (now - lastPing.current > pingEvery) {
        lastPing.current = now;
        void refreshSession();
      }
    };
    EVENTS.forEach((e) => window.addEventListener(e, onActivity, { passive: true }));
    const id = window.setInterval(() => {
      const idle = Date.now() - Math.max(last.current, readShared());
      if (idle >= limit) {
        void logout('idle');
      } else if (idle >= limit - warnWindow) {
        setLeft(Math.max(1, Math.ceil((limit - idle) / 1000)));
      } else {
        setLeft(0);
      }
    }, 1000);
    return () => {
      EVENTS.forEach((e) => window.removeEventListener(e, onActivity));
      window.clearInterval(id);
      if (moveTimer) window.clearTimeout(moveTimer);
    };
  }, [minutes, bump, logout, refreshSession]);

  if (!minutes || left <= 0) return null;
  return (
    <div role="alertdialog" aria-live="assertive" className="fixed bottom-6 left-1/2 -translate-x-1/2 z-toast w-[min(92vw,28rem)] rounded-lg border border-border-strong bg-surface shadow-overlay p-4 flex items-start gap-3">
      <div className="flex-1 min-w-0 space-y-2">
        <p className="text-sm font-medium text-foreground">{t('assurance.auth.idleWarnTitle')}</p>
        <p className="text-sm text-muted">{t('assurance.auth.idleWarnBody', { n: left })}</p>
        <Button variant="primary" size="sm" onClick={bump}>
          {t('assurance.auth.idleStay')}
        </Button>
      </div>
    </div>
  );
}
