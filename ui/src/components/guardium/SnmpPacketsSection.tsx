// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Incoming SNMP packets (diagnostics): latest raw packets arriving on UDP 162, their statuses and a per-packet hex dump.
// Counters and the test trap live on the receiver view, so they are not repeated here. Polls every 2 s while shown and listening.

import React, { useCallback, useEffect, useState } from 'react';
import { Check, Copy, Eye, RefreshCw } from 'lucide-react';
import { formatZonedTime } from '@/lib/timezone';
import { fmtTime } from '@/lib/format';
import { Card } from '@/components/ui/Card';
import DataTable, { type Column } from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { Modal } from '@/components/assurance/shared';
import { useCopyText } from '@/lib/useCopyText';
import Button from '@/components/ui/Button';
import { SkeletonTable } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { localizeApiBody } from '@/lib/apiError';

interface RawPacket {
  id: string;
  timestamp: string;
  source_ip: string;
  length: number;
  snmp_version?: string;
  status: string;
  status_text: string;
  /** English status text (absent in old records). */
  status_text_en?: string;
  error_en?: string;
  error?: string;
  hex_dump: string;
  raw_ascii: string;
  leef_lines?: string[];
}

// Packet outcome -> badge tone: forwarded is the healthy path, rejected packets are errors, packets without a LEEF line need a look.
const PACKET_TONE: Record<string, BadgeTone> = {
  leef_forwarded: 'ok',
  no_leef: 'warn',
  bad_packet: 'danger',
  community_mismatch: 'danger',
  source_not_allowed: 'danger',
};

