// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { CheckCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Modal, TextInput, apiCallRaw, fmtTimeSec, useApi } from '../shared';

interface StoreEvent {
  id: number;
  at: string;
  key: string;
  kind: string;
  detail: string;
  detail_en?: string;
  healed: boolean;
  acknowledged_at?: string;
  acknowledged_by?: string;
  ack_note?: string;
}

/**
 * Tampering events in the locked store (last 30 days) and the administrator's "investigated" mark: the alarm closes, the record and the
 * audit trail stay. Repeating events of the same kind collapse into one row with a count. The card is hidden when there is no event.
 */
export default function StoreEventsPanel({ canAck, onChanged }: { canAck: boolean; onChanged: () => void }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const ev = useApi<{ events: StoreEvent[] }>('/api/v1/assurance/coldtier/store-events');
  const [open, setOpen] = useState<StoreEvent | null>(null);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const events = ev.data?.events || [];
  if (!events.length) return null;
  const ack = async (id: number) => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', `/api/v1/assurance/coldtier/store-events/${id}/ack`, { note });
    setBusy(false);
    if (!r.ok) {
      setErr(r.json?.detail || r.json?.error || t('assurance.coldtier.late.httpError', { s: r.status }));
      return;
    }
    setOpen(null);
    setNote('');
    toast(t('assurance.coldtier.events.acked'), 'success');
    void ev.reload();
    onChanged();
  };
  return (
    <Card>
      <CardHeader title={t('assurance.coldtier.events.title')} info={t('assurance.coldtier.events.hint')} />
      <div className="p-2" data-testid="coldtier-store-events">
        <DataTable<StoreEvent>
          dense
          rows={events}
          rowKey={(e) => e.id}
          groupBy={{ key: (e) => `${e.kind}|${e.acknowledged_at ? 'closed' : 'open'}` }}
          rowActions={(e) =>
            canAck && !e.acknowledged_at ? (
              <RowActions
                items={[
                  {
                    id: 'ack',
                    label: t('assurance.coldtier.events.ack'),
                    icon: CheckCheck,
                    onSelect: () => {
                      setOpen(e);
                      setNote('');
                      setErr('');
                    },
                    testId: `coldtier-event-ack-${e.id}`,
                  },
                ]}
              />
            ) : null
          }
          columns={[
            { key: 'kind', header: t('assurance.coldtier.events.colKind'), render: (e) => <span className="font-medium">{t(`assurance.coldtier.events.kind.${e.kind}`)}</span> },
            { key: 'healed', header: t('assurance.coldtier.events.colHealed'), render: (e) => <StatusBadge tone={e.healed ? 'ok' : 'danger'} label={e.healed ? t('assurance.coldtier.events.healed') : t('assurance.coldtier.events.notHealed')} /> },
            { key: 'at', header: t('assurance.coldtier.events.colAt'), render: (e) => <span className="whitespace-nowrap">{fmtTimeSec(e.at)}</span> },
            { key: 'key', header: t('assurance.coldtier.events.colKey'), render: (e) => <span className="block max-w-[260px] break-all font-mono text-xs text-muted">{e.key}</span> },
            { key: 'detail', header: t('assurance.coldtier.events.colDetail'), render: (e) => <span className="block max-w-[360px] break-words text-xs">{(locale === 'en' && e.detail_en) || e.detail}</span> },
            {
              key: 'ack',
              header: t('assurance.coldtier.events.colAck'),
              render: (e) =>
                e.acknowledged_at ? (
                  <span className="block text-xs leading-tight">
                    <StatusBadge tone="ok" label={t('assurance.coldtier.events.closed')} />
                    <span className="mt-0.5 block text-muted">{t('assurance.coldtier.events.ackBy', { by: e.acknowledged_by || '', at: fmtTimeSec(e.acknowledged_at) })}</span>
                    {e.ack_note && <span className="block break-words text-muted">{t('assurance.coldtier.events.note', { note: e.ack_note })}</span>}
                  </span>
                ) : (
                  <StatusBadge tone="danger" label={t('assurance.coldtier.events.open')} />
                ),
            },
          ]}
        />
      </div>
      {open && (
        <Modal
          open
          onClose={() => setOpen(null)}
          title={t('assurance.coldtier.events.ackTitle')}
          footer={
            <>
              <Btn variant="ghost" onClick={() => setOpen(null)}>{t('assurance.common.cancel')}</Btn>
              <Btn variant="primary" loading={busy} disabled={!note.trim()} onClick={() => void ack(open.id)} testId={`coldtier-event-ack-save-${open.id}`}>
                {t('assurance.coldtier.events.ackSave')}
              </Btn>
            </>
          }
        >
          <p className="text-sm text-foreground">
            {t(`assurance.coldtier.events.kind.${open.kind}`)} <span className="text-muted">{fmtTimeSec(open.at)}</span>
          </p>
          <TextInput value={note} maxLength={500} placeholder={t('assurance.coldtier.events.notePlaceholder')} aria-label={t('assurance.coldtier.events.notePlaceholder')} onChange={(x) => setNote(x.target.value)} />
          {err && <ErrorBox error={err} />}
        </Modal>
      )}
    </Card>
  );
}
