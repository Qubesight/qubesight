// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Small mindmap-specific formatters and the operation-class palette.

type TFunc = (key: string, params?: Record<string, string | number>) => string;

/** Formats seconds compactly, e.g. "5m 49s" (i18n keys mindmap.dur.*). */
export function fmtDuration(sec: number, t: TFunc): string {
  if (!isFinite(sec) || sec < 0) return '—';
  const s = Math.round(sec);
  if (s < 60) return t('mindmap.dur.s', { s });
  const m = Math.floor(s / 60);
  if (m < 60) return s % 60 ? t('mindmap.dur.ms', { m, s: s % 60 }) : t('mindmap.dur.m', { m });
  const h = Math.floor(m / 60);
  if (h < 48) return m % 60 ? t('mindmap.dur.hm', { h, m: m % 60 }) : t('mindmap.dur.h', { h });
  return t('mindmap.dur.d', { d: Math.floor(h / 24), h: h % 24 });
}

/**
 * Colors per operation class. Tailwind classes are written out in full so they end up in the compiled CSS. The palette is small and
 * meaningful: read (info), insert/execute (success), update (warning), delete (danger), schema/privilege (primary), admin/other (neutral).
 * `dot` is the same color as a CSS variable (no hard-coded hex; follows the theme).
 */
const TONE = {
  info: { bar: 'bg-info', chip: 'bg-surface-2 text-info border-border', dot: 'var(--info)' },
  success: { bar: 'bg-success', chip: 'bg-surface-2 text-success border-border', dot: 'var(--success)' },
  warning: { bar: 'bg-warning', chip: 'bg-surface-2 text-warning border-border', dot: 'var(--warning)' },
  danger: { bar: 'bg-danger', chip: 'bg-surface-2 text-danger border-border', dot: 'var(--danger)' },
  primary: { bar: 'bg-primary', chip: 'bg-surface-2 text-primary border-border', dot: 'var(--primary)' },
  neutral: { bar: 'bg-tertiary', chip: 'bg-surface-2 text-muted border-border', dot: 'var(--tertiary)' },
};

const CLASS_STYLE: Record<string, { bar: string; chip: string; dot: string }> = {
  SELECT: TONE.info,
  SESSION: TONE.info,
  INSERT: TONE.success,
  EXEC: TONE.success,
  PROC: TONE.success,
  UPDATE: TONE.warning,
  DELETE: TONE.danger,
  TRUNCATE: TONE.danger,
  DCL: TONE.primary,
  DDL: TONE.primary,
  TCL: TONE.primary,
  ADMIN: TONE.neutral,
  OTHER: TONE.neutral,
};

export function classStyle(cls?: string) {
  return CLASS_STYLE[cls || 'OTHER'] || CLASS_STYLE.OTHER;
}
