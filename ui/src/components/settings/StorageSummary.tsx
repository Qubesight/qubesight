// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// "Where your data is kept, and for how long": retention is spread over three places: hot data and the disk guard (this tab), the cold /
// locked archive (Assurance -> Audit and Integrity -> Immutable archive) and the configuration backups (Data and Backup -> Backup settings).
// This card summarises the three at a glance and links each row to its details; the setting forms stay where they are.
// StorageSummaryLink: the one-line "full summary" link on the Immutable archive tab (another hub).

import React, { useEffect, useMemo, useState } from 'react';
import Link from 'next/link';
import { ArrowRight } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { fmtNum, fmtPct } from '@/lib/format';
import { hubTabVisible, leafVisible, navLeaf } from '@/lib/nav';
import { useAccess } from '@/components/shell/useAccess';
import { Skeleton } from '@/components/ui/Skeleton';
import { CardHeader } from '@/components/ui/Card';
import { apiGet } from '@/components/assurance/shared';
import type { ColdTierConfigView } from '@/components/assurance/archive/types';
import type { BackupConfig, BackupKeyStatus } from '@/components/assurance/continuity/types';

const ARCHIVE_HREF = '/assurance/audit?tab=archive';
const BACKUP_HREF = '/data?tab=config';
const LIFECYCLE_HREF = '/data?tab=retention';

/** Whether the sidebar leaf is visible in this context (show the link only when it can be opened). */
function useLeafVisible(id: string): boolean {
  const access = useAccess();
  return useMemo(() => {
    const leaf = navLeaf(id);
    return !!leaf && leafVisible(leaf, access);
  }, [access, id]);
}

type BackupState =
  | { kind: 'loading' }
  | { kind: 'unavailable' }
  | { kind: 'error' }
  | { kind: 'ok'; cfg: BackupConfig; key: BackupKeyStatus | null };

function Row({ label, value, sub, badge, link, testId }: {
  label: string;
  value: React.ReactNode;
  sub?: React.ReactNode;
  /** State of the row as a badge (the value itself stays in foreground text). */
  badge?: React.ReactNode;
  link?: React.ReactNode;
  testId: string;
}) {
  return (
    <li className="grid grid-cols-1 items-baseline gap-x-4 gap-y-0.5 px-4 py-2.5 md:grid-cols-[minmax(0,200px)_minmax(0,1fr)_auto]" data-testid={testId}>
      <p className="text-sm text-muted">{label}</p>
      <div className="min-w-0">
        <p className="flex flex-wrap items-center gap-2 text-sm font-medium text-foreground">{badge}{value}</p>
        {sub && <div className="mt-0.5 text-xs text-muted">{sub}</div>}
      </div>
      {link && <div className="shrink-0 md:text-right">{link}</div>}
    </li>
  );
}

