// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// In-app confirmation dialog: replaces the browser's own window.confirm dialog.
// Usage: const { confirm, dialog } = useConfirm(); ... if (!(await confirm({ title, body }))) return; ... add {dialog} to the JSX.

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { useI18n } from '@/i18n';
import { Btn, Modal } from '@/components/assurance/shared';

export interface ConfirmOptions {
  title: React.ReactNode;
  body?: React.ReactNode;
  /** Text of the confirm button; "Confirm" if not given. */
  confirmLabel?: string;
  /** Hard-to-undo action: the confirm button uses the danger color and the dialog starts on Cancel (Enter does not confirm). Default true. */
  danger?: boolean;
  /** The work behind the button (e.g. the DELETE call). While it runs the dialog stays open, the confirm button shows busy and both buttons are disabled
   *  (no double click); the dialog closes and confirm() resolves true when it finishes. */
  run?: () => Promise<unknown>;
}

export function useConfirm(): { confirm: (o: ConfirmOptions) => Promise<boolean>; dialog: React.ReactNode } {
  const { t } = useI18n();
  const [opts, setOpts] = useState<ConfirmOptions | null>(null);
  const [busy, setBusy] = useState(false);
  const running = useRef(false);
  const resolver = useRef<((v: boolean) => void) | null>(null);

  const confirm = useCallback(
    (o: ConfirmOptions) =>
      new Promise<boolean>((resolve) => {
        resolver.current?.(false); // a previous question still open is treated as dismissed
        resolver.current = resolve;
        setOpts(o);
      }),
    [],
  );
  const accept = useCallback(async () => {
    if (running.current) return;
    const o = opts;
    if (o?.run) {
      running.current = true;
      setBusy(true);
      try { await o.run(); } finally { running.current = false; setBusy(false); }
    }
    done(true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [opts]);
  const done = useCallback((v: boolean) => {
    const r = resolver.current;
    resolver.current = null;
    setOpts(null);
    r?.(v);
  }, []);
  // When the component unmounts, a pending question is treated as dismissed (so the awaiting promise does not hang).
  useEffect(() => () => resolver.current?.(false), []);

  const dialog = (
    <Modal
      open={!!opts}
      onClose={() => { if (!running.current) done(false); }}
      dismissible={!busy}
      title={opts?.title ?? ''}
      footer={
        <>
          <Btn onClick={() => done(false)} disabled={busy} testId="confirm-cancel" initialFocus={opts?.danger !== false}>
            {t('assurance.common.cancel')}
          </Btn>
          <Btn variant={opts?.danger === false ? 'primary' : 'danger'} onClick={() => void accept()} loading={busy} disabled={busy} testId="confirm-ok">
            {opts?.confirmLabel || t('assurance.common.confirm')}
          </Btn>
        </>
      }
    >
      {opts?.body ? <div className="text-sm text-foreground leading-relaxed">{opts.body}</div> : null}
    </Modal>
  );
  return { confirm, dialog };
}
