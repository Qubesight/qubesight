// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { createContext, useContext, useEffect, useMemo, useState } from 'react';
import { useAuth } from '@/lib/auth';
import { getStaticLocale, useI18n } from '@/i18n';
import { fetchWithRetry } from '@/lib/api';
import { apiErrorText } from '@/lib/apiError';
import { shapeDate, type DateShape } from '@/lib/zonedInput';

const DEFAULT_TIME_ZONE = 'Europe/Istanbul';
const SUPPORTED_TIME_ZONES = [
  'Europe/Istanbul', 'UTC', 'Europe/London', 'Europe/Berlin',
  'America/New_York', 'America/Chicago', 'America/Los_Angeles',
  'Asia/Dubai', 'Asia/Singapore', 'Asia/Tokyo',
] as const;

/**
 * Selectable time zones: a fixed list + the installation's time zone (the server's default_time_zone; even if not in the list, e.g. America/Denver).
 * The default is the installation's zone, not a fixed Europe/Istanbul.
 */
function selectableTimeZones(installZone?: string | null): string[] {
  const list: string[] = [...SUPPORTED_TIME_ZONES];
  const z = (installZone || '').trim();
  if (z && !list.includes(z) && isValidTimeZone(z)) list.unshift(z);
  return list;
}

function isValidTimeZone(zone: string): boolean {
  try { new Intl.DateTimeFormat('en-US', { timeZone: zone }); return true; } catch { return false; }
}

type TimeZoneContextValue = {
  timeZone: string;
  /** The installation's time zone (in effect while no setting is saved). */
  installTimeZone: string;
  /** Zones selectable in Settings. */
  options: string[];
  setTimeZone: (value: string) => Promise<void>;
  /** formatShape in the Settings time zone and the UI language; minute precision unless the shape says otherwise. */
  formatDateTime: (value: string | Date, shape?: DateShape) => string;
};

const TimeZoneContext = createContext<TimeZoneContextValue | undefined>(undefined);

export function parseServerDate(value: string | Date): Date {
  if (value instanceof Date) return value;
  const input = value.trim();
  const hasZone = /(?:Z|[+-]\d{2}:?\d{2})$/i.test(input);
  const normalized = !hasZone && /^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}/.test(input)
    ? `${input.replace(' ', 'T')}Z`
    : input;
  return new Date(normalized);
}

// The "Display time zone" in Settings; shared with helpers that cannot use hooks (module level).
let activeTimeZone: string = DEFAULT_TIME_ZONE;
/** Active product time zone for module-level helpers (in components prefer useTimeZone().timeZone). */
export const getActiveTimeZone = (): string => activeTimeZone;

/** Formats a date/time in the Settings time zone (the browser time zone is not used). */
export function formatZoned(
  input: string | number | Date | null | undefined,
  options: Intl.DateTimeFormatOptions,
  locale: string = currentIntlLocale(),
): string {
  if (input === null || input === undefined || input === '') return '—';
  const date = typeof input === 'number' ? new Date(input) : parseServerDate(input);
  if (Number.isNaN(date.getTime())) return String(input);
  return new Intl.DateTimeFormat(locale, { hour12: false, ...options, timeZone: activeTimeZone }).format(date);
}
/** Intl locale name for the selected app language (EN en-US, TR tr-TR). Calls that give no locale use this. */
function currentIntlLocale(): string {
  return getStaticLocale() === 'en' ? 'en-US' : 'tr-TR';
}

export type { DateShape } from '@/lib/zonedInput';

/** The one date-time shape of the UI (see shapeDate in zonedInput.ts), in the Settings time zone unless one is given. */
export function formatShape(
  input: string | number | Date | null | undefined,
  shape: DateShape = {},
  locale: string = currentIntlLocale(),
  timeZone: string = activeTimeZone,
): string {
  if (input === null || input === undefined || input === '') return '—';
  const date = typeof input === 'number' ? new Date(input) : parseServerDate(input);
  if (Number.isNaN(date.getTime())) return String(input);
  return shapeDate(date, shape, locale, timeZone);
}

export const formatZonedDate = (v: Parameters<typeof formatZoned>[0], l: string = currentIntlLocale()) => formatShape(v, { time: 'none' }, l);
export const formatZonedTime = (v: Parameters<typeof formatZoned>[0], l: string = currentIntlLocale()) => formatShape(v, { date: false, time: 'second' }, l);
/** Date and time with seconds (event and audit lists). */
export const formatZonedDateTime = (v: Parameters<typeof formatZoned>[0], l: string = currentIntlLocale()) => formatShape(v, { time: 'second' }, l);

export function TimeZoneProvider({ children }: { children: React.ReactNode }) {
  const [timeZone, setTimeZoneState] = useState(DEFAULT_TIME_ZONE);
  const [installTimeZone, setInstallTimeZone] = useState('');
  activeTimeZone = timeZone;
  const { isAuthenticated, user } = useAuth();
  // While the password change / MFA enrollment gate is open the server also rejects this endpoint (403); when the gate lifts (gated=false) the setting is read.
  const gated = !!(user?.must_change_password || user?.mfa_enrollment_required);
  // Formatting such as month names follows the UI language (the time zone is a separate setting).
  const { t, locale } = useI18n();
  const intlLocale = locale === 'en' ? 'en-US' : 'tr-TR';

  useEffect(() => {
    if (!isAuthenticated || gated) return;
    let cancelled = false;
    void fetchWithRetry<{ time_zone: string; default_time_zone?: string }>('/api/v1/system/time-zone', { useCache: false }).then((result) => {
      const zone = result.data?.time_zone;
      const install = result.data?.default_time_zone || '';
      if (cancelled || !result.ok) return;
      if (install && isValidTimeZone(install)) setInstallTimeZone(install);
      if (zone && selectableTimeZones(install).includes(zone)) setTimeZoneState(zone);
    });
    return () => { cancelled = true; };
  }, [isAuthenticated, gated]);

  const value = useMemo<TimeZoneContextValue>(() => ({
    timeZone,
    installTimeZone,
    options: selectableTimeZones(installTimeZone),
    setTimeZone: async (next) => {
      if (!selectableTimeZones(installTimeZone).includes(next)) throw new Error(t('settings.timezone.errors.invalid'));
      const result = await fetchWithRetry<{ time_zone: string; error?: string }>('/api/v1/system/time-zone', {
        method: 'POST', headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ time_zone: next }), maxRetries: 0,
      });
      if (!result.ok || result.data?.time_zone !== next) {
        throw new Error((result.ok ? result.data?.error : apiErrorText(result.error)) || t('settings.timezone.errors.saveFailed'));
      }
      setTimeZoneState(next);
    },
    formatDateTime: (input, shape = {}) => formatShape(input, shape, intlLocale, timeZone),
  }), [timeZone, installTimeZone, intlLocale, t]);

  return <TimeZoneContext.Provider value={value}>{children}</TimeZoneContext.Provider>;
}

export function useTimeZone() {
  const value = useContext(TimeZoneContext);
  if (!value) throw new Error('useTimeZone must be used within TimeZoneProvider');
  return value;
}
