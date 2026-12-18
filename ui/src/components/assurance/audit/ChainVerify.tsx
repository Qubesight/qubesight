// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useState } from 'react';
import { ShieldCheck } from 'lucide-react';
import { useI18n } from '@/i18n';
import { SkeletonText } from '@/components/ui/Skeleton';
import { Card, CardHeader } from '@/components/ui/Card';
import { Kpi, KpiRow } from '@/components/ui/Kpi';
import MetaList from '@/components/ui/MetaList';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, CodeBlock, ErrorBox, Spinner, apiCall, fmtNum, fmtTime, useApi, useLoc } from '../shared';
import type { Loc } from '../shared';
import { Disclosure } from '../Disclosure';

interface VerifyResult {
  checked: number;
  ok: boolean;
  first_bad_seq?: number;
  reason?: string;
  /** English form of `reason` (the server derives it from known patterns). */
  reason_en?: string;
  last_hash?: string;
  signatures_verified: number;
  from_seq: number;
  to_seq: number;
  total_events: number;
  duration_ms: number;
  key_ids: string[];
  verified_at: string;
}
interface Keys {
  keys: { key_id: string; algorithm: string; public_pem: string; status: string; created_at: string }[];
  verification: Loc | string;
}

/**
 * Integrity view of the audit events: re-verifies the audit chain (SHA-256 links + Ed25519 signatures) on request and shows the result.
 * Next to it sits the external copy state (children: ForwardingLine); the public key a third party verifies with spans the row below.
 */
export function ChainVerifyPanel({ children }: { children?: React.ReactNode }) {
  const { t, locale } = useI18n();
  const loc = useLoc();
  const [res, setRes] = useState<VerifyResult | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const keys = useApi<Keys>('/api/v1/assurance/audit/public-key');
  const run = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall<VerifyResult>('GET', '/api/v1/assurance/audit/verify');
    setBusy(false);
    if (r.ok) setRes(r.data);
    else setErr(r.error);
  };
  const reason = res ? (locale === 'en' && res.reason_en) || res.reason || '' : '';
  return (
    <div className="grid grid-cols-1 items-start gap-3 xl:grid-cols-2">
      <Card testId="audit-integrity">
        <CardHeader
          title={
            <span className="inline-flex items-center gap-2">
              {t('assurance.audit.chainTitle')}
              {res ? (
                <StatusBadge tone={res.ok ? 'ok' : 'danger'} label={res.ok ? t('assurance.audit.verifyOkShort') : t('assurance.audit.verifyBadShort')} testId="audit-chain-result" />
              ) : (
                !busy && <StatusBadge tone="neutral" label={t('assurance.audit.notVerified')} />
              )}
            </span>
          }
          info={t('assurance.audit.chainHint')}
          actions={
            <Btn variant="primary" onClick={run} loading={busy} testId="audit-chain-verify">
              <ShieldCheck className="h-3.5 w-3.5" aria-hidden="true" /> {t('assurance.audit.verifyNow')}
            </Btn>
          }
        />
        <div className="space-y-3 p-4">
          {!res && !busy && !err && <p className="text-sm text-muted">{t('assurance.audit.verifyPrompt')}</p>}
          {err && <ErrorBox error={err} />}
          {busy && <Spinner label={t('assurance.audit.verifying')} />}
          {res && (
            <>
              <KpiRow className="grid-cols-2 md:grid-cols-4">
                <Kpi compact label={t('assurance.audit.checked')} value={fmtNum(res.checked)} />
                <Kpi compact label={t('assurance.audit.signatures')} value={fmtNum(res.signatures_verified)} />
                <Kpi compact label={t('assurance.audit.durationMs')} value={fmtNum(res.duration_ms)} />
                <Kpi compact label={t('assurance.audit.keys')} value={fmtNum((res.key_ids || []).length)} sub={(res.key_ids || []).join(', ')} />
              </KpiRow>
              <MetaList
                layout="grid"
                items={[
                  { label: t('assurance.audit.firstBad'), value: res.first_bad_seq ? `#${res.first_bad_seq}` : '', hidden: res.ok },
                  { label: t('assurance.audit.reason'), value: reason, hidden: res.ok, testId: 'audit-chain-reason' },
                  { label: t('assurance.audit.lastHash'), value: <span className="font-mono text-xs break-all">{res.last_hash || ''}</span> },
                  { label: t('assurance.audit.verifiedAt'), value: fmtTime(res.verified_at) },
                ]}
              />
            </>
          )}
        </div>
      </Card>
      {children}
      <Card className="p-4 xl:col-span-2">
        <Disclosure summary={t('assurance.audit.publicKey')} testId="audit-public-key">
          <p>{t('assurance.audit.publicKeyHint')}</p>
          {keys.loading && !keys.data ? (
            <SkeletonText lines={6} />
          ) : keys.error ? (
            <ErrorBox error={keys.error} onRetry={keys.reload} />
          ) : (
            <div className="space-y-3">
              {keys.data?.keys.map((k) => (
                <div key={k.key_id} className="space-y-2">
                  <MetaList
                    items={[
                      { label: t('assurance.audit.keyStatus'), value: <StatusBadge status={k.status} tone={k.status === 'active' ? 'ok' : 'neutral'} /> },
                      { label: t('assurance.audit.keyId'), value: <span className="font-mono">{k.key_id}</span> },
                      { label: t('assurance.audit.algorithm'), value: k.algorithm },
                      { label: t('assurance.audit.created'), value: fmtTime(k.created_at) },
                    ]}
                  />
                  <CodeBlock>{k.public_pem}</CodeBlock>
                </div>
              ))}
              {/* The chain formula (technical text from the server) is shown only under "Advanced". */}
              {keys.data?.verification && (
                <Disclosure kind="advanced">
                  <p className="font-mono text-xs break-words">{loc(keys.data.verification)}</p>
                </Disclosure>
              )}
            </div>
          )}
        </Disclosure>
      </Card>
    </div>
  );
}
