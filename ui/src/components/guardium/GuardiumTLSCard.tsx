// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useState } from 'react';
import { ShieldAlert, Download, Save } from 'lucide-react';
import Button from '@/components/ui/Button';
import { Card } from '@/components/ui/Card';
import StatusBadge from '@/components/ui/StatusBadge';
import { Skeleton } from '@/components/ui/Skeleton';
import { useI18n } from '@/i18n';
import { shortFingerprint } from '@/components/health/GuardiumHealthOverview';
import InfoHint from '@/components/ui/InfoHint';

// Guardium certificate trust (cmd/control-plane/internal/api/guardium_tls_settings.go). The setting lives in PostgreSQL, so backups carry it.
type Mode = 'verify' | 'ca' | 'insecure';

interface TLSSettings {
  mode: Mode;
  ca_pem?: string;
  from_install?: boolean;
  updated_at?: string;
  updated_by?: string;
}

interface PeerCert {
  subject: string;
  issuer: string;
  not_after: string;
  sha256: string;
  self_signed: boolean;
  is_ca: boolean;
  pem: string;
}

// The PEM header is a format marker and is not translated.
const PEM_PLACEHOLDER = '-----BEGIN CERTIFICATE-----';

interface PeerTarget {
  host: string;
  role: 'central_manager' | 'managed_unit';
  certificates?: PeerCert[];
  accepted: boolean;
  reason?: string;
  error?: string;
}

/** Appends the chosen certificate (skips a duplicate): every Guardium appliance may have its own certificate. */
function appendPEM(current: string, pem: string): string {
  const p = pem.trim();
  if (current.includes(p)) return current;
  return current.trim() ? `${current.trim()}\n${p}` : p;
}

interface Props {
  cmIPs: string[];
  canConfigure: boolean;
}

/** Body of the TLS endpoints; errors carry only `error`. */
type TLSResponse = Partial<TLSSettings> & { error?: string; targets?: PeerTarget[] };

async function readJSON(res: Response): Promise<TLSResponse> {
  const text = await res.text();
  try {
    return JSON.parse(text);
  } catch {
    return { error: text.slice(0, 300) };
  }
}

