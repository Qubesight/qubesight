// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Pipeline -> Parsing (stage 1: reading a line). One sub-tab row:
//   - Built-in parsers: parsers shipped with the product and what they read in the last 24 hours
//   - Your rules: parse rules (PARSER_RULE) for syslog lines, and the wizard
//   - Unrecognized logs: lines no parser recognised; they are NOT written to the event table (queue)
// The legacy ?section=unparsed link opens Unrecognized logs.

import React, { useCallback, useEffect, useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { useI18n } from '@/i18n';
import { useSubTab } from '@/components/shell/SubTabs';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import { lazyTab } from '@/components/shell/lazyTab';
import { apiErrorText } from '@/lib/apiError';
import StatusBadge from '@/components/ui/StatusBadge';
import BuiltinParsersView, { type BuiltinInfo } from './BuiltinParsersView';

const SystemRulesView = lazyTab<{ scope: 'parse' }>(() => import('./SystemRulesView'));
const LogStreamView = lazyTab(() => import('./LogStreamView'));

const SUBS = ['builtin', 'parse', 'unparsed'];

export default function ParseRulesView() {
  const { t } = useI18n();
  const sp = useSearchParams();
  const [sub, setSub] = useSubTab(SUBS, sp.get('section') === 'unparsed' ? 'unparsed' : undefined);
  const [builtin, setBuiltin] = useState<BuiltinInfo | null>(null);
  const [builtinErr, setBuiltinErr] = useState<string | null>(null);
  const loadBuiltin = useCallback(() => {
    fetch('/api/v1/system/parsers/builtin')
      .then(async (res) => {
        if (!res.ok) throw new Error(apiErrorText(await res.text().catch(() => '')) || `HTTP ${res.status}`);
        setBuiltin(await res.json());
        setBuiltinErr(null);
      })
      .catch((e: unknown) => setBuiltinErr(e instanceof Error ? e.message : String(e)));
  }, []);
  useEffect(() => {
    loadBuiltin();
  }, [loadBuiltin]);
  const queue = builtin?.unparsed_queue.rows ?? 0;
  return (
    <div className="flex-1 min-h-0 flex flex-col px-6 pt-3 pb-4 gap-3">
      <SegmentedFilter
        testId="parse-subtabs"
        className="self-start"
        label={t('pipeFlow.subView')}
        value={sub}
        onChange={setSub}
        options={[
          { id: 'builtin', testId: 'subtab-builtin', label: t('pipeFlow.parseTabs.builtin'), count: builtin ? builtin.parsers.filter((p) => p.rows_24h > 0).length : undefined },
          { id: 'parse', testId: 'subtab-parse', label: t('pipeFlow.parseTabs.rules'), count: builtin && builtin.user_rules.length ? builtin.user_rules.length : undefined },
          {
            id: 'unparsed',
            testId: 'subtab-unparsed',
            label: <>{t('pipeFlow.parseTabs.unparsed')}{queue > 0 && <StatusBadge tone="warn" dot={false} label={queue} testId="unparsed-badge" />}</>,
          },
        ]}
      />
      {/* Sub-views use a full-height root; this container sizes them to the remaining height. */}
      <div className="flex-1 min-h-0 flex flex-col [&>div]:!h-auto [&>div]:!min-h-0">
        {sub === 'builtin' && (
          <div className="flex-1 min-h-0 overflow-auto">
            <BuiltinParsersView info={builtin} error={builtinErr} onOpenUnparsed={() => setSub('unparsed')} onOpenRules={() => setSub('parse')} />
          </div>
        )}
        {sub === 'parse' && <SystemRulesView scope="parse" />}
        {sub === 'unparsed' && <LogStreamView onChanged={loadBuiltin} />}
      </div>
    </div>
  );
}
