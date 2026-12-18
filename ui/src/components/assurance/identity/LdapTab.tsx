// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Directory and SSO -> LDAP / Active Directory. State, role mappings, the last test and the local sign-in rule are shown in one card;
// the long settings form (connection, attributes, group/user -> role mappings) is in the dialog opened by "Configure". The form state
// lives in useLdap, so unsaved input survives closing the dialog (the card shows "Unsaved changes"; the dialog can revert them).

import React, { useCallback, useEffect, useState } from 'react';
import { AlertTriangle, Pencil, Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, KV, Modal, NumInput, Panel, Select, Textarea, TextInput, Toggle, apiCallRaw, useApi } from '../shared';
import InfoHint from '@/components/ui/InfoHint';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import Stepper from '@/components/ui/Stepper';
import { LastTestMeta, RoleMappingTable, SectionHead, StepList } from './Compact';
import { LdapSummary, ROLES } from './types';
import { ldapStepLabel, ldapTransportLabel, roleLabel } from './labels';
import { useConfirm } from '../ConfirmModal';
import { draftDirty, reconcileDraft, type DraftState } from './draft';

interface Mapping {
  directory_group: string;
  role: string;
  permissions?: string[];
}
interface UserMapping {
  username: string;
  role: string;
}
interface LdapCfg {
  enabled: boolean;
  url: string;
  start_tls: boolean;
  allow_cleartext: boolean;
  insecure_skip_verify: boolean;
  ca_cert_pem: string;
  bind_dn: string;
  bind_password?: string;
  base_dn: string;
  user_filter: string;
  username_attr: string;
  email_attr: string;
  display_name_attr: string;
  person_ref_attr: string;
  group_base_dn: string;
  group_filter: string;
  member_of_attr: string;
  group_mappings: Mapping[];
  user_mappings: UserMapping[];
  default_role: string;
  auto_provision: boolean;
  timeout_seconds: number;
}
interface View extends LdapCfg {
  bind_password_set: boolean;
  status: LdapSummary;
  defaults: LdapCfg;
}
interface Step {
  name: string;
  ok: boolean;
  detail: string;
  /** English `detail` (absent when identical). */
  detail_en?: string;
  took_ms: number;
}
interface ApiError {
  error?: string;
  error_en?: string;
  detail?: string;
  detail_en?: string;
  message?: string;
}
interface TestLoginResult {
  ok: boolean;
  error?: string;
  error_en?: string;
  resolved_role?: string;
  matched_roles?: string[];
  user_mapped?: boolean;
  sod_conflict?: boolean;
  identity?: { dn: string; email?: string; groups?: string[] };
}
interface TestResult {
  ok: boolean;
  steps: Step[];
  warnings: string[];
  warnings_en?: string[];
}

/** ldap:// without StartTLS: user passwords cross the network in clear text. */
const ldapCleartext = (url: string | undefined, startTls: boolean | undefined) => /^\s*ldap:\/\//i.test(url || '') && !startTls;
const isLdaps = (url: string | undefined) => /^\s*ldaps:\/\//i.test(url || '');

/** Transport security warning (unencrypted connection, or certificate verification off). */
function LdapTransportWarnings({ cleartext, skipVerify, testId }: { cleartext: boolean; skipVerify: boolean; testId: string }) {
  const { t } = useI18n();
  if (!cleartext && !skipVerify) return null;
  return (
    <div className="flex items-start gap-2 border-b border-border pb-2 text-warning text-sm" role="alert" data-testid={testId}>
      <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" />
      <div className="space-y-1 break-words">
        {cleartext && (
          <p data-testid={`${testId}-cleartext`}>
            <b>{t('assurance.identity.ldapCleartextWarnTitle')}:</b> {t('assurance.identity.ldapCleartextWarn')}
            <InfoHint text={t('assurance.identity.ldapCleartextWarnInfo')} guide="integrations/ldap/" className="ml-1" />
          </p>
        )}
        {skipVerify && !cleartext && (
          <p data-testid={`${testId}-skip-verify`}>
            {t('assurance.identity.ldapSkipVerifyWarn')}
            <InfoHint text={t('assurance.identity.ldapSkipVerifyWarnInfo')} className="ml-1" />
          </p>
        )}
      </div>
    </div>
  );
}

