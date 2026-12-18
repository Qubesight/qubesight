// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Select fields in a sample line with the mouse (new parse rule wizard -> "Select fields"). Flow:
//   1. Select a region of the line: one pair ("seq=5") or a longer part ("INST01 seq=5 user=app_user ip=192.0.2.10"). Double-click selects a word.
//   2. A small popover next to the selection picks the key-value separator (= : , or other) and the pair separator (space , ; | tab); the most
//      likely combination is guessed. "Split into pairs": every key becomes fixed text, every value a named field (default name = key).
//   3. Simple use without separators still works: name the selected part ("5") directly. If the selection is a key ("seq") its value is captured.
//   4. A table below lists each field: key, sample value, editable name, target (a column or Additional info = additional_info) and in how
//      many sample lines of the shape the key occurs (lines without it will not match this rule: warning).
// Positions are browser text offsets; the server receives a list of pieces (spansToPieces), never offsets.

import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { X, Split, AlertTriangle, Heading, Tag } from 'lucide-react';
import { useI18n } from '@/i18n';
import {
  TARGET_KEYS, keyValueRange, splitKV, detectKVSeps, keyToName, syslogHeaderFields, KV_SEP_CHOICES, PAIR_SEP_CHOICES, type NamedSpan, type MarkedRegion,
} from './parseWizardLib';

const QUICK = ['db_user', 'client_ip', 'sql', 'session_id', 'db_name', 'server_ip', 'time', 'os_user', 'source_program'];
const IDENT = /^[A-Za-z][A-Za-z0-9_]*$/;
const COLORS = ['bg-primary/20 border-primary/50', 'bg-success/20 border-success/50', 'bg-warning/20 border-warning/50', 'bg-danger/15 border-danger/40', 'bg-surface-2 border-border'];
const PAIR_LABEL: Record<string, string> = { ' ': '␣', ',': ',', ';': ';', '|': '|', '\t': '⇥' };

interface Pending { start: number; end: number; x: number; y: number }
type Role = 'header' | 'kv' | 'field';
const REGION_CLS: Record<string, string> = {
  header: 'bg-warning/10 border-b-2 border-warning/60',
  kv: 'bg-success/10 border-b-2 border-success/60',
};

