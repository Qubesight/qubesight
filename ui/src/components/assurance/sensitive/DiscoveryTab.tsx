// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Discovery: two methods that find sensitive columns. Active scan signs in to the database and checks column names and sample values;
// discovery from logs reads the SQL text that is already monitored and never connects. The choice is kept in ?sec= (active | log) so links
// open the same method; every finding of both methods is listed in the findings tab.

import { replaceUrl } from '@/lib/urlState';
import React, { useEffect } from 'react';
import { usePathname, useRouter, useSearchParams } from 'next/navigation';
import { useI18n } from '@/i18n';
import ScanTab from './ScanTab';
import { FIT_COL } from '../fit';
import LogDiscoveryTab from './LogDiscoveryTab';
import { useCapabilities } from '@/lib/capabilities';
import EnterpriseLock, { EnterpriseBadge } from '@/components/edition/EnterpriseLock';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import InfoHint from '@/components/ui/InfoHint';

type DiscoveryMethod = 'scan' | 'log';

export default function DiscoveryTab({ canEdit, onGoFindings, onGoSources }: { canEdit: boolean; onGoFindings: (source: DiscoveryMethod) => void; onGoSources: () => void }) {
  const { t } = useI18n();
  const router = useRouter();
  const pathname = usePathname();
  const sp = useSearchParams();
  // Active scan is Enterprise (active_sensitive_scan); Community opens discovery from logs by default.
  const scanOn = useCapabilities().hasCapability('active_sensitive_scan');
  // Old ?sec=scan links meant the connection list, which is the Data sources tab now; the active-scan section is ?sec=active.
  const legacyScan = sp.get('sec') === 'scan';
  useEffect(() => {
    if (!legacyScan) return;
    const p = new URLSearchParams(sp.toString());
    p.set('tab', 'sources');
    p.delete('sec');
    router.replace(`${pathname}?${p.toString()}`);
  }, [legacyScan, sp, pathname, router]);
  const sec: DiscoveryMethod = scanOn || sp.get('sec') === 'active' ? (sp.get('sec') === 'log' ? 'log' : 'scan') : 'log';
  const pick = (next: DiscoveryMethod) => {
    const p = new URLSearchParams(sp.toString());
    p.set('sec', next === 'scan' ? 'active' : 'log');
    replaceUrl(`${pathname}?${p.toString()}`);
  };
  const options: { id: DiscoveryMethod; label: string; hint: string }[] = [
    { id: 'scan', label: t('assurance.sensitive.tabScan'), hint: t('assurance.sensitive.tabScanHint') },
    { id: 'log', label: t('assurance.sensitive.tabLog'), hint: t('assurance.sensitive.tabLogHint') },
  ];
  return (
    <div className={FIT_COL} data-testid="sensitive-discovery" data-sec={sec}>
      <div className="shrink-0 flex items-center gap-2">
        <SegmentedFilter
          label={t('assurance.sensitive.tabDiscovery')}
          value={sec}
          onChange={(v) => pick(v as DiscoveryMethod)}
          testId="discovery-method"
          options={options.map((o) => ({
            id: o.id,
            testId: `discovery-sec-${o.id}`,
            label: (
              <>
                {o.label}
                {o.id === 'scan' && !scanOn && <EnterpriseBadge className="ml-1" />}
              </>
            ),
          }))}
        />
        <InfoHint text={options.find((o) => o.id === sec)?.hint} />
      </div>
      <div className="fit:flex-1 fit:min-h-0 fit:flex fit:flex-col" data-testid={sec === 'scan' ? 'discovery-scan' : 'discovery-log'}>
        {sec === 'scan' ? (
          scanOn ? <ScanTab canEdit={canEdit} onGoFindings={() => onGoFindings('scan')} onGoSources={onGoSources} /> : <EnterpriseLock feature={t('assurance.sensitive.tabScan')} />
        ) : (
          <LogDiscoveryTab canEdit={canEdit} onGoFindings={() => onGoFindings('log')} />
        )}
      </div>
    </div>
  );
}