type LdapApi = ReturnType<typeof useLdap>;

/** LDAP settings state and actions (save, connection test, test sign-in). */
export function useLdap() {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { confirm, dialog } = useConfirm();
  const { data, error, reload } = useApi<View>('/api/v1/assurance/identity/ldap');
  // Draft (form) plus the last saved settings: a view arriving from the server never overwrites unsaved input (see draft.ts).
  const [form, setForm] = useState<DraftState<LdapCfg>>({ draft: null, base: '' });
  const c = form.draft;
  const setC = (fn: (prev: LdapCfg | null) => LdapCfg | null) => setForm((f) => ({ ...f, draft: fn(f.draft) }));
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const [steps, setSteps] = useState<TestResult | null>(null);
  const [login, setLogin] = useState({ username: '', password: '' });
  const [loginRes, setLoginRes] = useState<TestLoginResult | null>(null);

  /** Takes the server view into the form; with force=false unsaved changes are kept. */
  const adopt = useCallback((v: View, force = false) => {
    const { status: _status, defaults: _defaults, bind_password_set: _set, ...cfg } = v;
    const next: LdapCfg = { ...cfg, bind_password: '', group_mappings: cfg.group_mappings || [], user_mappings: cfg.user_mappings || [] };
    setForm((f) => reconcileDraft(f, next, { force }));
  }, []);
  useEffect(() => {
    if (data) adopt(data);
  }, [data, adopt]);

  const set = (patch: Partial<LdapCfg>) => setC((prev) => (prev ? { ...prev, ...patch } : prev));
  const setMap = (i: number, patch: Partial<Mapping>) => setC((prev) => (prev ? { ...prev, group_mappings: prev.group_mappings.map((m, j) => (j === i ? { ...m, ...patch } : m)) } : prev));
  const setUserMap = (i: number, patch: Partial<UserMapping>) => setC((prev) => (prev ? { ...prev, user_mappings: prev.user_mappings.map((m, j) => (j === i ? { ...m, ...patch } : m)) } : prev));
  const dirty = draftDirty(form);
  const revert = () => {
    if (data) adopt(data, true);
    setErr('');
  };
  // Server error text: bilingual answers (e.g. a separation-of-duties refusal) show error_en in the English UI.
  const errText = (j: ApiError | null | undefined, status: number): string => (locale === 'en' && j?.error_en) || j?.detail || j?.message || j?.error || `HTTP ${status}`;

  /** Saves; true on success. */
  const save = async (): Promise<boolean> => {
    if (!c || !data) return false;
    const st = data.status;
    // Turning LDAP on ends password sign-in (and open sessions) for local accounts other than administrators and access managers.
    if (c.enabled && !data.enabled) {
      const n = (st.blocked_local_accounts || []).length;
      const ok = await confirm({
        title: t('assurance.identity.ldapEnableConfirmTitle'),
        body: n > 0 ? t('assurance.identity.ldapEnableConfirmBody', { n, users: st.blocked_local_accounts.join(', ') }) : t('assurance.identity.ldapEnableConfirmBodyNone'),
        confirmLabel: t('assurance.identity.ldapEnableConfirmOk'),
      });
      if (!ok) return false;
    }
    setBusy('save');
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/identity/ldap', c);
    setBusy('');
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      if (r.json?.test) setSteps(r.json.test);
      return false;
    }
    toast(t('assurance.identity.ldapSaved'), 'success');
    if (r.json) adopt(r.json as View, true); // the saved settings are now what the form holds (PUT returns the current view)
    void reload();
    return true;
  };
  const test = async () => {
    if (!c) return;
    setBusy('test');
    setErr('');
    const r = await apiCallRaw('POST', '/api/v1/assurance/identity/ldap/test', c);
    setBusy('');
    if (r.ok) {
      setSteps(r.json);
      void reload(); // for the last test time; unsaved input is kept (adopt with force=false)
    } else setErr(errText(r.json, r.status));
  };
  const testLogin = async () => {
    setBusy('login');
    const r = await apiCallRaw('POST', '/api/v1/assurance/identity/ldap/test-login', { username: login.username, password: login.password, config: c });
    setBusy('');
    setLoginRes(r.ok ? r.json : { ok: false, error: r.json?.detail || r.json?.error, error_en: r.json?.detail_en || r.json?.error_en });
  };
  return { data, error, reload, c, set, setMap, setUserMap, dirty, revert, busy, err, steps, login, setLogin, loginRes, save, test, testLogin, dialog };
}

