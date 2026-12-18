// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { statusTone } from '@/components/ui/StatusBadge';
import { Btn, ErrorBox, Field, Modal, Spinner, Table, TextInput, apiCallRaw, fmtTime, useApi } from '../shared';

// Source Health -> remove a disconnected source from monitoring. Admin only; the server checks the user's own password, refuses an active
// source and writes every action to the audit log. No logs are deleted; a source that sends logs again comes back on its own.

export const REMOVABLE = new Set(['silent', 'inactive', 'historical']);

interface RemovedSource {
  asset: string;
  engine?: string;
  status?: string;
  last_event?: string;
  removed_at: string;
  removed_by: string;
}

/** Removal dialog, confirmed with the user's own password. */
export function RemoveSourcesModal({ assets, onClose, onDone }: { assets: string[]; onClose: () => void; onDone: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [password, setPassword] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const first = useRef<HTMLInputElement>(null);
  useEffect(() => {
    first.current?.focus();
  }, []);
  const submit = async () => {
    if (!password || busy) return;
    setBusy(true);
    setError('');
    const r = await apiCallRaw('POST', '/api/v1/assurance/sources/remove', { assets, password });
    setBusy(false);
    if (!r.ok) {
      setPassword('');
      setError(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
      return;
    }
    const removed: { asset: string }[] = r.json?.removed || [];
    const refused: { asset: string; reason: string }[] = r.json?.refused || [];
    if (removed.length > 0) toast(t('assurance.sources.remove.done', { n: removed.length }), 'success');
    for (const x of refused) toast(t(x.reason === 'active' ? 'assurance.sources.remove.refusedActive' : 'assurance.sources.remove.refusedNotFound', { asset: x.asset }), 'error');
    onDone();
  };
  return (
    <Modal
      open
      onClose={onClose}
      title={t('assurance.sources.remove.title', { n: assets.length })}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn>
          <Btn variant="danger" onClick={() => void submit()} disabled={!password} loading={busy} testId="source-remove-confirm">
            {t('assurance.sources.remove.confirm')}
          </Btn>
        </>
      }
    >
      <form
        onSubmit={(e) => {
          e.preventDefault();
          void submit();
        }}
        className="space-y-3" data-testid="source-remove-form">
        <p className="text-xs text-foreground leading-relaxed">{t('assurance.sources.remove.body')}</p>
        <ul className="max-h-40 overflow-auto border-y border-border py-2 text-xs font-mono space-y-0.5" data-testid="source-remove-list">
          {assets.map((a) => (
            <li key={a} className="break-all">{a}</li>
          ))}
        </ul>
        {error && (
          <div role="alert" data-testid="source-remove-error">
            <ErrorBox error={error} />
          </div>
        )}
        <Field label={t('assurance.sources.remove.password')}>
          <TextInput ref={first} type="password" autoComplete="current-password" value={password} onChange={(e) => setPassword(e.target.value)} disabled={busy} data-testid="source-remove-password" />
        </Field>
      </form>
    </Modal>
  );
}

/** Removed sources and putting one back (admin). */
export function RemovedSourcesModal({ onClose, onChanged }: { onClose: () => void; onChanged: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const { data, loading, error, reload } = useApi<{ removed: RemovedSource[] }>('/api/v1/assurance/sources/removed');
  const [busy, setBusy] = useState('');
  const restore = async (asset: string) => {
    setBusy(asset);
    const r = await apiCallRaw('POST', '/api/v1/assurance/sources/restore', { assets: [asset] });
    setBusy('');
    if (!r.ok) {
      toast(r.json?.detail || r.json?.error || `HTTP ${r.status}`, 'error');
      return;
    }
    toast(t('assurance.sources.remove.restored', { asset }), 'success');
    void reload();
    onChanged();
  };
  return (
    <Modal open wide onClose={onClose} title={<span className="inline-flex items-center gap-1">{t('assurance.sources.remove.removedTitle')}<InfoHint text={t('assurance.sources.remove.removedHint')} /></span>} footer={<Btn onClick={onClose}>{t('assurance.common.close')}</Btn>}>
      {loading && !data ? (
        <Spinner />
      ) : error && !data ? (
        <ErrorBox error={error} onRetry={reload} />
      ) : (
        <Table
          rows={data?.removed}
          empty={t('assurance.sources.remove.noneRemoved')}
          rowKey={(x) => x.asset}
          columns={[
            { key: 'asset', header: t('assurance.sources.colAsset'), render: (x) => <b className="break-all">{x.asset}</b> },
            { key: 'status', header: t('assurance.sources.remove.colStatusThen'), render: (x) => (x.status ? <StatusBadge tone={statusTone(x.status)} label={t(`assurance.sources.statuses.${x.status}`)} /> : '—') },
            { key: 'last', header: t('assurance.sources.lastReceived'), render: (x) => <span className="whitespace-nowrap">{fmtTime(x.last_event || null)}</span> },
            { key: 'at', header: t('assurance.sources.remove.colRemovedAt'), render: (x) => <span className="whitespace-nowrap">{fmtTime(x.removed_at)}</span> },
            { key: 'by', header: t('assurance.sources.remove.colRemovedBy'), render: (x) => x.removed_by },
            {
              key: 'act',
              header: '',
              render: (x) => (
                <Btn size="sm" onClick={() => void restore(x.asset)} loading={busy === x.asset} testId={`source-restore-${x.asset}`}>
                  {t('assurance.sources.remove.restore')}
                </Btn>
              ),
            },
          ]}
        />
      )}
    </Modal>
  );
}
