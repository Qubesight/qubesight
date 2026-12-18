// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Display text of built-in reports: report_name is a Turkish identifier (record, delivery, filter key) and never changes; the catalog
// also provides name_en / description_en / category_en for built-in reports. In English these are shown; the user's own
// reports and built-in templates whose description they edited stay as written.

import { useCallback, useMemo } from 'react';
import { useI18n } from '@/i18n';

export type ReportTextFields = {
  report_name: string;
  description?: string;
  category?: string;
  name_en?: string;
  description_en?: string;
  category_en?: string;
};

export function useReportText() {
  const { locale } = useI18n();
  const en = locale === 'en';
  const name = useCallback((r?: ReportTextFields | null) => (!r ? '' : en && r.name_en ? r.name_en : r.report_name), [en]);
  const description = useCallback(
    (r?: ReportTextFields | null) => (!r ? undefined : en && r.description_en ? r.description_en : r.description),
    [en],
  );
  const category = useCallback(
    (r?: ReportTextFields | null) => (!r ? undefined : en && r.category_en ? r.category_en : r.category),
    [en],
  );
  return useMemo(() => ({ name, description, category }), [name, description, category]);
}
