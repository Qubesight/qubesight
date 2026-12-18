// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useMemo, useState } from 'react';
import { useParams } from 'next/navigation';
import { ArrowLeft, CheckCircle2, Download, ExternalLink, ShieldCheck, ShieldX, XCircle } from 'lucide-react';
import { useI18n } from '@/i18n';
import { BtnLink, ErrorBox, KV, Loc, PageShell, Panel, Spinner, apiGet, fmtTime } from '@/components/assurance/shared';

// Evidence pack verification: the link at the top of the document (HTML/PDF) sent to the auditor lands here. The platform recomputes the stored pack's digest,
// checks its signature and that the signing key belongs to this installation (GET /api/v1/assurance/evidence/verify). The id is part of the path:
// if the user is not signed in, the login page returns to the path, so the id is not lost.

interface EvidenceVerification {
  found: boolean;
  verified: boolean;
  hash_ok: boolean;
  signature_ok: boolean;
  key_trusted: boolean;
  pack_sha256: string;
  computed_sha256: string;
  key_id: string;
  created_at: string;
  created_by: string;
  error?: Loc;
  pack?: {
    generated_at?: string;
    scorecard?: { score?: number; pass?: number; warn?: number; fail?: number; info?: number };
    [k: string]: unknown;
  };
}

const ID_RE = /^[0-9a-f]{64}$/;

function Banner({ ok, title, text, extra }: { ok: boolean; title: string; text: string; extra?: React.ReactNode }) {
  const Icon = ok ? ShieldCheck : ShieldX;
  return (
    <section
      data-testid="evidence-verify-banner"
      data-verified={ok ? '1' : '0'}
      className="rounded-lg border border-border bg-surface p-4 flex items-start gap-3"
    >
      <Icon className={`w-6 h-6 shrink-0 ${ok ? 'text-success' : 'text-danger'}`} />
      <div className="min-w-0">
        <h2 className={`text-lg font-semibold ${ok ? 'text-success' : 'text-danger'}`}>{title}</h2>
        <p className="mt-1 text-sm text-foreground">{text}</p>
        {extra}
      </div>
    </section>
  );
}

function CheckRow({ ok, okText, badText }: { ok: boolean; okText: string; badText: string }) {
  return (
    <li className="flex items-start gap-2 text-sm">
      {ok ? <CheckCircle2 className="w-4 h-4 mt-0.5 shrink-0 text-success" /> : <XCircle className="w-4 h-4 mt-0.5 shrink-0 text-danger" />}
      <span className={ok ? 'text-foreground' : 'text-danger font-medium'}>{ok ? okText : badText}</span>
    </li>
  );
}

/** Printable view of the stored pack, in an isolated frame that runs no scripts. */
function StoredReport({ id, lang }: { id: string; lang: string }) {
  const { t } = useI18n();
  const [html, setHtml] = useState<string | null>(null);
  const [err, setErr] = useState('');
  useEffect(() => {
    let live = true;
    setHtml(null);
    setErr('');
    fetch(`/api/v1/assurance/evidence/verify?format=html&lang=${lang}&id=${id}`, { credentials: 'same-origin', cache: 'no-store' })
      .then(async (r) => {
        const body = await r.text();
        if (!live) return;
        if (r.ok) setHtml(body);
        else setErr(`HTTP ${r.status}`);
      })
      .catch((e: unknown) => live && setErr(e instanceof Error ? e.message : String(e)));
    return () => {
      live = false;
    };
  }, [id, lang]);
  if (err) return <p className="text-sm text-danger">{t('assurance.evidenceVerify.contentError', { e: err })}</p>;
  if (html === null) return <Spinner />;
  return (
    <iframe
      title={t('assurance.evidenceVerify.content')}
      sandbox=""
      srcDoc={html}
      data-testid="evidence-verify-content"
      className="w-full h-[75vh] min-h-[480px] rounded-lg border border-border bg-white"
    />
  );
}

