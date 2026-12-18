// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { AlertTriangle, Check, Copy, Fingerprint, Pencil, Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { useCopyText } from '@/lib/useCopyText';
import { Btn, ErrorBox, Field, Modal, NumInput, Panel, Select, Textarea, TextInput, Toggle, apiCall, apiCallRaw, fmtTime, useLoc } from '../shared';
import type { Loc } from '../shared';
import { ROLES } from './types';
import { Disclosure } from '../Disclosure';
import InfoHint from '@/components/ui/InfoHint';
import InfoBox from '@/components/ui/InfoBox';
import MetaList from '@/components/ui/MetaList';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import Stepper from '@/components/ui/Stepper';
import { LastTestMeta, RoleMappingTable, SectionHead, StepList } from './Compact';
import { draftDirty, reconcileDraft, type DraftState } from './draft';

// Identity & Access -> Directory and SSO -> SSO: single sign-on with an OpenID Connect provider. The page shows one source card (state,
// redirect address, connection test, test sign-in, passkey note, mappings, last test); the long settings form, the role mapping and the
// setup guide are in the dialog opened by "Configure". The form state lives in useSso, so unsaved input survives closing the dialog.
// Touch ID / passkey verification happens at the identity provider.

interface Mapping {
  directory_group: string;
  role: string;
  permissions?: string[];
}
interface SsoCfg {
  enabled: boolean;
  provider_name: string;
  issuer: string;
  client_id: string;
  client_secret?: string;
  public_base_url: string;
  scopes: string;
  groups_claim: string;
  username_claim: string;
  ca_cert_pem: string;
  force_reauth: boolean;
  allow_insecure_http: boolean;
  group_mappings: Mapping[];
  default_role: string;
  timeout_seconds: number;
}
interface Summary {
  configured: boolean;
  enabled: boolean;
  provider_name: string;
  issuer_host: string;
  issuer_scheme: string;
  mappings: number;
  sso_users: number;
  active_sso_sessions: number;
  last_login_at: string | null;
  last_test_at: string | null;
  last_test_ok: boolean | null;
  last_test_by: string;
}
interface View extends SsoCfg {
  client_secret_set: boolean;
  redirect_uri: string;
  status: Summary;
  defaults: SsoCfg;
}
interface Step {
  name: string;
  ok: boolean;
  advisory?: boolean;
  detail: Loc;
  took_ms: number;
}
interface TestRes {
  ok: boolean;
  steps: Step[];
  warnings: Loc[];
  redirect_uri: string;
  discovery?: {
    issuer: string;
    authorization_endpoint: string;
    token_endpoint: string;
    userinfo_endpoint: string;
    jwks_uri: string;
    keys: number;
    signing_algs: string[];
    pkce: boolean;
  };
}
interface Probe {
  ok: boolean;
  error_code?: string;
  error?: string;
  username?: string;
  raw_username?: string;
  email?: string;
  display_name?: string;
  subject?: string;
  groups: string[];
  claim_names: string[];
  userinfo_used: boolean;
  role?: string;
  matched_mappings: string[];
  default_role_used: boolean;
  sod_conflict: boolean;
  username_conflict: boolean;
  account_exists: boolean;
  account_disabled?: boolean;
}

const CALLBACK_PATH = '/api/v1/auth/oidc/callback';

// Setup guides: the steps per provider (dictionary sso.tab.guide.<id>Steps.<step>); `redirect` and `roles` name the step that shows the
// redirect address box and the suggested role keys box.
type GuideId = 'okta' | 'entra' | 'keycloak' | 'generic';
const GUIDES: Record<GuideId, { dict: string; steps: readonly string[]; redirect: string; roles: string }> = {
  okta: { dict: 'oktaSteps', steps: ['s1', 's2', 's3', 's4', 's5', 's6'], redirect: 's2', roles: 's4' },
  entra: { dict: 'entraSteps', steps: ['s1', 's2', 's3', 's4', 's5', 's6'], redirect: 's1', roles: 's3' },
  keycloak: { dict: 'keycloakSteps', steps: ['s1', 's2', 's3', 's4', 's5'], redirect: 's1', roles: 's3' },
  generic: { dict: 'genericSteps', steps: ['s1', 's2', 's3', 's4', 's5'], redirect: 's2', roles: 's5' },
};
const GUIDE_ORDER: GuideId[] = ['okta', 'entra', 'keycloak', 'generic'];
const PROBE_ERRORS = new Set(['not_configured', 'provider_unreachable', 'state_mismatch', 'provider_error', 'access_denied', 'token_exchange_failed', 'invalid_id_token', 'no_role', 'account_disabled', 'username_conflict', 'rate_limited', 'internal_error']);

