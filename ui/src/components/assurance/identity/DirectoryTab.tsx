// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Directory and SSO: the two identity sources (LDAP/AD and OIDC SSO) side by side, one card each with its state, role mappings, last
// test and source-specific notes. The long settings forms are in the dialogs opened by "Configure"; "Test connection" also tries input
// that is not saved yet. A test sign-in return (?probe=) shows its result in the SSO card. Old ?src= links keep working (both sources
// are visible anyway; the value is kept on the root for tests and deep links).

import React, { useState } from 'react';
import { useSearchParams } from 'next/navigation';
import { useI18n } from '@/i18n';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { ErrorBox } from '../shared';
import { LdapConfigModal, LdapSourceCard, LdapTestLoginModal, useLdap } from './LdapTab';
import { SsoConfigModal, SsoSourceCard, useSso } from './SsoTab';
import { useCapabilities } from '@/lib/capabilities';
import EnterpriseLock from '@/components/edition/EnterpriseLock';
import { FIT_BODY, FIT_FILL, FIT_PANEL } from './Compact';

type DirectorySource = 'ldap' | 'sso';

/** Source named by the URL: an explicit ?src= wins; a test sign-in return (?probe=) means SSO; otherwise LDAP. */
function directorySource(sp: URLSearchParams): DirectorySource {
  const src = sp.get('src');
  if (src === 'ldap' || src === 'sso') return src;
  return sp.get('probe') ? 'sso' : 'ldap';
}

export default function DirectoryTab({ canEdit, canTestLogin }: { canEdit: boolean; canTestLogin: boolean }) {
  const { t } = useI18n();
  const sp = useSearchParams();
  const src = directorySource(new URLSearchParams(sp.toString()));
  // SSO is an Enterprise feature (enterprise_auth); LDAP stays in Community.
  const ssoOn = useCapabilities().hasCapability('enterprise_auth');
  const l = useLdap();
  const s = useSso(ssoOn, canTestLogin);
  const [modal, setModal] = useState<'' | 'ldap' | 'ldap-login' | 'sso'>('');
  const close = () => setModal('');
  const ldapReady = !!l.data && !!l.c;
  const ssoReady = ssoOn && !s.unsupported && !!s.view && !!s.c;

  const ssoFallback = !ssoOn ? (
    <EnterpriseLock feature={t('sso.tabLabel')} compact />
  ) : s.unsupported ? (
    <ErrorBox error={t('sso.tab.unsupported')} />
  ) : s.loadErr && !s.view ? (
    <ErrorBox error={s.loadErr} onRetry={() => void s.reload()} />
  ) : (
    <SkeletonPanel cards={0} rows={5} cols={2} testId="sso-skeleton" />
  );

  return (
    <div className={`grid grid-cols-1 xl:grid-cols-2 gap-3 xl:fit:grid-rows-[minmax(0,1fr)] ${FIT_FILL}`} data-testid="identity-directory" data-src={src}>
      {ldapReady ? (
        <LdapSourceCard l={l} canEdit={canEdit} canTestLogin={canTestLogin} onConfigure={() => setModal('ldap')} onTestLogin={() => setModal('ldap-login')} className={FIT_PANEL} bodyClassName={FIT_BODY} />
      ) : l.error && !l.data ? (
        <ErrorBox error={l.error} onRetry={l.reload} />
      ) : (
        <SkeletonPanel cards={0} rows={5} cols={2} testId="ldap-skeleton" />
      )}

      {/* sso-tab wraps the SSO card and its dialog; end-to-end tests wait for data-loaded on it. */}
      <div className="flex min-h-0 flex-col" data-testid={ssoReady ? 'sso-tab' : undefined} data-loaded={ssoReady ? '1' : undefined}>
        {ssoReady ? <SsoSourceCard s={s} canEdit={canEdit} canProbe={canTestLogin} onConfigure={() => setModal('sso')} className={`${FIT_PANEL} flex-1`} bodyClassName={FIT_BODY} /> : ssoFallback}
        {ssoReady && <SsoConfigModal s={s} canEdit={canEdit} open={modal === 'sso'} onClose={close} />}
      </div>

      <LdapConfigModal l={l} canEdit={canEdit} open={modal === 'ldap'} onClose={close} />
      {canTestLogin && <LdapTestLoginModal l={l} open={modal === 'ldap-login'} onClose={close} />}
      {/* The confirm dialog (turning LDAP on) comes last so it is drawn above the settings dialog. */}
      {l.dialog}
    </div>
  );
}