/**
 * LDAP source card: state badges and actions in the header, facts as label/value pairs, then the saved role mappings, the last
 * connection test and the local sign-in rule. Editing happens in the settings dialog.
 */
export function LdapSourceCard({
  l,
  canEdit,
  canTestLogin,
  onConfigure,
  onTestLogin,
  className = '',
  bodyClassName = '',
}: {
  l: LdapApi;
  canEdit: boolean;
  canTestLogin: boolean;
  onConfigure: () => void;
  onTestLogin: () => void;
  className?: string;
  bodyClassName?: string;
}) {
  const { t } = useI18n();
  const d = l.data!;
  const st = d.status;
  const blocked = st.blocked_local_accounts || [];
  return (
    <Panel
      rule
      title={
        <span className="inline-flex flex-wrap items-center gap-2">
          {t('assurance.identity.ldapTitle')}
          <StatusBadge tone={st.enabled ? 'ok' : 'neutral'} label={st.enabled ? t('assurance.common.enabled') : t('assurance.common.disabled')} testId="ldap-enabled-badge" />
          {st.transport && <StatusBadge tone={st.transport === 'cleartext' ? 'warn' : 'ok'} label={ldapTransportLabel(st.transport)} />}
          {l.dirty && <StatusBadge tone="warn" label={t('assurance.identity.dirUnsaved')} />}
        </span>
      }
      info={t('assurance.identity.ldapSubtitle')}
      guide="integrations/ldap/"
      actions={
        <>
          <Btn size="sm" onClick={onConfigure} testId="ldap-configure">
            {canEdit ? t('assurance.identity.dirConfigure') : t('assurance.identity.dirView')}
          </Btn>
          {canEdit && (
            <Btn size="sm" onClick={l.test} loading={l.busy === 'test'} testId="ldap-test">
              {t('assurance.identity.ldapTest')}
            </Btn>
          )}
        </>
      }
      className={className}
      bodyClassName={`p-4 space-y-4 ${bodyClassName}`}
    >
      <div className="space-y-3" data-testid="ldap-card">
        {l.err && <ErrorBox error={l.err} />}
        <MetaList
          items={[
            { label: t('assurance.identity.ldapHost'), value: st.host ? <span className="font-mono text-xs">{st.host}</span> : '' },
            { label: t('assurance.identity.ldapMappings'), value: st.mappings },
            { label: t('assurance.identity.ldapUserMappings'), value: st.user_mappings ?? 0 },
            { label: t('assurance.identity.statDirectory'), value: st.directory_users },
          ]}
        />
        <LdapTransportWarnings cleartext={st.transport === 'cleartext'} skipVerify={!!st.insecure_skip_verify && !!st.transport} testId="ldap-card-transport-warning" />
      </div>
      <section className="space-y-2 border-t border-border pt-3" data-testid="ldap-mappings-summary">
        <SectionHead
          title={t('assurance.identity.dirMappings')}
          hint={t('assurance.identity.dirMappingsHint')}
          action={
            <Btn size="sm" variant="ghost" onClick={onConfigure} title={t('assurance.identity.ldapTitle')}>
              <Pencil className="w-3 h-3" /> {t('assurance.common.edit')}
            </Btn>
          }
        />
        <RoleMappingTable rows={(d.group_mappings || []).map((m) => ({ key: m.directory_group, role: m.role }))} keyHeader={t('assurance.identity.ldapGroup')} empty={t('assurance.identity.ldapNoMappings')} />
        <RoleMappingTable rows={(d.user_mappings || []).map((m) => ({ key: m.username, role: m.role }))} keyHeader={t('assurance.identity.ldapUserName')} empty={t('assurance.identity.ldapNoUserMappings')} />
        <MetaList items={[{ label: t('assurance.identity.ldapDefaultRole'), value: d.default_role ? t(`assurance.role.${d.default_role}`) : t('assurance.identity.ldapDenyUnmapped') }]} />
      </section>
      <section className="space-y-2 border-t border-border pt-3" data-testid="ldap-test-summary">
        <SectionHead
          title={t('assurance.identity.dirLastTest')}
          hint={t('assurance.identity.dirLastTestHint')}
          action={
            canTestLogin && (
              <Btn size="sm" variant="ghost" onClick={onTestLogin} testId="ldap-test-login-open">
                {t('assurance.identity.ldapTestLogin')}
              </Btn>
            )
          }
        />
        <LastTestMeta at={st.last_test_at} ok={st.last_test_ok} by={st.last_test_by} />
        {l.steps && <LdapSteps steps={l.steps} />}
      </section>
      <section className="space-y-2 border-t border-border pt-3" data-testid="ldap-local-rule">
        <SectionHead title={t('assurance.identity.ldapLocalTitle')} hint={t('assurance.identity.ldapLocalRule')} guide="integrations/ldap/" hintTestId="ldap-local-rule-hint" />
        <MetaList
          items={[
            {
              label: t('assurance.identity.ldapBreakGlass'),
              value: (
                <span className="inline-flex items-center gap-1">
                  <StatusBadge tone={st.break_glass_accounts > 0 ? 'ok' : 'danger'} label={String(st.break_glass_accounts)} />
                  {st.break_glass_accounts < 1 && <InfoHint text={t('assurance.identity.ldapBreakGlassNone')} />}
                </span>
              ),
            },
            {
              label: t('assurance.identity.ldapBlockedShort'),
              hint: `${t('assurance.identity.ldapBlockedLocal')}. ${t('assurance.identity.ldapBlockedLocalHint')}`,
              value:
                blocked.length === 0 ? (
                  <span className="inline-flex items-center gap-1 text-muted">
                    {t('assurance.identity.ui85.none')}
                    <InfoHint text={t('assurance.identity.ldapBlockedNone')} />
                  </span>
                ) : (
                  <span className="flex flex-wrap gap-1">
                    {blocked.map((u) => (
                      <StatusBadge key={u} tone="warn" dot={false} label={u} />
                    ))}
                  </span>
                ),
            },
          ]}
        />
      </section>
    </Panel>
  );
}