/** Same rule as the server: only localhost and loopback addresses (127.x.x.x, ::1) count as local. */
function isLocalHost(h: string): boolean {
  return h === 'localhost' || /^127\.\d+\.\d+\.\d+$/.test(h) || h === '[::1]' || h === '::1';
}

const normIssuer = (s: string) => s.trim().replace(/\/+$/, '');

/** Value box with a copy button. */
function CopyBox({ value, testId }: { value: string; testId?: string }) {
  const { t } = useI18n();
  const [done, setDone] = useState(false);
  const copyText = useCopyText();
  const copy = async () => {
    if (!(await copyText(value))) return;
    setDone(true);
    window.setTimeout(() => setDone(false), 2000);
  };
  return (
    <div className="flex items-start gap-2">
      <pre className="flex-1 text-xs font-mono bg-background border border-border rounded-lg p-2 overflow-x-auto whitespace-pre-wrap break-all" data-testid={testId}>
        {value}
      </pre>
      <Btn size="sm" onClick={copy} title={t('sso.tab.copy')}>
        {done ? <Check className="w-3.5 h-3.5 text-success" /> : <Copy className="w-3.5 h-3.5" />}
        {done ? t('sso.tab.copied') : t('sso.tab.copy')}
      </Btn>
    </div>
  );
}

type SsoApi = ReturnType<typeof useSso>;