export default function SpanSelector({ line, spans, onChange, samples, regions = [], onRegions }: {
  line: string; spans: NamedSpan[]; onChange: (s: NamedSpan[]) => void; samples?: string[];
  /** Marked regions (Header / Key=value): display and guidance only; unmarked text is a fixed anchor too. */
  regions?: MarkedRegion[]; onRegions?: (r: MarkedRegion[]) => void;
}) {
  const { t } = useI18n();
  const boxRef = useRef<HTMLDivElement>(null);
  const lineRef = useRef<HTMLDivElement>(null);
  const downIn = useRef(false);
  const [pending, setPending] = useState<Pending | null>(null);
  const [name, setName] = useState('');
  const [useKey, setUseKey] = useState(false);
  const [kvSep, setKvSep] = useState('=');
  const [customSep, setCustomSep] = useState('');
  const [pairSep, setPairSep] = useState(' ');
  const [customPair, setCustomPair] = useState('');
  const [role, setRole] = useState<Role>('field');
  const [hdrFields, setHdrFields] = useState(true);
  const sorted = useMemo(() => [...spans].sort((a, b) => a.start - b.start), [spans]);

  // Pieces: plain text (in its region colour) and named fields. Region borders split the plain text.
  const segs = useMemo(() => {
    const out: { start: number; end: number; span?: NamedSpan; idx?: number; role?: string }[] = [];
    const cuts = new Set<number>([0, line.length]);
    regions.forEach((r) => { cuts.add(r.start); cuts.add(r.end); });
    const roleAt = (i: number) => regions.find((r) => i >= r.start && i < r.end)?.role;
    const pushFree = (a: number, b: number) => {
      const pts = [...cuts].filter((c) => c > a && c < b).sort((x, y) => x - y);
      let p = a;
      for (const c of [...pts, b]) {
        if (c > p) out.push({ start: p, end: c, role: roleAt(p) });
        p = c;
      }
    };
    let pos = 0;
    sorted.forEach((sp, idx) => {
      if (sp.start > pos) pushFree(pos, sp.start);
      out.push({ start: sp.start, end: sp.end, span: sp, idx, role: roleAt(sp.start) });
      pos = sp.end;
    });
    if (pos < line.length) pushFree(pos, line.length);
    return out;
  }, [sorted, line, regions]);

  const offsetOf = (node: Node | null, off: number): number | null => {
    let el: Node | null = node;
    while (el && !(el instanceof HTMLElement && el.dataset.start !== undefined)) {
      if (el === lineRef.current) return null;
      el = el.parentNode;
    }
    if (!el || !(el instanceof HTMLElement)) return null;
    const base = Number(el.dataset.start);
    if (el.dataset.free === '1') return base + off;
    // Inside a named field: snap to the field's edge (the overlap check then rejects the selection).
    return base;
  };

  const capture = useCallback(() => {
    const sel = window.getSelection();
    if (!sel || sel.rangeCount === 0 || sel.isCollapsed || !lineRef.current) return;
    const r = sel.getRangeAt(0);
    if (!lineRef.current.contains(r.startContainer) || !lineRef.current.contains(r.endContainer)) return;
    const a = offsetOf(r.startContainer, r.startOffset);
    const b = offsetOf(r.endContainer, r.endOffset);
    if (a == null || b == null) return;
    let start = Math.min(a, b);
    let end = Math.max(a, b);
    while (start < end && /\s/.test(line[start])) start++;
    while (end > start && /\s/.test(line[end - 1])) end--;
    if (end <= start) return;
    if (sorted.some((s) => start < s.end && end > s.start)) return;
    const rect = r.getBoundingClientRect();
    const box = boxRef.current?.getBoundingClientRect();
    const det = detectKVSeps(line, start, end);
    setKvSep(det.n > 0 ? det.kv : line.slice(start, end).includes('=') ? '=' : det.kv);
    setPairSep(det.n > 0 ? det.pair : ' ');
    setCustomSep('');
    setCustomPair('');
    // Role guess: pairs -> Key=value; starts at the line start or is a syslog header -> Header; otherwise Single field.
    setRole(det.n > 0 ? 'kv' : start === 0 || syslogHeaderFields(line, start, end).length ? 'header' : 'field');
    setHdrFields(true);
    setPending({ start, end, x: rect.left - (box?.left || 0), y: rect.bottom - (box?.top || 0) + 6 });
    setName('');
    setUseKey(false);
  }, [line, sorted]);

  // The selection is taken even when the mouse is released outside the box (a drag may pass the end of the line).
  useEffect(() => {
    const up = () => {
      if (!downIn.current) return;
      downIn.current = false;
      setTimeout(capture, 0); // on double-click the browser sets the selection after mouseup
    };
    document.addEventListener('mouseup', up);
    return () => document.removeEventListener('mouseup', up);
  }, [capture]);

  useLayoutEffect(() => {
    if (!pending) return;
    const onKey = (e: KeyboardEvent) => { if (e.key === 'Escape') { e.stopPropagation(); setPending(null); } };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [pending]);

  const effKv = kvSep === 'custom' ? customSep : kvSep;
  const effPair = pairSep === 'custom' ? customPair : pairSep;
  const pairs = useMemo(() => (pending && effKv && effPair ? splitKV(line, pending.start, pending.end, effKv, effPair) : []), [pending, line, effKv, effPair]);
  const hdr = useMemo(() => (pending ? syslogHeaderFields(line, pending.start, pending.end) : []), [pending, line]);
  const markRegion = (r: MarkedRegion) => onRegions?.([...regions.filter((x) => x.end <= r.start || x.start >= r.end), r]);
  const kv = useMemo(() => {
    if (!pending) return null;
    const r = keyValueRange(line, pending.start, pending.end);
    return r && !sorted.some((s) => r.start < s.end && r.end > s.start) ? r : null;
  }, [pending, line, sorted]);
  const taken = (n: string, except?: NamedSpan) => spans.some((s) => s !== except && s.name === n);

  const uniqueName = (base: string, used: Set<string>) => {
    let n = keyToName(base);
    let i = 2;
    while (used.has(n)) n = `${keyToName(base)}_${i++}`;
    used.add(n);
    return n;
  };

  const splitPairs = () => {
    if (!pending || !pairs.length) return;
    const used = new Set(spans.map((s) => s.name));
    const stop = effPair === ' ' ? ' \t' : effPair;
    const add = pairs
      .filter((p) => !sorted.some((s) => p.valueStart < s.end && p.valueEnd > s.start))
      .map((p) => ({ start: p.valueStart, end: p.valueEnd, name: uniqueName(p.key, used), key: p.key, stop, quote: p.quote, sep: effKv }));
    onChange([...spans, ...add]);
    markRegion({ start: pending.start, end: pending.end, role: 'kv' });
    setPending(null);
    window.getSelection()?.removeAllRanges();
  };

  // Header: marked as a fixed anchor; optionally the standard syslog header fields (pri, host, app) become fields.
  const markHeader = () => {
    if (!pending) return;
    markRegion({ start: pending.start, end: pending.end, role: 'header' });
    if (hdrFields && hdr.length) {
      const used = new Set(spans.map((s) => s.name));
      const add = hdr.filter((h) => !sorted.some((s) => h.start < s.end && h.end > s.start) && !used.has(h.name))
        .map((h) => ({ start: h.start, end: h.end, name: h.name }));
      onChange([...spans, ...add]);
    }
    setPending(null);
    window.getSelection()?.removeAllRanges();
  };

  const addNamed = (n: string) => {
    const nm = n.trim();
    if (!pending || !IDENT.test(nm) || taken(nm)) return;
    const r = kv && !useKey ? kv : pending;
    const key = kv && !useKey ? line.slice(pending.start, pending.end) : undefined;
    const sep = key ? (line.slice(pending.end).match(/^["']?\s*([=:])/) || [])[1] : undefined;
    onChange([...spans, { start: r.start, end: r.end, name: nm, key, sep }]);
    setPending(null);
    window.getSelection()?.removeAllRanges();
  };

  const rename = (sp: NamedSpan, n: string) => {
    if (!n || taken(n, sp)) return;
    onChange(spans.map((x) => (x === sp ? { ...x, name: n } : x)));
  };

  const label = (k: string) => ((TARGET_KEYS as readonly string[]).includes(k) ? t(`pipeWiz.targets.${k}`) : k);
  const isCanon = (k: string) => (TARGET_KEYS as readonly string[]).includes(k);
  // In how many sample lines of the shape the key occurs.
  const presence = (sp: NamedSpan) => {
    if (!sp.key || !sp.sep || !samples || samples.length < 2) return null;
    const esc = (x: string) => x.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    const re = new RegExp(`(^|[^\\w.@-])["']?${esc(sp.key)}["']?\\s*${esc(sp.sep)}`);
    const n = samples.filter((s) => re.test(s)).length;
    return { n, of: samples.length };
  };

  return (
    <div ref={boxRef} className="relative space-y-2" data-testid="span-selector">
      {regions.length > 0 && (
        <div className="flex flex-wrap gap-1.5 text-xs" data-testid="span-regions">
          {[...regions].sort((a, b) => a.start - b.start).map((r) => (
            <span key={`${r.role}${r.start}`} className={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 ${REGION_CLS[r.role]}`} data-testid={`span-region-${r.role}`}>
              {r.role === 'header' ? <Heading className="w-3 h-3" aria-hidden /> : <Split className="w-3 h-3" aria-hidden />}
              <b>{t(`pipeWiz.select.role.${r.role}`)}</b>
              <span className="font-mono text-muted max-w-[260px] truncate">{line.slice(r.start, r.end)}</span>
              <button type="button" onClick={() => onRegions?.(regions.filter((x) => x !== r))} title={t('pipeWiz.select.remove')} className="text-muted hover:text-danger cursor-pointer"><X className="w-3 h-3" /></button>
            </span>
          ))}
          <span className="text-muted">{t('pipeWiz.select.unmarked')}</span>
        </div>
      )}
      <div ref={lineRef} onMouseDown={() => { downIn.current = true; }} onDoubleClick={() => setTimeout(capture, 0)}
        className="font-mono text-xs leading-[2.4] whitespace-pre-wrap break-all select-text bg-surface-2 border border-border rounded-md p-3 cursor-text" data-testid="span-line">
        {segs.map((s) =>
          s.span ? (
            <span key={`s${s.start}`} data-start={s.start} className={`relative inline rounded-sm border px-0.5 ${COLORS[(s.idx || 0) % COLORS.length]}`} title={s.span.why || ''} data-testid={`span-field-${s.span.name}`} data-role={s.role || ''}>
              <button type="button" onMouseDown={(e) => e.stopPropagation()} onClick={() => onChange(spans.filter((x) => x !== s.span))} title={t('pipeWiz.select.remove')}
                className="absolute -top-[1.35em] left-0 whitespace-nowrap text-2xs leading-none font-sans font-semibold px-1 py-0.5 rounded-sm bg-surface border border-border text-foreground hover:border-danger hover:text-danger cursor-pointer inline-flex items-center gap-0.5 select-none">
                {label(s.span.name)}{s.span.confidence ? <span className="text-muted font-normal">·{s.span.confidence}</span> : null}<X className="w-2.5 h-2.5" aria-hidden />
              </button>
              {line.slice(s.start, s.end)}
            </span>
          ) : (
            <span key={`f${s.start}`} data-start={s.start} data-free="1" data-role={s.role || ''} className={s.role ? REGION_CLS[s.role] : ''}>{line.slice(s.start, s.end)}</span>
          ),
        )}
      </div>

      {pending && (
        <div className="absolute z-10 w-[380px] max-w-full rounded-md border border-border bg-surface shadow-overlay p-2.5 space-y-2" style={{ left: Math.max(0, Math.min(pending.x, (boxRef.current?.clientWidth || 380) - 380)), top: pending.y }}
          data-testid="span-name-popover" role="dialog" aria-label={t('pipeWiz.select.nameTitle')}>
          <p className="text-xs text-muted">{t('pipeWiz.select.selected')}: <code className="font-mono text-foreground break-all">{line.slice(pending.start, pending.end).slice(0, 90)}</code></p>

          <div className="flex gap-1 text-xs" role="tablist" aria-label={t('pipeWiz.select.roleTitle')}>
            {(['header', 'kv', 'field'] as Role[]).map((r) => (
              <button key={r} type="button" role="tab" aria-selected={role === r} onClick={() => setRole(r)} data-testid={`span-role-${r}`}
                className={`flex-1 px-2 py-1 rounded border flex items-center justify-center gap-1 cursor-pointer ${role === r ? 'border-primary bg-primary/15 text-primary font-semibold' : 'border-border text-muted hover:text-foreground'}`}>
                {r === 'header' ? <Heading className="w-3.5 h-3.5" aria-hidden /> : r === 'kv' ? <Split className="w-3.5 h-3.5" aria-hidden /> : <Tag className="w-3.5 h-3.5" aria-hidden />}
                {t(`pipeWiz.select.role.${r}`)}
              </button>
            ))}
          </div>

          {role === 'header' && (
            <div className="rounded border border-warning/40 bg-warning/5 p-2 space-y-1.5 text-xs" data-testid="span-header">
              <p>{t('pipeWiz.select.headerHelp')}</p>
              {hdr.length > 0 && (
                <label className="flex items-start gap-1.5"><input type="checkbox" checked={hdrFields} onChange={(e) => setHdrFields(e.target.checked)} className="mt-0.5" data-testid="span-header-fields" />
                  <span>{t('pipeWiz.select.headerFields', { list: hdr.map((h) => `${h.name}=${line.slice(h.start, h.end)}`).join(', ') })}</span></label>
              )}
              <button type="button" onClick={markHeader} data-testid="span-header-apply" className="px-2 py-1 rounded-md bg-primary text-primary-foreground font-semibold flex items-center gap-1 cursor-pointer">
                <Heading className="w-3.5 h-3.5" aria-hidden /> {t('pipeWiz.select.headerApply')}
              </button>
            </div>
          )}

          {/* Key=value: split into pairs */}
          {role === 'kv' && <div className="rounded border border-primary/30 bg-primary/5 p-2 space-y-1.5" data-testid="span-split">
            <p className="text-xs font-semibold">{t('pipeWiz.select.splitTitle')}</p>
            <div className="flex flex-wrap items-center gap-1 text-xs">
              <span className="text-muted">{t('pipeWiz.select.kvSep')}:</span>
              {KV_SEP_CHOICES.map((c) => (
                <button key={c} type="button" onClick={() => setKvSep(c)} data-testid={`span-kvsep-${c === ',' ? 'comma' : c === ':' ? 'colon' : 'eq'}`}
                  className={`px-1.5 py-0.5 rounded border font-mono cursor-pointer ${kvSep === c ? 'border-primary bg-primary/15 text-primary font-bold' : 'border-border'}`}>{c}</button>
              ))}
              <button type="button" onClick={() => setKvSep('custom')} className={`px-1.5 py-0.5 rounded border cursor-pointer ${kvSep === 'custom' ? 'border-primary bg-primary/15 text-primary' : 'border-border'}`}>{t('pipeWiz.select.other')}</button>
              {kvSep === 'custom' && <input value={customSep} onChange={(e) => setCustomSep(e.target.value.slice(0, 3))} className="w-10 bg-surface-2 border border-border rounded px-1 font-mono" aria-label={t('pipeWiz.select.kvSep')} />}
            </div>
            <div className="flex flex-wrap items-center gap-1 text-xs">
              <span className="text-muted">{t('pipeWiz.select.pairSep')}:</span>
              {PAIR_SEP_CHOICES.filter((c) => c !== effKv).map((c) => (
                <button key={c} type="button" onClick={() => setPairSep(c)} title={c === ' ' ? t('pipeWiz.delims.space') : c === '\t' ? t('pipeWiz.delims.tab') : c}
                  className={`px-1.5 py-0.5 rounded border font-mono cursor-pointer ${pairSep === c ? 'border-primary bg-primary/15 text-primary font-bold' : 'border-border'}`}>{PAIR_LABEL[c]}</button>
              ))}
              <button type="button" onClick={() => setPairSep('custom')} data-testid="span-pairsep-custom" className={`px-1.5 py-0.5 rounded border cursor-pointer ${pairSep === 'custom' ? 'border-primary bg-primary/15 text-primary' : 'border-border'}`}>{t('pipeWiz.select.other')}</button>
              {pairSep === 'custom' && <input value={customPair} onChange={(e) => setCustomPair(e.target.value.slice(0, 5))} className="w-14 bg-surface-2 border border-border rounded px-1 font-mono" aria-label={t('pipeWiz.select.pairSep')} data-testid="span-pairsep-input" />}
            </div>
            {pairs.length > 0 ? (
              <p className="text-xs font-mono break-all text-muted" data-testid="span-split-preview">
                {pairs.slice(0, 8).map((p) => `${p.key} → ${line.slice(p.valueStart, p.valueEnd).slice(0, 24)}`).join(', ')}
              </p>
            ) : (
              <p className="text-xs text-muted">{t('pipeWiz.select.noPairs')}</p>
            )}
            <button type="button" onClick={splitPairs} disabled={!pairs.length} data-testid="span-split-apply"
              className="px-2 py-1 rounded-md bg-primary text-primary-foreground text-xs font-semibold flex items-center gap-1 disabled:opacity-40 cursor-pointer">
              <Split className="w-3.5 h-3.5" aria-hidden /> {t('pipeWiz.select.splitApply', { n: pairs.length })}
            </button>
          </div>}

          {/* Single field: name this part directly */}
          {role === 'field' && <>
          {kv && (
            <div className="rounded border border-border p-1.5 text-xs space-y-1" data-testid="span-key-hint">
              <p>{t('pipeWiz.select.keyHint', { key: line.slice(pending.start, pending.end), value: line.slice(kv.start, kv.end).slice(0, 40), name: name.trim() || '…' })}</p>
              <label className="flex items-center gap-1.5 text-muted"><input type="checkbox" checked={useKey} onChange={(e) => setUseKey(e.target.checked)} data-testid="span-use-key" />{t('pipeWiz.select.useKey')}</label>
            </div>
          )}
          <div className="flex flex-wrap gap-1">
            {QUICK.filter((k) => !taken(k)).map((k) => (
              <button key={k} type="button" onClick={() => addNamed(k)} data-testid={`span-quick-${k}`}
                className="px-1.5 py-0.5 rounded border border-border text-xs hover:border-primary hover:text-primary cursor-pointer">{label(k)}</button>
            ))}
          </div>
          <form onSubmit={(e) => { e.preventDefault(); addNamed(name); }} className="flex gap-1.5">
            <input list="span-name-list" value={name} onChange={(e) => setName(e.target.value)} placeholder={t('pipeWiz.select.customName')}
              className="flex-1 min-w-0 rounded-md border border-border bg-surface px-2 py-1 text-xs font-mono" data-testid="span-name-input" />
            <datalist id="span-name-list">{TARGET_KEYS.map((k) => <option key={k} value={k}>{label(k)}</option>)}</datalist>
            <button type="submit" disabled={!IDENT.test(name.trim()) || taken(name.trim())} className="px-2.5 py-1 rounded-md bg-primary text-primary-foreground text-xs font-semibold disabled:opacity-40 cursor-pointer" data-testid="span-name-add">{t('pipeWiz.select.add')}</button>
            <button type="button" onClick={() => setPending(null)} className="px-2 py-1 text-xs text-muted hover:text-foreground cursor-pointer">{t('sysPol.cancel')}</button>
          </form>
          {name.trim() && !IDENT.test(name.trim()) && <p className="text-2xs text-danger">{t('pipeWiz.select.badName')}</p>}
          </>}
          {role !== 'field' && (
            <div className="flex justify-end"><button type="button" onClick={() => setPending(null)} className="px-2 py-1 text-xs text-muted hover:text-foreground cursor-pointer">{t('sysPol.cancel')}</button></div>
          )}
        </div>
      )}

      {/* Field table: key, sample value, editable name, target, presence in the shape's sample lines */}
      {sorted.length > 0 && (
        <div className="rounded-md border border-border overflow-auto max-h-56" data-testid="span-fields-table">
          <table className="w-full text-xs text-left">
            <thead className="bg-surface-2/60 text-muted sticky top-0">
              <tr>
                <th className="py-1.5 px-2 font-semibold">{t('pipeWiz.select.colKey')}</th>
                <th className="py-1.5 px-2 font-semibold">{t('pipeWiz.select.colValue')}</th>
                <th className="py-1.5 px-2 font-semibold">{t('pipeWiz.select.colName')}</th>
                <th className="py-1.5 px-2 font-semibold">{t('pipeWiz.select.colTarget')}</th>
                <th className="py-1.5 px-2" />
              </tr>
            </thead>
            <tbody className="divide-y divide-border">
              {sorted.map((sp) => {
                const pr = presence(sp);
                return (
                  <tr key={`${sp.start}-${sp.end}`} data-testid={`span-row-${sp.name}`}>
                    <td className="py-1 px-2 font-mono">{sp.key || '—'}</td>
                    <td className="py-1 px-2 font-mono break-all max-w-[220px]">{line.slice(sp.start, sp.end).slice(0, 60)}</td>
                    <td className="py-1 px-2">
                      <NameInput value={sp.name} taken={(n) => taken(n, sp)} onCommit={(n) => rename(sp, n)} testId={`span-rename-${sp.name}`} />
                    </td>
                    <td className="py-1 px-2">
                      <select value={isCanon(sp.name) ? sp.name : '__extra'} onChange={(e) => rename(sp, e.target.value === '__extra' ? keyToName(sp.key || sp.name) : e.target.value)}
                        data-testid={`span-target-${sp.name}`} className="w-full bg-surface-2 border border-border rounded-md p-1 text-xs">
                        <option value="__extra">{t('pipeWiz.select.toExtraNamed', { name: isCanon(sp.name) ? keyToName(sp.key || t('pipeWiz.select.fieldWord')) : sp.name })}</option>
                        {TARGET_KEYS.map((k) => <option key={k} value={k} disabled={k !== sp.name && taken(k, sp)}>{label(k)}</option>)}
                      </select>
                      {pr && pr.n < pr.of && (
                        <p className="mt-0.5 text-2xs text-warning flex items-center gap-1" data-testid={`span-presence-${sp.name}`}>
                          <AlertTriangle className="w-3 h-3" aria-hidden />{t('pipeWiz.select.presence', { n: pr.n, of: pr.of, key: sp.key || '' })}
                        </p>
                      )}
                    </td>
                    <td className="py-1 px-2 text-right">
                      <button type="button" onClick={() => onChange(spans.filter((x) => x !== sp))} title={t('pipeWiz.select.remove')} className="p-1 text-muted hover:text-danger cursor-pointer"><X className="w-3.5 h-3.5" /></button>
                    </td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}

/** Name editing: local while typing; applied on Enter or blur when valid. */
function NameInput({ value, taken, onCommit, testId }: { value: string; taken: (n: string) => boolean; onCommit: (n: string) => void; testId: string }) {
  const [v, setV] = useState(value);
  useEffect(() => setV(value), [value]);
  const ok = IDENT.test(v.trim()) && !taken(v.trim());
  const commit = () => { if (ok && v.trim() !== value) onCommit(v.trim()); else setV(value); };
  return (
    <input value={v} onChange={(e) => setV(e.target.value)} onBlur={commit} onKeyDown={(e) => { if (e.key === 'Enter') { e.preventDefault(); commit(); } }}
      className={`w-full min-w-[90px] bg-surface-2 border rounded-md px-1.5 py-0.5 text-xs font-mono ${ok || v === value ? 'border-border' : 'border-danger'}`} data-testid={testId} />
  );
}