export default function EvidenceVerifyPage() {
  const { t, locale } = useI18n();
  const params = useParams<{ id: string }>();
  const id = useMemo(() => decodeURIComponent(String(params?.id || '')).trim().toLowerCase(), [params]);
  const valid = ID_RE.test(id);
  const [data, setData] = useState<EvidenceVerification | null>(null);
  const [loading, setLoading] = useState(valid);
  const [error, setError] = useState('');
  const [status, setStatus] = useState(0);
  const [nonce, setNonce] = useState(0);
  const reload = () => setNonce((n) => n + 1);
  useEffect(() => {
    if (!valid) return;
    let live = true;
    setLoading(true);
    void apiGet<EvidenceVerification>(`/api/v1/assurance/evidence/verify?id=${id}`).then((r) => {
      if (!live) return;
      setStatus(r.status);
      if (r.ok) {
        setData(r.data);
        setError('');
      } else {
        setData(null);
        setError(r.error || `HTTP ${r.status}`);
      }
      setLoading(false);
    });
    return () => {
      live = false;
    };
  }, [id, valid, nonce]);
  const lang = locale === 'en' ? 'en' : 'tr';

  const jsonHref = useMemo(() => {
    if (!data?.pack) return '';
    return `data:application/json;charset=utf-8,${encodeURIComponent(JSON.stringify(data.pack, null, 2))}`;
  }, [data]);

  const back = (
    <BtnLink href="/assurance" size="sm">
      <ArrowLeft className="w-3.5 h-3.5" /> {t('assurance.evidenceVerify.back')}
    </BtnLink>
  );

  let body: React.ReactNode;
  if (!valid) {
    body = <Banner ok={false} title={t('assurance.evidenceVerify.badId')} text={t('assurance.evidenceVerify.badIdText')} />;
  } else if (loading && !data) {
    body = <Spinner label={t('assurance.evidenceVerify.loading')} />;
  } else if (error && !data) {
    // 404: there is no such pack on this installation; other errors (permission, network) are shown as they are.
    body = status === 404 ? (
      <Banner ok={false} title={t('assurance.evidenceVerify.notFound')} text={t('assurance.evidenceVerify.notFoundText')} extra={<p className="mt-2 font-mono text-xs text-muted break-all">{id}</p>} />
    ) : (
      <ErrorBox error={error} onRetry={reload} />
    );
  } else if (data) {
    const sc = data.pack?.scorecard;
    const reason = data.error ? (lang === 'en' ? data.error.en : data.error.tr) : '';
    body = (
      <>
        <Banner
          ok={data.verified}
          title={data.verified ? t('assurance.evidenceVerify.verified') : t('assurance.evidenceVerify.failed')}
          text={data.verified ? t('assurance.evidenceVerify.verifiedText') : t('assurance.evidenceVerify.failedText')}
          extra={reason ? <p className="mt-2 text-xs text-danger">{t('assurance.evidenceVerify.reasons')}: {reason}</p> : undefined}
        />
        <div className="grid gap-4 lg:grid-cols-2">
          <Panel rule title={t('assurance.evidenceVerify.checks')}>
            <ul className="space-y-2" data-testid="evidence-verify-checks">
              <CheckRow ok={data.hash_ok} okText={t('assurance.evidenceVerify.hashOk')} badText={t('assurance.evidenceVerify.hashBad')} />
              <CheckRow ok={data.signature_ok} okText={t('assurance.evidenceVerify.sigOk')} badText={t('assurance.evidenceVerify.sigBad')} />
              <CheckRow ok={data.key_trusted} okText={t('assurance.evidenceVerify.keyOk')} badText={t('assurance.evidenceVerify.keyBad')} />
            </ul>
          </Panel>
          <Panel rule title={t('assurance.evidenceVerify.details')} info={t('assurance.evidenceVerify.compareHint')}>
            <KV
              rows={[
                { k: t('assurance.evidenceVerify.createdAt'), v: fmtTime(data.pack?.generated_at || data.created_at) },
                { k: t('assurance.evidenceVerify.createdBy'), v: data.created_by || '—' },
                ...(sc && typeof sc.score === 'number'
                  ? [{ k: t('assurance.evidenceVerify.score'), v: `${sc.score} / 100 — ${t('assurance.status.pass')} ${sc.pass ?? 0} · ${t('assurance.status.warn')} ${sc.warn ?? 0} · ${t('assurance.status.fail')} ${sc.fail ?? 0} · • ${sc.info ?? 0}` }]
                  : []),
                { k: t('assurance.evidenceVerify.packHash'), v: <span className="font-mono text-xs break-all" data-testid="evidence-verify-hash">{data.pack_sha256}</span> },
                { k: t('assurance.evidenceVerify.keyId'), v: <span className="font-mono text-xs">{data.key_id || '—'}</span> },
              ]}
            />
          </Panel>
        </div>
        {data.pack && (
          <Panel rule
            title={t('assurance.evidenceVerify.content')}
            subtitle={t('assurance.evidenceVerify.contentHint')}
            actions={
              <>
                <a
                  href={`/api/v1/assurance/evidence/verify?format=html&lang=${lang}&id=${id}`}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex items-center gap-1.5 px-2.5 py-1 rounded-md border border-border-strong text-sm font-medium text-foreground hover:bg-surface-2"
                >
                  <ExternalLink className="w-3.5 h-3.5" /> {t('assurance.evidenceVerify.openPrintable')}
                </a>
                {jsonHref && (
                  <BtnLink href={jsonHref} size="sm" download={`qubesight-assurance-evidence-${id.slice(0, 12)}.json`}>
                    <Download className="w-3.5 h-3.5" /> {t('assurance.evidenceVerify.downloadJson')}
                  </BtnLink>
                )}
              </>
            }
          >
            <StoredReport id={id} lang={lang} />
          </Panel>
        )}
      </>
    );
  }

  return (
    <PageShell icon={ShieldCheck} title={t('assurance.evidenceVerify.title')} subtitle={t('assurance.evidenceVerify.subtitle')} actions={back}>
      {body}
    </PageShell>
  );
}