/** SSO settings state and actions. With active=false (no enterprise_auth capability) the server is never called. */
export function useSso(active: boolean, canProbe = true) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const router = useRouter();
  const sp = useSearchParams();
  // The test sign-in result is administrator only (the server answers 403 to other roles), so ?probe= is ignored for other roles.
  const probeId = active && canProbe ? sp.get('probe') || '' : '';

  const [view, setView] = useState<View | null>(null);
  const [loadErr, setLoadErr] = useState('');
  const [unsupported, setUnsupported] = useState(false);
  // Draft (form) plus the last saved settings: a view arriving from the server never overwrites unsaved input (see draft.ts).
  const [form, setForm] = useState<DraftState<SsoCfg>>({ draft: null, base: '' });
  const formRef = useRef(form);
  formRef.current = form;
  const c = form.draft;
  const setC = (fn: (prev: SsoCfg | null) => SsoCfg | null) => setForm((f) => ({ ...f, draft: fn(f.draft) }));
  const [clearSecret, setClearSecret] = useState(false);
  const clearRef = useRef(clearSecret);
  clearRef.current = clearSecret;
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const [res, setRes] = useState<TestRes | null>(null);
  const [guide, setGuide] = useState<GuideId>('okta');
  const [probe, setProbe] = useState<Probe | null>(null);
  const [probeErr, setProbeErr] = useState('');

  /** Takes the server view into the form; with force=false unsaved changes (including a pending secret deletion) are kept. */
  const adopt = useCallback((v: View, force = false) => {
    const { status, defaults, client_secret_set: _secretSet, redirect_uri: _redirect, ...cfg } = v;
    const unsaved = !status.configured;
    const saved: SsoCfg = {
      ...cfg,
      client_secret: '',
      allow_insecure_http: !!cfg.allow_insecure_http,
      // First setup: this browser's address and the product's suggested role mappings are prefilled.
      public_base_url: cfg.public_base_url || (typeof window !== 'undefined' ? window.location.origin : ''),
      group_mappings: unsaved && (cfg.group_mappings || []).length === 0 ? defaults.group_mappings || [] : cfg.group_mappings || [],
    };
    const next = reconcileDraft(formRef.current, saved, { force, extraDirty: clearRef.current });
    formRef.current = next;
    setForm(next);
    if (next.draft === saved) setClearSecret(false);
  }, []);

  // Refreshes the state; the form returns to the saved settings only when nothing is unsaved (after a test, on capability refresh).
  const load = useCallback(async () => {
    const r = await apiCall<View>('GET', '/api/v1/assurance/identity/sso');
    if (r.ok && r.data) {
      setView(r.data);
      adopt(r.data);
      setLoadErr('');
      setUnsupported(false);
    } else if (r.status === 404 || r.status === 405) {
      setUnsupported(true);
    } else {
      setLoadErr(r.error || `HTTP ${r.status}`);
    }
  }, [adopt]);

  useEffect(() => {
    if (active) void load();
  }, [load, active]);

  useEffect(() => {
    if (!probeId) {
      setProbe(null);
      setProbeErr('');
      return;
    }
    let alive = true;
    void apiCall<Probe>('GET', `/api/v1/assurance/identity/sso/probe?id=${encodeURIComponent(probeId)}`).then((r) => {
      if (!alive) return;
      if (r.ok && r.data) {
        setProbe(r.data);
        setProbeErr('');
      } else {
        setProbe(null);
        setProbeErr(t('sso.tab.probeNotFound'));
      }
    });
    return () => {
      alive = false;
    };
  }, [probeId, t]);

  const redirectURI = useMemo(() => (c ? `${(c.public_base_url || '').trim().replace(/\/+$/, '')}${CALLBACK_PATH}` : ''), [c]);

  const set = (patch: Partial<SsoCfg>) => setC((prev) => (prev ? { ...prev, ...patch } : prev));
  const setMap = (i: number, patch: Partial<Mapping>) => setC((prev) => (prev ? { ...prev, group_mappings: prev.group_mappings.map((m, j) => (j === i ? { ...m, ...patch } : m)) } : prev));
  let issuerHost = '';
  let issuerHttp = false;
  try {
    const u = new URL(c?.issuer || '');
    issuerHost = u.hostname;
    issuerHttp = u.protocol === 'http:' && !isLocalHost(u.hostname);
  } catch {
    /* issuer is still being typed */
  }
  const errText = (j: { error?: string; error_en?: string; detail?: string; message?: string } | null | undefined, status: number): string => (locale === 'en' && j?.error_en) || j?.detail || j?.message || j?.error || `HTTP ${status}`;
  // allow_insecure_http only means something for a non-local http provider; otherwise it is sent as off.
  const body = () => ({ ...c!, allow_insecure_http: issuerHttp ? c!.allow_insecure_http : false, clear_client_secret: clearSecret });
  const dirty = draftDirty(form, clearSecret);
  const revert = () => {
    if (view) adopt(view, true);
    setErr('');
  };

  /** Saves; true on success. */
  const save = async (): Promise<boolean> => {
    if (!c) return false;
    setBusy('save');
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/identity/sso', body());
    setBusy('');
    if (!r.ok) {
      setErr(errText(r.json, r.status));
      if (r.json?.test) setRes(r.json.test);
      return false;
    }
    toast(t('sso.tab.saved'), 'success');
    setRes(null);
    setView(r.json);
    adopt(r.json, true);
    return true;
  };
  const test = async () => {
    if (!c) return;
    setBusy('test');
    setErr('');
    const r = await apiCallRaw('POST', '/api/v1/assurance/identity/sso/test', body());
    setBusy('');
    if (r.ok) {
      setRes(r.json);
      void load();
    } else setErr(errText(r.json, r.status));
  };
  const runProbe = () => {
    window.location.href = '/api/v1/auth/oidc/authorize?probe=1';
  };
  const closeProbe = () => router.replace('/assurance/identity?tab=directory&src=sso');

  return {
    view, loadErr, unsupported, reload: load, c, set, setMap, clearSecret, setClearSecret, busy, err, res, guide, setGuide, probe, probeErr,
    redirectURI, issuerHost, issuerHttp, dirty, revert, save, test, runProbe, closeProbe,
  };
}

/**
 * SSO source card: state badges and actions in the header, facts as label/value pairs, the test sign-in result (after returning from the
 * provider), the saved role mappings, the last connection test, the redirect address and the passkey note.
 */
