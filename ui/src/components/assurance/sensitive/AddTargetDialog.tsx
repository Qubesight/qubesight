// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { Btn, ErrorBox, Field, Modal, NumInput, Select, TextInput, Textarea, apiCallRaw } from '../shared';
import { ENGINES, PEM_PLACEHOLDER, TLS_MODES, engineLabel, serviceLabelKey } from './types';
import { errText } from './badges';

/** Adds a server that was not seen in the logs as a manual data source. */
export default function AddTargetDialog({ open, engines, onClose, onCreated }: { open: boolean; engines: { id: string; default_port: number }[]; onClose: () => void; onCreated: (id: string) => void }) {
  const { t } = useI18n();
  const [engine, setEngine] = useState<string>('postgresql');
  const [host, setHost] = useState('');
  const [port, setPort] = useState(5432);
  const [name, setName] = useState('');
  const [service, setService] = useState('');
  const [tls, setTls] = useState('verify');
  const [ca, setCa] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const defPort = (e: string) => engines.find((x) => x.id === e)?.default_port || 0;

  useEffect(() => {
    if (open) {
      setErr('');
      setHost('');
      setName('');
      setService('');
      setEngine('postgresql');
      setPort(defPort('postgresql') || 5432);
      setTls('verify');
      setCa('');
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('POST', '/api/v1/assurance/sensitive/scan/targets', { engine, host: host.trim(), port, display_name: name.trim(), service_name: service.trim(), tls_mode: tls, tls_ca_pem: tls === 'verify' ? ca : '' });
    setBusy(false);
    if (!r.ok) {
      setErr(errText(r));
      return;
    }
    onCreated(r.json.id);
  };

  return (
    <Modal
      open={open}
      onClose={onClose}
      title={t('assurance.sensitive.scan.addTarget')}
      footer={<><Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn><Btn variant="primary" onClick={save} loading={busy} disabled={!host.trim()}>{t('assurance.common.save')}</Btn></>}
    >
      {err && <ErrorBox error={err} />}
      <div className="grid grid-cols-2 gap-3">
        <Field label={t('assurance.sensitive.scan.colEngine')}>
          <Select
            value={engine}
            onChange={(v) => {
              setEngine(v);
              setPort(defPort(v) || port);
            }}
            options={ENGINES.map((e) => ({ value: e, label: engineLabel(e) }))}
          />
        </Field>
        <Field label={t('assurance.sensitive.scan.fPort')} required><NumInput value={port} min={1} max={65535} onChange={setPort} /></Field>
        <Field label={t('assurance.sensitive.scan.fHost')} required hint={t('assurance.sensitive.scan.addHint')} guide="integrations/scan-targets/" className="col-span-2"><TextInput value={host} onChange={(e) => setHost(e.target.value)} placeholder="db01.example.com" /></Field>
        <Field label={t('assurance.sensitive.scan.fName')}><TextInput value={name} onChange={(e) => setName(e.target.value)} /></Field>
        <Field label={t(serviceLabelKey(engine))}><TextInput value={service} onChange={(e) => setService(e.target.value)} /></Field>
        <Field label={t('assurance.sensitive.scan.fTls')} hint={t('assurance.sensitive.scan.tlsHint')} className="col-span-2">
          <Select value={tls} onChange={setTls} options={TLS_MODES.map((m) => ({ value: m, label: t(`assurance.sensitive.scan.tls.${m}`) }))} />
        </Field>
        {tls === 'verify' && (
          <Field label={t('assurance.sensitive.scan.fTlsCa')} hint={t('assurance.sensitive.scan.fTlsCaHint')} className="col-span-2">
            <Textarea mono rows={3} value={ca} placeholder={PEM_PLACEHOLDER} onChange={setCa} />
          </Field>
        )}
      </div>
    </Modal>
  );
}
