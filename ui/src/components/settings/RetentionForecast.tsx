// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Data and Backup -> Retention: a disk-fill forecast next to the retention setting. The "fits / does not fit" verdict and, while unlimited,
// the "about N more days fit" sentence come from the server in both languages; in a cluster there is one line per node.
import React from 'react';
import InfoHint from '@/components/ui/InfoHint';
import StatusBadge, { type BadgeTone } from '@/components/ui/StatusBadge';
import { useI18n } from '@/i18n';
import { useApi, useLoc } from '@/components/assurance/shared';
import { HOST_RESOURCES_URL, forecastTone, type HostResources } from '@/components/assurance/sources/hostResources';

// No badge while there is no forecast yet: the server sentence already says why.
const BADGE: Partial<Record<ReturnType<typeof forecastTone>, { tone: BadgeTone; key: string }>> = { success: { tone: 'ok', key: 'lifecycle.retention.forecastFits' }, warning: { tone: 'warn', key: 'lifecycle.retention.forecastShort' } };

export default function RetentionForecast() {
  const { t } = useI18n();
  const loc = useLoc();
  const { data } = useApi<HostResources>(HOST_RESOURCES_URL, 0);
  const nodes = (data?.nodes || []).filter((n) => n.role !== 'witness');
  if (!nodes.length) return null;
  return (
    <div className="space-y-1 border-t border-border pt-3 text-xs" data-testid="lifecycle-forecast">
      <div className="flex items-center gap-1 font-medium text-muted">
        {t('lifecycle.retention.forecastTitle')}
        <InfoHint text={t('lifecycle.retention.forecastHint')} guide="operations/data-lifecycle/" />
      </div>
      {nodes.map((n) => {
        const tone = forecastTone(n.forecast);
        const badge = BADGE[tone];
        return (
          <div
            key={n.node || 'self'}
            className="flex flex-wrap items-center gap-2 text-foreground"
            data-testid="lifecycle-forecast-line"
            data-tone={tone}
            data-fits={n.forecast?.fits === undefined ? '' : String(n.forecast.fits)}
          >
            {badge && <StatusBadge tone={badge.tone} label={t(badge.key)} />}
            {data?.cluster && <span className="font-medium">{n.node}</span>}
            <span className="min-w-0">{n.forecast_text ? loc(n.forecast_text) : t('lifecycle.retention.forecastNone')}</span>
          </div>
        );
      })}
    </div>
  );
}
