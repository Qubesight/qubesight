// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useEffect, useState } from 'react';
import { Mail, RotateCcw, Save } from 'lucide-react';
import { Btn, BtnLink } from '@/components/assurance/shared';
import { useTimeZone } from '@/lib/timezone';
import { useI18n } from '@/i18n';
import SessionTimeoutCard from './SessionTimeoutCard';
import { useConfigAccess } from '@/components/shell/useConfigAccess';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { useAccess } from '@/components/shell/useAccess';
import { READ_ROLES, allowed } from '@/lib/nav';
import { useAuth } from '@/lib/auth';
import AppearanceSettings from '@/components/ui/AppearanceSettings';
import { resetInfoBoxes } from '@/components/ui/InfoBox';
import { Card } from '@/components/ui/Card';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import Toolbar from '@/components/ui/Toolbar';

const inputClass = 'w-full h-8 rounded-md border border-border-strong bg-background px-2.5 text-sm text-foreground';

export default function GeneralSettingsView() {
  const { t } = useI18n();
  const { timeZone, setTimeZone, formatDateTime, options: tzOptions } = useTimeZone();
  // The display time zone is a product setting: only an administrator changes it (the server answers 403 to other roles).
  const { canConfigure } = useConfigAccess();
  const { user } = useAuth();
  const [tipsReset, setTipsReset] = useState(false);
  // The outgoing mail server lives under Notifications; this shortcut is shown only to roles that can open it.
  const access = useAccess();
  const showMailPointer = allowed({ capability: 'alert_delivery', roles: READ_ROLES }, access);
  // Explicit Save like every other setting card, so a mis-click in the list does not change the product time zone.
  const [tzDraft, setTzDraft] = useState(timeZone);
  const [tzSaving, setTzSaving] = useState(false);
  const [tzNotice, setTzNotice] = useState<{ ok: boolean; text: string } | null>(null);
  useEffect(() => { setTzDraft(timeZone); }, [timeZone]);
  const saveTimeZone = async () => {
    setTzSaving(true); setTzNotice(null);
    try {
      await setTimeZone(tzDraft);
      setTzNotice({ ok: true, text: t('settings.notices.timezoneSaved') });
    } catch (error) {
      setTzNotice({ ok: false, text: error instanceof Error ? error.message : t('settings.errors.timezoneSaveFailed') });
    } finally { setTzSaving(false); }
  };

  return (
    <div className="p-5 space-y-4 w-full min-w-0" data-testid="settings-general">
      <Toolbar
        meta={tipsReset ? <span role="status" data-testid="settings-tips-reset">{t('settings.tipsReset')}</span> : undefined}
        actions={
          <>
            <span data-testid="settings-show-tips">
              <Btn onClick={() => { resetInfoBoxes(user?.id || 'anon'); setTipsReset(true); }} testId="settings-show-tips-btn">
                <RotateCcw className="h-4 w-4" /> {t('info.showTipsAgain')}
              </Btn>
            </span>
            {showMailPointer && (
              <span data-testid="settings-mail-moved">
                <BtnLink href="/settings?tab=notify"><Mail className="h-4 w-4" /> {t('settings.mail.shortTitle')}</BtnLink>
              </span>
            )}
          </>
        }
      />
      <div className="grid grid-cols-1 xl:grid-cols-2 gap-4 items-stretch">
        <Card variant="setting" heading={t('sidebarX.appearance.title')} info={t('sidebarX.appearance.info')} testId="settings-appearance-card">
          <div data-testid="settings-appearance"><AppearanceSettings idPrefix="settings-appearance" /></div>
        </Card>
        <Card
          variant="setting"
          heading={t('settings.timezone.title')}
          info={t('settings.timezone.description')}
          guide="using/platform/settings/"
          testId="settings-timezone-card"
          footer={canConfigure
            ? <Btn variant="primary" onClick={() => void saveTimeZone()} loading={tzSaving} disabled={tzDraft === timeZone} testId="settings-timezone-save"><Save className="h-4 w-4" /> {t('common.save')}</Btn>
            : <AdminOnlyNote />}
        >
          <select value={tzDraft} disabled={!canConfigure} onChange={(event) => setTzDraft(event.target.value)} className={inputClass} data-testid="settings-timezone" aria-label={t('settings.timezone.title')}>
            {tzOptions.map((zone) => <option key={zone} value={zone}>{zone}</option>)}
          </select>
          <MetaList items={[{ label: t('settings.timezone.current'), value: <span className="font-mono tabular-nums">{formatDateTime(new Date())}</span> }]} />
          {tzNotice && <Notice tone={tzNotice.ok ? 'ok' : 'danger'} size="xs" role="status">{tzNotice.text}</Notice>}
        </Card>
      </div>
      <SessionTimeoutCard />
    </div>
  );
}
