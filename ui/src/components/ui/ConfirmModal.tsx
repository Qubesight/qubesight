// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// In-app confirmation dialog: replaces the browser's own confirm()/alert() dialogs (consistent with theme, language and long text).
// Usage:
//   const [ask, confirmEl] = useConfirm();
//   if (!(await ask({ title: '...', body: '...', tone: 'danger' }))) return;
//   ...  return (<>...{confirmEl}</>);
// If requireText is given, the confirm button stays disabled until the user types that text exactly (for irreversible actions).

import React, { useCallback, useRef, useState } from 'react';
import { AlertTriangle, Info } from 'lucide-react';
import { useI18n } from '@/i18n';
import Button from '@/components/ui/Button';
import { useModalFocus } from '@/components/ui/useModalFocus';

export interface ConfirmOptions {
  title: string;
  body?: React.ReactNode;
  confirmLabel?: string;
  cancelLabel?: string;
  /** danger: red confirm button and warning icon (default); primary: ordinary action. */
  tone?: 'danger' | 'primary';
  /** Start on Cancel although the tone is primary: the action changes a running system (certificate, policy on an appliance, intake). */
  startOnCancel?: boolean;
  /** Text that must be typed exactly to confirm. */
  requireText?: string;
  /** Information only (a single "OK" button): instead of alert(). */
  infoOnly?: boolean;
  /** Test ids of the dialog and its two buttons, for screens whose tests pin their own ids (defaults: confirm-modal, -ok, -cancel). */
  testIds?: { dialog?: string; ok?: string; cancel?: string };
}

type Pending = ConfirmOptions & { resolve: (ok: boolean) => void };

export function ConfirmModal({ pending, onClose }: { pending: Pending; onClose: (ok: boolean) => void }) {
  const { t } = useI18n();
  const [typed, setTyped] = useState('');
  const tone = pending.tone || 'danger';
  const textOk = !pending.requireText || typed.trim() === pending.requireText;
  // A destructive question, or one whose action changes a running system, starts on Cancel, so Enter right after opening does not run
  // it; typed confirmation starts on the text field.
  const startOnCancel = (tone === 'danger' || !!pending.startOnCancel) && !pending.infoOnly && !pending.requireText;

  const box = useRef<HTMLDivElement>(null);
  // Escape (topmost dialog only), initial focus on the autoFocus control, Tab kept inside, focus back to the opener.
  useModalFocus(box, true, () => onClose(false), { bodySelector: '[data-confirm-body]', capture: true });

  const Icon = tone === 'danger' ? AlertTriangle : Info;
  return (
    <div
      className="fixed inset-0 z-[10000] flex items-center justify-center qs-scrim p-4"
      role="dialog"
      aria-modal="true"
      aria-labelledby="qs-confirm-title"
      data-testid={pending.testIds?.dialog ?? 'confirm-modal'}
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose(false);
      }}
    >
      <div ref={box} tabIndex={-1} className="w-full max-w-md rounded-lg border border-border bg-surface shadow-overlay outline-none" data-confirm-body>
        <div className="flex items-start gap-3 px-5 pt-5">
          <span className={`mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center ${tone === 'danger' ? 'text-danger' : 'text-muted'}`}>
            <Icon className="h-4 w-4" />
          </span>
          <div className="min-w-0 flex-1">
            <h3 id="qs-confirm-title" className="text-sm font-semibold text-foreground">{pending.title}</h3>
            {pending.body && <div className="mt-1.5 whitespace-pre-line break-words text-xs leading-relaxed text-muted">{pending.body}</div>}
          </div>
        </div>
        {pending.requireText && (
          <div className="px-5 pt-4">
            <label className="mb-1 block text-xs text-muted" htmlFor="qs-confirm-input">
              {t('miscUi.confirmModal.typeToConfirm', { text: pending.requireText })}
            </label>
            <input
              id="qs-confirm-input"
              autoFocus
              value={typed}
              onChange={(e) => setTyped(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && textOk) onClose(true);
              }}
              autoComplete="off"
              spellCheck={false}
              data-testid="confirm-modal-input"
              className="w-full rounded-md border border-border-strong bg-background px-3 py-1.5 font-mono text-sm text-foreground focus:border-primary focus:outline-none"
            />
          </div>
        )}
        <div className="mt-5 flex justify-end gap-2 border-t border-border px-5 py-3">
          {!pending.infoOnly && (
            <Button autoFocus={startOnCancel} size="sm" variant="secondary" onClick={() => onClose(false)} data-testid={pending.testIds?.cancel ?? 'confirm-modal-cancel'}>
              {pending.cancelLabel || t('miscUi.confirmModal.cancel')}
            </Button>
          )}
          <Button
            autoFocus={!pending.requireText && !startOnCancel}
            size="sm"
            variant={tone === 'danger' && !pending.infoOnly ? 'danger' : 'primary'}
            disabled={!textOk}
            onClick={() => onClose(true)}
            data-testid={pending.testIds?.ok ?? 'confirm-modal-ok'}
          >
            {pending.confirmLabel || (pending.infoOnly ? t('miscUi.confirmModal.ok') : t('miscUi.confirmModal.confirm'))}
          </Button>
        </div>
      </div>
    </div>
  );
}

/** Promise-returning confirm: true = confirmed. The second item must be added to the component's output once. */
export function useConfirm(): [(o: ConfirmOptions) => Promise<boolean>, React.ReactElement | null] {
  const [pending, setPending] = useState<Pending | null>(null);
  const ask = useCallback(
    (o: ConfirmOptions) =>
      new Promise<boolean>((resolve) => {
        setPending((prev) => {
          prev?.resolve(false); // if a confirmation is open when a new one arrives, the old one is treated as rejected
          return { ...o, resolve };
        });
      }),
    []
  );
  const close = useCallback((ok: boolean) => {
    setPending((prev) => {
      prev?.resolve(ok);
      return null;
    });
  }, []);
  const el = pending ? <ConfirmModal key={pending.title + (pending.requireText || '')} pending={pending} onClose={close} /> : null;
  return [ask, el];
}
