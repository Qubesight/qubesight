// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Guardium SNMP profile: the version and credentials applied to Guardium appliances and used by the health view's SNMP queries.
// The save endpoint (/api/v1/guardium/smtp, named after the product settings it belongs to) writes the whole settings object: what was read
// is sent back with only the SNMP fields changed (a masked community / password keeps the stored value on the server).
// Only a configuration role may change it (the server answers 403 otherwise); other roles see the fields read-only. Hidden when the
// endpoint is not available.

import React, { useEffect, useState } from 'react';
import { Save } from 'lucide-react';
import { SkeletonLine } from '@/components/ui/Skeleton';
import { CubeLoader } from '@/components/ui/CubeLoader';
import { Card } from '@/components/ui/Card';
import Button from '@/components/ui/Button';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { useI18n } from '@/i18n';
import { useConfigAccess } from '@/components/shell/useConfigAccess';

type ProductSettings = Record<string, unknown> & {
  mail_password?: string;
  snmp_version?: string;
  snmp_community?: string;
  snmp_v3_user?: string;
  snmp_v3_auth_proto?: string;
  snmp_v3_auth_password?: string;
  snmp_v3_priv_proto?: string;
  snmp_v3_priv_password?: string;
};

const inputClass = 'w-full rounded-md border border-border bg-background px-3 py-2 text-sm text-foreground';

export default function SnmpProfileCard({ className = '' }: { className?: string }) {
  const { t } = useI18n();
  const { canConfigure } = useConfigAccess();
  const [settings, setSettings] = useState<ProductSettings | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<{ ok: boolean; text: string } | null>(null);

  useEffect(() => {
    void fetchWithRetry<{ settings?: ProductSettings }>('/api/v1/guardium/smtp', { bypassCache: true, maxRetries: 0 }).then((r) => {
      if (r.ok && r.data) setSettings(r.data.settings || {});
      else setUnavailable(true);
    });
  }, []);

  const setField = (key: keyof ProductSettings, value: string) => {
    setSettings((current) => ({ ...(current || {}), [key]: value }));
  };

  const save = async () => {
    if (!settings) return;
    setSaving(true);
    setNotice(null);
    try {
      const result = await fetchWithRetry<{ status?: string; settings?: ProductSettings; error?: string }>('/api/v1/guardium/smtp', {
        method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(settings), maxRetries: 0,
      });
      if (!result.ok || result.data?.status !== 'ok') throw new Error((result.ok ? result.data?.error : apiErrorText(result.error)) || t('settings.errors.saveFailed'));
      // The outgoing mail password is never returned; the field stays empty (sending it empty keeps the stored password).
      setSettings({ ...(result.data?.settings || settings), mail_password: '' });
      setNotice({ ok: true, text: t('settings.notices.snmpSaved') });
    } catch (error) {
      setNotice({ ok: false, text: error instanceof Error ? error.message : t('settings.errors.saveError') });
    } finally {
      setSaving(false);
    }
  };

  if (unavailable) return null;
  const footer = (
    <>
      {notice && <span role="status" className={`mr-auto text-xs ${notice.ok ? 'text-muted' : 'text-danger'}`}>{notice.text}</span>}
      {canConfigure ? (
        <Button variant="secondary" size="sm" onClick={() => void save()} disabled={!settings || saving} data-testid="guardium-snmp-profile-save">
          {saving ? <CubeLoader className="h-3.5 w-3.5 animate-spin" /> : <Save className="h-3.5 w-3.5" aria-hidden="true" />}
          {t('settings.snmp.save')}
        </Button>
      ) : (
        <AdminOnlyNote />
      )}
    </>
  );
  return (
    <Card variant="setting" className={className} testId="guardium-snmp-profile" heading={t('settings.snmp.title')} info={t('settings.snmp.description')} footer={footer}>
      <fieldset disabled={!canConfigure} className="m-0 min-w-0 border-0 p-0">
        {!settings ? <div role="status" aria-label={t('common.loading')} className="grid gap-4 md:grid-cols-2"><SkeletonLine className="h-9 w-full" /><SkeletonLine className="h-9 w-full" /></div> : (
          <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
            <label className="text-xs text-muted">{t('settings.snmp.version')}<select className={`${inputClass} mt-1.5`} value={settings.snmp_version || 'v2c'} onChange={(e) => setField('snmp_version', e.target.value)}><option value="v2c">v2c</option><option value="v3">{t('settings.snmp.v3AuthPriv')}</option></select></label>
            {settings.snmp_version === 'v3' ? <>
              <label className="text-xs text-muted">{t('settings.snmp.v3User')}<input className={`${inputClass} mt-1.5`} value={settings.snmp_v3_user || ''} onChange={(e) => setField('snmp_v3_user', e.target.value)} /></label>
              <label className="text-xs text-muted">{t('settings.snmp.authProto')}<select className={`${inputClass} mt-1.5`} value={settings.snmp_v3_auth_proto || 'SHA'} onChange={(e) => setField('snmp_v3_auth_proto', e.target.value)}><option value="SHA">SHA</option><option value="MD5">MD5</option></select></label>
              <label className="text-xs text-muted">{t('settings.snmp.authPassword')}<input type="password" autoComplete="new-password" className={`${inputClass} mt-1.5`} value={settings.snmp_v3_auth_password || ''} onChange={(e) => setField('snmp_v3_auth_password', e.target.value)} placeholder={t('settings.snmp.authPasswordPlaceholder')} /></label>
              <label className="text-xs text-muted">{t('settings.snmp.privProto')}<select className={`${inputClass} mt-1.5`} value={settings.snmp_v3_priv_proto || 'AES'} onChange={(e) => setField('snmp_v3_priv_proto', e.target.value)}><option value="AES">AES</option><option value="DES">DES</option></select></label>
              <label className="text-xs text-muted">{t('settings.snmp.privPassword')}<input type="password" autoComplete="new-password" className={`${inputClass} mt-1.5`} value={settings.snmp_v3_priv_password || ''} onChange={(e) => setField('snmp_v3_priv_password', e.target.value)} placeholder={t('settings.snmp.privPasswordPlaceholder')} /></label>
            </> : <label className="text-xs text-muted">{t('settings.snmp.community')}<input type="password" autoComplete="new-password" className={`${inputClass} mt-1.5`} value={settings.snmp_community || ''} onChange={(e) => setField('snmp_community', e.target.value)} placeholder={t('settings.snmp.communityPlaceholder')} /></label>}
          </div>
        )}
      </fieldset>
    </Card>
  );
}
