// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useEffect, useState } from 'react';
import { useI18n } from '@/i18n';
import { useTheme } from '@/components/ThemeProvider';
import SegmentedFilter from '@/components/ui/SegmentedFilter';

// Language, theme and text size: Settings > General and My account render this same component, so both write the same i18n and theme
// context and stay in sync. idPrefix only separates the test ids.
function Seg<T extends string>({ label, value, options, onPick, testId }: { label: string; value: T; options: { v: T; text: string }[]; onPick: (v: T) => void; testId: string }) {
  return (
    <div className="flex items-center gap-3">
      <span className="w-28 shrink-0 text-xs text-muted">{label}</span>
      <SegmentedFilter
        label={label}
        value={value}
        onChange={(id) => onPick(id as T)}
        testId={testId}
        options={options.map((o) => ({ id: o.v, label: o.text, testId: `${testId}-${o.v}` }))}
      />
    </div>
  );
}

export default function AppearanceSettings({ idPrefix = 'appearance' }: { idPrefix?: string }) {
  const { t, locale, setLocale } = useI18n();
  const { theme, setTheme } = useTheme();
  const [size, setSizeState] = useState<'normal' | 'large'>('normal');
  useEffect(() => { try { setSizeState(localStorage.getItem('qubesight-text-size') === 'large' ? 'large' : 'normal'); } catch { /* no storage: keep the default */ } }, []);
  const setSize = (v: 'normal' | 'large') => {
    setSizeState(v);
    try { localStorage.setItem('qubesight-text-size', v); } catch { /* the in-memory state is enough */ }
    document.documentElement.classList.toggle('text-large', v === 'large');
  };
  return (
    <div className="space-y-2.5" data-testid={`${idPrefix}-group`}>
      <Seg label={t('sidebarX.appearance.language')} value={locale} onPick={setLocale} testId={`${idPrefix}-language`}
        options={[{ v: 'tr', text: t('mfa.account.language.tr') }, { v: 'en', text: t('mfa.account.language.en') }]} />
      <Seg label={t('sidebarX.appearance.theme')} value={theme} onPick={setTheme} testId={`${idPrefix}-theme`}
        options={[{ v: 'light', text: t('sidebarX.theme.light') }, { v: 'dark', text: t('sidebarX.theme.dark') }]} />
      <Seg label={t('sidebarX.appearance.textSize')} value={size} onPick={setSize} testId={`${idPrefix}-textsize`}
        options={[{ v: 'normal', text: t('sidebarX.appearance.textNormal') }, { v: 'large', text: t('sidebarX.appearance.textLarge') }]} />
    </div>
  );
}
