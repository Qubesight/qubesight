// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Alert window -> "Asked the person" (intent mail, docs/ALERT_INTENT_MAIL.md): person tickets opened with the alert's evidence, one
// short line per ticket (awaiting suggestion / asked, awaiting reply / replied) and the ticket link. The reply text is in the ticket. A reply does not close the alert.
// If there is no ticket, no Enterprise capability, or the request fails, nothing is drawn.

import React from 'react';
import Link from 'next/link';
import { useI18n } from '@/i18n';
import { useCapabilities } from '@/lib/capabilities';
import InfoHint from '@/components/ui/InfoHint';
import { fmtRelative, fmtTime, useApi } from '@/components/assurance/shared';
import { askedLineKey, type AlertTicketLine } from './types';

export default function AlertAskedLine({ alertId }: { alertId: number }) {
  const { capabilities, hasCapability } = useCapabilities();
  if (!capabilities || !hasCapability('orchestration')) return null;
  return <Lines alertId={alertId} />;
}

function Lines({ alertId }: { alertId: number }) {
  const { t } = useI18n();
  const api = useApi<{ tickets: AlertTicketLine[] }>(`/api/v1/person-tickets/by-alert/${alertId}`);
  const list = api.data?.tickets ?? [];
  if (list.length === 0) return null;
  return (
    <section className="border-t border-border pt-3" data-testid="alert-asked">
      <h4 className="flex items-center gap-1 text-sm font-medium text-foreground">
        {t('automation.intent.line.title')}
        <InfoHint text={t('automation.intent.line.info')} />
      </h4>
      <ul className="mt-1 space-y-0.5">
        {list.map((l) => {
          const key = askedLineKey(l);
          const id = (
            <Link href={`/assurance/tickets?id=${encodeURIComponent(l.ticket_id)}`} className="font-medium text-primary hover:underline" data-testid="alert-asked-link">
              {l.ticket_id}
            </Link>
          );
          const text = t(`automation.intent.line.${key}`, { name: l.person_name || '—', id: '\u0000', when: l.replied_at ? fmtRelative(l.replied_at) : '' });
          const [before, after = ''] = text.split('\u0000');
          return (
            <li key={l.ticket_id} className={`text-sm ${key === 'answered' ? 'text-success' : 'text-foreground'}`} data-testid="alert-asked-row" data-state={key} title={l.replied_at ? fmtTime(l.replied_at) : fmtTime(l.created_at)}>
              {before}
              {id}
              {after}
              {key === 'answered' && l.ai_class ? <span className="ml-1 text-xs text-muted">· {t(`personTickets.class.${l.ai_class}`)}</span> : null}
            </li>
          );
        })}
      </ul>
    </section>
  );
}