export default function StorageSummary({
  retentionDays,
  cold,
  onJump,
}: {
  /** With the Retention tab split into sub-sections, "Details" opens the matching one (otherwise it scrolls to the card on the page). */
  onJump?: (target: 'cold' | 'policy') => void;
  retentionDays: number;
  /** undefined: not read yet; null: could not be read. */
  cold: ColdTierConfigView | null | undefined;
}) {
  const { t } = useI18n();
  const access = useAccess();
  const canBackup = access.hasCapability('disaster_recovery');
  const showArchive = useLeafVisible('assurance-audit');
  const showBackup = hubTabVisible('data', 'config', access);
  const [backup, setBackup] = useState<BackupState>({ kind: 'loading' });

  useEffect(() => {
    if (!canBackup) {
      setBackup({ kind: 'unavailable' });
      return;
    }
    let live = true;
    void (async () => {
      const [c, k] = await Promise.all([
        apiGet<{ config: BackupConfig }>('/api/v1/assurance/backup/config'),
        apiGet<BackupKeyStatus>('/api/v1/assurance/backup/key'),
      ]);
      if (!live) return;
      if (!c.ok || !c.data?.config) setBackup({ kind: c.status === 403 ? 'unavailable' : 'error' });
      else setBackup({ kind: 'ok', cfg: c.data.config, key: k.ok ? k.data : null });
    })();
    return () => {
      live = false;
    };
  }, [canBackup]);

  const jump = (id: string) => {
    if (onJump) onJump(id === 'lifecycle-cold' ? 'cold' : 'policy');
    else document.getElementById(id)?.scrollIntoView({ behavior: 'smooth', block: 'start' });
  };
  const linkCls = 'inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline cursor-pointer';
  const pageLink = (href: string, testId: string) => (
    <Link href={href} className={linkCls} data-testid={testId}>
      {t('lifecycle.summary.details')} <ArrowRight className="w-3 h-3" />
    </Link>
  );
  const pending = <Skeleton className="h-4 w-40 mt-1" />;

  // Hot data: with the locked archive on, the hot window limits ClickHouse (days or disk %), otherwise the retention period. Disk usage and
  // thresholds are not repeated here: they are on the Disk status card right below.
  const coldOn = !!cold && cold.mode !== 'off';
  let hotValue: React.ReactNode;
  if (cold === undefined) hotValue = pending;
  else if (coldOn && cold.hot_mode === 'disk') hotValue = t('lifecycle.summary.hotDisk', { pct: fmtPct(cold.hot_disk_percent || 0, 0) });
  else if (coldOn) hotValue = t('lifecycle.summary.hotDays', { days: fmtNum(cold.hot_days) });
  else if (retentionDays > 0) hotValue = t('lifecycle.summary.hotDays', { days: fmtNum(retentionDays) });
  else hotValue = t('lifecycle.summary.hotUnlimited');
  const hotSub = coldOn ? t('lifecycle.summary.hotSubCold') : '';

  // Cold / locked archive.
  let coldValue: React.ReactNode;
  let coldSub: string | undefined;
  let coldBadge: React.ReactNode;
  if (cold === undefined) coldValue = pending;
  else if (cold === null) {
    coldValue = '—';
    coldSub = t('lifecycle.summary.loadFailed');
  } else if (coldOn) {
    coldBadge = <StatusBadge tone="ok" label={t('lifecycle.summary.coldOnBadge')} />;
    coldValue = t('lifecycle.summary.coldOn', { years: fmtNum(cold.cold_years) });
    coldSub = cold.mode === 'external' ? t('lifecycle.cold.modes.external') : t('lifecycle.cold.modes.local');
  } else {
    coldBadge = <StatusBadge tone="warn" label={t('lifecycle.summary.coldOff')} />;
    coldValue = null;
    coldSub = t('lifecycle.summary.coldOffSub');
  }

  // Configuration (PostgreSQL) backups: method, lock days, passphrase.
  let bValue: React.ReactNode;
  let bSub: React.ReactNode;
  let bBadge: React.ReactNode;
  if (backup.kind === 'loading') bValue = pending;
  else if (backup.kind === 'unavailable') {
    bValue = '—';
    bSub = t('lifecycle.summary.unavailable');
  } else if (backup.kind === 'error') {
    bValue = '—';
    bSub = t('lifecycle.summary.loadFailed');
  } else {
    const c = backup.cfg;
    if (c.method === 'minio') bValue = t('lifecycle.summary.backupMinio', { days: fmtNum(c.pg_lock_days) });
    else if (c.method === 'sftp') bValue = t('lifecycle.summary.backupSftp', { host: c.sftp?.host || '—' });
    else if (c.s3?.enabled) bValue = t('lifecycle.summary.backupS3', { bucket: c.s3.bucket || '—' });
    else bValue = t('lifecycle.summary.backupLocal');
    // The default passphrase is public knowledge: it does not count as "passphrase set".
    const keyDefault = !!backup.key?.set && !!backup.key?.default;
    const keySet = !!backup.key?.set && !keyDefault;
    bSub = (
      <span className="inline-flex flex-wrap items-center gap-1.5">
        {!c.enabled && <StatusBadge tone="warn" label={t('lifecycle.summary.backupOff')} testId="storage-summary-backup-off" />}
        <StatusBadge tone={keySet ? 'ok' : 'warn'} label={keySet ? t('lifecycle.summary.keySet') : keyDefault ? t('lifecycle.summary.keyDefault') : t('lifecycle.summary.keyMissingShort')} testId="storage-summary-key" />
        {!keySet && !keyDefault && <InfoHint text={t('lifecycle.summary.keyMissing')} />}
      </span>
    );
    const tone: BadgeTone = !c.enabled || (!c.method && !c.s3?.enabled) ? 'warn' : keySet ? 'ok' : 'warn';
    bBadge = <StatusBadge tone={tone} label={t(tone === 'ok' ? 'lifecycle.summary.stateOk' : 'lifecycle.summary.stateCheck')} />;
  }

  return (
    <section className="rounded-lg border border-border bg-surface text-sm" data-testid="storage-summary">
      <CardHeader title={t('lifecycle.summary.title')} info={t('lifecycle.summary.hint')} />
      <ul className="divide-y divide-border">
        <Row
          testId="storage-summary-hot"
          label={t('lifecycle.summary.hot')}
          value={hotValue}
          sub={hotSub || undefined}
          link={
            <button type="button" className={linkCls} onClick={() => jump(coldOn ? 'lifecycle-cold' : 'lifecycle-retention')} data-testid="storage-summary-hot-link">
              {t('lifecycle.summary.details')} <ArrowRight className="w-3 h-3" />
            </button>
          }
        />
        <Row
          testId="storage-summary-cold"
          label={t('lifecycle.summary.cold')}
          value={coldValue}
          sub={coldSub}
          badge={coldBadge}
          link={showArchive ? pageLink(ARCHIVE_HREF, 'storage-summary-cold-link') : undefined}
        />
        <Row
          testId="storage-summary-backup"
          label={t('lifecycle.summary.backup')}
          value={bValue}
          sub={bSub}
          badge={bBadge}
          link={showBackup ? pageLink(BACKUP_HREF, 'storage-summary-backup-link') : undefined}
        />
      </ul>
    </section>
  );
}

/** One line on the Immutable archive tab: a link to the full storage summary (not drawn when Data and Backup -> Retention is not visible). */
export function StorageSummaryLink() {
  const { t } = useI18n();
  const access = useAccess();
  const visible = useMemo(() => hubTabVisible('data', 'retention', access), [access]);
  if (!visible) return null;
  return (
    <p className="text-xs text-muted" data-testid="storage-summary-link">
      <Link href={LIFECYCLE_HREF} className="inline-flex items-center gap-1 font-medium text-primary hover:underline">
        {t('lifecycle.summary.fullLink')} <ArrowRight className="w-3 h-3" />
      </Link>
    </p>
  );
}
