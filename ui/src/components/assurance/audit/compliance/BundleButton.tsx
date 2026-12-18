// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React from 'react';
import { FileArchive, FileDown } from 'lucide-react';
import { useI18n } from '@/i18n';
import InfoHint from '@/components/ui/InfoHint';
import RowActions, { type RowAction } from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { fmtBytes } from '../../shared';
import { BASE, eventsHref, shortHash, type Run } from './types';

type T = (k: string, p?: Record<string, string | number>) => string;

/**
 * Download items of a run: the evidence bundle (or "generate now" on an older run without one) and, when asked, every evidence event
 * (one CSV per evidence + manifest.csv, a live streamed query that is separate from the bundle).
 */
export function bundleItems(run: Run, onGenerate: (r: Run) => void, t: T, withEvents: boolean): RowAction[] {
  const b = run.bundle;
  const items: RowAction[] = [];
  if (!b) {
    items.push({ id: 'bundle-generate', label: t('compliance.bundle.generateShort'), icon: FileArchive, title: t('compliance.bundle.generateInfo'), onSelect: () => onGenerate(run), testId: 'compliance-bundle-generate' });
  } else if (b.state !== 'generating' && b.state !== 'failed') {
    items.push({ id: 'bundle', label: t('compliance.bundle.button'), icon: FileArchive, href: `${BASE}/runs/${run.id}/bundle`, download: true, title: b.manifest_sha256, testId: 'compliance-bundle-download' });
  }
  if (withEvents) items.push({ id: 'events', label: t('compliance.events.allShort'), icon: FileDown, href: eventsHref(run.id), download: true, title: t('compliance.events.allInfo'), testId: 'compliance-events-download' });
  return items;
}

/** State of the run's evidence bundle as badges: generating, failed, size + manifest digest, live label, cut files. */
export function BundleState({ run }: { run: Run }) {
  const { t } = useI18n();
  const b = run.bundle;
  if (!b) {
    return (
      <span className="inline-flex items-center gap-1">
        <StatusBadge tone="neutral" label={t('compliance.bundle.none')} />
        <InfoHint text={t('compliance.bundle.generateInfo')} />
      </span>
    );
  }
  if (b.state === 'generating') return <StatusBadge tone="running" label={t('compliance.bundle.generating')} />;
  if (b.state === 'failed') return <StatusBadge tone="danger" label={t('compliance.bundle.failed')} />;
  return (
    <span className="inline-flex flex-wrap items-center gap-1.5 text-xs" data-testid="compliance-bundle">
      <span className="inline-flex items-center gap-1 whitespace-nowrap text-muted" title={b.manifest_sha256}>
        {t('compliance.bundle.size', { size: fmtBytes(b.bytes), n: b.files })}
        <InfoHint text={t('compliance.bundle.hash', { hash: shortHash(b.manifest_sha256) })} />
      </span>
      {b.live && (
        <span className="inline-flex items-center gap-0.5">
          <StatusBadge tone="warn" label={t('compliance.bundle.live')} />
          <InfoHint text={t('compliance.bundle.liveInfo')} />
        </span>
      )}
      {b.truncated_files > 0 && <StatusBadge tone="warn" label={t('compliance.bundle.truncated', { n: b.truncated_files })} />}
    </span>
  );
}

/** "Downloads" menu next to the PDF: evidence bundle (or generate) and all evidence events, with the bundle state beside it. */
export default function BundleButton({ run, onGenerate }: { run: Run; onGenerate: (r: Run) => void }) {
  const { t } = useI18n();
  return (
    <span className="inline-flex flex-wrap items-center gap-2">
      <RowActions buttonLabel={t('compliance.downloads')} items={bundleItems(run, onGenerate, t, true)} testId="compliance-downloads" />
      <BundleState run={run} />
    </span>
  );
}