export function SsoSourceCard({ s, canEdit, canProbe, onConfigure, className = '', bodyClassName = '' }: { s: SsoApi; canEdit: boolean; canProbe: boolean; onConfigure: () => void; className?: string; bodyClassName?: string }) {
  const { t } = useI18n();
  const v = s.view!;
  const st = v.status;
  const probeNote = !canProbe ? t('sso.tab.probeAdminOnly') : !st.enabled ? t('sso.tab.probeNeedsEnabled') : '';
  return (
    <Panel
      rule
      title={
        <span className="inline-flex flex-wrap items-center gap-2">
          {t('sso.tab.title')}
          <StatusBadge tone={st.enabled ? 'ok' : 'neutral'} label={st.enabled ? t('assurance.common.enabled') : t('assurance.common.disabled')} testId="sso-enabled-badge" />
          {s.dirty && <StatusBadge tone="warn" label={t('assurance.identity.dirUnsaved')} />}
        </span>
      }
      info={t('sso.tab.subtitle')}
      guide="integrations/sso-oidc/"
      actions={
        <>
          <Btn size="sm" onClick={onConfigure} testId="sso-configure">
            {canEdit ? t('assurance.identity.dirConfigure') : t('assurance.identity.dirView')}
          </Btn>
          {canEdit && (
            <Btn size="sm" onClick={s.test} loading={s.busy === 'test'} testId="sso-test">
              {t('sso.tab.test')}
            </Btn>
          )}
        </>
      }
      className={className}
      bodyClassName={`p-4 space-y-4 ${bodyClassName}`}
    >
      <div className="space-y-3" data-testid="sso-card">
        {canProbe && st.enabled && s.dirty && <p className="text-xs text-warning" data-testid="sso-probe-dirty">{t('sso.tab.dirtyProbe')}</p>}
        {s.err && <ErrorBox error={s.err} />}
        <MetaList
          items={[
            { label: t('sso.tab.statProvider'), value: st.provider_name },
            { label: t('sso.tab.statIssuer'), value: st.issuer_host ? <span className="font-mono text-xs">{st.issuer_scheme}://{st.issuer_host}</span> : '' },
            { label: t('sso.tab.statMappings'), value: st.mappings },
            { label: t('sso.tab.statUsers'), value: st.sso_users },
            { label: t('sso.tab.statSessions'), value: st.active_sso_sessions },
            { label: t('sso.tab.statLastLogin'), value: st.last_login_at ? fmtTime(st.last_login_at) : '' },
          ]}
        />
      </div>
      {(s.probe || s.probeErr) && <ProbeResult s={s} />}
      <section className="space-y-2 border-t border-border pt-3" data-testid="sso-mappings-summary">
        <SectionHead
          title={t('assurance.identity.dirMappings')}
          hint={`${t('assurance.identity.dirMappingsHint')} ${t('sso.tab.mappingOrderNote')}`}
          action={
            <Btn size="sm" variant="ghost" onClick={onConfigure} title={t('sso.tab.title')}>
              <Pencil className="w-3 h-3" /> {t('assurance.common.edit')}
            </Btn>
          }
        />
        <RoleMappingTable rows={(v.group_mappings || []).map((m) => ({ key: m.directory_group, role: m.role }))} keyHeader={t('sso.tab.group')} empty={t('sso.tab.noMappings')} />
        <MetaList items={[{ label: t('sso.tab.defaultRole'), value: v.default_role ? t(`assurance.role.${v.default_role}`) : t('sso.tab.denyUnmapped') }]} />
      </section>
      <section className="space-y-2 border-t border-border pt-3" data-testid="sso-test-summary">
        <SectionHead
          title={t('assurance.identity.dirLastTest')}
          hint={t('assurance.identity.dirLastTestHint')}
          action={
            <span className="inline-flex items-center gap-1">
              <Btn size="sm" variant="ghost" onClick={s.runProbe} disabled={!canProbe || !st.enabled || s.dirty} title={probeNote || undefined} testId="sso-probe">
                <Fingerprint className="w-3.5 h-3.5" /> {t('sso.tab.probeButton')}
              </Btn>
              <InfoHint text={probeNote ? `${t('sso.tab.probeBody')} ${probeNote}` : t('sso.tab.probeBody')} guide="integrations/sso-oidc/" testId="sso-probe-hint" />
            </span>
          }
        />
        <LastTestMeta at={st.last_test_at} ok={st.last_test_ok} by={st.last_test_by} />
        {s.res && <SsoTestSteps res={s.res} />}
      </section>
      <section className="space-y-2 border-t border-border pt-3">
        <SectionHead title={t('sso.tab.redirectTitle')} hint={t('sso.tab.redirectHint')} />
        <CopyBox value={s.redirectURI} testId="sso-redirect-uri" />
      </section>
      <section className="space-y-2 border-t border-border pt-3" data-testid="sso-passkey-help">
        <InfoBox id="sso-passkey" title={t('sso.tab.passkeyTitle')} defaultCollapsed>
          <p>{t('sso.tab.passkeyBody1')}</p>
          <p className="mt-1">{t('sso.tab.passkeyBody2')}</p>
          <p className="mt-1">{t('sso.tab.passkeyBody3')}</p>
        </InfoBox>
        {s.issuerHttp && (
          <p className="flex items-start gap-1.5 text-xs text-warning" data-testid="sso-passkey-http-warning">
            <AlertTriangle className="w-3.5 h-3.5 mt-0.5 shrink-0" /> {t('sso.tab.passkeyHttpWarn')} <span className="font-mono">{s.issuerHost}</span>
          </p>
        )}
      </section>
    </Panel>
  );
}

/** Result of a test sign-in at the provider (after the round trip back with ?probe=); Close drops the parameter. */
function ProbeResult({ s }: { s: SsoApi }) {
  const { t } = useI18n();
  const { probe, probeErr } = s;
  return (
    <section className="space-y-2 border-t border-border pt-3">
      <SectionHead
        title={t('sso.tab.probeResult')}
        action={
          <Btn size="sm" variant="ghost" onClick={s.closeProbe}>
            {t('sso.tab.probeClose')}
          </Btn>
        }
      />
      {probeErr && <p className="text-xs text-danger">{probeErr}</p>}
      {probe && (
        <div className="space-y-2 text-xs" data-testid="sso-probe-result" data-ok={probe.ok ? '1' : '0'}>
          <span className="inline-flex flex-wrap items-center gap-2">
            <StatusBadge tone={probe.ok ? 'ok' : 'danger'} label={probe.ok ? t('sso.tab.probeOk') : t('sso.tab.probeFailed')} />
            {!probe.ok && probe.error_code && (
              <span className="text-foreground">
                {t(`sso.login.errors.${PROBE_ERRORS.has(probe.error_code) ? probe.error_code : 'generic'}`)}
                {probe.error ? ` (${probe.error})` : ''}
              </span>
            )}
          </span>
          <MetaList
            layout="grid"
            items={[
              { label: t('sso.tab.probeUsername'), value: probe.username },
              { label: t('sso.tab.probeEmail'), value: probe.email },
              {
                label: t('sso.tab.probeGroups'),
                value: probe.groups.length ? (
                  <span className="flex flex-wrap gap-1">
                    {probe.groups.map((g) => (
                      <StatusBadge key={g} tone={probe.matched_mappings.includes(g) ? 'ok' : 'neutral'} dot={false} label={g} />
                    ))}
                  </span>
                ) : (
                  <StatusBadge tone="warn" label={t('sso.tab.probeNoGroups')} />
                ),
              },
              { label: t('sso.tab.probeMatched'), value: probe.matched_mappings.join(', ') },
              { label: t('sso.tab.probeRole'), value: probe.role ? t(`assurance.role.${probe.role}`) : '' },
              {
                label: t('sso.tab.probeAccount'),
                value: probe.account_disabled ? <StatusBadge tone="danger" label={t('sso.tab.probeAccountDisabled')} /> : probe.account_exists ? t('sso.tab.probeAccountExists') : t('sso.tab.probeAccountNew'),
              },
            ]}
          />
          <Disclosure kind="advanced">
            <MetaList
              layout="grid"
              items={[
                { label: t('sso.tab.probeUserinfo'), value: probe.userinfo_used ? t('assurance.common.yes') : t('assurance.common.no') },
                { label: t('sso.tab.probeClaims'), value: <span className="break-all font-mono text-xs">{probe.claim_names.join(', ')}</span> },
              ]}
            />
          </Disclosure>
          {probe.default_role_used && <p className="text-muted">{t('sso.tab.probeDefaultUsed')}</p>}
          {probe.sod_conflict && <p className="text-warning">{t('sso.tab.probeSod')}</p>}
          {probe.username_conflict && <p className="text-danger">{t('sso.tab.probeConflict')}</p>}
        </div>
      )}
    </section>
  );
}

function SsoTestSteps({ res, testId = 'sso-test-result' }: { res: TestRes; testId?: string }) {
  const { t } = useI18n();
  const loc = useLoc();
  return (
    <>
      <StepList
        testId={testId}
        ok={res.ok}
        warnings={res.warnings.map((w) => loc(w))}
        steps={res.steps.map((x) => ({ key: x.name, label: t(`sso.tab.steps.${x.name}`), ok: x.ok, advisory: x.advisory, detail: loc(x.detail), ms: x.took_ms }))}
      />
      {res.discovery && (
        <Disclosure summary={t('sso.tab.discoveryInfo')} className="mt-3 pt-3 border-t border-border">
          <MetaList
            layout="grid"
            items={[
              { label: t('sso.tab.endpointAuthorize'), value: <span className="font-mono text-xs break-all">{res.discovery.authorization_endpoint}</span> },
              { label: t('sso.tab.endpointToken'), value: <span className="font-mono text-xs break-all">{res.discovery.token_endpoint}</span> },
              { label: t('sso.tab.endpointUserinfo'), value: <span className="font-mono text-xs break-all">{res.discovery.userinfo_endpoint}</span> },
              { label: t('sso.tab.endpointKeys'), value: <span className="font-mono text-xs break-all">{res.discovery.jwks_uri}</span> },
              { label: t('sso.tab.keysLabel'), value: res.discovery.keys },
            ]}
          />
        </Disclosure>
      )}
    </>
  );
}

/** SSO settings dialog: provider fields, group/role mapping and the setup guide. */
export function SsoConfigModal({ s, canEdit, open, onClose }: { s: SsoApi; canEdit: boolean; open: boolean; onClose: () => void }) {
  const { t } = useI18n();
  const c = s.c;
  const view = s.view;
  if (!open || !c || !view) return null;
  const st = view.status;
  const { set, setMap, clearSecret, setClearSecret, issuerHttp, redirectURI, guide, setGuide } = s;
  const secretNotCarried = canEdit && view.client_secret_set && !clearSecret && !c.client_secret && (normIssuer(c.issuer) !== view.issuer || c.client_id.trim() !== view.client_id);
  const originMismatch = typeof window !== 'undefined' && c.public_base_url.trim() !== '' && c.public_base_url.trim().replace(/\/+$/, '') !== window.location.origin;
  const roleKeys = (view.defaults.group_mappings || []).map((m) => m.directory_group).join('\n');
  const g = GUIDES[guide];
  return (
    <Modal
      open={open}
      onClose={onClose}
      wide
      title={t('sso.tab.title')}
      footer={
        <>
          {canEdit && s.dirty && <Btn variant="ghost" onClick={s.revert} testId="sso-revert">{t('assurance.identity.dirRevert')}</Btn>}
          <Btn onClick={onClose}>{t('assurance.common.close')}</Btn>
          {canEdit && (
            <>
              <Btn onClick={s.test} loading={s.busy === 'test'}>{t('sso.tab.test')}</Btn>
              <Btn variant="primary" onClick={async () => { if (await s.save()) onClose(); }} loading={s.busy === 'save'} testId="sso-save">{t('assurance.common.save')}</Btn>
            </>
          )}
        </>
      }
    >
      <div className="space-y-4" data-testid="sso-config-form">
        <Stepper
          testId="sso-stepper"
          steps={[
            { id: 'app', title: t('sso.tab.stepApp'), info: t('sso.tab.stepAppInfo'), guide: 'integrations/sso-oidc/', status: c.issuer.trim() ? 'done' : 'todo' },
            { id: 'client', title: t('sso.tab.stepClient'), status: c.client_id.trim() && (c.client_secret || view.client_secret_set) ? 'done' : 'todo' },
            { id: 'redirect', title: t('sso.tab.stepRedirect'), slot: <CopyBox value={redirectURI} testId="sso-redirect-uri-step" /> },
            { id: 'map', title: t('sso.tab.stepMap'), info: t('sso.tab.mappingsHint'), status: c.group_mappings.length > 0 || c.default_role ? 'done' : 'todo' },
            { id: 'test', title: t('sso.tab.stepTest'), status: st.last_test_ok ? 'done' : 'todo' },
          ]}
        />
        {s.err && <ErrorBox error={s.err} />}
        {!canEdit && <p className="text-xs text-muted">{t('sso.tab.readOnly')}</p>}
        <Toggle checked={c.enabled} onChange={(b) => set({ enabled: b })} disabled={!canEdit} label={t('sso.tab.enabled')} />
        <div className="grid grid-cols-2 gap-3">
          <Field label={t('sso.tab.providerName')} hint={t('sso.tab.providerNameHint')}>
            <TextInput value={c.provider_name} disabled={!canEdit} placeholder="Okta" onChange={(e) => set({ provider_name: e.target.value })} />
          </Field>
          <Field label={t('sso.tab.clientId')} required hint={t('sso.tab.clientIdHint')}>
            <TextInput value={c.client_id} disabled={!canEdit} autoComplete="off" onChange={(e) => set({ client_id: e.target.value })} />
          </Field>
          <Field label={t('sso.tab.issuer')} required hint={t('sso.tab.issuerHint')} className="col-span-2">
            <TextInput value={c.issuer} disabled={!canEdit} placeholder="https://idp.example.com" autoComplete="off" onChange={(e) => set({ issuer: e.target.value })} data-testid="sso-issuer" />
            {issuerHttp && (
              <div className="mt-1.5 space-y-1" data-testid="sso-http-optin">
                <Toggle checked={c.allow_insecure_http} onChange={(b) => set({ allow_insecure_http: b })} disabled={!canEdit} label={t('sso.tab.allowHttp')} />
                <p className="text-xs text-warning">
                  {t('sso.tab.allowHttpHint')}
                  <InfoHint text={t('sso.tab.allowHttpHintInfo')} className="ml-1" />
                </p>
                {!c.allow_insecure_http && <p className="text-xs text-danger" data-testid="sso-http-needs-optin">{t('sso.tab.httpNeedsOptIn')}</p>}
              </div>
            )}
          </Field>
          <Field label={t('sso.tab.publicUrl')} required hint={t('sso.tab.publicUrlHint')} className="col-span-2">
            <div className="flex gap-2">
              <TextInput value={c.public_base_url} disabled={!canEdit} placeholder="https://dbaudit.example.com" autoComplete="off" onChange={(e) => set({ public_base_url: e.target.value })} data-testid="sso-public-url" />
              {canEdit && <Btn size="sm" onClick={() => set({ public_base_url: window.location.origin })}>{t('sso.tab.useThisBrowser')}</Btn>}
            </div>
            {originMismatch && <p className="text-xs text-warning mt-1" data-testid="sso-origin-warning">{t('sso.tab.originMismatch', { current: window.location.origin, configured: c.public_base_url.trim().replace(/\/+$/, '') })}</p>}
          </Field>
          <Field label={t('sso.tab.clientSecret')} hint={view.client_secret_set && !clearSecret ? t('sso.tab.clientSecretSet') : t('sso.tab.clientSecretHint')} className="col-span-2">
            <TextInput type="password" autoComplete="new-password" value={c.client_secret || ''} disabled={!canEdit} onChange={(e) => set({ client_secret: e.target.value })} />
            {canEdit && view.client_secret_set && (
              <div className="mt-1.5">
                <Toggle checked={clearSecret} onChange={setClearSecret} label={t('sso.tab.clientSecretClear')} />
              </div>
            )}
            {secretNotCarried && <p className="text-xs text-warning mt-1" data-testid="sso-secret-not-carried">{t('sso.tab.secretNotCarried')}</p>}
          </Field>
          <Field label={t('sso.tab.scopes')} hint={t('sso.tab.scopesHint')} className="col-span-2">
            <TextInput value={c.scopes} disabled={!canEdit} onChange={(e) => set({ scopes: e.target.value })} />
          </Field>
          <Field label={t('sso.tab.groupsClaim')} hint={t('sso.tab.groupsClaimHint')}>
            <TextInput value={c.groups_claim} disabled={!canEdit} placeholder="groups" onChange={(e) => set({ groups_claim: e.target.value })} />
          </Field>
          <Field label={t('sso.tab.usernameClaim')} hint={t('sso.tab.usernameClaimHint')}>
            <TextInput value={c.username_claim} disabled={!canEdit} placeholder="preferred_username" onChange={(e) => set({ username_claim: e.target.value })} />
          </Field>
          <Field label={t('sso.tab.ca')} hint={t('sso.tab.caHint')} className="col-span-2">
            <Textarea value={c.ca_cert_pem} rows={3} mono disabled={!canEdit} onChange={(v) => set({ ca_cert_pem: v })} />
          </Field>
          <Field label={t('sso.tab.timeout')}>
            <NumInput value={c.timeout_seconds} min={1} max={60} disabled={!canEdit} onChange={(n) => set({ timeout_seconds: n })} />
          </Field>
        </div>
        <div className="flex items-center gap-1">
          <Toggle checked={c.force_reauth} onChange={(b) => set({ force_reauth: b })} disabled={!canEdit} label={t('sso.tab.forceReauth')} />
          <InfoHint text={t('sso.tab.forceReauthHint')} />
        </div>

        <section className="pt-4 border-t border-border space-y-2" data-testid="sso-mappings">
          <div className="flex items-start justify-between gap-3">
            <div>
              <h3 className="text-sm font-semibold text-foreground">
                {t('sso.tab.mappings')}
                <InfoHint text={t('sso.tab.mappingsHint')} className="ml-1" />
              </h3>
            </div>
            {canEdit && <Btn size="sm" onClick={() => set({ group_mappings: [...c.group_mappings, { directory_group: '', role: 'analyst' }] })}><Plus className="w-3.5 h-3.5" /> {t('assurance.common.add')}</Btn>}
          </div>
          {c.group_mappings.length === 0 && <p className="text-xs text-muted">{t('sso.tab.noMappings')}</p>}
          {c.group_mappings.map((m, i) => (
            <div key={i} className="grid grid-cols-[1fr_150px_auto] gap-2 items-end">
              <Field label={t('sso.tab.group')} required><TextInput value={m.directory_group} disabled={!canEdit} onChange={(e) => setMap(i, { directory_group: e.target.value })} /></Field>
              <Field label={t('assurance.identity.colRole')}><Select value={m.role} disabled={!canEdit} onChange={(v) => setMap(i, { role: v })} options={ROLES.map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))} /></Field>
              {canEdit && (
                <button type="button" className="p-2 text-danger cursor-pointer" onClick={() => set({ group_mappings: c.group_mappings.filter((_, j) => j !== i) })} aria-label={t('assurance.common.delete')}>
                  <Trash2 className="w-4 h-4" />
                </button>
              )}
            </div>
          ))}
          <Field label={t('sso.tab.defaultRole')} hint={t('sso.tab.defaultRoleHint')}>
            <Select value={c.default_role || ''} disabled={!canEdit} onChange={(v) => set({ default_role: v })} options={[{ value: '', label: t('sso.tab.denyUnmapped') }, ...['analyst', 'dba', 'auditor'].map((r) => ({ value: r, label: t(`assurance.role.${r}`) }))]} />
          </Field>
          <Disclosure>
            <p className="text-xs" data-testid="sso-mapping-order-note">{t('sso.tab.mappingOrderNote')}</p>
          </Disclosure>
        </section>

        {s.res && (
          <section className="pt-4 border-t border-border space-y-2">
            <h3 className="text-sm font-semibold text-foreground">{t('sso.tab.testResult')}</h3>
            <SsoTestSteps res={s.res} testId="sso-test-result-modal" />
          </section>
        )}

        <section className="pt-4 border-t border-border space-y-2">
          <div className="flex items-start justify-between gap-3 flex-wrap">
            <div>
              <h3 className="text-sm font-semibold text-foreground">
                {t('sso.tab.guide.title')}
                <InfoHint text={`${t('sso.tab.guide.subtitle')} ${t('sso.tab.guide.labelsNote')}`} guide="integrations/sso-oidc/" className="ml-1" />
              </h3>
            </div>
            <SegmentedFilter
              label={t('sso.tab.guide.title')}
              value={guide}
              onChange={(id) => setGuide(id as GuideId)}
              options={GUIDE_ORDER.map((id) => ({ id, label: t(`sso.tab.guide.${id}`), testId: `sso-guide-${id}` }))}
            />
          </div>
          {/* The guide starts open while SSO is off (during setup) and collapsed once it is on. */}
          <Disclosure summary={t('sso.tab.guide.show')} defaultOpen={!st.enabled}>
            <div className="space-y-3 text-xs text-foreground" data-testid="sso-guide" data-guide={guide}>
              <Stepper
                testId="sso-guide-steps"
                steps={g.steps.map((k) => ({
                  id: k,
                  title: t(`sso.tab.guide.${g.dict}.${k}`),
                  slot: k === g.redirect ? <CopyBox value={redirectURI} testId="sso-redirect-uri-guide" /> : k === g.roles ? <CopyBox value={roleKeys} testId="sso-role-keys" /> : undefined,
                }))}
              />
              <InfoBox id="sso-trouble" title={t('sso.tab.guide.troubleTitle')} defaultCollapsed>
                <ul className="list-disc pl-5 space-y-1 leading-relaxed">
                  <li>{t('sso.tab.guide.trouble1')}</li>
                  <li>{t('sso.tab.guide.trouble2')}</li>
                  <li>{t('sso.tab.guide.trouble3')}</li>
                  <li>{t('sso.tab.guide.trouble4')}</li>
                </ul>
                <p className="pt-1">{t('sso.tab.guide.localLogin')}</p>
              </InfoBox>
            </div>
          </Disclosure>
        </section>
      </div>
    </Modal>
  );
}
