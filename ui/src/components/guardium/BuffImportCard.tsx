// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Guardium Buff Usage Monitor history import (two months backfill): per-device progress, recent events and rescan.
// The card is hidden entirely if there is no device to import (or the endpoint is off: 403/404).

import React, { useCallback, useEffect, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { fetchWithRetry } from '@/lib/api';
import { formatZonedDate, formatZonedDateTime } from '@/lib/timezone';
import { fmtPct, fmtTime } from '@/lib/format';
import { valueLabel } from '@/lib/values';
import Button from '@/components/ui/Button';
import { Card, CardHeader } from '@/components/ui/Card';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import { localizeApiBody } from '@/lib/apiError';
import { useToast } from '@/components/ui/Toast';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import RowActions from '@/components/ui/RowActions';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';

interface BufferImportDevice {
  cm_ip: string;
  device_host: string;
  next_from: string;
  completed: boolean;
  updated_at: string;
  progress_percent: number;
}

interface BufferImportEvent {
  event_at: string;
  cm_ip: string;
  device_host: string;
  window_from: string;
  window_to: string;
  rows: number;
  status: string;
  detail?: string;
}

const IMPORT_STATUS_URL = '/api/v1/guardium/health/buffer-usage/import-status';

export default function BuffImportCard() {
  const { t } = useI18n();
  // Restarting the import is admin-only (the server returns 403 to other roles).
  const { canConfigure } = useConfigAccess();
  const [devices, setDevices] = useState<BufferImportDevice[]>([]);
  const [events, setEvents] = useState<BufferImportEvent[]>([]);
  const [visible, setVisible] = useState(false);
  const [restarting, setRestarting] = useState<string | null>(null);
  const [error, setError] = useState('');
  const [collecting, setCollecting] = useState(false);
  const toast = useToast();

  // Import now: runs the current and reconciliation reads immediately.
  const collectNow = async () => {
    setCollecting(true);
    try {
      const result = await fetchWithRetry<{ results: Array<{ rows: number; reconciled_rows: number; collector_host: string; error?: string }> }>('/api/v1/guardium/health/buffer-usage', { method: 'POST', timeoutMs: 190_000, maxRetries: 0 });
      if (!result.ok || !result.data) throw new Error(result.error || t('healthC.practices.collectFailed'));
      const failures = result.data.results.filter((item) => item.error);
      const count = result.data.results.reduce((sum, item) => sum + item.rows, 0);
      const reconciled = result.data.results.reduce((sum, item) => sum + (item.reconciled_rows || 0), 0);
      toast(failures.length ? t('healthC.practices.collectPartial', { count, reconciled, hosts: failures.map((item) => item.collector_host || 'CM').join(', '), error: failures[0].error || '' }) : t('healthC.practices.collectSuccess', { count, reconciled }), failures.length ? 'warning' : 'success');
      await load();
    } catch (err) {
      toast(err instanceof Error ? err.message : t('healthC.practices.collectFailed'), 'error');
    } finally { setCollecting(false); }
  };

  const load = useCallback(async () => {
    try {
      const response = await fetch(IMPORT_STATUS_URL);
      if (!response.ok) {
        if (response.status === 403 || response.status === 404) setVisible(false);
        return;
      }
      const data = localizeApiBody(await response.json());
      setDevices(Array.isArray(data.devices) ? data.devices : []);
      setEvents(Array.isArray(data.events) ? data.events : []);
      setVisible(Array.isArray(data.devices) && data.devices.length > 0);
    } catch (err) {
      console.error('buffer usage import status read failed', err);
    }
  }, []);

  useEffect(() => {
    load();
    const interval = setInterval(() => {
      if (!document.hidden) load();
    }, 10000);
    return () => clearInterval(interval);
  }, [load]);

  const restart = async (device: BufferImportDevice) => {
    setRestarting(`${device.cm_ip}/${device.device_host}`);
    setError('');
    const result = await fetchWithRetry(IMPORT_STATUS_URL, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ cm_ip: device.cm_ip, device_host: device.device_host }),
    });
    if (!result.ok) setError(result.error || `HTTP ${result.status}`);
    await load();
    setRestarting(null);
  };

  if (!visible) return null;
  const deviceState = (device: BufferImportDevice, latest?: BufferImportEvent) =>
    latest?.status === 'error' ? 'error' : device.completed ? 'completed' : latest?.status === 'running' ? 'running' : 'queued';
  const STATE_LABEL: Record<string, string> = {
    error: t('commandCenter.bufferStatusError'),
    completed: t('commandCenter.bufferStatusCompleted'),
    running: t('commandCenter.bufferStatusReading'),
    queued: t('commandCenter.bufferStatusQueued'),
  };
  const STATE_TONE: Record<string, BadgeTone> = { error: 'danger', completed: 'ok', running: 'running', queued: 'info' };
  return (
    <Card className="overflow-hidden" data-testid="guardium-buff-import">
      <CardHeader title={t('commandCenter.bufferImportTitle')} info={t('commandCenter.bufferImportDesc')} actions={
        <div className="flex items-center gap-2">
          {canConfigure && (
            <Button variant="secondary" size="sm" onClick={collectNow} loading={collecting} disabled={collecting} data-testid="buff-collect-now">
              {t('commandCenter.bufferCollectNow')}
            </Button>
          )}
          <Button variant="ghost" size="icon-sm" onClick={load} aria-label={t('common.refresh')} title={t('common.refresh')}>
            <RefreshCw className="w-3.5 h-3.5" />
          </Button>
        </div>
      } />
      {error && <div className="px-4 pt-3"><Notice tone="danger" role="alert">{error}</Notice></div>}
      {/* Wide screens: device tiles left, recent import events right, so the card stays short under the chart. */}
      <div className="xl:grid xl:grid-cols-2">
      <div className="grid gap-3 p-4 sm:grid-cols-2 content-start">
        {devices.map((device) => {
          const key = `${device.cm_ip}/${device.device_host}`;
          const latest = events.find((event) => event.cm_ip === device.cm_ip && event.device_host === device.device_host);
          const state = deviceState(device, latest);
          return <div key={key} className="rounded-lg border border-border bg-surface-2/40 p-3 space-y-2" data-testid="buff-import-device" data-state={state}>
            <div className="flex items-center justify-between gap-2 min-w-0">
              <span className="font-medium text-sm text-foreground truncate" title={device.device_host}>{device.device_host}</span>
              <div className="flex items-center gap-1 shrink-0">
                <StatusBadge tone={STATE_TONE[state]} label={STATE_LABEL[state]} pulse={state === 'running'} />
                {canConfigure && <RowActions menuLabel={t('healthC.snmp.moreActions')} testId="buff-import-actions" items={[
                  { id: 'rescan', label: restarting === key ? t('commandCenter.bufferQueueing') : t('commandCenter.bufferRescan'), icon: RefreshCw, disabled: restarting !== null, onSelect: () => restart(device), testId: 'buff-rescan' },
                ]} />}
              </div>
            </div>
            <MetaList items={[
              { label: 'CM', value: device.cm_ip },
              { label: t('healthC.snmp.metaNext'), value: fmtTime(device.next_from) },
            ]} />
            <div className="flex items-center gap-2">
              <div className="h-1.5 flex-1 rounded-full bg-border overflow-hidden" role="progressbar" aria-valuenow={device.progress_percent} aria-valuemin={0} aria-valuemax={100} aria-label={device.device_host}><div className="h-full bg-primary transition-all" style={{ width: `${device.progress_percent}%` }} /></div>
              <span className="text-xs text-muted tabular-nums">{fmtPct(device.progress_percent, 0)}</span>
            </div>
            {latest?.detail && latest.status === 'error' && <p className="text-xs text-danger break-words">{latest.detail}</p>}
          </div>;
        })}
      </div>
      <div className="border-t xl:border-t-0 xl:border-l border-border px-4 py-3">
        <h4 className="text-xs font-semibold text-foreground mb-2">{t('commandCenter.bufferEventsTitle')}</h4>
        <div className="max-h-52 xl:max-h-40 overflow-y-auto space-y-1 text-xs text-muted">
          {events.slice(0, 40).map((event, index) => <div key={`${event.cm_ip}/${event.device_host}/${event.event_at}/${index}`} className="flex flex-wrap items-center gap-x-3 gap-y-0.5 border-b border-border/40 py-1">
            <span className="tabular-nums">{formatZonedDateTime(event.event_at)}</span>
            <span className="text-foreground">{event.device_host}</span>
            <span className="tabular-nums">{event.window_from ? `${formatZonedDate(event.window_from)} → ${formatZonedDate(event.window_to)}` : ''}</span>
            <StatusBadge status={event.status} label={t('commandCenter.bufferEventRows', { status: event.status === 'reconciled' ? t('commandCenter.bufferStatusReconciled') : valueLabel('status', event.status), n: event.rows })} />
            {event.detail && <span className="break-all">{event.detail}</span>}
          </div>)}
        </div>
      </div>
      </div>
    </Card>
  );
}
