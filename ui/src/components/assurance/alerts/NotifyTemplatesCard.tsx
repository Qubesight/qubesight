// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Notification templates (Settings -> Notifications): the alert email subject, HTML and plain-text body and the outgoing syslog message
// (MSG) are Go templates; an empty template is the built-in format. While typing, a sample sensitive-data alert is rendered as a live
// preview (nothing is sent). On save the server tries the templates with sample notifications and refuses a failing part; at send time a
// part that fails falls back to the built-in format, so a template can never lose an alert. Every role that sees the tab reads and
// previews; only an administrator saves.

import React, { useEffect, useRef, useState } from 'react';
import InfoHint from '@/components/ui/InfoHint';
import { RotateCcw, Save, Wand2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { fmtDateTime } from '@/lib/format';
import AdminOnlyNote from '@/components/ui/AdminOnlyNote';
import { Card } from '@/components/ui/Card';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import SegmentedFilter from '@/components/ui/SegmentedFilter';
import StatusBadge from '@/components/ui/StatusBadge';
import { Disclosure } from '../Disclosure';
import { Btn, Field, Select, Textarea, Toggle } from '../shared';

type TemplateSet = { mail_subject: string; mail_html: string; mail_text: string; syslog: string; syslog_no_sd: boolean };
type Variable = { name: string; desc: string; desc_en: string; example?: string };
type TplError = { part: string; error: string };
type Loaded = { templates: TemplateSet & { updated_at?: string; updated_by?: string }; examples: TemplateSet; variables: Variable[] };
type Preview = { subject: string; html: string; text: string; syslog: string; errors: TplError[] };

const URL = '/api/v1/assurance/notifications/templates';
const EMPTY: TemplateSet = { mail_subject: '', mail_html: '', mail_text: '', syslog: '', syslog_no_sd: false };

function pick(t: Partial<TemplateSet> | undefined): TemplateSet {
  return {
    mail_subject: t?.mail_subject || '',
    mail_html: t?.mail_html || '',
    mail_text: t?.mail_text || '',
    syslog: t?.syslog || '',
    syslog_no_sd: !!t?.syslog_no_sd,
  };
}

const same = (a: TemplateSet, b: TemplateSet) =>
  a.mail_subject === b.mail_subject && a.mail_html === b.mail_html && a.mail_text === b.mail_text && a.syslog === b.syslog && a.syslog_no_sd === b.syslog_no_sd;

export default function NotifyTemplatesCard({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const [loaded, setLoaded] = useState<Loaded | null>(null);
  const [value, setValue] = useState<TemplateSet>(EMPTY);
  const [tab, setTab] = useState<'mail' | 'syslog'>('mail');
  const [format, setFormat] = useState<'rfc5424' | 'cef'>('rfc5424');
  const [lang, setLang] = useState<'' | 'tr' | 'en'>('');
  const [preview, setPreview] = useState<Preview | null>(null);
  const [previewErr, setPreviewErr] = useState('');
  const [saving, setSaving] = useState(false);
  const [notice, setNotice] = useState<{ ok: boolean; text: string } | null>(null);
  const [saveErrors, setSaveErrors] = useState<TplError[]>([]);
  const seq = useRef(0);

  useEffect(() => {
    void fetchWithRetry<Loaded>(URL, { bypassCache: true, maxRetries: 0 }).then((r) => {
      if (r.ok && r.data) {
        setLoaded(r.data);
        setValue(pick(r.data.templates));
      } else {
        setNotice({ ok: false, text: apiErrorText(r.error) || t('assurance.notifyTpl.fetchFailed') });
      }
    });
  }, []); // eslint-disable-line react-hooks/exhaustive-deps

  // Live preview 500 ms after typing stops; a late answer to an older request never overwrites a newer one.
  useEffect(() => {
    if (!loaded) return;
    const my = ++seq.current;
    const h = setTimeout(() => {
      void fetchWithRetry<Preview>(`${URL}/preview`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ ...value, format, lang }),
        maxRetries: 0,
      }).then((r) => {
        if (my !== seq.current) return;
        if (r.ok && r.data) {
          setPreview(r.data);
          setPreviewErr('');
        } else {
          setPreviewErr(apiErrorText(r.error) || t('assurance.notifyTpl.previewFailed'));
        }
      });
    }, 500);
    return () => clearTimeout(h);
  }, [value, format, lang, loaded]); // eslint-disable-line react-hooks/exhaustive-deps

  const saved = loaded ? pick(loaded.templates) : EMPTY;
  const dirty = loaded !== null && !same(value, saved);
  const set = (k: keyof TemplateSet, v: string | boolean) => setValue((cur) => ({ ...cur, [k]: v }));

  const loadExample = () => {
    if (!loaded) return;
    const ex = loaded.examples;
    if (tab === 'mail') setValue((cur) => ({ ...cur, mail_subject: ex.mail_subject, mail_html: ex.mail_html, mail_text: ex.mail_text }));
    else setValue((cur) => ({ ...cur, syslog: ex.syslog }));
  };
  const resetBuiltin = () => {
    if (tab === 'mail') setValue((cur) => ({ ...cur, mail_subject: '', mail_html: '', mail_text: '' }));
    else setValue((cur) => ({ ...cur, syslog: '', syslog_no_sd: false }));
  };

  const save = async () => {
    setSaving(true);
    setNotice(null);
    setSaveErrors([]);
    try {
      const r = await fetchWithRetry<{ templates: Loaded['templates'] }>(URL, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(value),
        maxRetries: 0,
      });
      if (!r.ok || !r.data) {
        try {
          const body = JSON.parse(r.error || '') as { errors?: TplError[] };
          if (Array.isArray(body.errors)) setSaveErrors(body.errors);
        } catch {
          /* plain-text error body */
        }
        setNotice({ ok: false, text: apiErrorText(r.error) || t('assurance.notifyTpl.saveFailed') });
        return;
      }
      setLoaded((cur) => (cur ? { ...cur, templates: r.data!.templates } : cur));
      setValue(pick(r.data.templates));
      setNotice({ ok: true, text: t('assurance.notifyTpl.saved') });
    } finally {
      setSaving(false);
    }
  };

  const errs = [...saveErrors, ...(preview?.errors || [])];
  const errFor = (part: string) => errs.find((e) => e.part === part || e.part === 'all')?.error;
  const partLabel = (custom: boolean) => (
    <StatusBadge tone={custom ? 'info' : 'neutral'} label={custom ? t('assurance.notifyTpl.custom') : t('assurance.notifyTpl.builtin')} className="ml-2" />
  );
  const ErrLine = ({ part }: { part: string }) => {
    const e = errFor(part);
    return e ? <Notice tone="danger" role="alert" size="xs"><span className="font-mono break-words">{e}</span></Notice> : null;
  };
  const ro = !canEdit || loaded === null;

  return (
    <Card
      variant="setting"
      testId="notify-templates-card"
      heading={t('assurance.notifyTpl.title')}
      info={t('assurance.notifyTpl.description')}
      footer={
        <>
          <span className="mr-auto flex min-w-0 flex-wrap items-center gap-3">
            {loaded?.templates.updated_at && (
              <span className="text-xs text-muted">{t('assurance.notifyTpl.lastChange', { by: loaded.templates.updated_by || '—', at: fmtDateTime(loaded.templates.updated_at) })}</span>
            )}
            {notice && (
              <Notice tone={notice.ok ? 'ok' : 'danger'} role="status" size="xs">
                {notice.text}
              </Notice>
            )}
          </span>
          {canEdit ? (
            <Btn variant="primary" onClick={() => void save()} loading={saving} disabled={!dirty} testId="notify-templates-save">
              <Save className="w-3.5 h-3.5" /> {t('common.save')}
            </Btn>
          ) : (
            <AdminOnlyNote />
          )}
        </>
      }
    >
        <div className="flex flex-wrap items-center gap-2">
          <SegmentedFilter
            label={t('assurance.notifyTpl.title')}
            value={tab}
            onChange={(id) => setTab(id === 'syslog' ? 'syslog' : 'mail')}
            testId="notify-templates-kind"
            options={[
              { id: 'mail', label: t('assurance.notifyTpl.tabMail'), testId: 'notify-templates-kind-mail' },
              { id: 'syslog', label: t('assurance.notifyTpl.tabSyslog'), testId: 'notify-templates-kind-syslog' },
            ]}
          />
          {canEdit && (
            <RowActions
              testId="notify-templates-actions"
              items={[
                { id: 'example', label: t('assurance.notifyTpl.loadExample'), icon: Wand2, onSelect: loadExample, disabled: ro, testId: 'notify-templates-example' },
                { id: 'builtin', label: t('assurance.notifyTpl.resetBuiltin'), icon: RotateCcw, onSelect: resetBuiltin, disabled: ro, testId: 'notify-templates-builtin' },
              ]}
            />
          )}
        </div>

        <div className="grid grid-cols-1 xl:grid-cols-2 gap-4">
          <div className="space-y-3 min-w-0">
            {tab === 'mail' ? (
              <>
                <Field label={<>{t('assurance.notifyTpl.subject')}{partLabel(!!value.mail_subject.trim())}</>}>
                  <Textarea value={value.mail_subject} onChange={(v) => set('mail_subject', v)} rows={2} mono disabled={ro} placeholder={t('assurance.notifyTpl.builtinPlaceholder')} />
                </Field>
                <ErrLine part="mail_subject" />
                <Field label={<>{t('assurance.notifyTpl.html')}{partLabel(!!value.mail_html.trim())}</>} hint={t('assurance.notifyTpl.htmlHint')}>
                  <Textarea value={value.mail_html} onChange={(v) => set('mail_html', v)} rows={14} mono disabled={ro} placeholder={t('assurance.notifyTpl.builtinPlaceholder')} />
                </Field>
                <ErrLine part="mail_html" />
                <Field label={<>{t('assurance.notifyTpl.text')}{partLabel(!!value.mail_text.trim())}</>} hint={t('assurance.notifyTpl.textHint')}>
                  <Textarea value={value.mail_text} onChange={(v) => set('mail_text', v)} rows={6} mono disabled={ro} placeholder={t('assurance.notifyTpl.builtinPlaceholder')} />
                </Field>
                <ErrLine part="mail_text" />
              </>
            ) : (
              <>
                <Field label={<>{t('assurance.notifyTpl.syslogMsg')}{partLabel(!!value.syslog.trim())}</>} hint={t('assurance.notifyTpl.syslogHint')}>
                  <Textarea value={value.syslog} onChange={(v) => set('syslog', v)} rows={6} mono disabled={ro} placeholder={t('assurance.notifyTpl.builtinPlaceholder')} />
                </Field>
                <ErrLine part="syslog" />
                <div className="flex items-center gap-1">
                  <Toggle checked={value.syslog_no_sd} onChange={(b) => set('syslog_no_sd', b)} disabled={ro} label={t('assurance.notifyTpl.noSD')} />
                  <InfoHint text={t('assurance.notifyTpl.noSDHint')} />
                </div>
              </>
            )}
            <ErrLine part="all" />
            <Disclosure summary={t('assurance.notifyTpl.variables')} testId="notify-templates-vars">
              <ul className="space-y-1.5 text-xs">
                {(loaded?.variables || []).map((v) => (
                  <li key={v.name}>
                    <code className="font-mono text-primary break-words">{v.name}</code>
                    <span className="text-muted"> — {locale === 'en' ? v.desc_en : v.desc}</span>
                    {v.example && <code className="block font-mono text-muted">{v.example}</code>}
                  </li>
                ))}
              </ul>
            </Disclosure>
          </div>

          <div className="space-y-2 min-w-0" data-testid="notify-templates-preview">
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-xs font-semibold text-muted">{t('assurance.notifyTpl.preview')}<InfoHint text={t('assurance.notifyTpl.previewHint')} guide="administration/notification-templates/" className="ml-1" /></span>
              <div className="w-36">
                <Select
                  value={lang}
                  onChange={(v) => setLang(v === 'tr' || v === 'en' ? v : '')}
                  options={[
                    { value: '', label: t('assurance.notifyTpl.langSaved') },
                    { value: 'tr', label: t('assurance.notifyLang.tr') },
                    { value: 'en', label: t('assurance.notifyLang.en') },
                  ]}
                />
              </div>
              {tab === 'syslog' && (
                <div className="w-36">
                  <Select value={format} onChange={(v) => setFormat(v === 'cef' ? 'cef' : 'rfc5424')} options={[{ value: 'rfc5424', label: 'RFC 5424' }, { value: 'cef', label: 'CEF' }]} />
                </div>
              )}
            </div>
            {previewErr && <Notice tone="danger" size="xs">{previewErr}</Notice>}
            {preview && tab === 'mail' && (
              <div className="space-y-2">
                <div className="text-xs">
                  <span className="text-muted">{t('assurance.notifyTpl.subject')}: </span>
                  <span className="font-semibold break-words">{preview.subject}</span>
                </div>
                {/* Email HTML in an isolated frame: no script runs and it cannot reach the page (empty sandbox = everything off). */}
                <iframe title={t('assurance.notifyTpl.html')} sandbox="" srcDoc={preview.html} className="w-full h-[460px] rounded-lg border border-border bg-white" />
                <details className="text-xs">
                  <summary className="cursor-pointer text-muted">{t('assurance.notifyTpl.text')}</summary>
                  <pre className="mt-1 p-2 rounded bg-surface-2 text-xs whitespace-pre-wrap break-words">{preview.text}</pre>
                </details>
              </div>
            )}
            {preview && tab === 'syslog' && (
              <pre className="p-3 rounded-lg bg-surface-2 text-foreground text-xs leading-5 whitespace-pre-wrap break-all" data-testid="notify-templates-syslog-line">
                {preview.syslog}
              </pre>
            )}
          </div>
        </div>

    </Card>
  );
}