export default function SnmpPacketsSection() {
  const { t, locale } = useI18n();
  const stText = (p: { status: string; status_text: string; status_text_en?: string }) => (locale === 'en' ? p.status_text_en || p.status_text : p.status_text) || p.status;
  const copyText = useCopyText();
  const [packets, setPackets] = useState<RawPacket[]>([]);
  const [loaded, setLoaded] = useState(false); // skeleton until the first response arrives
  const [selected, setSelected] = useState<RawPacket | null>(null);
  const [autoRefresh, setAutoRefresh] = useState(true);
  const [copiedField, setCopiedField] = useState<string | null>(null);

  const fetchPackets = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/guardium/snmp/raw-packets?limit=50');
      if (res.ok) {
        const data = localizeApiBody(await res.json());
        if (Array.isArray(data.packets)) setPackets(data.packets);
      }
    } catch (e) {
      console.error('Failed to fetch SNMP raw packets', e);
    } finally {
      setLoaded(true);
    }
  }, []);

  useEffect(() => {
    fetchPackets();
    if (!autoRefresh) return;
    const interval = setInterval(() => {
      if (typeof document !== 'undefined' && document.hidden) return;
      fetchPackets();
    }, 2000);
    return () => clearInterval(interval);
  }, [autoRefresh, fetchPackets]);

  const copyToClipboard = async (text: string, field: string) => {
    if (!(await copyText(text))) return;
    setCopiedField(field);
    setTimeout(() => setCopiedField(null), 2000);
  };

  const columns: Column<RawPacket>[] = [
    { key: 'time', header: t('dashboard.colTime'), className: 'whitespace-nowrap tabular-nums text-muted', render: (p) => formatZonedTime(p.timestamp) },
    { key: 'src', header: t('commandCenter.thSourceIp'), className: 'whitespace-nowrap font-mono', render: (p) => p.source_ip },
    { key: 'proto', header: t('commandCenter.thProtocol'), className: 'whitespace-nowrap text-muted', render: (p) => p.snmp_version || 'v1/v2c' },
    { key: 'size', header: t('commandCenter.thSize'), className: 'whitespace-nowrap tabular-nums text-muted', render: (p) => t('commandCenter.unitBytes', { n: p.length }) },
    { key: 'status', header: t('common.status'), className: 'whitespace-nowrap', render: (p) => <StatusBadge tone={PACKET_TONE[p.status] || 'neutral'} label={stText(p)} /> },
    {
      key: 'leef', header: t('commandCenter.thRawLeef'), className: 'max-w-md truncate font-mono text-xs',
      render: (p) => <span title={p.raw_ascii}>{p.leef_lines && p.leef_lines.length > 0 ? p.leef_lines[0] : p.error ? `[${p.error}] ${p.raw_ascii.slice(0, 60)}` : p.raw_ascii.slice(0, 80)}</span>,
    },
  ];

  const copyBtn = (field: string, text: string, label: string) => (
    <Button variant="ghost" size="sm" onClick={() => void copyToClipboard(text, field)}>
      {copiedField === field ? <Check className="w-3.5 h-3.5 text-success" /> : <Copy className="w-3.5 h-3.5" />}
      {copiedField === field ? t('commandCenter.copied') : label}
    </Button>
  );

  return (
    <Card
      variant="setting"
      heading={<span className="inline-flex items-center gap-2">{t('guardIngest.packetsTitle')}{packets.length > 0 && <span className="text-xs tabular-nums text-muted">{packets.length}</span>}</span>}
      info={t('guardIngest.packetsDesc')}
      testId="snmp-packets"
      actions={
        <>
          <Button
            variant="ghost"
            size="sm"
            onClick={() => setAutoRefresh((p) => !p)}
            aria-pressed={autoRefresh}
            title={t('commandCenter.snmpAutoRefreshTitle')}
            data-testid="snmp-packets-live"
          >
            <StatusBadge tone={autoRefresh ? 'running' : 'neutral'} pulse={autoRefresh} label={autoRefresh ? t('commandCenter.snmpListening') : t('commandCenter.snmpStopped')} />
          </Button>
          <Button variant="ghost" size="icon-sm" onClick={fetchPackets} title={t('common.refresh')} aria-label={t('common.refresh')}>
            <RefreshCw className="w-3.5 h-3.5" />
          </Button>
        </>
      }
    >
      {!loaded && packets.length === 0 ? (
        <SkeletonTable rows={5} cols={6} />
      ) : (
        // The table takes the remaining screen height; the page does not scroll, the table scrolls inside itself.
        <div className="max-h-[480px] fit:max-h-[calc(100vh-18rem)] overflow-auto custom-scrollbar">
          <DataTable
            columns={columns}
            rows={packets}
            rowKey={(p) => p.id}
            dense
            stickyHeader
            testId="snmp-packets-table"
            rowTestId="snmp-packet-row"
            onRowClick={(p) => setSelected(p)}
            rowLabel={(p) => t('commandCenter.modalTitle', { id: p.id })}
            rowActions={(p) => (
              <RowActions
                menuLabel={t('commandCenter.modalTitle', { id: p.id })}
                items={[{ id: 'hex', label: t('commandCenter.hexDump'), icon: Eye, onSelect: () => setSelected(p), testId: 'snmp-packet-hex' }]}
              />
            )}
            emptyTitle={t('commandCenter.snmpEmptyTitle')}
            emptyDescription={`${t('commandCenter.snmpEmptyDescLead')}${t('commandCenter.snmpEmptyDescStrong')}${t('commandCenter.snmpEmptyDescTail')}`}
          />
        </div>
      )}

      {/* Packet detail: status, parsed LEEF line, printable text and full hex dump. */}
      <Modal
        open={!!selected}
        onClose={() => setSelected(null)}
        size="xl"
        testId="snmp-packet-dialog"
        title={selected ? <span className="font-mono">{t('commandCenter.modalTitle', { id: selected.id })}</span> : ''}
        footer={<Button variant="secondary" size="sm" onClick={() => setSelected(null)}>{t('common.close')}</Button>}
      >
        {selected && (
          <div className="space-y-4 text-xs">
            <MetaList items={[
              { label: t('common.status'), value: <StatusBadge tone={PACKET_TONE[selected.status] || 'neutral'} label={stText(selected)} /> },
              { label: t('commandCenter.thSourceIp'), value: <span className="font-mono">{selected.source_ip}</span> },
              { label: t('commandCenter.thSize'), value: t('commandCenter.unitBytes', { n: selected.length }) },
              { label: t('dashboard.colTime'), value: fmtTime(selected.timestamp) },
              { label: t('commandCenter.thProtocol'), value: selected.snmp_version || 'v1/v2c' },
            ]} />
            {selected.error && <Notice tone="danger">{t('commandCenter.parseError', { error: locale === 'en' ? selected.error_en || selected.error : selected.error })}</Notice>}

            {selected.leef_lines && selected.leef_lines.length > 0 && (
              <div className="space-y-1.5">
                <div className="flex items-center justify-between text-xs font-medium text-muted">
                  <span>{t('commandCenter.leefSection')}</span>
                  {copyBtn('leef', selected.leef_lines.join('\n'), t('commandCenter.copyLeef'))}
                </div>
                {selected.leef_lines.map((line, idx) => (
                  <div key={idx} className="p-3 rounded-lg border border-border break-all select-all font-mono text-xs text-foreground">{line}</div>
                ))}
              </div>
            )}

            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs font-medium text-muted">
                <span>{t('commandCenter.asciiSection')}</span>
                {copyBtn('ascii', selected.raw_ascii, t('commandCenter.copyText'))}
              </div>
              <div className="p-3 rounded-lg bg-surface-2 border border-border text-foreground leading-relaxed break-all select-all max-h-36 overflow-y-auto custom-scrollbar font-mono text-xs">
                {selected.raw_ascii}
              </div>
            </div>

            <div className="space-y-1.5">
              <div className="flex items-center justify-between text-xs font-medium text-muted">
                <span>{t('commandCenter.hexSection')}</span>
                {copyBtn('hex', selected.hex_dump, t('commandCenter.copyHex'))}
              </div>
              <pre className="p-3.5 rounded-lg bg-surface-2 border border-border text-foreground font-mono text-xs leading-tight overflow-x-auto custom-scrollbar select-all">
                {selected.hex_dump}
              </pre>
            </div>
          </div>
        )}
      </Modal>
    </Card>
  );
}
