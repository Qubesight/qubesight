// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Alert window -> "Agent note" (docs/ORCHESTRATION_AGENTS.md B4 alert_triage): the triage note an agent wrote when the alert opened. The note is written in a single
// language (the run's language = the installation's notification language; the other field is empty) and is not translated: the text in the UI language if present, otherwise the other one; if it
// differs from the UI language a small language label is shown (agentNoteView). The heading shows the agent's name in the UI language (EN: name_en if set). The text
// is Markdown: rendered with the chat's safe renderer (ChatMarkdown; HTML is not interpreted). If there is no note or the request fails (Community: empty
// list) nothing is drawn.

import React from 'react';
import { useI18n } from '@/i18n';
import { fmtRelative, fmtTime, useApi } from '@/components/assurance/shared';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';
import { agentNoteView, type AlertNote } from './types';

export default function AgentNote({ alertId }: { alertId: number }) {
  const { t, locale } = useI18n();
  const api = useApi<{ notes: AlertNote[] }>(`/api/v1/agents/alert-notes?alert=${alertId}`);
  const note = api.data?.notes?.[0];
  if (!note) return null;
  const v = agentNoteView(note, locale);
  if (!v.text) return null;
  return (
    <section className="border-t border-border pt-3" data-testid="alert-agent-note">
      <h4 className="flex flex-wrap items-baseline gap-2 text-sm font-medium text-foreground">
        {t('orch.note.title')}
        <span className="text-xs font-normal text-muted" title={fmtTime(note.created_at)}>
          {v.name} · {fmtRelative(note.created_at)}
        </span>
        {v.lang && (
          <span className="rounded border border-border px-1 text-xs font-normal uppercase text-muted" data-testid="alert-agent-note-lang">
            {v.lang}
          </span>
        )}
      </h4>
      <div className="mt-1 text-foreground" data-testid="alert-agent-note-text">
        <ChatMarkdown text={v.text} />
      </div>
    </section>
  );
}
