// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Result of a rule preview run: who would be asked what (last 24 hours, nothing is sent). A row opens the exact mail. Same data the old inline table showed.

import React, { useState } from 'react';
import { useI18n } from '@/i18n';
import EmptyState from '@/components/ui/EmptyState';
import StatusBadge from '@/components/ui/StatusBadge';
import { Modal } from '@/components/assurance/shared';
import InfoHint from '@/components/ui/InfoHint';
import { decisionTone, type PreviewResp } from '@/components/automation/types';
import { reasonText } from '@/components/automation/format';

export default function PreviewPeopleModal({ data, name, onClose }: { data: PreviewResp; name: string; onClose: () => void }) {
  const { t } = useI18n();
  const [open, setOpen] = useState('');
  const people = data.people ?? [];
  return (
    <Modal open wide onClose={onClose} title={`${name} — ${t('automation.preview.title')}`}>
      <div className="mb-2"><InfoHint text={t('automation.preview.info')} /></div>
      <div data-testid="auto-preview-people">
        {(data.run?.notes ?? []).includes('changes_unavailable') && <p role="status" className="mb-2 text-sm text-warning" data-testid="auto-preview-unavailable">{t('automation.check.unavailable')}</p>}
        {people.length === 0 ? (
          <EmptyState size="sm" title={t('automation.preview.nobody')} />
        ) : (
          <table className="w-full text-left text-sm">
            <thead className="border-b border-border-strong text-xs text-muted">
              <tr className="h-9">
                <th className="px-2 font-normal">{t('automation.col.person')}</th>
                <th className="px-2 font-normal">{t('automation.col.decision')}</th>
                <th className="px-2 font-normal">{t('automation.col.count')}</th>
                <th className="px-2 font-normal">{t('automation.col.tables')}</th>
              </tr>
            </thead>
            <tbody>
              {people.map((p) => (
                <React.Fragment key={p.person_mail}>
                  <tr tabIndex={0} className="cursor-pointer border-t border-border hover:bg-surface-2" onClick={() => setOpen(open === p.person_mail ? '' : p.person_mail)}
                    onKeyDown={(e) => { if (e.key === 'Enter') setOpen(open === p.person_mail ? '' : p.person_mail); }} data-testid="auto-preview-row">
                    <td className="px-2 py-1.5"><span className="font-medium text-foreground">{p.person_name || '—'}</span> <span className="text-muted">{p.person_mail}</span></td>
                    <td className="px-2 py-1.5"><StatusBadge tone={decisionTone(p.decision)} label={t(`automation.dec.${p.decision}`)} />{p.reason ? <span className="ml-1 text-muted">{reasonText(t, p.reason)}</span> : null}</td>
                    <td className="px-2 py-1.5 tabular-nums">{p.count}</td>
                    <td className="px-2 py-1.5 text-muted">{(p.tables ?? []).join(', ')}</td>
                  </tr>
                  {open === p.person_mail && (
                    <tr className="border-t border-border bg-surface-2"><td colSpan={4} className="px-2 py-2"><p className="text-sm font-medium text-foreground">{p.subject}</p><pre className="mt-1 whitespace-pre-wrap font-sans text-sm text-foreground" data-testid="auto-preview-body">{p.body}</pre></td></tr>
                  )}
                </React.Fragment>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </Modal>
  );
}
