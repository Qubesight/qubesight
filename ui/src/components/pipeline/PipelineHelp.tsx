// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Pipeline tab explanations live behind the (i) next to the page title (HubShell `info`); tab bodies carry no explanation line.
// Text: a one-sentence summary plus "How does it work?" items (pipeWiz.help.<id>.*). The user guide has the full description.

import React from 'react';
import { useI18n } from '@/i18n';

export type PipelineHelpId = 'flow' | 'rules' | 'unparsed' | 'ingest' | 'trace' | 'threat';

const MORE: Record<PipelineHelpId, number> = { flow: 3, rules: 3, unparsed: 4, ingest: 4, trace: 2, threat: 3 };

/** Body of the title (i): summary sentence + items. The subtitle line has its own key (pipeWiz.help.<id>.sub, <= 90 characters). */
export function usePipelineHelp(id: PipelineHelpId): { subtitle: string; info: React.ReactNode } {
  const { t } = useI18n();
  const items = Array.from({ length: MORE[id] }, (_, i) => t(`pipeWiz.help.${id}.more${i + 1}`));
  return {
    subtitle: t(`pipeWiz.help.${id}.sub`),
    info: (
      <div className="space-y-1.5" data-testid={`pipeline-help-${id}`}>
        <p>{t(`pipeWiz.help.${id}.line`)}</p>
        <ul className="list-disc space-y-1 pl-4">
          {items.map((x, i) => (
            <li key={i}>{x}</li>
          ))}
        </ul>
      </div>
    ),
  };
}