function LdapSteps({ steps }: { steps: TestResult }) {
  const { locale } = useI18n();
  const en = locale === 'en';
  const warnings = en && steps.warnings_en?.length === (steps.warnings || []).length ? steps.warnings_en! : steps.warnings || [];
  return (
    <StepList
      ok={steps.ok}
      warnings={warnings}
      steps={steps.steps.map((s) => ({ key: s.name, label: ldapStepLabel(s.name), ok: s.ok, detail: (en && s.detail_en) || s.detail, ms: s.took_ms }))}
    />
  );
}

/** LDAP settings dialog: connection and attribute fields, group -> role and user -> role mappings. */
export function LdapConfigModal({ l, canEdit, open, onClose }: { l: LdapApi; canEdit: boolean; open: boolean; onClose: () => void }) {
  const { t } = useI18n();
  const c = l.c;
  const data = l.data;
  if (!open || !c || !data) return null;
  const { set, setMap, setUserMap } = l;
  return (
    <Modal
      open={open}
      onClose={onClose}
      wide
      title={t('assurance.identity.ldapTitle')}
      footer={
        <>
          {canEdit && l.dirty && <Btn variant="ghost" onClick={l.revert} testId="ldap-revert">{t('assurance.identity.dirRevert')}</Btn>}
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
          {canEdit && (
            <>
              <Btn onClick={l.test} loading={l.busy === 'test'}>{t('assurance.identity.ldapTest')}</Btn>
              <Btn variant="primary" onClick={async () => { if (await l.save()) onClose(); }} loading={l.busy === 'save'} testId="ldap-save">{t('assurance.common.save')}</Btn>
            </>
          )}
        </>
      }
    >
      <div className="space-y-4" data-testid="ldap-config-form">
        <Stepper
          testId="ldap-stepper"
          steps={[
            { id: 'server', title: t('assurance.identity.ldapStep1'), info: t('assurance.identity.ldapTlsHint'), status: c.url ? 'done' : 'todo' },
            { id: 'account', title: t('assurance.identity.ldapStep2'), info: t('assurance.identity.ldapStep2Info'), status: c.bind_dn && c.base_dn ? 'done' : 'todo' },
            { id: 'roles', title: t('assurance.identity.ldapStep3'), info: t('assurance.identity.ldapMappingsHint'), status: c.group_mappings.length + c.user_mappings.length > 0 || c.default_role ? 'done' : 'todo' },
            { id: 'test', title: t('assurance.identity.ldapStep4'), status: data.status.last_test_ok ? 'done' : 'todo' },
          ]}
        />
        {l.err && <ErrorBox error={l.err} />}
        {!canEdit && <p className="text-xs text-muted">{t('assurance.identity.ldapReadOnly')}</p>}
        <Toggle checked={c.enabled} onChange={(b) => set({ enabled: b })} disabled={!canEdit} label={t('assurance.identity.ldapEnabled')} />
        <LdapTransportWarnings cleartext={ldapCleartext(c.url, c.start_tls)} skipVerify={c.insecure_skip_verify} testId="ldap-form-transport-warning" />
        <div className="grid grid-cols-2 gap-3">
          <Field label={t('assurance.identity.ldapUrl')} required hint={t('assurance.identity.ldapUrlHint')} guide="integrations/ldap/" className="col-span-2">
            <TextInput value={c.url} disabled={!canEdit} placeholder="ldaps://ldap.example.com:636" onChange={(e) => set({ url: e.target.value })} />
          </Field>
          <div className="col-span-2 flex flex-wrap gap-x-6 gap-y-2">
            <Toggle checked={c.start_tls} onChange={(b) => set({ start_tls: b })} disabled={!canEdit} label={t('assurance.identity.ldapStartTls')} />
            <Toggle checked={c.allow_cleartext} onChange={(b) => set({ allow_cleartext: b })} disabled={!canEdit} label={t('assurance.identity.ldapCleartext')} />
            <Toggle checked={c.insecure_skip_verify} onChange={(b) => set({ insecure_skip_verify: b })} disabled={!canEdit} label={t('assurance.identity.ldapSkipVerify')} />
          </div>
          {isLdaps(c.url) && c.start_tls && <p className="col-span-2 text-xs text-warning">{t('assurance.identity.ldapStartTlsIgnored')}</p>}
          <Field label={t('assurance.identity.ldapCa')} hint={t('assurance.identity.ldapCaHint')} className="col-span-2">
            <Textarea value={c.ca_cert_pem} rows={3} mono disabled={!canEdit} onChange={(v) => set({ ca_cert_pem: v })} />
          </Field>
          <Field label={t('assurance.identity.ldapBindDn')} required>
            <TextInput value={c.bind_dn} disabled={!canEdit} placeholder="cn=svc-reader,ou=svc,dc=example,dc=com" onChange={(e) => set({ bind_dn: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.ldapBindPw')} hint={data.bind_password_set ? t('assurance.identity.ldapBindPwSet') : undefined}>
            <TextInput type="password" autoComplete="new-password" value={c.bind_password || ''} disabled={!canEdit} onChange={(e) => set({ bind_password: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.ldapBaseDn')} required hint={t('assurance.identity.ldapStep2Info')}>
            <TextInput value={c.base_dn} disabled={!canEdit} placeholder="ou=people,dc=example,dc=com" onChange={(e) => set({ base_dn: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.ldapTimeout')}>
            <NumInput value={c.timeout_seconds} min={1} max={60} disabled={!canEdit} onChange={(n) => set({ timeout_seconds: n })} />
          </Field>
          <Field label={t('assurance.identity.ldapUserFilter')} required hint={t('assurance.identity.ldapUserFilterHint')} className="col-span-2">
            <TextInput value={c.user_filter} disabled={!canEdit} onChange={(e) => set({ user_filter: e.target.value })} />
          </Field>
          <Field label={t('assurance.identity.ldapAttrUser')}><TextInput value={c.username_attr} disabled={!canEdit} onChange={(e) => set({ username_attr: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapAttrMail')}><TextInput value={c.email_attr} disabled={!canEdit} onChange={(e) => set({ email_attr: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapAttrName')}><TextInput value={c.display_name_attr} disabled={!canEdit} onChange={(e) => set({ display_name_attr: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapAttrPerson')} hint={t('assurance.identity.ldapAttrPersonHint')}><TextInput value={c.person_ref_attr} disabled={!canEdit} onChange={(e) => set({ person_ref_attr: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapMemberOf')} hint={t('assurance.identity.ldapMemberOfHint')}><TextInput value={c.member_of_attr} disabled={!canEdit} onChange={(e) => set({ member_of_attr: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapGroupBase')}><TextInput value={c.group_base_dn} disabled={!canEdit} onChange={(e) => set({ group_base_dn: e.target.value })} /></Field>
          <Field label={t('assurance.identity.ldapGroupFilter')} hint={t('assurance.identity.ldapGroupFilterHint')} className="col-span-2"><TextInput value={c.group_filter} disabled={!canEdit} onChange={(e) => set({ group_filter: e.target.value })} /></Field>
        </div>
        <div className="flex flex-wrap gap-x-6 gap-y-2">
          <Toggle checked={c.auto_provision} onChange={(b) => set({ auto_provision: b })} disabled={!canEdit} label={t('assurance.identity.ldapAutoProvision')} />
        </div>

        <section className="pt-4 border-t border-border space-y-2">
          <div className="flex items-start justify-between gap-3">
            <div>
              <h3 className="text-sm font-semibold text-foreground">
                {t('assurance.identity.ldapMappings')}
                <InfoHint text={t('assurance.identity.ldapMappingsHint')} className="ml-1" />
              </h3>
            </div>
            {canEdit && <Btn size="sm" onClick={() => set({ group_mappings: [...c.group_mappings, { directory_group: '', role: 'analyst' }] })}><Plus className="w-3.5 h-3.5" /> {t('assurance.common.add')}</Btn>}
          </div>
          {c.group_mappings.length === 0 && <p className="text-xs text-muted">{t('assurance.identity.ldapNoMappings')}</p>}
          {c.group_mappings.map((m, i) => (
            <div key={i} className="grid grid-cols-[1fr_150px_auto] gap-2 items-end">
              <Field label={t('assurance.identity.ldapGroup')} required><TextInput value={m.directory_group} placeholder="cn=analysts,dc=example,dc=com" disabled={!canEdit} onChange={(e) => setMap(i, { directory_group: e.target.value })} /></Field>
              <Field label={t('assurance.identity.colRole')}><Select value={m.role} disabled={!canEdit} onChange={(v) => setMap(i, { role: v })} options={ROLES.map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))} /></Field>
              {canEdit && (
                <button type="button" className="p-2 text-danger cursor-pointer" onClick={() => set({ group_mappings: c.group_mappings.filter((_, j) => j !== i) })} aria-label={t('assurance.common.delete')}>
                  <Trash2 className="w-4 h-4" />
                </button>
              )}
            </div>
          ))}
          <Field label={t('assurance.identity.ldapDefaultRole')} hint={t('assurance.identity.ldapDefaultRoleHint')}>
            <Select value={c.default_role || ''} disabled={!canEdit} onChange={(v) => set({ default_role: v })} options={[{ value: '', label: t('assurance.identity.ldapDenyUnmapped') }, ...['analyst', 'dba', 'auditor'].map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))]} />
          </Field>
        </section>

        <section className="pt-4 border-t border-border space-y-2" data-testid="ldap-user-mappings">
          <div className="flex items-start justify-between gap-3">
            <div>
              <h3 className="text-sm font-semibold text-foreground">
                {t('assurance.identity.ldapUserMappings')}
                <InfoHint text={t('assurance.identity.ldapUserMappingsHint')} className="ml-1" />
              </h3>
            </div>
            {canEdit && <Btn size="sm" onClick={() => set({ user_mappings: [...c.user_mappings, { username: '', role: 'analyst' }] })}><Plus className="w-3.5 h-3.5" /> {t('assurance.common.add')}</Btn>}
          </div>
          {c.user_mappings.length === 0 && <p className="text-xs text-muted">{t('assurance.identity.ldapNoUserMappings')}</p>}
          {c.user_mappings.map((m, i) => (
            <div key={i} className="grid grid-cols-[1fr_150px_auto] gap-2 items-end">
              <Field label={t('assurance.identity.ldapUserName')}><TextInput value={m.username} disabled={!canEdit} onChange={(e) => setUserMap(i, { username: e.target.value.trim() })} placeholder="jdoe" autoComplete="off" /></Field>
              <Field label={t('assurance.identity.colRole')}><Select value={m.role} disabled={!canEdit} onChange={(v) => setUserMap(i, { role: v })} options={ROLES.map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))} /></Field>
              {canEdit && (
                <button type="button" className="p-2 text-danger cursor-pointer" onClick={() => set({ user_mappings: c.user_mappings.filter((_, j) => j !== i) })} aria-label={t('assurance.common.delete')}>
                  <Trash2 className="w-4 h-4" />
                </button>
              )}
            </div>
          ))}
        </section>

        {l.steps && (
          <section className="pt-4 border-t border-border space-y-2">
            <h3 className="text-sm font-semibold text-foreground">{t('assurance.identity.ldapTestResult')}</h3>
            <LdapSteps steps={l.steps} />
          </section>
        )}
      </div>
    </Modal>
  );
}

/** LDAP test sign-in dialog (administrator only): runs the whole sign-in flow for the given user without opening a session. */
export function LdapTestLoginModal({ l, open, onClose }: { l: LdapApi; open: boolean; onClose: () => void }) {
  const { t, locale } = useI18n();
  if (!open) return null;
  const { login, setLogin, loginRes } = l;
  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t('assurance.identity.ldapTestLogin')}
      footer={
        <>
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
          <Btn variant="primary" onClick={l.testLogin} loading={l.busy === 'login'} disabled={!login.username || !login.password}>{t('assurance.identity.ldapTestLogin')}</Btn>
        </>
      }
    >
      <Field label={t('assurance.identity.fUsername')} required hint={t('assurance.identity.ldapTestLoginHint')}><TextInput value={login.username} onChange={(e) => setLogin({ ...login, username: e.target.value })} autoComplete="off" /></Field>
      <Field label={t('assurance.identity.fPassword')} required><TextInput type="password" value={login.password} onChange={(e) => setLogin({ ...login, password: e.target.value })} autoComplete="new-password" /></Field>
      {loginRes && (
        <div className="space-y-2 pt-1 text-xs" role="status">
          <span className="inline-flex flex-wrap items-center gap-2">
            <StatusBadge tone={loginRes.ok ? 'ok' : 'danger'} label={loginRes.ok ? t('assurance.common.ok') : t('assurance.common.failed')} />
            <span className="text-foreground">{loginRes.ok ? t('assurance.identity.ldapLoginOk', { role: roleLabel(loginRes.resolved_role) }) : (locale === 'en' && loginRes.error_en) || loginRes.error}</span>
          </span>
          {loginRes.identity && (
            <KV rows={[
              { k: t('assurance.identity.ldapDn'), v: <span className="font-mono">{loginRes.identity.dn}</span> },
              { k: t('assurance.identity.fEmail'), v: loginRes.identity.email || '—' },
              { k: t('assurance.identity.ldapGroups'), v: (loginRes.identity.groups || []).join(', ') || '—' },
              { k: t('assurance.identity.ldapMatched'), v: (loginRes.matched_roles || []).map((r) => roleLabel(r)).join(', ') || '—' },
              ...(loginRes.user_mapped ? [{ k: t('assurance.identity.ldapRoleSource'), v: t('assurance.identity.ldapRoleFromUser') }] : []),
            ]} />
          )}
          {loginRes.sod_conflict && <p className="text-warning">{t('assurance.identity.ldapSodConflict')}</p>}
        </div>
      )}
    </Modal>
  );
}