export default function GuardiumTLSCard({ cmIPs, canConfigure }: Props) {
  const { t } = useI18n();
  const [current, setCurrent] = useState<TLSSettings | null>(null);
  const [mode, setMode] = useState<Mode>('verify');
  const [caPEM, setCaPEM] = useState('');
  const [peer, setPeer] = useState<PeerTarget[] | null>(null);
  const [busy, setBusy] = useState<'' | 'save' | 'peer'>('');
  const [notice, setNotice] = useState<{ type: 'success' | 'error'; text: string } | null>(null);
  // Appliances whose certificate is not trusted are listed first (read from the health overview), so a user arriving from the briefing sees them.
  const [untrusted, setUntrusted] = useState<{ name: string; detail?: string }[]>([]);

  const load = useCallback(async () => {
    try {
      const res = await fetch('/api/v1/guardium/tls');
      const data = await readJSON(res);
      if (!res.ok) throw new Error(data.error || t('guardium.unknownError'));
      setCurrent(data as TLSSettings);
      setMode((data as TLSSettings).mode);
      setCaPEM(data.ca_pem || '');
    } catch (err) {
      setNotice({ type: 'error', text: (err instanceof Error && err.message) || t('guardium.unknownError') });
    }
  }, [t]);

  useEffect(() => {
    load();
  }, [load]);

  useEffect(() => {
    let alive = true;
    fetch('/api/v1/guardium/health/overview', { credentials: 'same-origin' })
      .then((r) => (r.ok ? r.json() : null))
      .then((d) => {
        if (!alive || !d || !Array.isArray(d.issues)) return;
        const issues = d.issues as { reason?: string; name?: string; detail?: string }[];
        setUntrusted(issues.filter((i) => i && i.reason === 'tls_untrusted').map((i) => ({ name: String(i.name || ''), detail: i.detail })));
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [current]);

  const save = async () => {
    setBusy('save');
    setNotice(null);
    try {
      const res = await fetch('/api/v1/guardium/tls', {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ mode, ca_pem: mode === 'ca' ? caPEM : '' }),
      });
      const data = await readJSON(res);
      if (!res.ok) throw new Error(data.error || t('guardium.unknownError'));
      setCurrent(data as TLSSettings);
      setPeer(null);
      setNotice({ type: 'success', text: t('guardTls.saved') });
    } catch (err) {
      setNotice({ type: 'error', text: (err instanceof Error && err.message) || t('guardium.unknownError') });
    } finally {
      setBusy('');
    }
  };

  const fetchPeer = async () => {
    if (cmIPs.length === 0) return;
    setBusy('peer');
    setNotice(null);
    try {
      const res = await fetch('/api/v1/guardium/tls/peer', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ cm_ip: cmIPs[0] }),
      });
      const data = await readJSON(res);
      if (!res.ok) throw new Error(data.error || t('guardium.unknownError'));
      setPeer(Array.isArray(data.targets) ? data.targets : []);
    } catch (err) {
      setNotice({ type: 'error', text: (err instanceof Error && err.message) || t('guardium.unknownError') });
    } finally {
      setBusy('');
    }
  };

  if (!current) {
    return notice ? (
      <Card className="p-4 text-xs text-danger">{notice.text}</Card>
    ) : (
      <Skeleton className="h-24 w-full" />
    );
  }

  const insecure = current.mode === 'insecure';
  const dirty = mode !== current.mode || (mode === 'ca' && caPEM.trim() !== (current.ca_pem || '').trim());
  const modes: Mode[] = ['verify', 'ca', 'insecure'];

  const footer = canConfigure ? (
    <Button variant="secondary" size="sm" onClick={save} disabled={!dirty || busy !== '' || (mode === 'ca' && caPEM.trim() === '')} className="gap-1.5" data-testid="guardium-tls-save">
      <Save className="w-3.5 h-3.5" aria-hidden="true" />
      {t('common.save')}
    </Button>
  ) : undefined;

  return (
    <Card
      variant="setting"
      testId="guardium-tls-card"
      heading={
        <span className="inline-flex flex-wrap items-center gap-2">
          {t('guardTls.title')}
          <StatusBadge tone={insecure ? 'warn' : 'ok'} label={t(`guardTls.mode.${current.mode}`)} testId="guardium-tls-current" />
        </span>
      }
      info={`${t(`guardTls.current.${current.mode}`)}${current.from_install ? ` ${t('guardTls.fromInstall')}` : ''}`}
      footer={footer}
    >
      {untrusted.length > 0 && (
        <div role="status" className="rounded-md border border-warning/40 px-3 py-2 text-xs text-foreground" data-testid="guardium-tls-untrusted">
          <p className="font-medium flex items-center gap-1.5">
            <ShieldAlert className="w-4 h-4 text-warning shrink-0" aria-hidden="true" />
            {t('guardTls.untrustedTitle', { n: untrusted.length })}
            <InfoHint text={t('guardTls.untrustedHint')} />
          </p>
          <ul className="mt-1 space-y-0.5">
            {untrusted.map((u) => (
              <li key={u.name} className="flex flex-wrap gap-x-3 font-mono text-xs" title={u.detail || undefined}>
                <span>{u.name}</span>
                {u.detail ? <span className="text-muted">{shortFingerprint(u.detail)}</span> : null}
              </li>
            ))}
          </ul>
        </div>
      )}

      {canConfigure && (
        <div className="space-y-2">
          <div role="radiogroup" aria-label={t('guardTls.title')} className="space-y-1.5">
            {modes.map((m) => (
              <label key={m} className="flex items-center gap-2 text-sm cursor-pointer">
                <input type="radio" name="guardium-tls-mode" value={m} checked={mode === m} onChange={() => setMode(m)} />
                <span className="text-foreground">{t(`guardTls.mode.${m}`)}</span>
                <InfoHint text={t(`guardTls.modeDesc.${m}`)} />
              </label>
            ))}
          </div>

          {mode === 'ca' && (
            <div className="space-y-2">
              <textarea
                value={caPEM}
                onChange={(e) => setCaPEM(e.target.value)}
                rows={6}
                spellCheck={false}
                placeholder={PEM_PLACEHOLDER}
                aria-label={t('guardTls.caLabel')}
                className="w-full rounded-md border border-border bg-background px-2 py-1.5 font-mono text-xs text-foreground"
              />
              {cmIPs.length > 0 && (
                <Button variant="outline" size="sm" onClick={fetchPeer} disabled={busy !== ''} className="gap-1.5">
                  <Download className="w-3.5 h-3.5" aria-hidden="true" />
                  {t('guardTls.fetchPeers')}
                </Button>
              )}
              {peer && (
                <div className="space-y-2" data-testid="guardium-tls-peer">
                  {peer.map((target) => (
                    <div key={target.host} className="space-y-1.5">
                      <p className="flex flex-wrap items-center gap-2 text-xs font-medium text-foreground">
                        <span className="font-mono">{target.host}</span>
                        <StatusBadge tone="neutral" dot={false} label={t(`guardTls.role.${target.role}`)} />
                      </p>
                      {target.error ? (
                        <p className="text-xs text-danger break-words">{t('guardTls.peerError', { reason: target.error })}</p>
                      ) : (
                        <p role="status" className={`text-xs break-words ${target.accepted ? 'text-success' : 'text-warning'}`}>
                          {target.accepted ? t('guardTls.peerAccepted') : t('guardTls.peerRefused', { reason: target.reason || '' })}
                        </p>
                      )}
                      {(target.certificates || []).map((c) => (
                        <div key={c.sha256} className="rounded-md border border-border p-2 text-xs space-y-0.5">
                          <p className="font-medium text-foreground break-words">{c.subject}</p>
                          <p className="text-muted break-words">{t('guardTls.issuer')}: {c.issuer}</p>
                          <p className="text-muted font-mono break-all">SHA-256 {c.sha256}</p>
                          <div className="flex items-center justify-between gap-2">
                            <span className="text-muted">
                              {c.self_signed ? t('guardTls.selfSigned') : c.is_ca ? t('guardTls.isCA') : t('guardTls.leaf')}
                            </span>
                            {caPEM.includes(c.pem.trim()) ? (
                              <StatusBadge tone="ok" label={t('guardTls.trusted')} />
                            ) : (
                              <button type="button" onClick={() => setCaPEM((cur) => appendPEM(cur, c.pem))} className="text-primary font-semibold hover:underline">
                                {t('guardTls.useCert')}
                              </button>
                            )}
                          </div>
                        </div>
                      ))}
                    </div>
                  ))}
                  <p data-keep-visible className="flex items-start gap-1 text-xs text-muted"><span>{t('guardTls.compareHint')}</span><InfoHint text={t('guardTls.compareInfo')} side="top" testId="guardium-tls-compare-hint" /></p>
                </div>
              )}
            </div>
          )}

          {mode === 'insecure' && <p role="alert" className="rounded-md border border-warning/40 px-3 py-2 text-xs text-warning">{t('guardTls.insecureWarn')}</p>}
        </div>
      )}

      {notice && <p role={notice.type === 'error' ? 'alert' : 'status'} className={`text-xs ${notice.type === 'error' ? 'text-danger' : 'text-success'}`}>{notice.text}</p>}
    </Card>
  );
}
