// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// One click from an alert, ticket or unmapped-account row: "mark as application account" (kind=service in the account directory).
// A marked account is skipped by the intent e-mail and the sensitive-read alert. The same button undoes only what it did.
// Roles: admin, analyst, access manager (account rows only). Other roles see the state badge only.

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import { Btn, apiCall, useApi } from '@/components/assurance/shared';
import StatusBadge from '@/components/ui/StatusBadge';

export const SERVICE_MARK_URL = '/api/v1/assurance/identity/service-mark';

export interface ServiceMarkState {
  db_user: string;
  server: string;
  service: boolean;
  marked: boolean;
}

type Props =
  | { source: 'alert' | 'ticket'; refId: string; dbUser?: never; server?: never; initialService?: never; onChanged?: (undo: boolean) => void; onOptimistic?: never }
  | { source: 'account'; refId?: never; dbUser: string; server: string; initialService: boolean; onChanged?: (undo: boolean) => void; onOptimistic?: (undo: boolean) => void };

export function canMarkService(role: string, source: string): boolean {
  if (role === 'access_manager') return source === 'account';
  return role === 'admin' || role === 'analyst';
}

export default function ServiceMarkButton(p: Props) {
  const { t } = useI18n();
  const { user } = useAuth();
  const toast = useToast();
  const role = canonicalRole(user?.role);
  const can = canMarkService(role, p.source);
  // Alerts and tickets read the state from the server (it derives the account from evidence); an account row gets it from the list.
  const stateUrl = p.source === 'account' ? null : `${SERVICE_MARK_URL}?source=${p.source}&ref=${encodeURIComponent(p.refId)}`;
  const st = useApi<ServiceMarkState>(stateUrl);
  const [local, setLocal] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);
  if (p.source !== 'account' && (st.error || !st.data)) return null;
  const service = local ?? (p.source === 'account' ? p.initialService : !!st.data?.service);

  const run = async (undo: boolean) => {
    setBusy(true);
    const body = p.source === 'account' ? { source: 'account', db_user: p.dbUser, server: p.server, undo } : { source: p.source, ref: p.refId, undo };
    const call = apiCall<{ changed: boolean; state: ServiceMarkState; items_resolved?: number; tickets_closed?: string[] }>('POST', SERVICE_MARK_URL, body);
    // Optimistic: the row leaves its list at once (the caller removes it); the server answer below confirms or the caller reloads the truth.
    if (p.source === 'account') p.onOptimistic?.(undo);
    const r = await call;
    setBusy(false);
    if (!r.ok || !r.data) {
      toast(r.error, 'error');
      if (p.source === 'account') p.onChanged?.(undo); // rolled back: the caller reads the server's list again
      return;
    }
    setLocal(!!r.data.state?.service);
    const settled = !undo && ((r.data.items_resolved ?? 0) > 0 || (r.data.tickets_closed?.length ?? 0) > 0);
    toast(settled ? `${t('serviceMark.done')} ${t('serviceMark.settled', { n: r.data.items_resolved ?? 0, t: r.data.tickets_closed?.length ?? 0 })}` : t(undo ? 'serviceMark.undone' : 'serviceMark.done'), 'success');
    if (stateUrl) void st.reload();
    p.onChanged?.(undo);
  };

  if (service) {
    return (
      <span className="inline-flex items-center gap-1.5" data-testid="service-mark" data-state="service">
        <StatusBadge tone="neutral" label={t('serviceMark.badge')} />
        {can && (
          <Btn size="sm" variant="ghost" loading={busy} onClick={() => void run(true)} testId="service-mark-undo">
            {t('serviceMark.undo')}
          </Btn>
        )}
      </span>
    );
  }
  if (!can) return null;
  return (
    <span className="inline-flex items-center gap-1" data-testid="service-mark" data-state="person">
      <Btn size="sm" variant="secondary" loading={busy} onClick={() => void run(false)} testId="service-mark-btn">
        {t('serviceMark.mark')}
      </Btn>
      <InfoHint text={t('serviceMark.info')} />
    </span>
  );
}
